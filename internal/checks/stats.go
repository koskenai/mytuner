package checks

// Ported from mysql_stats, get_other_process_memory, get_gcache_memory and logical_cpu_cores
// of MySQLTuner-perl.

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

const docTableCache = "https://mariadb.com/kb/en/library/optimizing-table_open_cache/"

// StatsCheck is the main performance section: memory against RAM, slow queries,
// connections, name resolution, query cache, sorts, joins, temporary tables, thread
// cache, table cache, open files, table locks and the binary log cache.
type StatsCheck struct{}

func init() { register(StatsCheck{}) }

func (StatsCheck) Name() string { return "stats" }

func (StatsCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Performance"
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	up := p.SN("Uptime")

	// Uptime and traffic.
	if up < 86400 {
		add(mytuner.Advice{ID: "stats.uptime-under-24h", Level: mytuner.Todo, Title: "Short uptime",
			Message: fmt.Sprintf("The server started %s ago. Recommendations may be inaccurate until it runs for 24 hours.", prettyUptime(up))})
	}
	qps := 0.0
	if up > 0 {
		qps, _ = strconv.ParseFloat(fmt.Sprintf("%.3f", p.SN("Questions")/up), 64)
	}
	add(mytuner.Advice{ID: "stats.activity", Level: mytuner.Info, Title: "Server activity",
		Message: fmt.Sprintf("Up for %s: %s queries (%s qps), %s connections, %s sent, %s received. Reads %.0f%%, writes %.0f%%.",
			prettyUptime(up), hrNum(p.SN("Questions")), hrNum(qps), hrNum(p.SN("Connections")), hrBytesRnd(p.SN("Bytes_sent")), hrBytesRnd(p.SN("Bytes_received")),
			p.C("pct_reads"), p.C("pct_writes"))})

	// Binary log.
	if p.V("log_bin") == "OFF" {
		add(mytuner.Advice{ID: "stats.binlog-disabled", Level: mytuner.Info, Title: "Binary log off", Message: "Binary logging is disabled.", DocRef: p.docVar("log_bin")})
	} else {
		gtid := "OFF"
		if p.VHas("gtid_mode") {
			gtid = p.V("gtid_mode")
		}
		add(mytuner.Advice{ID: "stats.binlog-enabled", Level: mytuner.Info, Title: "Binary log on", Message: fmt.Sprintf("Binary logging is enabled (gtid_mode %s).", gtid), DocRef: p.docVar("log_bin")})
	}

	// Memory summary and buffers.
	other := statsOtherProcessMemory(p)
	var mem []string
	if p.MemoryKnown {
		if h := p.Host; h != nil && h.MemTotal > 0 {
			mem = append(mem, "Host RAM: "+hrBytes(float64(h.MemTotal)), "Memory budget of the server: "+hrBytes(p.PhysicalMemory))
		} else {
			mem = append(mem, "Physical memory: "+hrBytes(p.PhysicalMemory))
		}
	}
	mem = append(mem, "Max server memory: "+hrBytes(p.C("max_peak_memory")))
	if p.Local {
		mem = append(mem, "Other process memory: "+hrBytes(other))
	}
	if v := p.V("temptable_max_ram"); p.VHas("temptable_max_ram") && isInt(v) && !p.MariaDB() && statsTmpEngine(p) == "TempTable" {
		mem = append(mem, fmt.Sprintf("Total buffers: %s global + %s temptable + %s per thread (%s max threads)",
			hrBytes(p.C("server_buffers")), hrBytes(num(v)), hrBytes(p.C("per_thread_buffers_without_tmp")), p.V("max_connections")))
	} else {
		mem = append(mem, fmt.Sprintf("Total buffers: %s global + %s per thread (%s max threads)",
			hrBytes(p.C("server_buffers")), hrBytes(p.C("per_thread_buffers")), p.V("max_connections")))
	}
	mem = append(mem, "Performance_schema max memory: "+hrBytesRnd(p.C("pf_memory")))
	mem = append(mem, "Galera GCache max memory: "+hrBytesRnd(statsGcacheMemory(p)))
	add(mytuner.Advice{ID: "stats.memory-summary", Level: mytuner.Info, Title: "Memory summary",
		Message: fmt.Sprintf("The server can use up to %s with every connection busy.", hrBytes(p.C("max_peak_memory"))),
		Detail:  strings.Join(mem, "\n")})

	buf := []string{
		"Key buffer: " + hrBytes(p.VN("key_buffer_size")),
		"Max tmp table: " + hrBytes(p.C("max_tmp_table_size")),
	}
	if p.VHas("query_cache_type") {
		t := p.V("query_cache_type")
		mode := "ON DEMAND"
		switch {
		case t == "0" || t == "OFF":
			mode = "DISABLED"
		case t == "1":
			mode = "ALL REQUESTS"
		}
		buf = append(buf, "Query cache: "+t+" - "+mode, "Query cache size: "+hrBytes(p.VN("query_cache_size")))
	}
	buf = append(buf,
		"Read buffer (per thread): "+hrBytes(p.VN("read_buffer_size")),
		"Read rnd buffer (per thread): "+hrBytes(p.VN("read_rnd_buffer_size")),
		"Sort buffer (per thread): "+hrBytes(p.VN("sort_buffer_size")),
		"Thread stack (per thread): "+hrBytes(p.VN("thread_stack")),
		"Join buffer (per thread): "+hrBytes(p.VN("join_buffer_size")))
	if p.V("log_bin") != "OFF" {
		buf = append(buf, "Binlog cache: "+hrBytes(p.VN("binlog_cache_size")))
	}
	add(mytuner.Advice{ID: "stats.buffers", Level: mytuner.Info, Title: "Buffer sizes",
		Message: fmt.Sprintf("Global buffers take %s. Each connection can take %s.", hrBytes(p.C("server_buffers")), hrBytes(p.C("per_thread_buffers"))),
		Detail:  strings.Join(buf, "\n")})

	// Memory against RAM.
	memLevel := func(pctRAM float64) mytuner.Level {
		if pctRAM > 100 {
			return mytuner.Bad
		}
		return mytuner.Warn
	}
	usedMsg := fmt.Sprintf("The maximum memory use of the server until now is %s (%.2f%% of %s).", hrBytes(p.C("max_used_memory")), p.C("pct_max_used_memory"), p.ramName())
	m := strings.ToLower(p.V("version_compile_machine"))
	is32 := m != "" && !strings.Contains(m, "64") && m != "s390x"
	switch {
	case is32 && p.C("max_used_memory") > 2*1024*1024*1024:
		add(mytuner.Advice{ID: "stats.memory-32bit-over-2g", Level: mytuner.Bad, Title: "Over 2 GB on a 32-bit server",
			Message: usedMsg, Detail: "An allocation of more than 2 GB of RAM can make a 32-bit system unstable. Move to a 64-bit build of the server."})
	case !p.MemoryKnown:
		add(mytuner.Advice{ID: "stats.memory-unknown", Level: mytuner.Info, Title: "Host memory unknown",
			Message: fmt.Sprintf("The server can use up to %s, but the RAM of its host is unknown.", hrBytes(p.C("max_peak_memory"))),
			Detail:  "Run mytuner on the database host with -os-inspect, or pass -forcemem, to compare memory use with RAM."})
	case p.C("pct_max_used_memory") > 85:
		add(mytuner.Advice{ID: "stats.memory-used-high", Level: memLevel(p.C("pct_max_used_memory")), Title: "High memory use", Message: usedMsg})
	default:
		add(mytuner.Advice{ID: "stats.memory-used-ok", Level: mytuner.OK, Title: "Memory used", Message: usedMsg})
	}
	if p.MemoryKnown {
		possible := fmt.Sprintf("The most memory the server can use is %s (%.2f%% of %s).", hrBytes(p.C("max_peak_memory")), p.C("pct_max_physical_memory"), p.ramName())
		if p.C("pct_max_physical_memory") > 85 {
			add(mytuner.Advice{ID: "stats.memory-possible-high", Level: memLevel(p.C("pct_max_physical_memory")), Title: "High possible memory use",
				Message: possible, Detail: "Reduce the memory use of the server for system stability. Lower max_connections or the per-thread buffers."})
		} else {
			add(mytuner.Advice{ID: "stats.memory-possible-ok", Level: mytuner.OK, Title: "Possible memory use", Message: possible})
		}
		if p.PhysicalMemory < p.C("max_peak_memory")+other {
			add(mytuner.Advice{ID: "stats.memory-overall-exceeds-ram", Level: mytuner.Bad, Title: "Memory use above RAM",
				Message: fmt.Sprintf("The server memory (%s) plus other processes (%s) exceeds %s (%s).", hrBytes(p.C("max_peak_memory")), hrBytes(other), p.ramName(), hrBytes(p.PhysicalMemory)),
				Detail:  "Dedicate this server to the database for the highest performance."})
		} else {
			add(mytuner.Advice{ID: "stats.memory-overall-ok", Level: mytuner.OK, Title: "Memory fits in RAM",
				Message: fmt.Sprintf("The server memory (%s) plus other processes (%s) fits in %s (%s).", hrBytes(p.C("max_peak_memory")), hrBytes(other), p.ramName(), hrBytes(p.PhysicalMemory))})
		}
	}

	// Slow queries.
	slow := fmt.Sprintf("%.0f%% of queries are slow (%s of %s).", p.C("pct_slow_queries"), hrNum(p.SN("Slow_queries")), hrNum(p.SN("Questions")))
	if p.C("pct_slow_queries") > 5 {
		add(mytuner.Advice{ID: "stats.slow-queries-high", Level: mytuner.Warn, Title: "Many slow queries", Message: slow,
			Detail: "Find them in the slow query log and add indexes or rewrite them.", DocRef: p.docVar("long_query_time")})
	} else {
		add(mytuner.Advice{ID: "stats.slow-queries-ok", Level: mytuner.OK, Title: "Slow queries", Message: slow})
	}
	if p.VN("long_query_time") > 10 {
		add(mytuner.Advice{ID: "stats.long-query-time-high", Level: mytuner.Todo, Title: "long_query_time above 10",
			Message: fmt.Sprintf("long_query_time is %s seconds.", p.V("long_query_time")), Detail: "Set long_query_time to 10 or less.", DocRef: p.docVar("long_query_time")})
	}
	slowVar := "slow_query_log"
	if !p.VHas(slowVar) {
		slowVar = "log_slow_queries"
	}
	if p.VHas(slowVar) && statsMySQLFalse(p.V(slowVar)) {
		add(mytuner.Advice{ID: "stats.slow-query-log-off", Level: mytuner.Todo, Title: "Slow query log off",
			Message: fmt.Sprintf("%s is %s.", slowVar, p.V(slowVar)), Detail: "Enable the slow query log to troubleshoot bad queries.", DocRef: p.docVar(slowVar)})
	}

	// Connections.
	conn := fmt.Sprintf("The highest connection count was %.0f%% of max_connections (%s of %s).", p.C("pct_connections_used"), dash(p.S("Max_used_connections")), dash(p.V("max_connections")))
	if p.C("pct_connections_used") > 85 {
		add(mytuner.Advice{ID: "stats.connections-high", Level: mytuner.Warn, Title: "Connections near the limit", Message: conn,
			Detail: fmt.Sprintf("Raise max_connections above %s, or lower wait_timeout below %s and interactive_timeout below %s. Reduce or eliminate persistent connections to reduce connection usage.",
				dash(p.V("max_connections")), dash(p.V("wait_timeout")), dash(p.V("interactive_timeout"))), DocRef: p.docVar("max_connections")})
	} else {
		add(mytuner.Advice{ID: "stats.connections-ok", Level: mytuner.OK, Title: "Connection usage", Message: conn})
	}
	aborted := fmt.Sprintf("The server aborted %.2f%% of the connection attempts (%s of %s).", p.C("pct_connections_aborted"), dash(p.S("Aborted_connects")), dash(p.S("Connections")))
	if p.C("pct_connections_aborted") > 3 {
		add(mytuner.Advice{ID: "stats.aborted-connections-high", Level: mytuner.Warn, Title: "Many aborted connections", Message: aborted,
			Detail: "Reduce or eliminate unclosed connections and network issues."})
	} else {
		add(mytuner.Advice{ID: "stats.aborted-connections-ok", Level: mytuner.OK, Title: "Aborted connections", Message: aborted})
	}

	// Name resolution.
	snr := p.V("skip_name_resolve")
	switch {
	case p.V("skip_networking") == "ON":
		add(mytuner.Advice{ID: "stats.name-resolution-skipped-no-network", Level: mytuner.Info, Title: "Name resolution not tested",
			Message: "skip_networking is ON, so the name resolution test does not apply."})
	case !p.VHas("skip_name_resolve"):
		add(mytuner.Advice{ID: "stats.name-resolution-skipped-no-var", Level: mytuner.Info, Title: "Name resolution not tested",
			Message: "The server has no skip_name_resolve variable."})
	// perl: the cPanel files are read on the host that runs the tool even for a remote server.
	case p.Local && statsCPanel():
		if snr != "OFF" && snr != "" && snr != "0" {
			add(mytuner.Advice{ID: "stats.cpanel-skip-name-resolve", Level: mytuner.Warn, Title: "skip_name_resolve on cPanel",
				Message: fmt.Sprintf("This is a cPanel/Flex host and skip_name_resolve is %s.", snr),
				Detail:  "cPanel recommends that skip-name-resolve stays disabled (OFF). See https://support.cpanel.net/hc/en-us/articles/21664293830423."})
		}
	case snr != "ON" && snr != "1":
		add(mytuner.Advice{ID: "stats.name-resolution-active", Level: mytuner.Warn, Title: "Name resolution on",
			Message: "The server makes a reverse name lookup for each new connection. This can decrease performance.",
			Detail:  "Configure your accounts with IP addresses or subnets only. Then set skip_name_resolve=ON.", DocRef: p.docVar("skip_name_resolve")})
	}

	// Query cache.
	switch {
	case !p.GE(4, 0, 0):
		add(mytuner.Advice{ID: "stats.query-cache-upgrade", Level: mytuner.Todo, Title: "No query cache", Message: "Upgrade MySQL to version 4+ to use the query cache."})
	case !p.MariaDB() && p.GE(8, 0, 0):
		add(mytuner.Advice{ID: "stats.query-cache-removed", Level: mytuner.Info, Title: "No query cache", Message: "MySQL 8.0 removed the query cache."})
	case p.VN("query_cache_size") < 1 || p.V("query_cache_type") == "OFF":
		add(mytuner.Advice{ID: "stats.query-cache-disabled", Level: mytuner.OK, Title: "Query cache off",
			Message: "The query cache is disabled. This prevents mutex contention on multiprocessor machines.", DocRef: p.docVar("query_cache_type")})
	case p.SN("Com_select") == 0:
		add(mytuner.Advice{ID: "stats.query-cache-no-selects", Level: mytuner.Warn, Title: "Query cache not measurable",
			Message: "mytuner cannot analyze the query cache because no SELECT statement ran."})
	default:
		// MDEV-4981: in MariaDB, Com_select includes the query cache hits.
		total := p.SN("Com_select")
		if !p.MariaDB() {
			total += p.SN("Qcache_hits")
		}
		eff := fmt.Sprintf("Query cache efficiency is %.1f%% (%s cached of %s selects).", p.C("query_cache_efficiency"), hrNum(p.SN("Qcache_hits")), hrNum(total))
		if p.C("query_cache_efficiency") < 20 {
			add(mytuner.Advice{ID: "stats.query-cache-low-efficiency", Level: mytuner.Warn, Title: "Query cache inefficient", Message: eff,
				Detail: "Set query_cache_size=0 and query_cache_type=0. The query cache adds mutex contention.", DocRef: p.docVar("query_cache_type")})
		} else {
			add(mytuner.Advice{ID: "stats.query-cache-efficiency-ok", Level: mytuner.OK, Title: "Query cache efficiency", Message: eff})
			prunes := fmt.Sprintf("The query cache prunes %.0f entries per day.", p.C("query_cache_prunes_per_day"))
			if p.C("query_cache_prunes_per_day") > 98 {
				d := fmt.Sprintf("Raise query_cache_size above %s.", hrBytesRnd(p.VN("query_cache_size")))
				if p.VN("query_cache_size") >= 128*1024*1024 {
					d += " A query cache size over 128M may decrease performance."
				}
				add(mytuner.Advice{ID: "stats.query-cache-prunes-high", Level: mytuner.Warn, Title: "Query cache prunes", Message: prunes, Detail: d, DocRef: p.docVar("query_cache_size")})
			} else {
				add(mytuner.Advice{ID: "stats.query-cache-prunes-ok", Level: mytuner.OK, Title: "Query cache prunes", Message: prunes})
			}
		}
	}

	// Sorts.
	sorts := fmt.Sprintf("%.0f%% of sorts needed a temporary table (%s merge passes of %s sorts).", p.C("pct_temp_sort_table"), hrNum(p.SN("Sort_merge_passes")), hrNum(p.C("total_sorts")))
	switch {
	case p.C("total_sorts") == 0:
		add(mytuner.Advice{ID: "stats.no-sorts", Level: mytuner.OK, Title: "Sorts", Message: "No sort needed a temporary table."})
	case p.C("pct_temp_sort_table") > 10:
		add(mytuner.Advice{ID: "stats.sort-temp-tables-high", Level: mytuner.Warn, Title: "Sorts on temporary tables", Message: sorts,
			Detail: fmt.Sprintf("Raise sort_buffer_size above %s and read_rnd_buffer_size above %s.", hrBytesRnd(p.VN("sort_buffer_size")), hrBytesRnd(p.VN("read_rnd_buffer_size"))),
			DocRef: p.docVar("sort_buffer_size")})
	default:
		add(mytuner.Advice{ID: "stats.sort-temp-tables-ok", Level: mytuner.OK, Title: "Sorts", Message: sorts})
	}

	// Joins.
	if p.C("joins_without_indexes_per_day") > 250 {
		d := fmt.Sprintf("Raise join_buffer_size above %s, or always use indexes with JOINs. Raise join_buffer_size only until no JOIN runs without an index.", hrBytes(p.VN("join_buffer_size")))
		if p.VN("join_buffer_size") >= 4*1024*1024 {
			d = "Always use indexes with JOINs. join_buffer_size is already 4M or more."
		}
		add(mytuner.Advice{ID: "stats.joins-without-indexes", Level: mytuner.Warn, Title: "Joins without indexes",
			Message: fmt.Sprintf("%.0f joins ran without indexes (%.0f per day).", p.C("joins_without_indexes"), p.C("joins_without_indexes_per_day")),
			Detail:  d, DocRef: p.docVar("join_buffer_size")})
	} else {
		add(mytuner.Advice{ID: "stats.joins-without-indexes-ok", Level: mytuner.OK, Title: "Joins", Message: "Few or no joins ran without indexes."})
	}

	// Temporary tables.
	if p.SN("Created_tmp_tables") > 0 {
		tmp := fmt.Sprintf("The server created %.0f%% of the temporary tables on disk (%s of %s).", p.C("pct_temp_disk"), hrNum(p.SN("Created_tmp_disk_tables")), hrNum(p.SN("Created_tmp_tables")))
		switch {
		case p.C("pct_temp_disk") > 25 && p.C("max_tmp_table_size") < 256*1024*1024:
			add(mytuner.Advice{ID: "stats.tmp-disk-high", Level: mytuner.Warn, Title: "Temporary tables on disk", Message: tmp,
				Detail: fmt.Sprintf("Raise tmp_table_size above %s and max_heap_table_size above %s. Keep the two values equal. Reduce the SELECT DISTINCT queries that have no LIMIT clause.",
					hrBytesRnd(p.VN("tmp_table_size")), hrBytesRnd(p.VN("max_heap_table_size"))), DocRef: p.docVar("tmp_table_size")})
		case p.C("pct_temp_disk") > 25:
			add(mytuner.Advice{ID: "stats.tmp-disk-high-large-tmp", Level: mytuner.Warn, Title: "Temporary tables on disk", Message: tmp,
				Detail: "The temporary table size is already large. Reduce the result set sizes. Reduce the SELECT DISTINCT queries without LIMIT clauses."})
		default:
			add(mytuner.Advice{ID: "stats.tmp-disk-ok", Level: mytuner.OK, Title: "Temporary tables", Message: tmp})
		}
	} else {
		add(mytuner.Advice{ID: "stats.no-tmp-tables", Level: mytuner.OK, Title: "Temporary tables", Message: "The server created no temporary table on disk."})
	}

	// TempTable mmap against the free space of tmpdir, on the local host only.
	if v := p.V("temptable_max_mmap"); isInt(v) && num(v) > 0 && p.Local {
		dir := strings.FieldsFunc(p.V("tmpdir"), func(r rune) bool { return r == ':' || r == ';' })
		first := "/tmp"
		if len(dir) > 0 && dir[0] != "" {
			first = dir[0]
		}
		if avail, ok := statsFreeDiskBytes(first); ok {
			if num(v) > avail {
				add(mytuner.Advice{ID: "stats.temptable-mmap-over-disk", Level: mytuner.Warn, Title: "temptable_max_mmap above free disk",
					Message: fmt.Sprintf("temptable_max_mmap (%s) is greater than the free disk space on %s (%s).", hrBytes(num(v)), first, hrBytes(avail)),
					Detail:  fmt.Sprintf("Reduce temptable_max_mmap, or make more disk space free in %s, to prevent TempTable engine failures.", first), DocRef: p.docVar("temptable_max_mmap")})
			} else {
				add(mytuner.Advice{ID: "stats.temptable-mmap-ok", Level: mytuner.OK, Title: "temptable_max_mmap fits on disk",
					Message: fmt.Sprintf("temptable_max_mmap (%s) fits in the free disk space on %s (%s).", hrBytes(num(v)), first, hrBytes(avail))})
			}
		}
	}

	// Thread cache.
	switch {
	case p.V("have_threadpool") == "YES":
		add(mytuner.Advice{ID: "stats.thread-cache-threadpool", Level: mytuner.Info, Title: "Thread cache unused",
			Message: "The thread pool is on, so the server ignores thread_cache_size."})
	case p.V("thread_cache_size") == "0":
		add(mytuner.Advice{ID: "stats.thread-cache-disabled", Level: mytuner.Warn, Title: "Thread cache off",
			Message: "thread_cache_size is 0, so every connection creates a thread.", Detail: "Set thread_cache_size to 4 as a starting value.", DocRef: p.docVar("thread_cache_size")})
	default:
		tc := fmt.Sprintf("Thread cache hit rate is %.0f%% (%s threads created for %s connections).", p.C("thread_cache_hit_rate"), hrNum(p.SN("Threads_created")), hrNum(p.SN("Connections")))
		if p.C("thread_cache_hit_rate") <= 50 {
			add(mytuner.Advice{ID: "stats.thread-cache-hit-rate-low", Level: mytuner.Warn, Title: "Low thread cache hit rate", Message: tc,
				Detail: fmt.Sprintf("Raise thread_cache_size above %s.", p.V("thread_cache_size")), DocRef: p.docVar("thread_cache_size")})
		} else {
			add(mytuner.Advice{ID: "stats.thread-cache-ok", Level: mytuner.OK, Title: "Thread cache", Message: tc})
		}
	}

	// Table cache.
	if p.SN("Open_tables") > 0 {
		var tcm string
		if !p.SHas("Table_open_cache_hits") {
			tcm = fmt.Sprintf("Table cache hit rate is %.0f%% (%s open of %s opened tables).", p.C("table_cache_hit_rate"), hrNum(p.SN("Open_tables")), hrNum(p.SN("Opened_tables")))
		} else {
			tcm = fmt.Sprintf("Table cache hit rate is %.0f%% (%s hits of %s requests).", p.C("table_cache_hit_rate"), hrNum(p.SN("Table_open_cache_hits")), hrNum(p.SN("Table_open_cache_hits")+p.SN("Table_open_cache_misses")))
		}
		if p.C("table_cache_hit_rate") < 20 {
			tv := "table_cache"
			if p.GE(5, 1, 0) {
				tv = "table_open_cache"
			}
			add(mytuner.Advice{ID: "stats.table-cache-hit-rate-low", Level: mytuner.Warn, Title: "Low table cache hit rate", Message: tcm,
				Detail: fmt.Sprintf("Raise %[1]s above %[2]s in small steps to avoid file descriptor limits. open_files_limit (%[3]s) should stay greater than %[1]s. "+
					"Read https://bit.ly/2Fulv7r before you raise it over 64. On MariaDB, read %[4]s. The scalability problem affects MyISAM only (https://bugs.mysql.com/bug.php?id=49177). MySQL 5.7.9 and newer do not have this problem.",
					tv, dash(p.V(tv)), dash(p.V("open_files_limit")), docTableCache), DocRef: p.docVar(tv)})
			// perl: the MariaDB test reads version, which calculations may have cut; is_mariadb is used here.
			if p.GE(5, 6, 6) && !p.MariaDB() && p.VHas("table_open_cache_instances") {
				// perl: logical_cpu_cores counts the CPUs of the host that runs the tool even for a
				// remote server; here the count is used only for a local server.
				if cpus := statsLogicalCPUs(p); cpus > 1 {
					rec := math.Ceil(float64(cpus) * 0.5)
					if rec > 16 {
						rec = 16
					}
					if p.VN("table_open_cache_instances") < rec {
						add(mytuner.Advice{ID: "stats.table-open-cache-instances-low", Level: mytuner.Warn, Title: "Few table cache instances",
							Message: fmt.Sprintf("table_open_cache_instances is %s, but the recommended value is %.0f for %d CPUs.", p.V("table_open_cache_instances"), rec, cpus),
							Detail:  fmt.Sprintf("Set table_open_cache_instances=%.0f.", rec), DocRef: p.docVar("table_open_cache_instances")})
					}
				}
			} else if p.MariaDB() && p.GE(10, 2, 2) && p.VN("table_open_cache_instances") > 0 {
				add(mytuner.Advice{ID: "stats.table-open-cache-instances-autosized", Level: mytuner.Info, Title: "Table cache instances autosized",
					Message: fmt.Sprintf("MariaDB 10.2.2+ autosizes table_open_cache_instances. The current value is %s.", p.V("table_open_cache_instances")), DocRef: p.docVar("table_open_cache_instances")})
			}
		} else {
			add(mytuner.Advice{ID: "stats.table-cache-ok", Level: mytuner.OK, Title: "Table cache", Message: tcm})
		}
	}

	// Table definition cache against the number of tables. audit_table_definition_cache
	// belongs to the table_definition_cache check.
	if s, err := p.One(ctx, "SELECT COUNT(*) FROM information_schema.tables"); err != nil {
		add(queryFailed("stats.table-count-query-failed", section, "the number of tables", err))
	} else {
		n := num(s)
		switch {
		case !p.VHas("table_definition_cache"):
			add(mytuner.Advice{ID: "stats.no-table-definition-cache", Level: mytuner.Info, Title: "No table_definition_cache", Message: "The server has no table_definition_cache variable."})
		case p.VN("table_definition_cache") == -1:
			add(mytuner.Advice{ID: "stats.table-definition-cache-autosized", Level: mytuner.Info, Title: "table_definition_cache autosized",
				Message: "table_definition_cache is -1 (autosizing).", DocRef: p.docVar("table_definition_cache")})
		case p.VN("table_definition_cache") < n:
			add(mytuner.Advice{ID: "stats.table-definition-cache-low", Level: mytuner.Warn, Title: "table_definition_cache below table count",
				Message: fmt.Sprintf("table_definition_cache (%s) is less than the number of tables (%.0f).", p.V("table_definition_cache"), n),
				Detail:  fmt.Sprintf("Raise table_definition_cache above %.0f, or set it to -1 (autosizing) where supported.", n), DocRef: p.docVar("table_definition_cache")})
		default:
			add(mytuner.Advice{ID: "stats.table-definition-cache-ok", Level: mytuner.OK, Title: "table_definition_cache",
				Message: fmt.Sprintf("table_definition_cache (%s) is at least the number of tables (%.0f).", p.V("table_definition_cache"), n)})
		}
	}

	// Open files.
	files := fmt.Sprintf("%.0f%% of open_files_limit is in use (%s of %s).", p.C("pct_files_open"), hrNum(p.SN("Open_files")), hrNum(p.VN("open_files_limit")))
	if p.C("pct_files_open") > 85 {
		add(mytuner.Advice{ID: "stats.open-files-high", Level: mytuner.Warn, Title: "Open files near the limit", Message: files,
			Detail: fmt.Sprintf("Raise open_files_limit above %s.", p.V("open_files_limit")), DocRef: p.docVar("open_files_limit")})
	} else {
		add(mytuner.Advice{ID: "stats.open-files-ok", Level: mytuner.OK, Title: "Open files", Message: files})
	}

	// Table locks.
	if p.C("pct_table_locks_immediate") < 95 {
		add(mytuner.Advice{ID: "stats.table-locks-waited", Level: mytuner.Warn, Title: "Table lock waits",
			Message: fmt.Sprintf("The server acquired only %.0f%% of the table locks immediately.", p.C("pct_table_locks_immediate")),
			Detail:  "Optimize the queries, use InnoDB, or do both to reduce lock waits."})
	} else {
		add(mytuner.Advice{ID: "stats.table-locks-ok", Level: mytuner.OK, Title: "Table locks",
			Message: fmt.Sprintf("The server acquired %.0f%% of the table locks immediately (%s of %s).", p.C("pct_table_locks_immediate"),
				hrNum(p.SN("Table_locks_immediate")), hrNum(p.SN("Table_locks_waited")+p.SN("Table_locks_immediate")))})
	}

	// Binary log cache.
	if p.CHas("pct_binlog_cache") {
		use, disk := p.SN("Binlog_cache_use"), p.SN("Binlog_cache_disk_use")
		bc := fmt.Sprintf("%.2f%% of binary log cache uses stayed in memory (%.0f of %.0f).", p.C("pct_binlog_cache"), use-disk, use)
		if p.C("pct_binlog_cache") < 90 && use > 0 {
			add(mytuner.Advice{ID: "stats.binlog-cache-small", Level: mytuner.Warn, Title: "Binary log cache spills to disk", Message: bc,
				Detail: fmt.Sprintf("Raise binlog_cache_size from %s to %s.", p.V("binlog_cache_size"), hrBytes(p.VN("binlog_cache_size")+16*1024*1024)), DocRef: p.docVar("binlog_cache_size")})
		} else {
			add(mytuner.Advice{ID: "stats.binlog-cache-ok", Level: mytuner.OK, Title: "Binary log cache", Message: bc})
		}
	}

	// concurrent_insert.
	switch {
	case !p.GE(5, 1, 0):
		add(mytuner.Advice{ID: "stats.concurrent-insert-upgrade", Level: mytuner.Todo, Title: "No asynchronous write", Message: "Upgrade to MySQL 5.5+ to use asynchronous write."})
	// perl: tests for OFF and asks for 'ON', but the values are NEVER, AUTO and ALWAYS (or 0, 1
	// and 2). NEVER and OFF mean off here, and the advice names AUTO.
	case strings.EqualFold(p.V("concurrent_insert"), "OFF") || strings.EqualFold(p.V("concurrent_insert"), "NEVER"):
		add(mytuner.Advice{ID: "stats.concurrent-insert-off", Level: mytuner.Todo, Title: "concurrent_insert off",
			Message: fmt.Sprintf("concurrent_insert is %s.", p.V("concurrent_insert")), Detail: "Set concurrent_insert to AUTO to enable it.", DocRef: p.docVar("concurrent_insert")})
	// perl: an absent variable also asked to enable it; here only a present 0 or empty value does.
	case p.VHas("concurrent_insert") && (p.V("concurrent_insert") == "" || p.V("concurrent_insert") == "0"):
		add(mytuner.Advice{ID: "stats.concurrent-insert-zero", Level: mytuner.Todo, Title: "concurrent_insert off",
			Message: "concurrent_insert is 0.", Detail: "Set concurrent_insert to 1 to enable it.", DocRef: p.docVar("concurrent_insert")})
	}
	return out
}

