package checks

// Ported from mysql_indexes of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// IndexesCheck lists the indexes with the worst selectivity, databases without indexes and
// indexes that performance_schema never saw used.
type IndexesCheck struct{}

func init() { register(IndexesCheck{}) }

func (IndexesCheck) Name() string { return "indexes" }

func (IndexesCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Indexes"
	if !p.GE(5, 5, 0) {
		return []mytuner.Advice{{ID: "indexes.version-too-old", Level: mytuner.Info, Section: section,
			Title:   "Index metrics not available",
			Message: "This server version has no index metrics in information_schema. The check is skipped."}}
	}
	var out []mytuner.Advice
	const skip = "('mysql', 'information_schema', 'performance_schema')"

	// The ten indexes with the worst selectivity.
	sel, err := schemaRows(ctx, p, `SELECT CONCAT(t.TABLE_SCHEMA, '.', t.TABLE_NAME), CONCAT(s.INDEX_NAME, '(', s.COLUMN_NAME, ')'),
 s.SEQ_IN_INDEX, s2.max_columns, s.CARDINALITY, t.TABLE_ROWS, s.INDEX_TYPE,
 ROUND(((s.CARDINALITY / IFNULL(t.TABLE_ROWS, 0.01)) * 100), 2) AS sel
FROM information_schema.STATISTICS s
 INNER JOIN information_schema.TABLES t ON s.TABLE_SCHEMA = t.TABLE_SCHEMA AND s.TABLE_NAME = t.TABLE_NAME
 INNER JOIN (
  SELECT TABLE_SCHEMA, TABLE_NAME, INDEX_NAME, MAX(SEQ_IN_INDEX) AS max_columns
  FROM information_schema.STATISTICS
  WHERE TABLE_SCHEMA NOT IN `+skip+` AND INDEX_TYPE <> 'FULLTEXT'
  GROUP BY TABLE_SCHEMA, TABLE_NAME, INDEX_NAME
 ) AS s2 ON s.TABLE_SCHEMA = s2.TABLE_SCHEMA AND s.TABLE_NAME = s2.TABLE_NAME AND s.INDEX_NAME = s2.INDEX_NAME
WHERE t.TABLE_SCHEMA NOT IN `+skip+`
 AND t.TABLE_ROWS > 10
 AND s.CARDINALITY IS NOT NULL
 AND (s.CARDINALITY / IFNULL(t.TABLE_ROWS, 0.01)) < 8.00
ORDER BY sel
LIMIT 10`, 8)
	if err != nil {
		out = append(out, queryFailed("indexes.selectivity-query-failed", section, "the index selectivity", err))
	} else if len(sel) > 0 {
		var inv, low []string
		for _, r := range sel {
			line := fmt.Sprintf("%s on %s: %s of %s columns, cardinality %s, %s rows, type %s, selectivity %s%%",
				r[1], r[0], r[2], r[3], r[4], r[5], r[6], r[7])
			inv = append(inv, line)
			if num(r[7]) < 25 {
				low = append(low, fmt.Sprintf("%s on %s: %s%%", r[1], r[0], r[7]))
			}
		}
		out = append(out, mytuner.Advice{ID: "indexes.worst-selectivity", Level: mytuner.Info, Section: section,
			Title:   "Indexes with the worst selectivity",
			Message: fmt.Sprintf("The %d indexes with the lowest share of distinct values.", len(sel)),
			Detail:  schemaList(inv)})
		if len(low) > 0 {
			out = append(out, mytuner.Advice{ID: "indexes.low-selectivity", Level: mytuner.Warn, Section: section,
				Title:   "Indexes with low selectivity",
				Message: fmt.Sprintf("%d indexes have a selectivity below 25%%.", len(low)),
				Detail:  schemaDetail("An index with few distinct values rarely helps a query. Check whether each one is needed.", low),
				DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/mysql-indexes.html"})
		}
	}

	// Indexes per database.
	// perl: the Perl lists every index of every database; the counts per database are enough here.
	per, err := schemaRows(ctx, p, "SELECT t.TABLE_SCHEMA, SUM(t.TABLE_TYPE = 'BASE TABLE'), "+
		"(SELECT COUNT(DISTINCT s.TABLE_NAME, s.INDEX_NAME) FROM information_schema.STATISTICS s WHERE s.INDEX_SCHEMA = t.TABLE_SCHEMA AND s.INDEX_NAME IS NOT NULL) "+
		"FROM information_schema.TABLES t WHERE t.TABLE_SCHEMA NOT IN ("+schemaSystemDBsPercona+") "+
		"GROUP BY t.TABLE_SCHEMA ORDER BY t.TABLE_SCHEMA", 3)
	if err != nil {
		out = append(out, queryFailed("indexes.per-database-query-failed", section, "the indexes of each database", err))
	} else if len(per) > 0 {
		var inv, none []string
		total := 0.0
		for _, r := range per {
			total += num(r[2])
			inv = append(inv, fmt.Sprintf("%s: %.0f indexes on %.0f tables", r[0], num(r[2]), num(r[1])))
			if num(r[2]) == 0 && num(r[1]) > 1 {
				none = append(none, r[0])
			}
		}
		out = append(out, mytuner.Advice{ID: "indexes.per-database", Level: mytuner.Info, Section: section,
			Title:   "Indexes per database",
			Message: fmt.Sprintf("%.0f indexes in %d databases.", total, len(per)),
			Detail:  schemaList(inv)})
		if len(none) > 0 {
			out = append(out, mytuner.Advice{ID: "indexes.database-without-index", Level: mytuner.Warn, Section: section,
				Title:   "Databases without indexes",
				Message: fmt.Sprintf("%d databases have several tables and no index: %s.", len(none), strings.Join(schemaFirstN(none), ", ")),
				Detail:  "Add indexes on the tables of these databases."})
		}
	}

	if p.V("performance_schema") != "ON" {
		return out
	}
	unused, err := schemaRows(ctx, p, "SELECT CONCAT(object_schema, '.', object_name), index_name "+
		"FROM performance_schema.table_io_waits_summary_by_index_usage "+
		"WHERE index_name IS NOT NULL AND count_star = 0 AND index_name <> 'PRIMARY' "+
		"AND object_schema NOT IN "+skip+" ORDER BY count_star, object_schema, object_name"+schemaLimitSQL(p), 2)
	if err != nil {
		out = append(out, queryFailed("indexes.unused-query-failed", section, "the unused indexes", err))
	} else if len(unused) > 0 {
		var l []string
		for _, r := range unused {
			l = append(l, fmt.Sprintf("%s on %s", r[1], r[0]))
		}
		out = append(out, mytuner.Advice{ID: "indexes.unused", Level: mytuner.Warn, Section: section,
			Title:   "Unused indexes",
			Message: fmt.Sprintf("%d indexes were not used since the server started.", len(unused)),
			Detail:  schemaDetail("Remove unused indexes. Check first that the uptime covers the whole workload, including monthly jobs.", l),
			DocRef:  "https://dev.mysql.com/doc/refman/8.4/en/performance-schema-table-io-waits-summary-by-index-usage-table.html"})
	}
	return out
}
