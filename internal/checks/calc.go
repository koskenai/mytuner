package checks

import (
	"context"
	"math"
	"regexp"
	"strings"
)

// calculations fills Calc with the same keys as %mycalc of the Perl MySQLTuner.
func (p *Probe) calculations(ctx context.Context) {
	maria := p.MariaDB()
	// version without its suffix, as calculations strips it.
	if v := p.V("version"); v != "" {
		if i := strings.LastIndex(v, "-"); i > 0 {
			p.Var["version"] = v[:i]
		}
	}
	p.perThreadBuffers(maria)
	p.Calc["server_buffers"] = p.serverBuffers()
	pf := p.pfMemory(ctx)
	p.Calc["pf_memory"] = pf
	p.Calc["max_used_memory"] = p.C("server_buffers") + p.C("max_total_per_thread_buffers") + pf
	p.Calc["max_peak_memory"] = p.C("server_buffers") + p.C("total_per_thread_buffers") + pf
	if p.MemoryKnown && p.PhysicalMemory > 0 {
		p.Calc["pct_max_used_memory"] = round2(pct(p.C("max_used_memory"), p.PhysicalMemory))
		p.Calc["pct_max_physical_memory"] = round2(pct(p.C("max_peak_memory"), p.PhysicalMemory))
	}
	p.trafficAndSortRatios()
	p.keyBufferRatios()
	if p.GE(5, 0, 0) {
		if s, err := p.DB.One(ctx, "SELECT IFNULL(SUM(INDEX_LENGTH), 0) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('information_schema') AND ENGINE = 'MyISAM'"); err == nil {
			p.Calc["total_myisam_indexes"] = num(s)
		}
		if s, err := p.DB.One(ctx, "SELECT IFNULL(SUM(INDEX_LENGTH), 0) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('information_schema') AND ENGINE = 'Aria'"); err == nil {
			p.Calc["total_aria_indexes"] = num(s)
		}
	}
	p.queryCacheEfficiency(maria)

	// InnoDB
	if !p.VHas("innodb_log_files_in_group") || p.VN("innodb_log_files_in_group") == 0 {
		p.Var["innodb_log_files_in_group"] = "1"
	}
	if !p.VHas("innodb_buffer_pool_instances") {
		p.Var["innodb_buffer_pool_instances"] = "1"
	}
	if p.V("have_innodb") == "YES" {
		bp := p.VN("innodb_buffer_pool_size")
		switch {
		case p.VHas("innodb_redo_log_capacity") && bp > 0:
			p.Calc["innodb_log_size_pct"] = p.VN("innodb_redo_log_capacity") / bp * 100
		case p.V("innodb_log_file_size") != "" && bp > 0:
			p.Calc["innodb_log_size_pct"] = p.VN("innodb_log_file_size") * p.VN("innodb_log_files_in_group") * 100 / bp
		default:
			p.Calc["innodb_log_size_pct"] = 0
		}
	}
	if !p.VHas("innodb_buffer_pool_size") {
		p.Calc["innodb_log_size_pct"] = 0
		p.Var["innodb_buffer_pool_size"] = "0"
	}
	if !p.SHas("Innodb_buffer_pool_reads") {
		p.Stat["Innodb_buffer_pool_read_requests"], p.Stat["Innodb_buffer_pool_reads"] = "1", "1"
	}
	if p.SHas("Innodb_buffer_pool_read_requests") {
		rr := p.SN("Innodb_buffer_pool_read_requests")
		p.Calc["pct_read_efficiency"] = round2(pct(rr, rr+p.SN("Innodb_buffer_pool_reads")))
	}
	if !p.SHas("Innodb_log_writes") {
		p.Stat["Innodb_log_write_requests"], p.Stat["Innodb_log_writes"] = "1", "1"
	}
	if p.SHas("Innodb_log_write_requests") {
		wr := p.SN("Innodb_log_write_requests")
		p.Calc["pct_write_efficiency"] = round2(pct(wr-p.SN("Innodb_log_writes"), wr))
	}
	if p.SHas("Innodb_buffer_pool_pages_total") {
		t := p.SN("Innodb_buffer_pool_pages_total")
		p.Calc["pct_innodb_buffer_used"] = round2(pct(t-p.SN("Innodb_buffer_pool_pages_free"), t))
	}
	// Binlog cache
	if p.VHas("log_bin") && p.V("log_bin") != "OFF" && p.SHas("Binlog_cache_use") && p.SHas("Binlog_cache_disk_use") {
		u := p.SN("Binlog_cache_use")
		p.Calc["pct_binlog_cache"] = round2(pct(u-p.SN("Binlog_cache_disk_use"), u))
	}
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }
func round1(f float64) float64 { return math.Round(f*10) / 10 }

