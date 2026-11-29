package checks

// Ported from mysql_naming_conventions, find_dominant_style and get_compatible_styles of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"regexp"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// NamingCheck compares the names of tables, views, indexes and columns with the naming
// style most of them use, and looks for plural table names and unclear boolean and date columns.
type NamingCheck struct{}

func init() { register(NamingCheck{}) }

func (NamingCheck) Name() string { return "naming" }

var schemaStyles = []struct {
	name string
	re   *regexp.Regexp
}{
	{"snake_case", regexp.MustCompile(`^[a-z0-9]+(?:_[a-z0-9]+)*$`)},
	{"camelCase", regexp.MustCompile(`^[a-z0-9]+(?:[A-Z0-9][a-z0-9]*)*$`)},
	{"PascalCase", regexp.MustCompile(`^[A-Z0-9][a-z0-9]*(?:[A-Z0-9][a-z0-9]*)*$`)},
	{"kebab-case", regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)},
	{"UPPER_SNAKE_CASE", regexp.MustCompile(`^[A-Z0-9]+(?:_[A-Z0-9]+)*$`)},
}

var (
	schemaRePlural    = regexp.MustCompile(`(?i)[^s]s$`)
	schemaRePluralOK  = regexp.MustCompile(`(?i)status|address|glass|process`)
	schemaReBoolType  = regexp.MustCompile(`(?i)tinyint\(1\)|bool`)
	schemaReBoolName  = regexp.MustCompile(`^(is_|has_|was_|had_)`)
	schemaReDateType  = regexp.MustCompile(`(?i)date|time`)
	schemaReDateName  = regexp.MustCompile(`(_at|_date|_time)$`)
	schemaDocIdentify = "https://dev.mysql.com/doc/refman/8.4/en/identifiers.html"
)

// schemaStyleFits reports whether name fits the style (get_compatible_styles).
func schemaStyleFits(name, style string) bool {
	for _, s := range schemaStyles {
		if s.name == style {
			return name != "" && s.re.MatchString(name)
		}
	}
	return false
}

// schemaDominantStyle is find_dominant_style: the style most names fit, snake_case on a tie at zero.
func schemaDominantStyle(names []string) string {
	best, max := "snake_case", 0
	for _, s := range schemaStyles {
		n := 0
		for _, name := range names {
			if name != "" && s.re.MatchString(name) {
				n++
			}
		}
		if n > max {
			best, max = s.name, n
		}
	}
	return best
}