func statsTmpEngine(p *Probe) string {
	if p.VHas("internal_tmp_mem_storage_engine") {
		return p.V("internal_tmp_mem_storage_engine")
	}
	return "TempTable"
}

// statsMySQLFalse is is_mysql_false.
func statsMySQLFalse(v string) bool {
	switch strings.ToUpper(strings.TrimSpace(v)) {
	case "0", "OFF", "NO", "FALSE", "DISABLE", "DISABLED":
		return true
	}
	return false
}

func statsCPanel() bool {
	for _, f := range []string{"/usr/local/cpanel/cpanel", "/var/cpanel/cpanel.config", "/etc/cpupdate.conf"} {
		if fh, err := os.Open(f); err == nil {
			fh.Close()
			return true
		}
	}
	return false
}

// statsGcacheMemory is get_gcache_memory: gcache.size from wsrep_provider_options, in bytes.
func statsGcacheMemory(p *Probe) float64 {
	for _, o := range strings.Split(p.V("wsrep_provider_options"), ";") {
		k, v, ok := strings.Cut(o, "=")
		if !ok || strings.TrimSpace(k) != "gcache.size" {
			continue
		}
		v = strings.TrimSpace(v)
		mult := 1.0
		switch {
		case strings.HasSuffix(v, "G"):
			mult, v = 1<<30, strings.TrimSuffix(v, "G")
		case strings.HasSuffix(v, "M"):
			mult, v = 1<<20, strings.TrimSuffix(v, "M")
		case strings.HasSuffix(v, "K"):
			mult, v = 1<<10, strings.TrimSuffix(v, "K")
		}
		return num(v) * mult
	}
	return 0
}