// posInt returns the variable when it is a positive whole number, else 0.
func (p *Probe) posInt(k string) float64 {
	if v := p.V(k); isInt(v) && num(v) > 0 {
		return num(v)
	}
	return 0
}

// perThreadBuffers is calculate_per_thread_buffers.
func (p *Probe) perThreadBuffers(maria bool) {
	rawTmp, rawHeap := p.posInt("tmp_table_size"), p.posInt("max_heap_table_size")
	maxTmp := rawTmp
	if rawTmp > rawHeap && rawHeap > 0 {
		maxTmp = rawHeap
	}
	per := 0.0
	for _, k := range []string{"read_buffer_size", "read_rnd_buffer_size", "sort_buffer_size", "thread_stack", "join_buffer_size", "binlog_cache_size"} {
		per += p.posInt(k)
	}
	per += maxTmp
	without := per - maxTmp
	engine := p.V("internal_tmp_mem_storage_engine")
	if engine == "" {
		engine = "TempTable"
	}
	maxConn := p.posInt("max_connections")
	used := 0.0
	if v := p.S("Max_used_connections"); isInt(v) && num(v) > 0 {
		used = num(v)
	}
	var total, maxTotal float64
	if ttr := p.posInt("temptable_max_ram"); ttr > 0 && !maria && engine == "TempTable" {
		total = without*maxConn + math.Min(ttr, maxTmp*maxConn)
		maxTotal = without*used + math.Min(ttr, maxTmp*used)
	} else {
		total = per * maxConn
		maxTotal = per * used
	}
	p.Calc["max_tmp_table_size"] = maxTmp
	p.Calc["per_thread_buffers"] = per
	p.Calc["per_thread_buffers_without_tmp"] = without
	p.Calc["total_per_thread_buffers"] = total
	p.Calc["max_total_per_thread_buffers"] = maxTotal
}

// serverBuffers is calculate_server_buffers.
func (p *Probe) serverBuffers() float64 {
	t := 0.0
	for _, k := range []string{"key_buffer_size", "innodb_buffer_pool_size", "innodb_additional_mem_pool_size", "innodb_log_buffer_size", "query_cache_size", "aria_pagecache_buffer_size"} {
		t += p.posInt(k)
	}
	return t
}

var pfsMemory = regexp.MustCompile(`(\d+)\s*$`)

// pfMemory is get_pf_memory: the memory that performance_schema says it uses.
func (p *Probe) pfMemory(ctx context.Context) float64 {
	if !p.VHas("performance_schema") || p.V("performance_schema") == "OFF" {
		return 0
	}
	lines, err := p.DB.Lines(ctx, "SHOW ENGINE PERFORMANCE_SCHEMA STATUS")
	if err != nil {
		return 0
	}
	var hit []string
	for _, l := range lines {
		if strings.Contains(l, "\tperformance_schema.memory\t") {
			hit = append(hit, l)
		}
	}
	if len(hit) != 1 {
		return 0
	}
	if m := pfsMemory.FindStringSubmatch(hit[0]); m != nil {
		return num(m[1])
	}
	return 0
}

