package checks

// Ported from check_query_anti_patterns of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// AntiPatternsCheck finds statement digests that scan whole tables or create temporary
// tables on disk, from performance_schema.
type AntiPatternsCheck struct{}

func init() { register(AntiPatternsCheck{}) }

func (AntiPatternsCheck) Name() string { return "anti_patterns" }

// The catalog queries are left out: they are mostly mytuner's own.
const antiPatternsExclude = "AND (SCHEMA_NAME IS NULL OR SCHEMA_NAME NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')) " +
	"AND DIGEST_TEXT NOT LIKE '%information\\_schema%' AND DIGEST_TEXT NOT LIKE '%performance\\_schema%' AND DIGEST_TEXT NOT LIKE '%`sys`%' AND DIGEST_TEXT NOT LIKE 'SHOW %' AND DIGEST_TEXT NOT LIKE '%`mysql` .%' "

func (AntiPatternsCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Query anti-patterns"
	if !p.GE(5, 6, 0) {
		return []mytuner.Advice{{ID: "anti_patterns.version-too-old", Level: mytuner.Info, Section: section, Title: "Anti-patterns not checked",
			Message: "The performance_schema analysis needs MySQL or MariaDB 5.6 or later."}}
	}
	pfs := p.V("performance_schema")
	if !p.VHas("performance_schema") {
		pfs, _ = p.One(ctx, "SELECT @@performance_schema")
		if pfs == "1" {
			pfs = "ON"
		}
	}
	if !strings.EqualFold(strings.TrimSpace(pfs), "ON") {
		return []mytuner.Advice{{ID: "anti_patterns.pfs-off", Level: mytuner.Info, Section: section, Title: "Anti-patterns not checked",
			Message: "performance_schema is disabled.", DocRef: p.docVar("performance_schema")}}
	}
	var out []mytuner.Advice

	// Full table scans.
	r, err := p.Query(ctx, "SELECT digest_text, count_star, sum_no_index_used, sum_no_good_index_used "+
		"FROM performance_schema.events_statements_summary_by_digest "+
		"WHERE (sum_no_index_used > 0 OR sum_no_good_index_used > 0) "+antiPatternsExclude+
		"ORDER BY sum_no_index_used DESC LIMIT 5")
	switch {
	case err != nil:
		out = append(out, queryFailed("anti_patterns.full-scans-query-failed", section, "the statement digests with full scans", err))
	case len(r.Rows) > 0:
		var lines []string
		for _, row := range r.Rows {
			if len(row) >= 3 {
				lines = append(lines, fmt.Sprintf("[full scan %s of %s] %s", row[2], row[1], antiPatternsDigest(row[0])))
			}
		}
		out = append(out, mytuner.Advice{ID: "anti_patterns.full-scans", Level: mytuner.Warn, Section: section, Title: "Queries with full table scans",
			Message: fmt.Sprintf("%d statement digests run full table scans.", len(r.Rows)),
			Detail:  strings.Join(lines, "\n") + "\nOptimize these queries. Use EXPLAIN to find the missing indexes."})
	default:
		out = append(out, mytuner.Advice{ID: "anti_patterns.no-full-scans", Level: mytuner.OK, Section: section, Title: "No full scan patterns",
			Message: "No statement digest shows full table scans."})
	}

	// Temporary tables on disk.
	r, err = p.Query(ctx, "SELECT digest_text, count_star, sum_created_tmp_disk_tables "+
		"FROM performance_schema.events_statements_summary_by_digest "+
		"WHERE sum_created_tmp_disk_tables > 0 "+antiPatternsExclude+
		"ORDER BY sum_created_tmp_disk_tables DESC LIMIT 5")
	switch {
	case err != nil:
		out = append(out, queryFailed("anti_patterns.disk-tmp-query-failed", section, "the statement digests with disk temporary tables", err))
	case len(r.Rows) > 0:
		var lines []string
		for _, row := range r.Rows {
			if len(row) >= 3 {
				lines = append(lines, fmt.Sprintf("[disk temp %s of %s] %s", row[2], row[1], antiPatternsDigest(row[0])))
			}
		}
		out = append(out, mytuner.Advice{ID: "anti_patterns.disk-tmp-tables", Level: mytuner.Warn, Section: section, Title: "Queries with disk temporary tables",
			Message: fmt.Sprintf("%d statement digests create temporary tables on disk.", len(r.Rows)),
			Detail:  strings.Join(lines, "\n") + "\nFind the queries that create the most temporary tables on disk. Optimize them, or raise tmp_table_size."})
	}
	return out
}

// antiPatternsDigest collapses white space and keeps the first 100 characters.
func antiPatternsDigest(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > 100 {
		return string(r[:100]) + "..."
	}
	return s
}
