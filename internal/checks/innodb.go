package checks

// Ported from mysql_innodb of MySQLTuner-perl, with the helpers it uses: cpu_cores,
// logical_cpu_cores, is_docker, the storage part of detect_infrastructure and the
// InnoDB part of check_storage_engines (%enginestats).

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/internal/osinspect"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// InnoDBCheck sizes the buffer pool and the redo log and reviews InnoDB efficiency,
// transactions, flushing and deadlock settings.
type InnoDBCheck struct{}

func init() { register(InnoDBCheck{}) }

func (InnoDBCheck) Name() string { return "innodb" }

const innodbSection = "InnoDB"

func (InnoDBCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}

	if p.V("have_innodb") != "YES" {
		def := "InnoDB"
		if p.VHas("default_storage_engine") {
			def = p.V("default_storage_engine")
		}
		switch {
		case p.GE(5, 5, 0) && def == "InnoDB":
			add(mytuner.Advice{ID: "innodb.disabled-default-engine", Level: mytuner.Bad, Title: "InnoDB disabled but default",
				Message: "The InnoDB storage engine is disabled, but InnoDB is the default storage engine.",
				Detail:  "Enable InnoDB, or set default_storage_engine to an engine the server has.", DocRef: p.docVar("default_storage_engine")})
		case p.GE(5, 5, 0):
			add(mytuner.Advice{ID: "innodb.disabled", Level: mytuner.Info, Title: "InnoDB disabled",
				Message: fmt.Sprintf("The InnoDB storage engine is disabled. %s is the default storage engine.", def)})
		default:
			add(mytuner.Advice{ID: "innodb.disabled", Level: mytuner.Info, Title: "InnoDB disabled",
				Message: "The InnoDB storage engine is disabled."})
		}
		return out
	}

	// %enginestats{InnoDB} of check_storage_engines.
	dataSize := 0.0
	sizeKnown := true
	if s, err := p.One(ctx, "SELECT SUM(DATA_LENGTH+INDEX_LENGTH) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'mysql') AND ENGINE = 'InnoDB'"); err != nil {
		sizeKnown = false
		add(queryFailed("innodb.data-size-query-failed", section, "the size of the InnoDB tables", err))
	} else if s == "" || s == "NULL" {
		// perl: badprint. InnoDB is the system engine, so on a fresh server the warning is noise.
		add(mytuner.Advice{ID: "innodb.no-tables", Level: mytuner.Info, Title: "No InnoDB tables",
			Message: "InnoDB is enabled, but no table uses it."})
	} else {
		dataSize = num(s)
	}

	bp := p.VN("innodb_buffer_pool_size")
	add(innodbBuffers(p))

	// innodb_file_per_table
	if p.V("innodb_file_per_table") == "ON" {
		add(mytuner.Advice{ID: "innodb.file-per-table-on", Level: mytuner.OK, Title: "File per table",
			Message: "innodb_file_per_table is ON.", DocRef: p.docVar("innodb_file_per_table")})
	} else {
		add(mytuner.Advice{ID: "innodb.file-per-table-off", Level: mytuner.Warn, Title: "File per table off",
			Message: fmt.Sprintf("innodb_file_per_table is %s, so every table is in the system tablespace.", dash(p.V("innodb_file_per_table"))),
			Detail:  "Set innodb_file_per_table=ON.", DocRef: p.docVar("innodb_file_per_table")})
	}

	// Buffer pool size against the architecture limit.
	// perl: $arch comes from uname on a local host and from --defaultarch (64) on a remote one.
	// mytuner reads version_compile_machine, which the server reports in both cases. The
	// 64-bit branch that compares with 2^64-1 can never fire and is not ported.
	if m := strings.ToLower(p.V("version_compile_machine")); m != "" {
		is64 := strings.Contains(m, "64") || m == "s390x"
		const lim32 = 4294967295
		switch {
		case !is64 && bp > lim32:
			add(mytuner.Advice{ID: "innodb.buffer-pool-32bit-limit", Level: mytuner.Warn, Title: "Buffer pool above the 32-bit limit",
				Message: fmt.Sprintf("innodb_buffer_pool_size is %s, above the %s limit of a 32-bit server.", hrBytes(bp), hrBytes(lim32)),
				Detail:  fmt.Sprintf("Keep innodb_buffer_pool_size under %s on a 32-bit server.", hrBytes(lim32)), DocRef: p.docVar("innodb_buffer_pool_size")})
		case !is64 && bp < lim32:
			add(mytuner.Advice{ID: "innodb.buffer-pool-32bit-under-limit", Level: mytuner.OK, Title: "Buffer pool within the 32-bit limit",
				Message: fmt.Sprintf("innodb_buffer_pool_size is %s, under the %s limit of a 32-bit server.", hrBytes(bp), hrBytes(lim32))})
		case is64:
			add(mytuner.Advice{ID: "innodb.buffer-pool-64bit-under-limit", Level: mytuner.OK, Title: "Buffer pool within the 64-bit limit",
				Message: fmt.Sprintf("innodb_buffer_pool_size is %s, under the limit of a 64-bit server.", hrBytes(bp))})
		}
	}

	// Buffer pool against the data size. Without the data size there is nothing to compare.
	switch {
	case !sizeKnown:
		// The query failure is already reported.
	case bp > dataSize:
		add(mytuner.Advice{ID: "innodb.buffer-pool-fits-data", Level: mytuner.OK, Title: "Buffer pool holds the data",
			Message: fmt.Sprintf("innodb_buffer_pool_size is %s and the InnoDB data and indexes take %s.", hrBytes(bp), hrBytes(dataSize)),
			DocRef:  p.docVar("innodb_buffer_pool_size")})
	default:
		a := mytuner.Advice{ID: "innodb.buffer-pool-smaller-than-data", Level: mytuner.Warn, Title: "Buffer pool smaller than the data",
			Message: fmt.Sprintf("innodb_buffer_pool_size is %s, but the InnoDB data and indexes take %s.", hrBytes(bp), hrBytes(dataSize)),
			Detail:  fmt.Sprintf("Set innodb_buffer_pool_size to at least %s if possible.", hrBytes(dataSize)), DocRef: p.docVar("innodb_buffer_pool_size")}
		budget, shared := p.memoryBudget()
		sug := SuggestBufferPool(budget, shared, dataSize, p.bufferPoolUnit())
		if sug > bp {
			why := fmt.Sprintf("1.25 × the InnoDB data and indexes (%s), rounded up to the chunk size.", hrBytes(dataSize))
			if budget > 0 && sug < dataSize*1.25 {
				why = fmt.Sprintf("The InnoDB data and indexes take %s, but the buffer pool can use at most %s of the memory budget (%s).", hrBytes(dataSize), map[bool]string{true: "50%", false: "75%"}[shared], hrBytes(budget))
			}
			a.Detail = fmt.Sprintf("Set innodb_buffer_pool_size to %s. %s", hrBytes(sug), why)
			// The buffer pool resizes online since MySQL 5.7.5 and MariaDB 10.2.2.
			restart := !(p.MariaDB() && p.GE(10, 2, 2) || !p.MariaDB() && p.GE(5, 7, 5))
			a.Change = &mytuner.Fix{Kind: mytuner.FixSetting, Setting: "innodb_buffer_pool_size", Current: fmt.Sprintf("%.0f", bp), Suggested: fmt.Sprintf("%.0f", sug), Restart: restart, Reason: why}
		}
		add(a)
	}

	out = append(out, innodbRedoLog(p, bp)...)
	out = append(out, innodbInstancesAndChunks(p, bp)...)
	out = append(out, innodbEfficiency(p)...)
	out = append(out, innodbTransactions(p)...)
	out = append(out, innodbStorage(p)...)
	out = append(out, innodbIndexRatio(ctx, p)...)
	out = append(out, innodbEngineTuning(ctx, p)...)
	return out
}

