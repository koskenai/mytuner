package checks

// Ported from mysql_databases of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// DatabasesCheck sizes the user databases and looks for mixed engines, collations and charsets.
type DatabasesCheck struct{}

func init() { register(DatabasesCheck{}) }

func (DatabasesCheck) Name() string { return "databases" }

const schemaDocTables = "https://dev.mysql.com/doc/refman/8.4/en/information-schema-tables-table.html"

func (DatabasesCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Databases"
	var out []mytuner.Advice
	if !p.GE(5, 5, 0) {
		return []mytuner.Advice{{ID: "databases.version-too-old", Level: mytuner.Info, Section: section,
			Title:   "Database metrics not available",
			Message: "This server version has no database metrics in information_schema. The check does not run."}}
	}
	const skip = "('mysql', 'performance_schema', 'information_schema', 'sys')"

	dbs, err := p.Lines(ctx, "SELECT SCHEMA_NAME FROM information_schema.SCHEMATA WHERE SCHEMA_NAME NOT IN "+skip+" ORDER BY SCHEMA_NAME")
	if err != nil {
		return append(out, queryFailed("databases.list-query-failed", section, "the database list", err))
	}

	// All user databases together.
	tot, err := schemaRows(ctx, p, "SELECT SUM(TABLE_ROWS), SUM(DATA_LENGTH), SUM(INDEX_LENGTH), SUM(DATA_LENGTH+INDEX_LENGTH), "+
		"SUM(TABLE_TYPE = 'BASE TABLE'), SUM(TABLE_TYPE = 'VIEW') FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN "+skip, 6)
	if err != nil {
		out = append(out, queryFailed("databases.total-query-failed", section, "the size of the user databases", err))
	} else if len(tot) > 0 {
		t := tot[0]
		nIdx, _ := p.One(ctx, "SELECT COUNT(DISTINCT TABLE_SCHEMA, TABLE_NAME, INDEX_NAME) FROM information_schema.STATISTICS WHERE TABLE_SCHEMA NOT IN "+skip)
		charsets, _ := p.Lines(ctx, "SELECT DISTINCT CHARACTER_SET_NAME FROM information_schema.COLUMNS WHERE CHARACTER_SET_NAME IS NOT NULL AND TABLE_SCHEMA NOT IN "+skip)
		colls, _ := p.Lines(ctx, "SELECT DISTINCT TABLE_COLLATION FROM information_schema.TABLES WHERE TABLE_COLLATION IS NOT NULL AND TABLE_SCHEMA NOT IN "+skip)
		engines, _ := p.Lines(ctx, "SELECT DISTINCT ENGINE FROM information_schema.TABLES WHERE ENGINE IS NOT NULL AND TABLE_SCHEMA NOT IN "+skip)
		data, idx, size := num(t[1]), num(t[2]), num(t[3])
		detail := []string{
			fmt.Sprintf("Tables: %.0f", num(t[4])),
			fmt.Sprintf("Views: %.0f", num(t[5])),
			fmt.Sprintf("Indexes: %.0f", num(nIdx)),
			fmt.Sprintf("Charsets: %d (%s)", len(charsets), strings.Join(charsets, ", ")),
			fmt.Sprintf("Collations: %d (%s)", len(colls), strings.Join(colls, ", ")),
			fmt.Sprintf("Rows: %.0f", num(t[0])),
			fmt.Sprintf("Data: %s (%s%%)", hrBytes(data), pctS(data, size)),
			fmt.Sprintf("Indexes: %s (%s%%)", hrBytes(idx), pctS(idx, size)),
			fmt.Sprintf("Engines: %d (%s)", len(engines), strings.Join(engines, ", ")),
		}
		out = append(out, mytuner.Advice{ID: "databases.summary", Level: mytuner.Info, Section: section,
			Title:   "User databases",
			Message: fmt.Sprintf("User databases: %d, with %s of data and indexes.", len(dbs), hrBytes(size)),
			Detail:  strings.Join(detail, "\n"), DocRef: schemaDocTables})
	}
	if len(dbs) == 0 {
		return out
	}

	// One row per database. The Perl runs these queries once per database; grouping gives the same values.
	// With -schema-limit the rows come from the first SchemaLimit tables only.
	src := "information_schema.TABLES WHERE TABLE_SCHEMA NOT IN " + skip
	read := ""
	if p.SchemaLimit > 0 {
		src = "(SELECT TABLE_SCHEMA, TABLE_NAME, TABLE_ROWS, DATA_LENGTH, INDEX_LENGTH, ENGINE, TABLE_COLLATION, TABLE_TYPE FROM information_schema.TABLES " +
			"WHERE TABLE_SCHEMA NOT IN " + skip + " ORDER BY TABLE_SCHEMA, TABLE_NAME" + schemaLimitSQL(p) + ") t"
		if n, err := p.One(ctx, "SELECT COUNT(*) FROM "+src); err == nil {
			read = schemaLimitNote(p, int(num(n)))
		}
	}
	per, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, SUM(TABLE_ROWS), SUM(DATA_LENGTH), SUM(INDEX_LENGTH), SUM(DATA_LENGTH+INDEX_LENGTH), "+
		"COUNT(DISTINCT ENGINE), COUNT(TABLE_NAME), COUNT(DISTINCT TABLE_COLLATION), SUM(TABLE_TYPE = 'BASE TABLE'), SUM(TABLE_TYPE = 'VIEW'), "+
		"GROUP_CONCAT(DISTINCT ENGINE ORDER BY ENGINE SEPARATOR ', ') "+
		"FROM "+src+" GROUP BY TABLE_SCHEMA ORDER BY TABLE_SCHEMA", 11)
	if err != nil {
		return append(out, queryFailed("databases.per-database-query-failed", section, "the size of each database", err))
	}
	colWhere := "TABLE_SCHEMA NOT IN " + skip
	if p.SchemaLimit > 0 {
		names := []string{"''"}
		for _, r := range per {
			names = append(names, my.QuoteLiteral(r[0]))
		}
		colWhere = "TABLE_SCHEMA IN (" + strings.Join(names, ", ") + ")"
	}
	type colInfo struct{ charsets, colls []string }
	cols := map[string]colInfo{}
	if rows, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, GROUP_CONCAT(DISTINCT CHARACTER_SET_NAME ORDER BY CHARACTER_SET_NAME SEPARATOR ','), "+
		"GROUP_CONCAT(DISTINCT COLLATION_NAME ORDER BY COLLATION_NAME SEPARATOR ',') FROM information_schema.COLUMNS "+
		"WHERE "+colWhere+" GROUP BY TABLE_SCHEMA", 3); err != nil {
		out = append(out, queryFailed("databases.columns-query-failed", section, "the column charsets", err))
	} else {
		split := func(s string) []string {
			if s = schemaNull(s); s == "" {
				return nil
			}
			return strings.Split(s, ",")
		}
		for _, r := range rows {
			cols[r[0]] = colInfo{split(r[1]), split(r[2])}
		}
	}

	var inv, noTables, idxBig, mixedEng, mixedColl, mixedCS, mixedColColl []string
	withTables := 0
	for _, r := range per {
		db := r[0]
		data, idx, size := num(r[2]), num(r[3]), num(r[4])
		nTables := num(r[8])
		inv = append(inv, fmt.Sprintf("%s: %.0f tables, %.0f views, %.0f rows, data %s (%s%%), indexes %s (%s%%), engines %s",
			db, nTables, num(r[9]), num(r[1]), hrBytes(data), pctS(data, size), hrBytes(idx), pctS(idx, size), dash(schemaNull(r[10]))))
		if nTables == 0 {
			noTables = append(noTables, db)
			continue
		}
		withTables++
		if schemaIsNumeric(r[2]) && schemaIsNumeric(r[3]) && data < idx {
			idxBig = append(idxBig, fmt.Sprintf("%s: data %s, indexes %s", db, hrBytes(data), hrBytes(idx)))
		}
		// perl: the Perl reports the engine count twice (COUNT(DISTINCT ENGINE) at positions 5 and 8);
		// both lines say the same thing, so they are one advice here.
		if num(r[5]) > 1 {
			mixedEng = append(mixedEng, fmt.Sprintf("%s: %.0f engines (%s)", db, num(r[5]), schemaNull(r[10])))
		}
		if num(r[7]) > 1 {
			mixedColl = append(mixedColl, fmt.Sprintf("%s: %.0f collations", db, num(r[7])))
		}
		ci := cols[db]
		if len(ci.charsets) > 1 {
			mixedCS = append(mixedCS, fmt.Sprintf("%s: %s", db, strings.Join(ci.charsets, ", ")))
		}
		if len(ci.colls) > 1 {
			mixedColColl = append(mixedColColl, fmt.Sprintf("%s: %s", db, strings.Join(ci.colls, ", ")))
		}
	}
	if len(inv) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.per-database", Level: mytuner.Info, Section: section,
			Title:   "Database sizes",
			Message: fmt.Sprintf("%d databases hold tables or views.%s", len(inv), read),
			Detail:  schemaList(inv), DocRef: schemaDocTables})
	}
	if len(noTables) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.no-tables", Level: mytuner.Warn, Section: section,
			Title:   "Databases without tables",
			Message: fmt.Sprintf("%d databases have no base table: %s.", len(noTables), strings.Join(schemaFirstN(noTables), ", ")),
			Detail:  "Drop the database when nothing uses it."})
	}
	if len(idxBig) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.index-larger-than-data", Level: mytuner.Warn, Section: section,
			Title:   "Indexes larger than data",
			Message: fmt.Sprintf("In %d databases the indexes use more space than the data.", len(idxBig)),
			Detail:  schemaDetail("Find the redundant or unused indexes in these databases.", idxBig)})
	}
	if withTables == 0 {
		return out
	}
	if len(mixedEng) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.mixed-engines", Level: mytuner.Warn, Section: section,
			Title:   "Several storage engines in one database",
			Message: fmt.Sprintf("%d databases mix storage engines.", len(mixedEng)),
			Detail:  schemaDetail("Use one storage engine (InnoDB is a good choice) for all tables in each of these databases.", mixedEng)})
	} else {
		out = append(out, mytuner.Advice{ID: "databases.single-engine", Level: mytuner.OK, Section: section,
			Title: "One storage engine per database", Message: "Each database uses one storage engine for all its tables."})
	}
	if len(mixedColl) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.mixed-table-collations", Level: mytuner.Warn, Section: section,
			Title:   "Several table collations in one database",
			Message: fmt.Sprintf("%d databases have tables with different collations.", len(mixedColl)),
			Detail:  schemaDetail("Use the same collation for all tables in each of these databases.", mixedColl)})
	} else {
		out = append(out, mytuner.Advice{ID: "databases.single-table-collation", Level: mytuner.OK, Section: section,
			Title: "One table collation per database", Message: "Each database uses one collation for all its tables."})
	}
	if len(mixedCS) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.mixed-column-charsets", Level: mytuner.Warn, Section: section,
			Title:   "Several column charsets in one database",
			Message: fmt.Sprintf("%d databases have text columns with different charsets.", len(mixedCS)),
			Detail:  schemaDetail("Use one charset for the columns of each of these databases where possible.", mixedCS)})
	} else {
		out = append(out, mytuner.Advice{ID: "databases.single-column-charset", Level: mytuner.OK, Section: section,
			Title: "One column charset per database", Message: "In each database all text columns use the same charset."})
	}
	if len(mixedColColl) > 0 {
		out = append(out, mytuner.Advice{ID: "databases.mixed-column-collations", Level: mytuner.Warn, Section: section,
			Title:   "Several column collations in one database",
			Message: fmt.Sprintf("%d databases have text columns with different collations.", len(mixedColColl)),
			Detail:  schemaDetail("Use one collation for the columns of each of these databases where possible.", mixedColColl)})
	} else {
		out = append(out, mytuner.Advice{ID: "databases.single-column-collation", Level: mytuner.OK, Section: section,
			Title: "One column collation per database", Message: "In each database all text columns use the same collation."})
	}
	return out
}

// schemaIsNumeric matches the Perl test /^\d+(?:\.\d+)?$/.
func schemaIsNumeric(s string) bool {
	if s == "" {
		return false
	}
	dot := false
	for i, c := range s {
		switch {
		case c >= '0' && c <= '9':
		case c == '.' && !dot && i > 0 && i < len(s)-1:
			dot = true
		default:
			return false
		}
	}
	return true
}

// schemaFirstN returns at most schemaMaxItems items for a one-line list.
func schemaFirstN(items []string) []string {
	if len(items) > schemaMaxItems {
		return append(append([]string{}, items[:schemaMaxItems]...), fmt.Sprintf("and %d more", len(items)-schemaMaxItems))
	}
	return items
}