var statsProcessor = regexp.MustCompile(`^processor\s*:\s*\d+`)

// statsLogicalCPUs is logical_cpu_cores: the processor lines of /proc/cpuinfo, read only
// when the server runs on this host. It returns 0 when the count is unknown.
func statsLogicalCPUs(p *Probe) int {
	if !p.Local {
		return 0
	}
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return runtime.NumCPU()
	}
	defer f.Close()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if statsProcessor.MatchString(sc.Text()) {
			n++
		}
	}
	if n == 0 {
		return runtime.NumCPU()
	}
	return n
}

var (
	statsSkipDB      = regexp.MustCompile(`(?i)mysqld|mariadbd|garbd`)
	statsSkipSystemd = regexp.MustCompile(`(?i)systemd`)
	statsKThread     = regexp.MustCompile(`\[.*\]`)
)

// statsOtherProcessMemory is get_other_process_memory: the resident memory of every process
// except the database servers, systemd and kernel threads. It reads /proc instead of running
// ps, and only when the server runs on this host.
func statsOtherProcessMemory(p *Probe) float64 {
	if !p.Local {
		return 0
	}
	if h := p.Host; h != nil && h.MemTotal > 0 {
		return hostOtherMemory(h)
	}
	dirs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		return 0
	}
	page := float64(os.Getpagesize())
	total := 0.0
	for _, d := range dirs {
		statm, err := os.ReadFile(d + "/statm")
		if err != nil {
			continue
		}
		f := strings.Fields(string(statm))
		if len(f) < 2 {
			continue
		}
		cmd := ""
		if b, err := os.ReadFile(d + "/cmdline"); err == nil {
			cmd = strings.TrimSpace(string(bytes.ReplaceAll(b, []byte{0}, []byte{' '})))
		}
		if cmd == "" {
			// ps shows a process without a command line, such as a kernel thread, as [comm].
			c, _ := os.ReadFile(d + "/comm")
			cmd = "[" + strings.TrimSpace(string(c)) + "]"
		}
		if statsSkipDB.MatchString(cmd) || statsSkipSystemd.MatchString(cmd) || statsKThread.MatchString(cmd) {
			continue
		}
		total += num(f[1]) * page
	}
	return total
}

// statsPlural returns "1 table" or "3 tables".
func statsPlural(n float64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return strconv.FormatFloat(n, 'f', -1, 64) + " " + word + "s"
}

// statsDetailList joins at most 10 lines and says how many more there are.
func statsDetailList(lines []string) string {
	if len(lines) <= 10 {
		return strings.Join(lines, "\n")
	}
	return strings.Join(lines[:10], "\n") + fmt.Sprintf("\n... and %d more", len(lines)-10)
}

// hostOtherMemory is the memory of the other processes that the server must share. On a shared
// host the budget already leaves it out, so it is 0. A cgroup limit below the RAM leaves room for
// the other processes, so only the part above that room counts.
func hostOtherMemory(h *mytuner.Host) float64 {
	if !h.Dedicated {
		return 0
	}
	room := float64(h.MemTotal) - float64(h.OtherRSS)
	if d := float64(h.Budget) - room; d > 0 {
		return d
	}
	return 0
}