// innodbBuffers is the --buffers listing (on under --verbose) and the thread concurrency line.
func innodbBuffers(p *Probe) mytuner.Advice {
	var d []string
	item := func(k, v string) { d = append(d, k+": "+v) }
	if p.VHas("innodb_buffer_pool_size") {
		item("buffer pool", hrBytes(p.VN("innodb_buffer_pool_size")))
	}
	if p.VHas("innodb_buffer_pool_instances") {
		item("buffer pool instances", p.V("innodb_buffer_pool_instances"))
	}
	if p.VHas("innodb_buffer_pool_chunk_size") {
		item("buffer pool chunk size", hrBytes(p.VN("innodb_buffer_pool_chunk_size")))
	}
	if p.VHas("innodb_additional_mem_pool_size") {
		item("additional mem pool", hrBytes(p.VN("innodb_additional_mem_pool_size")))
	}
	if p.VHas("innodb_redo_log_capacity") {
		item("redo log capacity", hrBytes(p.VN("innodb_redo_log_capacity")))
	} else if p.VHas("innodb_log_file_size") {
		lf := p.VN("innodb_log_file_size")
		item("log file size", hrBytes(lf))
		total := lf
		if p.VHas("innodb_log_files_in_group") {
			item("log files in group", p.V("innodb_log_files_in_group"))
			total = p.VN("innodb_log_files_in_group") * lf
		}
		item("total log file size", fmt.Sprintf("%s (%s%% of buffer pool)", hrBytes(total), innodbFmtNum(p.C("innodb_log_size_pct"))))
	}
	if p.VHas("innodb_log_buffer_size") {
		item("log buffer", hrBytes(p.VN("innodb_log_buffer_size")))
	}
	page := 16384.0
	if ps := p.V("innodb_page_size"); innodbNumeric.MatchString(ps) && num(ps) > 0 {
		page = num(ps)
	}
	if p.SHas("Innodb_buffer_pool_pages_free") {
		item("buffer free", hrBytes(p.SN("Innodb_buffer_pool_pages_free")*page))
	}
	if p.SHas("Innodb_buffer_pool_pages_total") {
		used := math.Max(0, p.SN("Innodb_buffer_pool_pages_total")-p.SN("Innodb_buffer_pool_pages_free"))
		item("buffer used", hrBytes(used*page))
	}
	if p.VHas("innodb_thread_concurrency") {
		item("thread concurrency", p.V("innodb_thread_concurrency"))
	}
	return mytuner.Advice{ID: "innodb.buffers", Level: mytuner.Info, Section: innodbSection, Title: "InnoDB buffers",
		Message: fmt.Sprintf("InnoDB is enabled. The buffer pool is %s.", hrBytes(p.VN("innodb_buffer_pool_size"))),
		Detail:  strings.Join(d, ", ") + "."}
}

// innodbFmtNum prints a calculated ratio the short way: 75, 37.5, 12.35.
func innodbFmtNum(f float64) string { return strconv.FormatFloat(round2(f), 'f', -1, 64) }

