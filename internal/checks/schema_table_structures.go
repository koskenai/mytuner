package checks

// Ported from mysql_table_structures of MySQLTuner-perl (the checks it runs itself; the
// naming, foreign_keys and modeling checks port the subs it calls at the end).

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// TableStructuresCheck looks for tables without a primary key, weak primary keys, large
// tables without secondary indexes, non-InnoDB tables and non-UTF-8 columns.
type TableStructuresCheck struct{}

func init() { register(TableStructuresCheck{}) }

func (TableStructuresCheck) Name() string { return "table_structures" }

var (
	schemaReInt     = regexp.MustCompile(`(?i)int`)
	schemaReUnsign  = regexp.MustCompile(`(?i)unsigned`)
	schemaReAutoInc = regexp.MustCompile(`(?i)auto_increment`)
	schemaReUUID    = regexp.MustCompile(`(?i)uuid`)
	schemaReBinary  = regexp.MustCompile(`(?i)binary`)
)

const schemaDocPK = "https://dev.mysql.com/doc/refman/8.4/en/innodb-index-types.html"

func (TableStructuresCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Table structures"
	var out []mytuner.Advice
	lim := schemaLimitSQL(p)

	// Tables without a primary or unique key.
	noPK, err := schemaRows(ctx, p, "SELECT c.TABLE_SCHEMA, c.TABLE_NAME FROM information_schema.COLUMNS c "+
		"JOIN information_schema.TABLES t USING (TABLE_SCHEMA, TABLE_NAME) "+
		"WHERE c.TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") AND t.TABLE_TYPE = 'BASE TABLE' "+
		"GROUP BY c.TABLE_SCHEMA, c.TABLE_NAME HAVING SUM(IF(c.COLUMN_KEY IN ('PRI', 'UNI'), 1, 0)) = 0 "+
		"ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME"+lim, 2)
	if err != nil {
		out = append(out, queryFailed("table_structures.no-pk-query-failed", section, "the tables without a primary key", err))
	} else if len(noPK) > 0 {
		var l []string
		for _, r := range noPK {
			l = append(l, r[0]+"."+r[1])
		}
		out = append(out, mytuner.Advice{ID: "table_structures.no-primary-key", Level: mytuner.Warn, Section: section,
			Title:   "Tables without a primary key",
			Message: fmt.Sprintf("%d tables have no primary key.", len(noPK)),
			Detail:  schemaDetail("Give every table an explicit primary key, for performance, maintenance and replication.", l), DocRef: schemaDocPK})
	} else {
		out = append(out, mytuner.Advice{ID: "table_structures.all-have-primary-key", Level: mytuner.OK, Section: section,
			Title: "Primary keys", Message: "All tables have a primary key."})
	}

	// Primary key columns: naming, surrogate key type, UUID storage.
	pks, err := schemaRows(ctx, p, "SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE, c.COLUMN_TYPE, c.EXTRA "+
		"FROM information_schema.COLUMNS c JOIN information_schema.TABLES t USING (TABLE_SCHEMA, TABLE_NAME) "+
		"WHERE t.TABLE_TYPE = 'BASE TABLE' AND c.COLUMN_KEY = 'PRI' AND c.TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") "+
		"ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION"+lim, 6)
	if err != nil {
		out = append(out, queryFailed("table_structures.pk-query-failed", section, "the primary key columns", err))
	} else {
		var naming, surrogate, uuid []string
		namingT, surrogateT := map[string]bool{}, map[string]bool{}
		for _, r := range pks {
			schema, table, col, dt, ct, extra := r[0], r[1], r[2], r[3], r[4], r[5]
			st := schema + "." + table
			if col != "id" && col != table+"_id" {
				naming = append(naming, fmt.Sprintf("%s: '%s'", st, col))
				namingT[st] = true
			}
			if !schemaReInt.MatchString(dt) || !schemaReUnsign.MatchString(ct) ||
				(!schemaReAutoInc.MatchString(extra) && !schemaReAutoInc.MatchString(ct)) {
				if schemaReUUID.MatchString(col) {
					if !schemaReBinary.MatchString(dt) || !strings.Contains(ct, "16") {
						uuid = append(uuid, fmt.Sprintf("%s: '%s' is %s", st, col, ct))
					}
				} else {
					surrogate = append(surrogate, strings.TrimSpace(fmt.Sprintf("%s: '%s' is %s %s", st, col, ct, extra)))
					surrogateT[st] = true
				}
			}
		}
		if len(naming) > 0 {
			out = append(out, mytuner.Advice{ID: "table_structures.pk-naming", Level: mytuner.Warn, Section: section,
				Title:   "Primary key names",
				Message: fmt.Sprintf("In %d tables the primary key is not named 'id' or '<table>_id'.", len(namingT)),
				Detail:  schemaDetail(fmt.Sprintf("Use 'id' or '<table>_id' for the primary key in %d tables.", len(namingT)), naming)})
		}
		if len(surrogate) > 0 {
			out = append(out, mytuner.Advice{ID: "table_structures.pk-not-surrogate", Level: mytuner.Todo, Section: section,
				Title:   "Primary keys that are not surrogate keys",
				Message: fmt.Sprintf("In %d tables the primary key is not BIGINT UNSIGNED AUTO_INCREMENT.", len(surrogateT)),
				Detail:  schemaDetail(fmt.Sprintf("Use BIGINT UNSIGNED AUTO_INCREMENT for the primary key in %d tables.", len(surrogateT)), surrogate),
				DocRef:  schemaDocPK})
		}
		if len(uuid) > 0 {
			out = append(out, mytuner.Advice{ID: "table_structures.uuid-pk-not-binary", Level: mytuner.Warn, Section: section,
				Title:   "UUID primary keys stored as text",
				Message: fmt.Sprintf("%d UUID primary keys are not stored as BINARY(16).", len(uuid)),
				Detail:  schemaDetail("Store UUID primary keys as BINARY(16).", uuid)})
		}
	}

	// Large tables (more than 1 GB) without a secondary index.
	large, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, TABLE_NAME, (DATA_LENGTH + INDEX_LENGTH) FROM information_schema.TABLES t "+
		"WHERE TABLE_TYPE = 'BASE TABLE' AND (DATA_LENGTH + INDEX_LENGTH) > 1024*1024*1024 "+
		"AND (SELECT COUNT(*) FROM information_schema.STATISTICS s WHERE s.TABLE_SCHEMA = t.TABLE_SCHEMA AND s.TABLE_NAME = t.TABLE_NAME AND s.INDEX_NAME != 'PRIMARY') = 0 "+
		"AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY 3 DESC"+lim, 3)
	if err != nil {
		out = append(out, queryFailed("table_structures.large-query-failed", section, "the large tables", err))
	} else if len(large) > 0 {
		var l []string
		for _, r := range large {
			l = append(l, fmt.Sprintf("%s.%s: %s", r[0], r[1], hrBytes(num(r[2]))))
		}
		out = append(out, mytuner.Advice{ID: "table_structures.large-table-no-secondary-index", Level: mytuner.Warn, Section: section,
			Title:   "Large tables without secondary indexes",
			Message: fmt.Sprintf("%d tables are larger than 1 GB and have no secondary index.", len(large)),
			Detail:  schemaDetail("Add secondary indexes to these tables to make their queries faster.", l)})
	}

	// Tables that are not InnoDB.
	nonInno, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, TABLE_NAME, ENGINE FROM information_schema.TABLES t "+
		"WHERE ENGINE <> 'InnoDB' AND t.TABLE_TYPE = 'BASE TABLE' AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") "+
		"ORDER BY TABLE_SCHEMA, TABLE_NAME"+lim, 3)
	if err != nil {
		out = append(out, queryFailed("table_structures.engine-query-failed", section, "the table engines", err))
	} else if len(nonInno) > 0 {
		var l []string
		mem := 0
		for _, r := range nonInno {
			s := fmt.Sprintf("%s.%s: %s", r[0], r[1], r[2])
			if strings.EqualFold(r[2], "MEMORY") {
				s += " (MEMORY tables lose their rows when the server restarts. Use InnoDB in production.)"
				mem++
			}
			l = append(l, s)
		}
		msg := fmt.Sprintf("%d tables do not use InnoDB.", len(nonInno))
		if mem > 0 {
			msg += fmt.Sprintf(" %d of them are MEMORY tables.", mem)
		}
		out = append(out, mytuner.Advice{ID: "table_structures.non-innodb", Level: mytuner.Warn, Section: section,
			Title: "Tables that are not InnoDB", Message: msg,
			Detail: schemaDetail("Convert all tables to InnoDB, for performance and replication.", l),
			DocRef: "https://dev.mysql.com/doc/refman/8.4/en/converting-tables-to-innodb.html"})
	} else {
		out = append(out, mytuner.Advice{ID: "table_structures.all-innodb", Level: mytuner.OK, Section: section,
			Title: "Table engines", Message: "All tables are InnoDB tables."})
	}

	// Text columns that are not UTF-8.
	nonUTF8, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, TABLE_NAME, COLUMN_NAME, CHARACTER_SET_NAME, COLLATION_NAME, DATA_TYPE, CHARACTER_MAXIMUM_LENGTH "+
		"FROM information_schema.COLUMNS WHERE TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") "+
		"AND (CHARACTER_SET_NAME NOT LIKE 'utf8%' OR COLLATION_NAME NOT LIKE 'utf8%') "+
		"ORDER BY TABLE_SCHEMA, TABLE_NAME, ORDINAL_POSITION"+lim, 7)
	if err != nil {
		out = append(out, queryFailed("table_structures.charset-query-failed", section, "the column charsets", err))
	} else if len(nonUTF8) > 0 {
		var l []string
		for _, r := range nonUTF8 {
			l = append(l, fmt.Sprintf("%s.%s.%s: %s(%s) %s %s", r[0], r[1], r[2], r[5], r[6], r[3], r[4]))
		}
		out = append(out, mytuner.Advice{ID: "table_structures.non-utf8-columns", Level: mytuner.Warn, Section: section,
			Title:   "Text columns that are not UTF-8",
			Message: fmt.Sprintf("%d text columns do not use a UTF-8 charset.", len(nonUTF8)),
			Detail:  schemaDetail("Make all text columns UTF-8 (utf8mb4) for encoding support and performance.", l),
			DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/charset-unicode-utf8mb4.html"})
	} else {
		out = append(out, mytuner.Advice{ID: "table_structures.all-utf8", Level: mytuner.OK, Section: section,
			Title: "Column charsets", Message: "All text columns use a UTF-8 charset."})
	}
	return out
}
