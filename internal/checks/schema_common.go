package checks

// Shared helpers of the schema group (databases, tables, table_structures, indexes,
// schema_objects, naming, foreign_keys, modeling). Every name starts with "schema".

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// schemaSystemDBs is the list of system schemas the Perl skips in the structure checks.
const schemaSystemDBs = "'sys', 'mysql', 'performance_schema', 'information_schema'"

// schemaSystemDBsPercona is the list select_user_dbs skips.
const schemaSystemDBsPercona = "'mysql', 'information_schema', 'performance_schema', 'percona', 'sys'"

// schemaMaxItems is the number of items an advice lists in its Detail.
const schemaMaxItems = 10

// schemaLimitSQL returns " LIMIT n" when -schema-limit is set, else "".
func schemaLimitSQL(p *Probe) string {
	if p.SchemaLimit > 0 {
		return " LIMIT " + strconv.Itoa(p.SchemaLimit)
	}
	return ""
}

// schemaRows runs a query and returns its rows. Every row has at least n values,
// so callers can index them without a bounds check.
func schemaRows(ctx context.Context, p *Probe, q string, n int) ([][]string, error) {
	r, err := p.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	out := make([][]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		for len(row) < n {
			row = append(row, "")
		}
		out = append(out, row)
	}
	return out, nil
}

// schemaList joins at most schemaMaxItems items, one per line, and says how many were left out.
func schemaList(items []string) string {
	if len(items) <= schemaMaxItems {
		return strings.Join(items, "\n")
	}
	return strings.Join(items[:schemaMaxItems], "\n") + fmt.Sprintf("\n... and %d more.", len(items)-schemaMaxItems)
}

// schemaDetail puts a recommendation above a list.
func schemaDetail(rec string, items []string) string {
	if len(items) == 0 {
		return rec
	}
	if rec == "" {
		return schemaList(items)
	}
	return rec + "\n" + schemaList(items)
}

// schemaNull turns the NULL text of a query result into "".
func schemaNull(s string) string {
	if s == "NULL" {
		return ""
	}
	return s
}

// schemaLimitNote says that the lists were capped, for the Detail of an inventory advice.
func schemaLimitNote(p *Probe, n int) string {
	if p.SchemaLimit > 0 && n >= p.SchemaLimit {
		return fmt.Sprintf(" The list stops at %d rows (-schema-limit).", p.SchemaLimit)
	}
	return ""
}