// innodbRedoLog is the redo log part: the write rate rule on MySQL 8.0.30 and later,
// the 25% of the buffer pool rule before.
func innodbRedoLog(p *Probe, bp float64) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	// perl: the version test is numeric, so every MariaDB 10.x and 11.x took this branch and,
	// without innodb_redo_log_capacity, got no redo log advice. MariaDB takes the
	// innodb_log_file_size branch here.
	if !p.MariaDB() && p.GE(8, 0, 30) {
		if !p.VHas("innodb_redo_log_capacity") {
			return out
		}
		capacity := p.VN("innodb_redo_log_capacity")
		if p.V("innodb_dedicated_server") == "ON" {
			add(mytuner.Advice{ID: "innodb.redo-dedicated-server", Level: mytuner.OK, Title: "Redo log sized by the server",
				Message: fmt.Sprintf("innodb_dedicated_server is ON, so MySQL sizes the redo log itself. innodb_redo_log_capacity is %s.", hrBytes(capacity)),
				DocRef:  p.docVar("innodb_dedicated_server")})
			return out
		}
		uptime := p.SN("Uptime")
		if uptime <= 0 {
			uptime = 1
		}
		if uptime <= 3600 {
			add(mytuner.Advice{ID: "innodb.redo-uptime-short", Level: mytuner.Info, Title: "Redo log not sized yet",
				Message: fmt.Sprintf("innodb_redo_log_capacity is %s. The server uptime is less than one hour. This time is too short to size the redo log from the write rate.", hrBytes(capacity)),
				DocRef:  p.docVar("innodb_redo_log_capacity")})
			return out
		}
		hourly := p.SN("Innodb_os_log_written") / (uptime / 3600)
		rec := hourly
		minB := 100.0 * 1024 * 1024
		// perl: a remote host without --forcemem has no memory size and got the 100M minimum.
		// The 1G minimum of a host with more than 8G of RAM applies then.
		if !p.MemoryKnown || p.PhysicalMemory > 8*1024*1024*1024 {
			minB = 1024 * 1024 * 1024
		}
		rec = math.Max(rec, minB)
		rec = math.Min(rec, 16*1024*1024*1024)
		if rec < 1024*1024*1024 {
			rec = math.Ceil(rec/(100*1024*1024)) * (100 * 1024 * 1024)
		} else {
			rec = math.Ceil(rec/(1024*1024*1024)) * (1024 * 1024 * 1024)
		}
		if capacity < rec*0.9 {
			add(mytuner.Advice{ID: "innodb.redo-log-capacity-small", Level: mytuner.Warn, Title: "Redo log too small for the write rate",
				Message: fmt.Sprintf("innodb_redo_log_capacity is %s. InnoDB writes %s of redo log per hour. The recommended capacity is %s.", hrBytes(capacity), hrBytes(hourly), hrBytes(rec)),
				Detail:  fmt.Sprintf("Set innodb_redo_log_capacity to at least %s.", hrBytes(rec)), DocRef: p.docVar("innodb_redo_log_capacity")})
		} else {
			add(mytuner.Advice{ID: "innodb.redo-log-capacity-ok", Level: mytuner.OK, Title: "Redo log fits the write rate",
				Message: fmt.Sprintf("innodb_redo_log_capacity is %s. InnoDB writes %s of redo log per hour. The recommended capacity is %s.", hrBytes(capacity), hrBytes(hourly), hrBytes(rec)),
				DocRef:  p.docVar("innodb_redo_log_capacity")})
		}
		return out
	}

	if !p.CHas("innodb_log_size_pct") {
		return out
	}
	ratio := p.C("innodb_log_size_pct")
	lf, groups := p.VN("innodb_log_file_size"), p.V("innodb_log_files_in_group")
	if ratio < 20 || ratio > 30 {
		if p.VHas("innodb_redo_log_capacity") {
			add(mytuner.Advice{ID: "innodb.redo-log-ratio", Level: mytuner.Warn, Title: "Redo log not 25% of the buffer pool",
				Message: fmt.Sprintf("innodb_redo_log_capacity is %s and innodb_buffer_pool_size is %s, a ratio of %s%%. It should be 25%%.", hrBytes(p.VN("innodb_redo_log_capacity")), hrBytes(bp), innodbFmtNum(ratio)),
				Detail:  fmt.Sprintf("Set innodb_redo_log_capacity to %s if possible, so the redo log capacity equals 25%% of the buffer pool. A larger redo log means a longer crash recovery.", hrBytesRnd(bp/4)),
				DocRef:  p.docVar("innodb_redo_log_capacity")})
		} else {
			g := p.VN("innodb_log_files_in_group")
			if g == 0 {
				g = 1
			}
			detail := fmt.Sprintf("Set innodb_log_file_size to %s if possible, so the total log file size equals 25%% of the buffer pool. A larger innodb_log_file_size or innodb_log_files_in_group means a longer crash recovery.", hrBytes(bp/g/4))
			if p.LE(5, 6, 2) {
				detail += " On MySQL 5.6.2 and lower, the total innodb_log_file_size should not be more than (4096MB / log files in group) - 1MB."
			}
			add(mytuner.Advice{ID: "innodb.log-file-ratio", Level: mytuner.Warn, Title: "Log files not 25% of the buffer pool",
				Message: fmt.Sprintf("innodb_log_file_size is %s in %s file(s) and innodb_buffer_pool_size is %s, a ratio of %s%%. It should be 25%%.", hrBytes(lf), dash(groups), hrBytes(bp), innodbFmtNum(ratio)),
				Detail:  detail, DocRef: p.docVar("innodb_log_file_size")})
		}
		return out
	}
	if p.VHas("innodb_redo_log_capacity") {
		add(mytuner.Advice{ID: "innodb.redo-log-ratio-ok", Level: mytuner.OK, Title: "Redo log 25% of the buffer pool",
			Message: fmt.Sprintf("innodb_redo_log_capacity is %s and innodb_buffer_pool_size is %s, a ratio of %s%%.", hrBytes(p.VN("innodb_redo_log_capacity")), hrBytes(bp), innodbFmtNum(ratio)),
			DocRef:  p.docVar("innodb_redo_log_capacity")})
	} else {
		add(mytuner.Advice{ID: "innodb.log-file-ratio-ok", Level: mytuner.OK, Title: "Log files 25% of the buffer pool",
			Message: fmt.Sprintf("innodb_log_file_size is %s in %s file(s) and innodb_buffer_pool_size is %s, a ratio of %s%%.", hrBytes(lf), dash(groups), hrBytes(bp), innodbFmtNum(ratio)),
			Detail:  "Read https://bit.ly/2TcGgtU before you change innodb_log_file_size or innodb_log_files_in_group.", DocRef: p.docVar("innodb_log_file_size")})
	}
	return out
}