// trafficAndSortRatios is calculate_traffic_and_sort_ratios.
func (p *Probe) trafficAndSortRatios() {
	c := p.Calc
	for k, v := range map[string]float64{"pct_slow_queries": 0, "pct_connections_used": 0, "pct_connections_aborted": 0, "total_sorts": 0, "pct_temp_sort_table": 0,
		"joins_without_indexes": 0, "joins_without_indexes_per_day": 0, "pct_temp_disk": 0, "table_cache_hit_rate": 100, "pct_files_open": 0,
		"pct_table_locks_immediate": 100, "thread_cache_hit_rate": 100, "total_reads": 0, "total_writes": 0, "pct_reads": 0, "pct_writes": 0} {
		c[k] = v
	}
	q, conns, up := p.SN("Questions"), p.SN("Connections"), p.SN("Uptime")
	if q > 0 {
		c["pct_slow_queries"] = math.Trunc(p.SN("Slow_queries") / q * 100)
	}
	if mc := p.VN("max_connections"); mc > 0 {
		c["pct_connections_used"] = math.Min(100, math.Trunc(p.SN("Max_used_connections")/mc*100))
	}
	if conns > 0 {
		c["pct_connections_aborted"] = round2(pct(p.SN("Aborted_connects"), conns))
	}
	c["total_sorts"] = p.SN("Sort_scan") + p.SN("Sort_range")
	if c["total_sorts"] > 0 {
		c["pct_temp_sort_table"] = math.Trunc(p.SN("Sort_merge_passes") / c["total_sorts"] * 100)
	}
	c["joins_without_indexes"] = p.SN("Select_range_check") + p.SN("Select_full_join")
	if up > 0 {
		c["joins_without_indexes_per_day"] = math.Trunc(c["joins_without_indexes"] / (up / 86400))
	}
	if ct := p.SN("Created_tmp_tables"); ct > 0 {
		c["pct_temp_disk"] = math.Trunc(p.SN("Created_tmp_disk_tables") / ct * 100)
	}
	if ot := p.SN("Opened_tables"); ot > 0 {
		if !p.SHas("Table_open_cache_hits") {
			c["table_cache_hit_rate"] = math.Trunc(p.SN("Open_tables") * 100 / ot)
		} else if t := p.SN("Table_open_cache_hits") + p.SN("Table_open_cache_misses"); t > 0 {
			c["table_cache_hit_rate"] = math.Trunc(p.SN("Table_open_cache_hits") * 100 / t)
		}
	}
	if ofl := p.VN("open_files_limit"); ofl > 0 {
		c["pct_files_open"] = math.Trunc(p.SN("Open_files") * 100 / ofl)
	}
	if li := p.SN("Table_locks_immediate"); li > 0 {
		if lw := p.SN("Table_locks_waited"); lw > 0 {
			c["pct_table_locks_immediate"] = math.Trunc(li * 100 / (li + lw))
		}
	}
	if conns > 0 {
		c["thread_cache_hit_rate"] = math.Trunc(100 - p.SN("Threads_created")/conns*100)
	}
	if q > 0 {
		c["total_reads"] = p.SN("Com_select")
		c["total_writes"] = p.SN("Com_delete") + p.SN("Com_insert") + p.SN("Com_update") + p.SN("Com_replace")
		if s := c["total_reads"] + c["total_writes"]; s > 0 {
			c["pct_reads"] = math.Trunc(c["total_reads"] / s * 100)
			c["pct_writes"] = 100 - c["pct_reads"]
		} else {
			c["pct_reads"], c["pct_writes"] = 0, 100
		}
	}
}

// keyBufferRatios is calculate_key_buffer_ratios.
func (p *Probe) keyBufferRatios() {
	c := p.Calc
	c["pct_key_buffer_used"], c["pct_keys_from_mem"], c["pct_aria_keys_from_mem"], c["pct_wkeys_from_mem"] = 0, 0, 0, 0
	if p.GE(4, 1, 0) && p.VN("key_buffer_size") > 0 && p.SHas("Key_blocks_unused") && p.VHas("key_cache_block_size") {
		c["pct_key_buffer_used"] = round1((1 - p.SN("Key_blocks_unused")*p.VN("key_cache_block_size")/p.VN("key_buffer_size")) * 100)
	}
	if r := p.SN("Key_read_requests"); r > 0 {
		c["pct_keys_from_mem"] = round1(100 - p.SN("Key_reads")/r*100)
	}
	if r := p.SN("Aria_pagecache_read_requests"); r > 0 {
		c["pct_aria_keys_from_mem"] = round1(100 - p.SN("Aria_pagecache_reads")/r*100)
	}
	if r := p.SN("Key_write_requests"); r > 0 {
		c["pct_wkeys_from_mem"] = round1(p.SN("Key_writes") / r * 100)
	}
}

// queryCacheEfficiency is calculate_query_cache_efficiency.
func (p *Probe) queryCacheEfficiency(maria bool) {
	c := p.Calc
	c["query_cache_efficiency"], c["pct_query_cache_used"], c["query_cache_prunes_per_day"] = 0, 0, 0
	maj := p.Ver.Major
	if maj >= 8 && maj <= 10 && !maria {
		return
	}
	if maj < 4 {
		return
	}
	total := p.SN("Com_select")
	if !maria {
		total += p.SN("Qcache_hits")
	}
	if total > 0 {
		c["query_cache_efficiency"] = round1(p.SN("Qcache_hits") / total * 100)
	}
	if qs := p.VN("query_cache_size"); qs > 0 {
		c["pct_query_cache_used"] = round1(100 - p.SN("Qcache_free_memory")/qs*100)
	}
	if pr, up := p.SN("Qcache_lowmem_prunes"), p.SN("Uptime"); pr > 0 && up > 0 {
		c["query_cache_prunes_per_day"] = math.Trunc(pr / (up / 86400))
	}
}