func (NamingCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Naming conventions"
	var out []mytuner.Advice
	lim := schemaLimitSQL(p)
	issues := 0
	add := func(a mytuner.Advice, n int) {
		a.Section = section
		a.DocRef = schemaDocIdentify
		out = append(out, a)
		issues += n
	}

	// Tables.
	tables, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, TABLE_NAME FROM information_schema.TABLES WHERE TABLE_TYPE = 'BASE TABLE' "+
		"AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY TABLE_SCHEMA, TABLE_NAME"+lim, 2)
	if err != nil {
		out = append(out, queryFailed("naming.tables-query-failed", section, "the table names", err))
	} else {
		var names, plural, style []string
		for _, r := range tables {
			names = append(names, r[1])
		}
		dom := schemaDominantStyle(names)
		for _, r := range tables {
			if schemaRePlural.MatchString(r[1]) && !schemaRePluralOK.MatchString(r[1]) {
				plural = append(plural, r[0]+"."+r[1])
			}
			if !schemaStyleFits(r[1], dom) {
				style = append(style, r[0]+"."+r[1])
			}
		}
		if len(plural) > 0 {
			add(mytuner.Advice{ID: "naming.plural-table", Level: mytuner.Info, Title: "Plural table names",
				Message: fmt.Sprintf("%d table names look plural.", len(plural)),
				Detail:  schemaDetail(fmt.Sprintf("Use singular names for the %d tables.", len(plural)), plural)}, len(plural))
		}
		if len(style) > 0 {
			add(mytuner.Advice{ID: "naming.table-style", Level: mytuner.Warn, Title: "Table name style",
				Message: fmt.Sprintf("%d table names do not use %s, the style of most tables.", len(style), dom),
				Detail:  schemaDetail(fmt.Sprintf("Use %s for the %d tables.", dom, len(style)), style)}, len(style))
		}
	}

	// Views.
	views, err := schemaRows(ctx, p, "SELECT TABLE_SCHEMA, TABLE_NAME FROM information_schema.TABLES WHERE TABLE_TYPE = 'VIEW' "+
		"AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY TABLE_SCHEMA, TABLE_NAME"+lim, 2)
	if err != nil {
		out = append(out, queryFailed("naming.views-query-failed", section, "the view names", err))
	} else {
		var names, style []string
		for _, r := range views {
			names = append(names, r[1])
		}
		dom := schemaDominantStyle(names)
		for _, r := range views {
			if !schemaStyleFits(r[1], dom) {
				style = append(style, r[0]+"."+r[1])
			}
		}
		if len(style) > 0 {
			add(mytuner.Advice{ID: "naming.view-style", Level: mytuner.Warn, Title: "View name style",
				Message: fmt.Sprintf("%d view names do not use %s, the style of most views.", len(style), dom),
				Detail:  schemaDetail(fmt.Sprintf("Use %s for the %d views.", dom, len(style)), style)}, len(style))
		}
	}

	// Indexes.
	idx, err := schemaRows(ctx, p, "SELECT DISTINCT TABLE_SCHEMA, TABLE_NAME, INDEX_NAME FROM information_schema.STATISTICS WHERE INDEX_NAME != 'PRIMARY' "+
		"AND TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") ORDER BY TABLE_SCHEMA, TABLE_NAME, INDEX_NAME"+lim, 3)
	if err != nil {
		out = append(out, queryFailed("naming.indexes-query-failed", section, "the index names", err))
	} else {
		var names, style []string
		for _, r := range idx {
			names = append(names, r[2])
		}
		dom := schemaDominantStyle(names)
		for _, r := range idx {
			if !schemaStyleFits(r[2], dom) {
				style = append(style, r[0]+"."+r[1]+"."+r[2])
			}
		}
		if len(style) > 0 {
			add(mytuner.Advice{ID: "naming.index-style", Level: mytuner.Warn, Title: "Index name style",
				Message: fmt.Sprintf("%d index names do not use %s, the style of most indexes.", len(style), dom),
				Detail:  schemaDetail(fmt.Sprintf("Use %s for the %d indexes.", dom, len(style)), style)}, len(style))
		}
	}

	// Columns of base tables.
	// perl: the Perl matches /tinyint\(1\)|bool/ against DATA_TYPE, which never holds a
	// length or "bool", so the boolean test never fired. It is matched against COLUMN_TYPE here.
	cols, err := schemaRows(ctx, p, "SELECT c.TABLE_SCHEMA, c.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE, c.COLUMN_TYPE FROM information_schema.COLUMNS c "+
		"JOIN information_schema.TABLES t ON c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME "+
		"WHERE t.TABLE_TYPE = 'BASE TABLE' AND c.TABLE_SCHEMA NOT IN ("+schemaSystemDBs+") "+
		"ORDER BY c.TABLE_SCHEMA, c.TABLE_NAME, c.ORDINAL_POSITION"+lim, 5)
	if err != nil {
		out = append(out, queryFailed("naming.columns-query-failed", section, "the column names", err))
	} else {
		var names, style, boolean, date []string
		for _, r := range cols {
			names = append(names, r[2])
		}
		dom := schemaDominantStyle(names)
		for _, r := range cols {
			full := r[0] + "." + r[1] + "." + r[2]
			if !schemaStyleFits(r[2], dom) {
				style = append(style, full)
			}
			if (schemaReBoolType.MatchString(r[3]) || schemaReBoolType.MatchString(r[4])) && !schemaReBoolName.MatchString(r[2]) {
				boolean = append(boolean, full+" ("+r[4]+")")
			}
			if schemaReDateType.MatchString(r[3]) && !schemaReDateName.MatchString(r[2]) {
				date = append(date, full+" ("+r[3]+")")
			}
		}
		if len(style) > 0 {
			add(mytuner.Advice{ID: "naming.column-style", Level: mytuner.Warn, Title: "Column name style",
				Message: fmt.Sprintf("%d column names do not use %s, the style of most columns.", len(style), dom),
				Detail:  schemaDetail(fmt.Sprintf("Use %s for the %d columns.", dom, len(style)), style)}, len(style))
		}
		if len(boolean) > 0 {
			add(mytuner.Advice{ID: "naming.boolean-prefix", Level: mytuner.Info, Title: "Boolean column names",
				Message: fmt.Sprintf("%d boolean-like columns have no verb prefix such as is_ or has_.", len(boolean)),
				Detail:  schemaDetail("Start boolean column names with is_, has_, was_ or had_.", boolean)}, len(boolean))
		}
		if len(date) > 0 {
			add(mytuner.Advice{ID: "naming.date-suffix", Level: mytuner.Info, Title: "Date and time column names",
				Message: fmt.Sprintf("%d date or time columns have no _at, _date or _time suffix.", len(date)),
				Detail:  schemaDetail("End date and time column names with _at, _date or _time.", date)}, len(date))
		}
	}

	if issues == 0 && len(out) == 0 {
		out = append(out, mytuner.Advice{ID: "naming.no-issues", Level: mytuner.OK, Section: section,
			Title: "Naming conventions", Message: "No naming convention issues found."})
	}
	return out
}