// innodbInstancesAndChunks checks innodb_buffer_pool_instances and the chunk alignment.
func innodbInstancesAndChunks(p *Probe, bp float64) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	inst := p.VN("innodb_buffer_pool_instances")
	if !(p.MariaDB() && p.GE(10, 4, 0)) && p.VHas("innodb_buffer_pool_instances") {
		if inst > 64 {
			add(mytuner.Advice{ID: "innodb.buffer-pool-instances-over-64", Level: mytuner.Warn, Title: "Too many buffer pool instances",
				Message: fmt.Sprintf("innodb_buffer_pool_instances is %s.", p.V("innodb_buffer_pool_instances")),
				Detail:  "Set innodb_buffer_pool_instances to 64 or less.", DocRef: p.docVar("innodb_buffer_pool_instances")})
		}
		if bp > 1024*1024*1024 {
			want := math.Trunc(bp / (1024 * 1024 * 1024))
			note := ""
			if cpus := innodbCPUCores(p); cpus > 0 && want > float64(cpus) {
				note = fmt.Sprintf(" The number of CPU cores (%d) limits the value.", cpus)
				want = float64(cpus)
			}
			want = math.Min(want, 64)
			if inst != want {
				add(mytuner.Advice{ID: "innodb.buffer-pool-instances-mismatch", Level: mytuner.Warn, Title: "Buffer pool instances do not match the pool size",
					Message: fmt.Sprintf("innodb_buffer_pool_instances is %s for a buffer pool of %s.", p.V("innodb_buffer_pool_instances"), hrBytes(bp)),
					Detail:  fmt.Sprintf("Set innodb_buffer_pool_instances to %.0f.%s", want, note), DocRef: p.docVar("innodb_buffer_pool_instances")})
			} else {
				add(mytuner.Advice{ID: "innodb.buffer-pool-instances-ok", Level: mytuner.OK, Title: "Buffer pool instances",
					Message: fmt.Sprintf("innodb_buffer_pool_instances is %s.", p.V("innodb_buffer_pool_instances")), DocRef: p.docVar("innodb_buffer_pool_instances")})
			}
		} else if inst != 1 {
			add(mytuner.Advice{ID: "innodb.buffer-pool-instances-small-pool", Level: mytuner.Warn, Title: "Several instances for a small buffer pool",
				Message: fmt.Sprintf("innodb_buffer_pool_size is %s, 1G or less, and innodb_buffer_pool_instances is %s.", hrBytes(bp), p.V("innodb_buffer_pool_instances")),
				Detail:  "Set innodb_buffer_pool_instances to 1.", DocRef: p.docVar("innodb_buffer_pool_instances")})
		} else {
			add(mytuner.Advice{ID: "innodb.buffer-pool-instances-ok", Level: mytuner.OK, Title: "Buffer pool instances",
				Message: fmt.Sprintf("innodb_buffer_pool_instances is %s.", p.V("innodb_buffer_pool_instances")), DocRef: p.docVar("innodb_buffer_pool_instances")})
		}
	}

	chunk := p.VN("innodb_buffer_pool_chunk_size")
	switch {
	case p.MariaDB() && p.GE(10, 8, 0) && p.VHas("innodb_buffer_pool_chunk_size") && chunk == 0:
		add(mytuner.Advice{ID: "innodb.chunk-size-autosize", Level: mytuner.Info, Title: "Chunk size autosized",
			Message: "innodb_buffer_pool_chunk_size is 0 (autosize), so mytuner does not check the chunk alignment.", DocRef: p.docVar("innodb_buffer_pool_chunk_size")})
	case !p.VHas("innodb_buffer_pool_chunk_size") || chunk == 0 || !p.VHas("innodb_buffer_pool_size") || bp == 0 || !p.VHas("innodb_buffer_pool_instances") || inst == 0:
		undef := func(k string) string {
			if !p.VHas(k) {
				return "undefined"
			}
			return p.V(k)
		}
		add(mytuner.Advice{ID: "innodb.chunk-unknown", Level: mytuner.Warn, Title: "Chunk breakdown unknown",
			Message: "mytuner cannot calculate the chunk breakdown of the buffer pool because a value is missing or zero.",
			Detail: fmt.Sprintf("innodb_buffer_pool_size: %s, innodb_buffer_pool_chunk_size: %s, innodb_buffer_pool_instances: %s.",
				undef("innodb_buffer_pool_size"), undef("innodb_buffer_pool_chunk_size"), undef("innodb_buffer_pool_instances"))})
	default:
		chunks := math.Trunc(bp / chunk)
		expected := math.Trunc(chunk) * math.Trunc(inst)
		msg := fmt.Sprintf("The buffer pool has %.0f chunk(s) of %s for %s instance(s).", chunks, hrBytes(chunk), p.V("innodb_buffer_pool_instances"))
		if expected > 0 && math.Mod(math.Trunc(bp), expected) == 0 {
			add(mytuner.Advice{ID: "innodb.chunk-aligned", Level: mytuner.OK, Title: "Buffer pool aligned with chunks",
				Message: msg + " innodb_buffer_pool_size is a multiple of innodb_buffer_pool_chunk_size * innodb_buffer_pool_instances.", DocRef: p.docVar("innodb_buffer_pool_chunk_size")})
		} else {
			add(mytuner.Advice{ID: "innodb.chunk-not-aligned", Level: mytuner.Warn, Title: "Buffer pool not aligned with chunks",
				Message: msg + " innodb_buffer_pool_size is not a multiple of innodb_buffer_pool_chunk_size * innodb_buffer_pool_instances.",
				Detail:  "innodb_buffer_pool_size must always be equal to or a multiple of innodb_buffer_pool_chunk_size * innodb_buffer_pool_instances.", DocRef: p.docVar("innodb_buffer_pool_chunk_size")})
		}
	}
	return out
}

// innodbEfficiency is the read efficiency, write log efficiency and log waits part.
func innodbEfficiency(p *Probe) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	reads, reqs := p.SN("Innodb_buffer_pool_reads"), p.SN("Innodb_buffer_pool_read_requests")
	switch {
	case reads > reqs:
		add(mytuner.Advice{ID: "innodb.read-efficiency-unreliable", Level: mytuner.Info, Title: "Read efficiency not reliable",
			Message: fmt.Sprintf("Innodb_buffer_pool_reads (%.0f) is above Innodb_buffer_pool_read_requests (%.0f), so the read efficiency is not reliable.", reads, reqs)})
	case p.CHas("pct_read_efficiency") && p.C("pct_read_efficiency") < 90:
		add(mytuner.Advice{ID: "innodb.read-efficiency-low", Level: mytuner.Warn, Title: "Low buffer pool read efficiency",
			Message: fmt.Sprintf("The buffer pool served %s%% of reads from memory (%.0f hits of %.0f).", innodbFmtNum(p.C("pct_read_efficiency")), reqs, reads+reqs),
			Detail:  "Most reads go to disk. A larger innodb_buffer_pool_size keeps more data in memory.", DocRef: p.docVar("innodb_buffer_pool_size")})
	default:
		add(mytuner.Advice{ID: "innodb.read-efficiency-ok", Level: mytuner.OK, Title: "Buffer pool read efficiency",
			Message: fmt.Sprintf("The buffer pool served %s%% of reads from memory (%.0f hits of %.0f).", innodbFmtNum(p.C("pct_read_efficiency")), reqs, reads+reqs)})
	}

	writes, wreqs, waits := p.SN("Innodb_log_writes"), p.SN("Innodb_log_write_requests"), p.SN("Innodb_log_waits")
	logBuf := "innodb_log_buffer_size"
	switch {
	case !p.SHas("Innodb_log_writes") || !p.SHas("Innodb_log_write_requests"):
	case writes > wreqs:
		add(mytuner.Advice{ID: "innodb.write-efficiency-unreliable", Level: mytuner.Info, Title: "Write log efficiency not reliable",
			Message: fmt.Sprintf("Innodb_log_writes (%.0f) is above Innodb_log_write_requests (%.0f), so the write log efficiency is not reliable.", writes, wreqs)})
	case p.CHas("pct_write_efficiency") && p.C("pct_write_efficiency") < 90 && p.SHas("Innodb_log_waits") && waits > 0:
		add(mytuner.Advice{ID: "innodb.write-efficiency-low", Level: mytuner.Warn, Title: "Low write log efficiency",
			Message: fmt.Sprintf("The log buffer absorbed %s%% of log write requests (%.0f hits of %.0f). InnoDB waited for the log buffer %.0f times.", innodbFmtNum(math.Abs(p.C("pct_write_efficiency"))), math.Abs(wreqs-writes), wreqs, waits),
			Detail:  fmt.Sprintf("Set innodb_log_buffer_size above %s.", hrBytesRnd(p.VN(logBuf))), DocRef: p.docVar(logBuf)})
	default:
		add(mytuner.Advice{ID: "innodb.write-efficiency-ok", Level: mytuner.OK, Title: "Write log efficiency",
			Message: fmt.Sprintf("The log buffer absorbed %s%% of log write requests (%.0f hits of %.0f).", innodbFmtNum(p.C("pct_write_efficiency")), wreqs-writes, wreqs)})
	}

	if p.SHas("Innodb_log_waits") && p.SHas("Innodb_log_writes") && writes > 0.000001 && waits/writes > 0.000001 {
		add(mytuner.Advice{ID: "innodb.log-waits", Level: mytuner.Warn, Title: "InnoDB log waits",
			Message: fmt.Sprintf("InnoDB waited for the log buffer %.0f times in %.0f log writes (%s%%).", waits, writes, pctS(waits, writes)),
			Detail:  fmt.Sprintf("Set innodb_log_buffer_size above %s.", hrBytesRnd(p.VN(logBuf))), DocRef: p.docVar(logBuf)})
	} else {
		add(mytuner.Advice{ID: "innodb.log-waits-ok", Level: mytuner.OK, Title: "No InnoDB log waits",
			Message: fmt.Sprintf("InnoDB waited for the log buffer %.0f times in %.0f log writes.", waits, writes)})
	}
	return out
}

