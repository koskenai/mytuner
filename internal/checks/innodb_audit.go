package checks

// Ported from audit_innodb_ahi and audit_table_definition_cache of MySQLTuner-perl,
// with their call sites in mysql_innodb and mysql_stats.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// InnoDBAHICheck audits the adaptive hash index hit ratio and its partitions.
type InnoDBAHICheck struct{}

// TableDefinitionCacheCheck audits table_definition_cache evictions.
type TableDefinitionCacheCheck struct{}

func init() { register(InnoDBAHICheck{}, TableDefinitionCacheCheck{}) }

func (InnoDBAHICheck) Name() string { return "innodb_ahi" }

// innodbMySQLTrue is is_mysql_true: 1, ON, YES, TRUE, ENABLE or ENABLED.
func innodbMySQLTrue(v string) bool {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "1", "ON", "YES", "TRUE", "ENABLE", "ENABLED":
		return true
	}
	return false
}

// innodbMySQLFalse is is_mysql_false: 0, OFF, NO, FALSE, DISABLE or DISABLED.
func innodbMySQLFalse(v string) bool {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "0", "OFF", "NO", "FALSE", "DISABLE", "DISABLED":
		return true
	}
	return false
}

func (InnoDBAHICheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "InnoDB adaptive hash index"
	var out []mytuner.Advice
	// The Perl calls the audit from mysql_innodb, after the return for a server without InnoDB.
	if p.V("have_innodb") != "YES" {
		return out
	}
	if !innodbMySQLTrue(innodbOr(p, "innodb_adaptive_hash_index", "OFF")) {
		return out
	}
	hits, misses := innodbAHISearches(ctx, p)
	parts, inst := 1.0, 1.0
	if p.VHas("innodb_adaptive_hash_index_parts") {
		parts = p.VN("innodb_adaptive_hash_index_parts")
	}
	if p.VHas("innodb_buffer_pool_instances") {
		inst = p.VN("innodb_buffer_pool_instances")
	}
	if total := hits + misses; total > 50000 {
		if ratio := hits / total * 100; ratio < 15.0 {
			out = append(out, mytuner.Advice{ID: "innodb_ahi.low-hit-ratio", Level: mytuner.Warn, Section: section, Title: "Low adaptive hash index hit ratio",
				Message: fmt.Sprintf("The adaptive hash index served %.2f%% of %.0f searches, below 15%%.", ratio, total),
				Detail:  "Consider setting innodb_adaptive_hash_index=OFF on write-heavy workloads to remove the latch overhead and free memory.",
				DocRef:  p.docVar("innodb_adaptive_hash_index")})
		}
	}
	if inst > 1 && parts == 1 {
		out = append(out, mytuner.Advice{ID: "innodb_ahi.single-partition", Level: mytuner.Warn, Section: section, Title: "Adaptive hash index in one partition",
			Message: fmt.Sprintf("innodb_adaptive_hash_index_parts is 1 with %.0f buffer pool instances.", inst),
			Detail:  "Increase innodb_adaptive_hash_index_parts (for example to 8, or to the number of buffer pool instances) to reduce btr_search_latch contention.",
			DocRef:  p.docVar("innodb_adaptive_hash_index_parts")})
	}
	return out
}

// innodbAHISearches returns the searches that the adaptive hash index served and the
// searches that went to the B-tree.
//
// perl: reads Innodb_adaptive_hash_searches and Innodb_adaptive_hash_searches_btree from
// SHOW GLOBAL STATUS, which neither server has, so the hit ratio never fired. MariaDB names
// them Innodb_adaptive_hash_hash_searches and Innodb_adaptive_hash_non_hash_searches. MySQL
// has them only in information_schema.INNODB_METRICS.
func innodbAHISearches(ctx context.Context, p *Probe) (float64, float64) {
	if p.SHas("Innodb_adaptive_hash_searches") {
		return p.SN("Innodb_adaptive_hash_searches"), p.SN("Innodb_adaptive_hash_searches_btree")
	}
	if p.SHas("Innodb_adaptive_hash_hash_searches") {
		return p.SN("Innodb_adaptive_hash_hash_searches"), p.SN("Innodb_adaptive_hash_non_hash_searches")
	}
	if p.MariaDB() {
		return 0, 0
	}
	r, err := p.Query(ctx, "SELECT NAME, COUNT FROM information_schema.INNODB_METRICS WHERE NAME IN ('adaptive_hash_searches', 'adaptive_hash_searches_btree')")
	if err != nil {
		return 0, 0
	}
	var hits, misses float64
	for _, row := range r.Rows {
		if len(row) < 2 {
			continue
		}
		switch row[0] {
		case "adaptive_hash_searches":
			hits = num(row[1])
		case "adaptive_hash_searches_btree":
			misses = num(row[1])
		}
	}
	return hits, misses
}

func (TableDefinitionCacheCheck) Name() string { return "table_definition_cache" }

func (TableDefinitionCacheCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "Table definition cache"
	var out []mytuner.Advice
	tdc := p.VN("table_definition_cache")
	open, opened := p.SN("Open_table_definitions"), p.SN("Opened_table_definitions")
	uptime := 1.0
	if p.SHas("Uptime") {
		uptime = p.SN("Uptime")
	}
	if tdc <= 0 || uptime <= 0 {
		return out
	}
	fill := open / tdc * 100
	rate := opened / uptime
	if fill >= 90.0 && rate > 5.0 && opened > tdc*2 {
		suggest := float64(int64(tdc * 1.5))
		if suggest < 2000 {
			suggest = 2000
		}
		out = append(out, mytuner.Advice{ID: "table_definition_cache.high-eviction", Level: mytuner.Warn, Section: section, Title: "Table definition cache thrashing",
			Message: fmt.Sprintf("table_definition_cache is %.1f%% full (%.0f of %.0f). The server opens %.1f table definitions per second.", fill, open, tdc, rate),
			Detail:  fmt.Sprintf("Increase table_definition_cache (now %.0f) to at least %.0f to reduce table definition disk reads and mutex waits.", tdc, suggest),
			DocRef:  p.docVar("table_definition_cache")})
	}
	return out
}
