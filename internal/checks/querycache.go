package checks

// Ported from mariadb_query_cache_info of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// QueryCacheCheck lists the MariaDB query cache entries when the QUERY_CACHE_INFO plugin is active.
type QueryCacheCheck struct{}

func init() { register(QueryCacheCheck{}) }

func (QueryCacheCheck) Name() string { return "query_cache" }

func (QueryCacheCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Query cache"
	// perl: prints a skip line on other servers; the check does not apply there.
	if !p.MariaDB() && !strings.Contains(strings.ToLower(p.V("version_comment")), "mariadb") {
		return nil
	}
	status, err := p.One(ctx, "SELECT PLUGIN_STATUS FROM information_schema.PLUGINS WHERE PLUGIN_NAME = 'QUERY_CACHE_INFO'")
	if err != nil {
		return []mytuner.Advice{queryFailed("query_cache.plugin-query-failed", section, "the QUERY_CACHE_INFO plugin status", err)}
	}
	if status != "ACTIVE" {
		return []mytuner.Advice{{ID: "query_cache.info-plugin-inactive", Level: mytuner.Info, Section: section, Title: "QUERY_CACHE_INFO off",
			Message: "The QUERY_CACHE_INFO plugin is not active or not installed.", DocRef: "https://mariadb.com/kb/en/query_cache_info-plugin/"}}
	}
	out := []mytuner.Advice{{ID: "query_cache.info-plugin-active", Level: mytuner.OK, Section: section, Title: "QUERY_CACHE_INFO on",
		Message: "The QUERY_CACHE_INFO plugin is installed and active."}}
	r, err := p.Query(ctx, "SELECT statement_schema, LEFT(statement_text, 80), result_blocks_count, result_blocks_size FROM information_schema.query_cache_info")
	if err != nil {
		return append(out, queryFailed("query_cache.entries-query-failed", section, "the query cache entries", err))
	}
	if len(r.Rows) == 0 {
		return append(out, mytuner.Advice{ID: "query_cache.no-entries", Level: mytuner.Info, Section: section, Title: "Query cache empty",
			Message: "No query is in the query cache."})
	}
	var lines []string
	for _, row := range r.Rows {
		if len(row) < 4 {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s | %s | %s blocks | %s", row[0], strings.Join(strings.Fields(row[1]), " "), row[2], hrBytes(num(row[3]))))
	}
	return append(out, mytuner.Advice{ID: "query_cache.entries", Level: mytuner.Info, Section: section, Title: "Query cache entries",
		Message: fmt.Sprintf("The query cache holds %d queries.", len(r.Rows)),
		Detail:  "Schema | Query (first 80 characters) | Blocks | Size\n" + statsDetailList(lines)})
}