// innodbTransactions is the "InnoDB Transactions" subsection.
func innodbTransactions(p *Probe) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	iso := ""
	for _, k := range []string{"transaction_isolation", "tx_isolation", "isolation_level"} {
		if v := p.V(k); v != "" && v != "0" {
			iso = v
			break
		}
	}
	var d []string
	if iso != "" {
		d = append(d, "isolation level: "+iso)
	}
	if p.VHas("innodb_snapshot_isolation") {
		d = append(d, "innodb_snapshot_isolation: "+p.V("innodb_snapshot_isolation"))
	}
	if p.CHas("innodb_active_transactions") {
		d = append(d, fmt.Sprintf("active transactions: %.0f", p.C("innodb_active_transactions")))
	}
	longest := p.C("innodb_longest_transaction_duration")
	if p.CHas("innodb_longest_transaction_duration") && longest > 0 {
		d = append(d, "longest transaction: "+prettyUptime(longest))
	}
	if len(d) > 0 {
		add(mytuner.Advice{ID: "innodb.transactions", Level: mytuner.Info, Title: "InnoDB transactions",
			Message: "InnoDB transaction settings and activity.", Detail: strings.Join(d, ", ") + "."})
	}
	if p.VHas("innodb_snapshot_isolation") && p.V("innodb_snapshot_isolation") == "OFF" && iso == "REPEATABLE-READ" {
		add(mytuner.Advice{ID: "innodb.snapshot-isolation-off", Level: mytuner.Warn, Title: "Snapshot isolation off",
			Message: "innodb_snapshot_isolation is OFF with REPEATABLE-READ, so the stricter snapshot isolation is disabled.",
			Detail:  "Set innodb_snapshot_isolation=ON.", DocRef: p.docVar("innodb_snapshot_isolation")})
	}
	if longest > 3600 {
		add(mytuner.Advice{ID: "innodb.long-transaction", Level: mytuner.Warn, Title: "Long running transaction",
			Message: fmt.Sprintf("The longest open InnoDB transaction started %s ago.", prettyUptime(longest)),
			Detail:  "A long running transaction can increase the InnoDB history list length and decrease performance."})
	}
	return out
}

// innodbStorage is the "Infrastructure-Aware InnoDB Tuning" subsection.
func innodbStorage(p *Probe) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	st := innodbStorageType(p)
	if st == "unknown" {
		return out
	}
	ssd := strings.Contains(st, "SSD") || strings.Contains(st, "NVMe")
	if !ssd && st != "HDD" {
		add(mytuner.Advice{ID: "innodb.storage-mixed", Level: mytuner.Info, Title: "Mixed storage",
			Message: fmt.Sprintf("The host has %s storage, so mytuner does not compare the flushing settings with the disk type.", st)})
	}
	if p.VHas("innodb_flush_neighbors") {
		fn := p.VN("innodb_flush_neighbors")
		switch {
		case ssd && fn != 0:
			add(mytuner.Advice{ID: "innodb.flush-neighbors-ssd", Level: mytuner.Warn, Title: "Flush neighbors on SSD",
				Message: fmt.Sprintf("The storage is %s and innodb_flush_neighbors is %s.", st, p.V("innodb_flush_neighbors")),
				Detail:  "Set innodb_flush_neighbors to 0 on SSD or NVMe storage.", DocRef: p.docVar("innodb_flush_neighbors")})
		case ssd:
			add(mytuner.Advice{ID: "innodb.flush-neighbors-ssd-ok", Level: mytuner.OK, Title: "Flush neighbors off on SSD",
				Message: fmt.Sprintf("The storage is %s and innodb_flush_neighbors is 0.", st)})
		case st == "HDD" && fn == 0:
			add(mytuner.Advice{ID: "innodb.flush-neighbors-hdd-off", Level: mytuner.Warn, Title: "Flush neighbors off on HDD",
				Message: "The storage is HDD and innodb_flush_neighbors is 0.",
				Detail:  "Set innodb_flush_neighbors to 1 or 2 on HDD storage.", DocRef: p.docVar("innodb_flush_neighbors")})
		case st == "HDD":
			add(mytuner.Advice{ID: "innodb.flush-neighbors-hdd-ok", Level: mytuner.OK, Title: "Flush neighbors on HDD",
				Message: fmt.Sprintf("The storage is HDD and innodb_flush_neighbors is %s.", p.V("innodb_flush_neighbors"))})
		}
	}
	if p.VHas("innodb_io_capacity") && ssd && p.VN("innodb_io_capacity") <= 200 {
		add(mytuner.Advice{ID: "innodb.io-capacity-ssd-low", Level: mytuner.Warn, Title: "Low I/O capacity on SSD",
			Message: fmt.Sprintf("The storage is %s and innodb_io_capacity is %s, the default for spinning disks.", st, p.V("innodb_io_capacity")),
			Detail:  "Set innodb_io_capacity to 2000 or more on SSD or NVMe storage.", DocRef: p.docVar("innodb_io_capacity")})
	}
	return out
}

