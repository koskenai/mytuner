package checks

// Ported from mysql_tables of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// TablesCheck lists the user tables with their engine, indexes and columns, and finds
// tables with no index at all.
type TablesCheck struct{}

func init() { register(TablesCheck{}) }

func (TablesCheck) Name() string { return "tables" }

func (TablesCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Tables"
	if !p.GE(5, 5, 0) {
		return []mytuner.Advice{{ID: "tables.version-too-old", Level: mytuner.Info, Section: section,
			Title:   "Table metrics not available",
			Message: "This server version has no table column metrics in information_schema. The check does not run."}}
	}
	// perl: the Perl runs one index query and one column query per table. One query with
	// correlated counts returns the same numbers and honors -schema-limit.
	// PROCEDURE ANALYSE (colstat) is off by default and gone in MySQL 8.0, so it is not ported.
	q := "SELECT t.TABLE_SCHEMA, t.TABLE_NAME, IFNULL(t.ENGINE, ''), " +
		"(SELECT COUNT(DISTINCT s.INDEX_NAME) FROM information_schema.STATISTICS s WHERE s.TABLE_SCHEMA = t.TABLE_SCHEMA AND s.TABLE_NAME = t.TABLE_NAME), " +
		"(SELECT COUNT(*) FROM information_schema.COLUMNS c WHERE c.TABLE_SCHEMA = t.TABLE_SCHEMA AND c.TABLE_NAME = t.TABLE_NAME) " +
		"FROM information_schema.TABLES t WHERE t.TABLE_TYPE = 'BASE TABLE' AND t.TABLE_SCHEMA NOT IN (" + schemaSystemDBsPercona + ") " +
		"ORDER BY t.TABLE_SCHEMA, t.TABLE_NAME" + schemaLimitSQL(p)
	rows, err := schemaRows(ctx, p, q, 5)
	if err != nil {
		return []mytuner.Advice{queryFailed("tables.list-query-failed", section, "the table list", err)}
	}
	if len(rows) == 0 {
		return nil
	}
	var out []mytuner.Advice
	var inv, noIndex []string
	dbs := map[string]bool{}
	for _, r := range rows {
		dbs[r[0]] = true
		inv = append(inv, fmt.Sprintf("%s.%s (%s): %.0f indexes, %.0f columns", r[0], r[1], dash(r[2]), num(r[3]), num(r[4])))
		if num(r[3]) == 0 {
			noIndex = append(noIndex, r[0]+"."+r[1])
		}
	}
	out = append(out, mytuner.Advice{ID: "tables.inventory", Level: mytuner.Info, Section: section,
		Title:   "User tables",
		Message: fmt.Sprintf("%d base tables in %d databases.%s", len(rows), len(dbs), schemaLimitNote(p, len(rows))),
		Detail:  schemaList(inv)})
	if len(noIndex) > 0 {
		out = append(out, mytuner.Advice{ID: "tables.no-index", Level: mytuner.Warn, Section: section,
			Title:   "Tables without any index",
			Message: fmt.Sprintf("%d tables have no index defined: %s.", len(noIndex), strings.Join(schemaFirstN(noIndex), ", ")),
			Detail:  "Add at least a primary key on each of these tables."})
	}
	return out
}