// innodbIndexRatio is the "InnoDB Index/Data Ratio Check" subsection.
func innodbIndexRatio(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	q := "SELECT TABLE_SCHEMA, TABLE_NAME, DATA_LENGTH, INDEX_LENGTH, TABLE_ROWS FROM information_schema.TABLES " +
		"WHERE ENGINE='InnoDB' AND TABLE_ROWS > 50000 AND TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'mysql', 'sys')"
	if p.SchemaLimit > 0 {
		q += fmt.Sprintf(" LIMIT %d", p.SchemaLimit)
	}
	rows, err := p.Lines(ctx, q)
	if err != nil {
		return append(out, queryFailed("innodb.index-ratio-query-failed", section, "the InnoDB index/data ratios", err))
	}
	var under, over []string
	checked := 0
	for _, r := range rows {
		f := strings.Split(r, "\t")
		if len(f) < 5 {
			continue
		}
		checked++
		data, idx := num(f[2]), num(f[3])
		ratio := 0.0
		if data > 0 {
			ratio = num(fmt.Sprintf("%.2f", idx/data))
		}
		name := fmt.Sprintf("%s.%s (ratio %.2f, %s rows)", f[0], f[1], ratio, f[4])
		if ratio < 0.30 {
			under = append(under, name)
		} else if ratio > 0.60 {
			over = append(over, name)
		}
	}
	list := func(l []string) string {
		if len(l) > 10 {
			return strings.Join(l[:10], ", ") + fmt.Sprintf(", and %d more.", len(l)-10)
		}
		return strings.Join(l, ", ") + "."
	}
	switch {
	case checked == 0:
		out = append(out, mytuner.Advice{ID: "innodb.index-ratio-none", Level: mytuner.Info, Section: section, Title: "No large InnoDB tables",
			Message: "No InnoDB table has more than 50,000 rows, so mytuner calculated no index/data ratio."})
	default:
		if len(under) > 0 {
			out = append(out, mytuner.Advice{ID: "innodb.index-ratio-under-indexed", Level: mytuner.Warn, Section: section, Title: "Under-indexed tables",
				Message: fmt.Sprintf("%d of %d InnoDB tables with more than 50,000 rows have an index/data ratio below 0.3.", len(under), checked),
				Detail:  list(under)})
		}
		if len(over) > 0 {
			out = append(out, mytuner.Advice{ID: "innodb.index-ratio-over-indexed", Level: mytuner.Warn, Section: section, Title: "Over-indexed tables",
				Message: fmt.Sprintf("%d of %d InnoDB tables with more than 50,000 rows have an index/data ratio above 0.6.", len(over), checked),
				Detail:  list(over)})
		}
		if len(under) == 0 && len(over) == 0 {
			out = append(out, mytuner.Advice{ID: "innodb.index-ratio-ok", Level: mytuner.OK, Section: section, Title: "Index/data ratio",
				Message: fmt.Sprintf("All %d InnoDB tables with more than 50,000 rows have an index/data ratio between 0.3 and 0.6.", checked)})
		}
	}
	return out
}

// innodbEngineTuning is "PHASE 6: DEEP ENGINE TUNING & SAFEGUARDING" of mysql_innodb.
func innodbEngineTuning(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = innodbSection
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}

	// I/O pressure
	if wf := p.SN("Innodb_buffer_pool_wait_free"); p.SHas("Innodb_buffer_pool_wait_free") && wf > 0 {
		add(mytuner.Advice{ID: "innodb.buffer-pool-wait-free", Level: mytuner.Warn, Title: "Waits for free pages",
			Message: fmt.Sprintf("Innodb_buffer_pool_wait_free is %s. InnoDB waited for clean pages. This is a sign of I/O pressure.", p.S("Innodb_buffer_pool_wait_free")),
			Detail: fmt.Sprintf("Increase innodb_io_capacity (now %s) or innodb_io_capacity_max (now %s) to reduce the waits for free buffer pages.",
				innodbOr(p, "innodb_io_capacity", "0"), innodbOr(p, "innodb_io_capacity_max", "0")), DocRef: p.docVar("innodb_io_capacity")})
	}

	// Read-ahead efficiency
	if ra := p.SN("Innodb_buffer_pool_read_ahead"); p.SHas("Innodb_buffer_pool_read_ahead") && ra > 0 {
		ev := p.SN("Innodb_buffer_pool_read_ahead_evicted")
		if r := ev / ra * 100; r > 20 {
			add(mytuner.Advice{ID: "innodb.read-ahead-evicted", Level: mytuner.Warn, Title: "Read-ahead pages evicted unused",
				Message: fmt.Sprintf("InnoDB evicted %.2f%% of the read-ahead pages before any access to them.", r),
				Detail: fmt.Sprintf("Decrease innodb_read_ahead_threshold (now %s) or disable innodb_random_read_ahead to reduce read-ahead page eviction.",
					innodbOr(p, "innodb_read_ahead_threshold", "56")), DocRef: p.docVar("innodb_read_ahead_threshold")})
		}
	}

	// Purge lag
	if p.SHas("Innodb_history_list_length") && p.SN("Innodb_history_list_length") > 100000 {
		add(mytuner.Advice{ID: "innodb.history-list-long", Level: mytuner.Warn, Title: "Long history list",
			Message: fmt.Sprintf("Innodb_history_list_length is %s. The purge may be late.", p.S("Innodb_history_list_length")),
			Detail: fmt.Sprintf("Increase innodb_purge_threads (now %s, up to 32). Find the long running transactions to prevent MVCC purge lag.",
				innodbOr(p, "innodb_purge_threads", "0")), DocRef: p.docVar("innodb_purge_threads")})
	}

	// Change buffer on a read-heavy workload
	rr := p.SN("Innodb_rows_read")
	rw := p.SN("Innodb_rows_inserted") + p.SN("Innodb_rows_updated") + p.SN("Innodb_rows_deleted")
	if rw > 0 && rr/rw > 100 && p.VHas("innodb_change_buffering") && p.V("innodb_change_buffering") != "none" {
		add(mytuner.Advice{ID: "innodb.change-buffering-read-heavy", Level: mytuner.Warn, Title: "Change buffering on a read-heavy workload",
			Message: fmt.Sprintf("InnoDB reads %.0f rows per row written, but innodb_change_buffering is %s.", rr/rw, p.V("innodb_change_buffering")),
			Detail:  "Consider setting innodb_change_buffering = none to save buffer pool memory on read-only or read-heavy workloads.", DocRef: p.docVar("innodb_change_buffering")})
	}

	// Adaptive hash index on many cores
	if innodbOr(p, "innodb_adaptive_hash_index", "OFF") == "ON" {
		if n := innodbLogicalCores(p); n > 16 {
			add(mytuner.Advice{ID: "innodb.ahi-many-cores", Level: mytuner.Info, Title: "Adaptive hash index on many cores",
				Message: fmt.Sprintf("innodb_adaptive_hash_index is ON on a host with %d logical cores.", n),
				Detail:  "Monitor adaptive hash index (AHI) lock contention. Consider setting innodb_adaptive_hash_index = OFF if contention is high.", DocRef: p.docVar("innodb_adaptive_hash_index")})
		}
	}

	// Doublewrite pages and fdatasync
	if !p.MariaDB() && p.GE(8, 4, 0) && p.VHas("innodb_doublewrite_pages") && p.VN("innodb_doublewrite_pages") != 128 {
		add(mytuner.Advice{ID: "innodb.doublewrite-pages", Level: mytuner.Warn, Title: "Doublewrite pages not 128",
			Message: fmt.Sprintf("innodb_doublewrite_pages is %s, not aligned with modern SSD or NVMe storage.", p.V("innodb_doublewrite_pages")),
			Detail:  "Set innodb_doublewrite_pages = 128 for the best doublewrite buffer throughput on modern SSDs.", DocRef: p.docVar("innodb_doublewrite_pages")})
	}
	if p.V("innodb_use_fdatasync") == "OFF" {
		if fm := p.V("innodb_flush_method"); fm != "O_DIRECT" && fm != "O_DIRECT_NO_FSYNC" {
			add(mytuner.Advice{ID: "innodb.fdatasync-off", Level: mytuner.Info, Title: "fdatasync off",
				Message: fmt.Sprintf("innodb_use_fdatasync is OFF and innodb_flush_method is %s.", dash(fm)),
				Detail:  "If the server does not use O_DIRECT, consider innodb_use_fdatasync = ON to reduce the fsync system call overhead on Linux.", DocRef: p.docVar("innodb_use_fdatasync")})
		}
	}

	// NUMA
	if p.Local && !innodbInContainer(p) {
		nodes, _ := filepath.Glob("/sys/devices/system/node/node[0-9]*")
		if len(nodes) > 1 && p.V("innodb_numa_interleave") == "OFF" && p.PhysicalMemory > 34359738368 {
			add(mytuner.Advice{ID: "innodb.numa-interleave-off", Level: mytuner.Warn, Title: "NUMA interleave off",
				Message: fmt.Sprintf("The host has %d NUMA nodes and %s of RAM, but innodb_numa_interleave is OFF.", len(nodes), hrBytes(p.PhysicalMemory)),
				Detail:  "Enable innodb_numa_interleave = ON to balance buffer pool memory allocation across NUMA nodes.", DocRef: p.docVar("innodb_numa_interleave")})
		}
	}

	// MariaDB online temporary tablespace truncation
	if p.MariaDB() && p.GE(11, 4, 0) && p.VHas("innodb_truncate_temporary_tablespace_now") {
		add(mytuner.Advice{ID: "innodb.temp-tablespace-truncation", Level: mytuner.OK, Title: "Online temporary tablespace truncation",
			Message: "The server supports online truncation of the temporary tablespace (innodb_truncate_temporary_tablespace_now).", DocRef: p.docVar("innodb_truncate_temporary_tablespace_now")})
	}

	// Deadlocks from performance_schema
	if innodbOr(p, "performance_schema", "OFF") == "ON" && !p.MariaDB() && p.GE(8, 0, 0) {
		has, err := p.One(ctx, "SELECT 1 FROM information_schema.tables WHERE table_schema='performance_schema' AND table_name='events_errors_summary_global_by_error' LIMIT 1")
		if err != nil {
			add(queryFailed("innodb.deadlocks-query-failed", section, "the deadlock count", err))
		} else if has != "" && num(has) != 0 {
			n, err := p.One(ctx, "SELECT SUM(SUM_ERROR_RAISED) FROM performance_schema.events_errors_summary_global_by_error WHERE ERROR_NUMBER = 1213")
			if err != nil {
				add(queryFailed("innodb.deadlocks-query-failed", section, "the deadlock count", err))
			} else if num(n) > 0 {
				add(mytuner.Advice{ID: "innodb.deadlocks", Level: mytuner.Warn, Title: "Deadlocks",
					Message: fmt.Sprintf("InnoDB hit %s lock deadlocks (ER_LOCK_DEADLOCK).", n),
					Detail:  "Optimize application queries, transaction lengths and index coverage to reduce lock deadlocks."})
			}
		}
	}

	// Deadlock logging and monitors
	if p.VHas("innodb_print_all_deadlocks") {
		if p.V("innodb_print_all_deadlocks") == "OFF" {
			add(mytuner.Advice{ID: "innodb.print-all-deadlocks-off", Level: mytuner.Warn, Title: "Deadlock logging off",
				Message: "innodb_print_all_deadlocks is OFF, so the error log does not record deadlocks.",
				Detail:  "Enable innodb_print_all_deadlocks = ON to capture detailed transaction information in the error log when deadlocks occur.", DocRef: p.docVar("innodb_print_all_deadlocks")})
		} else {
			add(mytuner.Advice{ID: "innodb.print-all-deadlocks-on", Level: mytuner.OK, Title: "Deadlock logging on",
				Message: "innodb_print_all_deadlocks is ON.", DocRef: p.docVar("innodb_print_all_deadlocks")})
		}
	}
	if p.V("innodb_status_output") == "OFF" {
		add(mytuner.Advice{ID: "innodb.status-output-off", Level: mytuner.Info, Title: "Periodic status output off",
			Message: "innodb_status_output is OFF, so InnoDB does not write its periodic status to the error log.", DocRef: p.docVar("innodb_status_output")})
	}
	if p.VHas("innodb_status_output_locks") {
		if p.V("innodb_status_output_locks") == "OFF" {
			add(mytuner.Advice{ID: "innodb.status-output-locks-off", Level: mytuner.Info, Title: "Lock monitor off",
				Message: "innodb_status_output_locks is OFF.",
				Detail:  "When you troubleshoot lock contention, consider innodb_status_output_locks = ON. Then SHOW ENGINE INNODB STATUS shows the lock details.", DocRef: p.docVar("innodb_status_output_locks")})
		} else {
			add(mytuner.Advice{ID: "innodb.status-output-locks-on", Level: mytuner.OK, Title: "Lock monitor on",
				Message: "innodb_status_output_locks is ON.", DocRef: p.docVar("innodb_status_output_locks")})
		}
	}
	return out
}

// innodbOr is $myvar{k} // def.
func innodbOr(p *Probe, k, def string) string {
	if v, ok := p.VLookup(k); ok {
		return v
	}
	return def
}

// innodbCPUCores is cpu_cores: physical ids times core ids from /proc/cpuinfo, else the
// logical count (nproc). 0 when the server is not on this host.
// perl: the Perl reads the /proc/cpuinfo of the client host even for a remote server.
func innodbCPUCores(p *Probe) int {
	if !p.Local {
		return 0
	}
	f, err := os.Open("/proc/cpuinfo")
	if err != nil {
		return runtime.NumCPU()
	}
	defer f.Close()
	cpus, cores := map[string]bool{}, map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if !ok {
			continue
		}
		switch strings.TrimSpace(k) {
		case "physical id":
			cpus[strings.TrimSpace(v)] = true
		case "core id":
			cores[strings.TrimSpace(v)] = true
		}
	}
	if n := len(cpus) * len(cores); n > 0 {
		return n
	}
	return runtime.NumCPU()
}

// innodbLogicalCores is logical_cpu_cores: the processor lines of /proc/cpuinfo.
// 0 when the server is not on this host.
func innodbLogicalCores(p *Probe) int {
	if !p.Local {
		return 0
	}
	b, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		return runtime.NumCPU()
	}
	n := len(innodbProcessorLine.FindAll(b, -1))
	if n == 0 {
		return runtime.NumCPU()
	}
	return n
}

// innodbInContainer is is_docker.
func innodbInContainer(p *Probe) bool {
	if env, err := p.OS.Environment(); err == nil {
		switch env.Kind {
		case osinspect.EnvDocker, osinspect.EnvKubernetes, osinspect.EnvLXC:
			return true
		}
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if b, err := os.ReadFile("/proc/self/cgroup"); err == nil && innodbContainerCgroup.Match(b) {
		return true
	}
	switch os.Getenv("container") {
	case "docker", "podman", "lxc":
		return true
	}
	return false
}

var (
	innodbRAIDModel       = regexp.MustCompile(`(?i)MegaRAID|AVAGO|PERC|LSI|Smart\s*Array|ServeRAID|Adaptec|AACRAID|3ware|Areca|RAID`)
	innodbSkipBlock       = regexp.MustCompile(`^(loop|ram|nbd|zram|dm-|md)`)
	innodbNumeric         = regexp.MustCompile(`^\d+(?:\.\d+)?$`)
	innodbProcessorLine   = regexp.MustCompile(`(?m)^processor\s*:\s*\d+`)
	innodbContainerCgroup = regexp.MustCompile(`docker|kubepods|containerd|podman`)
)

// innodbStorageType is the local storage part of detect_infrastructure: SSD/NVMe, HDD,
// Mixed or unknown, from /sys/block. "unknown" when the server is not on this host.
// perl: the Perl also runs lspci, storcli and megacli to find RAID controllers; mytuner runs
// no external program, so a RAID controller is found only by its vendor or model name.
func innodbStorageType(p *Probe) string {
	if !p.Local {
		return "unknown"
	}
	blocks, _ := filepath.Glob("/sys/block/*")
	read := func(path string) (string, bool) {
		b, err := os.ReadFile(path)
		if err != nil {
			return "", false
		}
		return strings.TrimSpace(string(b)), true
	}
	ssd, hdd, raid := false, false, false
	for _, blk := range blocks {
		name := filepath.Base(blk)
		if innodbSkipBlock.MatchString(name) {
			continue
		}
		if strings.HasPrefix(name, "nvme") {
			ssd = true
			continue
		}
		vendor, _ := read(blk + "/device/vendor")
		model, _ := read(blk + "/device/model")
		if innodbRAIDModel.MatchString(vendor + " " + model) {
			raid = true
		}
		discard := 0.0
		if d, ok := read(blk + "/queue/discard_granularity"); ok && isInt(d) && num(d) > 0 {
			discard = num(d)
		}
		if rot, ok := read(blk + "/queue/rotational"); ok {
			if num(rot) == 0 || discard > 0 {
				ssd = true
			} else if num(rot) == 1 && !raid {
				hdd = true
			}
		}
	}
	switch {
	case ssd && !hdd:
		return "SSD/NVMe"
	case !ssd && hdd:
		return "HDD"
	case ssd && hdd:
		return "Mixed"
	}
	return "unknown"
}

// memoryBudget gives the memory that the server can use in bytes, 0 when unknown, and whether
// the host is shared with other processes.
func (p *Probe) memoryBudget() (float64, bool) {
	if p.Host != nil && p.Host.Budget > 0 {
		return float64(p.Host.Budget), !p.Host.Dedicated
	}
	if p.MemoryKnown {
		return p.PhysicalMemory, false
	}
	return 0, false
}

// bufferPoolUnit is the size that the server rounds innodb_buffer_pool_size to:
// innodb_buffer_pool_chunk_size × innodb_buffer_pool_instances.
func (p *Probe) bufferPoolUnit() float64 {
	chunk := p.VN("innodb_buffer_pool_chunk_size")
	if chunk <= 0 {
		chunk = 128 << 20
	}
	if n := p.VN("innodb_buffer_pool_instances"); n > 1 {
		chunk *= n
	}
	return chunk
}

// SuggestBufferPool gives the suggested innodb_buffer_pool_size in bytes: 1.25 × the InnoDB
// data and indexes, at most 75% of the memory budget (50% on a shared host), rounded up to a
// multiple of unit, with a minimum of 128 MiB. A budget of 0 means unknown: no upper limit.
func SuggestBufferPool(budget float64, shared bool, data, unit float64) float64 {
	if unit <= 0 {
		unit = 128 << 20
	}
	v := data * 1.25
	if budget > 0 {
		frac := 0.75
		if shared {
			frac = 0.50
		}
		if lim := budget * frac; v > lim {
			// Round the limit down, so the pool stays inside it.
			v = math.Floor(lim/unit) * unit
			if v < 128<<20 {
				v = 128 << 20
			}
			return v
		}
	}
	v = math.Ceil(v/unit) * unit
	if v < 128<<20 {
		v = 128 << 20
	}
	return v
}
