package checks

// Ported from check_workload_traffic of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

const docPFSWaits = "https://dev.mysql.com/doc/refman/8.4/en/performance-schema-wait-summary-tables.html"

var workloadDigits = regexp.MustCompile(`^(\d+)$`)

// workloadIntMax is the largest value of an integer column type, 0 for other types.
func workloadIntMax(dataType, columnType string) float64 {
	unsigned := strings.Contains(strings.ToLower(columnType), "unsigned")
	pick := func(u, s float64) float64 {
		if unsigned {
			return u
		}
		return s
	}
	switch dataType {
	case "tinyint":
		return pick(255, 127)
	case "smallint":
		return pick(65535, 32767)
	case "mediumint":
		return pick(16777215, 8388607)
	case "int", "integer":
		return pick(4294967295, 2147483647)
	case "bigint":
		return pick(18446744073709551615, 9223372036854775807)
	}
	return 0
}

// WorkloadCheck characterizes the traffic, finds the main wait class, high-churn
// fragmented tables and auto-increment columns close to their maximum.
type WorkloadCheck struct{}

func init() { register(WorkloadCheck{}) }

func (WorkloadCheck) Name() string { return "workload" }

func (WorkloadCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Workload"
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}

	// 1. Read-heavy, write-heavy or mixed.
	reads := p.SN("Com_select")
	writes := p.SN("Com_insert") + p.SN("Com_update") + p.SN("Com_delete") + p.SN("Com_replace")
	if total := reads + writes; total > 0 {
		r := reads / total
		switch {
		case r > 0.80:
			add(mytuner.Advice{ID: "workload.read-heavy", Level: mytuner.OK, Title: "Read-heavy workload",
				Message: fmt.Sprintf("The workload is read-heavy: %.1f%% of the statements are reads.", r*100)})
		case r < 0.20:
			add(mytuner.Advice{ID: "workload.write-heavy", Level: mytuner.Warn, Title: "Write-heavy workload",
				Message: fmt.Sprintf("The workload is write-heavy: %.1f%% of the statements are writes.", (1-r)*100),
				Detail:  "Size the redo log, the transaction log flushing and the doublewrite buffer for a write-heavy workload."})
		default:
			add(mytuner.Advice{ID: "workload.mixed", Level: mytuner.OK, Title: "Mixed workload",
				Message: fmt.Sprintf("The workload is mixed: %.1f%% reads, %.1f%% writes.", r*100, (1-r)*100)})
		}
	} else {
		add(mytuner.Advice{ID: "workload.no-traffic", Level: mytuner.Info, Title: "No traffic yet",
			Message: "The statement counters show no reads or writes yet."})
	}

	pfsOn := p.V("performance_schema") == "ON"

	// 2. Wait events.
	if pfsOn {
		lines, err := p.Lines(ctx, "SELECT EVENT_NAME, SUM_TIMER_WAIT FROM performance_schema.events_waits_summary_global_by_event_name WHERE SUM_TIMER_WAIT > 0 AND EVENT_NAME NOT LIKE 'idle%' AND EVENT_NAME NOT LIKE 'wait/io/table/%' ORDER BY SUM_TIMER_WAIT DESC LIMIT 5")
		if err != nil {
			add(queryFailed("workload.waits-query-failed", section, "the wait event summary", err))
		} else if len(lines) > 0 {
			var list []string
			var disk, lock, net float64
			for _, l := range lines {
				name, w, _ := strings.Cut(l, "\t")
				wait := num(w)
				list = append(list, fmt.Sprintf("%s: %.2fs", name, wait/1e12))
				switch {
				case strings.HasPrefix(name, "wait/io/file/"):
					disk += wait
				case strings.HasPrefix(name, "wait/synch/"):
					lock += wait
				case strings.HasPrefix(name, "wait/io/socket/"):
					net += wait
				}
			}
			add(mytuner.Advice{ID: "workload.top-waits", Level: mytuner.Info, Title: "Top wait events",
				Message: fmt.Sprintf("The %d wait events with the most total wait time, without idle and table I/O.", len(lines)),
				Detail:  strings.Join(list, "; ") + ".", DocRef: docPFSWaits})
			// perl: no minimum, so an idle server got a bottleneck verdict from a second of waits.
			// The waits must add up to at least 10 seconds and 1% of the uptime before one of them is called the bottleneck.
			if tw := disk + lock + net; tw > 0 && tw/1e12 >= 10 && tw/1e12 >= p.SN("Uptime")*0.01 {
				switch {
				case disk/tw > 0.5:
					add(mytuner.Advice{ID: "workload.bottleneck-disk", Level: mytuner.Warn, Title: "Disk I/O bottleneck",
						Message: "File I/O waits make up most of the top wait time: disk I/O is the main bottleneck.",
						Detail:  "Check the storage performance and the swap use, or increase the buffer pool.", DocRef: docPFSWaits})
				case lock/tw > 0.5:
					add(mytuner.Advice{ID: "workload.bottleneck-locks", Level: mytuner.Warn, Title: "Lock contention bottleneck",
						Message: "Mutex and lock waits make up most of the top wait time: lock contention is the main bottleneck.",
						Detail:  "Optimize slow transactions and reduce the lock wait timeout.", DocRef: docPFSWaits})
				case net/tw > 0.5:
					add(mytuner.Advice{ID: "workload.bottleneck-network", Level: mytuner.Warn, Title: "Network bottleneck",
						Message: "Socket waits make up most of the top wait time: network I/O is the main bottleneck.",
						Detail:  "Check the latency of the client connections and the network bandwidth.", DocRef: docPFSWaits})
				}
			}
		}
	}

	// 3. High-churn tables that are also fragmented.
	if pfsOn {
		workloadChurn(ctx, p, add, section)
	}

	// 4. Auto-increment exhaustion.
	q := "SELECT t.TABLE_SCHEMA, t.TABLE_NAME, c.COLUMN_NAME, c.DATA_TYPE, t.AUTO_INCREMENT, c.COLUMN_TYPE FROM information_schema.tables t JOIN information_schema.columns c ON t.table_schema = c.table_schema AND t.table_name = c.table_name WHERE c.extra = 'auto_increment' AND t.auto_increment IS NOT NULL AND t.table_schema NOT IN ('mysql', 'information_schema', 'performance_schema', 'sys')"
	if p.SchemaLimit > 0 {
		q += fmt.Sprintf(" LIMIT %d", p.SchemaLimit)
	}
	lines, err := p.Lines(ctx, q)
	if err != nil {
		add(queryFailed("workload.auto-increment-query-failed", section, "the auto-increment columns", err))
		return out
	}
	var near, half []string
	for _, l := range lines {
		f := strings.Split(strings.TrimRight(l, "\n"), "\t")
		for len(f) < 6 {
			f = append(f, "")
		}
		schema, table, col, typ, cur, colType := f[0], f[1], f[2], strings.ToLower(f[3]), f[4], f[5]
		curVal := 0.0
		if workloadDigits.MatchString(cur) {
			curVal = num(cur)
		}
		maxVal := workloadIntMax(typ, colType)
		if maxVal == 0 {
			continue
		}
		r := curVal / maxVal
		name := fmt.Sprintf("`%s`.`%s`.`%s` (%s)", schema, table, col, typ)
		switch {
		case r > 0.80:
			near = append(near, fmt.Sprintf("%s at %s, %.1f%% of %.0f", name, cur, r*100, maxVal))
		case r > 0.50:
			half = append(half, fmt.Sprintf("%s at %.1f%%", name, r*100))
		}
	}
	if len(near) > 0 {
		add(mytuner.Advice{ID: "workload.auto-increment-near-max", Level: mytuner.Bad, Title: "Auto-increment near its maximum",
			Message: fmt.Sprintf("%d auto-increment columns have used more than 80%% of their type's range. Inserts fail when a column reaches its maximum.", len(near)),
			Detail:  "Change the column type to BIGINT or reset the sequence: " + strings.Join(near, "; ") + "."})
	}
	if len(half) > 0 {
		shown := half
		more := ""
		if len(shown) > 10 {
			more = fmt.Sprintf("; and %d more", len(shown)-10)
			shown = shown[:10]
		}
		add(mytuner.Advice{ID: "workload.auto-increment-half-used", Level: mytuner.Info, Title: "Auto-increment past half",
			Message: fmt.Sprintf("%d auto-increment columns have used more than 50%% of their type's range.", len(half)),
			Detail:  strings.Join(shown, "; ") + more + "."})
	}
	return out
}

// workloadChurn matches the tables with the most writes against the fragmented tables
// of check_storage_engines.
func workloadChurn(ctx context.Context, p *Probe, add func(mytuner.Advice), section string) {
	lines, err := p.Lines(ctx, "SELECT OBJECT_SCHEMA, OBJECT_NAME, COUNT_WRITE FROM performance_schema.table_io_waits_summary_by_table WHERE OBJECT_SCHEMA NOT IN ('mysql', 'performance_schema', 'information_schema', 'sys') AND COUNT_WRITE > 1000 ORDER BY COUNT_WRITE DESC LIMIT 5")
	if err != nil {
		add(queryFailed("workload.churn-query-failed", section, "the table write counts", err))
		return
	}
	if len(lines) == 0 {
		return
	}
	churn := map[string]bool{}
	for _, l := range lines {
		f := strings.Split(l, "\t")
		if len(f) >= 2 && f[0] != "" && f[1] != "" {
			churn[f[0]+"."+f[1]] = true
		}
	}
	// perl: reads the list that check_storage_engines kept in %result; the same query runs here.
	notInnoDB := ""
	if v := p.V("innodb_file_per_table"); !p.VHas("innodb_file_per_table") || v == "OFF" {
		notInnoDB = " AND NOT ENGINE='InnoDB'"
	}
	frag, err := p.Lines(ctx, "SELECT TABLE_SCHEMA, TABLE_NAME, ENGINE, CAST(DATA_FREE AS SIGNED) FROM information_schema.TABLES WHERE TABLE_SCHEMA NOT IN ('information_schema', 'performance_schema', 'mysql') AND DATA_LENGTH/1024/1024>100 AND cast(DATA_FREE as signed)*100/(DATA_LENGTH+INDEX_LENGTH+cast(DATA_FREE as signed)) > 10 AND NOT ENGINE='MEMORY'"+notInnoDB)
	if err != nil {
		add(queryFailed("workload.fragmented-query-failed", section, "the fragmented tables", err))
		return
	}
	var matched []string
	for _, l := range frag {
		f := strings.Split(l, "\t")
		for len(f) < 4 {
			f = append(f, "")
		}
		if churn[f[0]+"."+f[1]] {
			matched = append(matched, fmt.Sprintf("`%s`.`%s` (free: %s)", f[0], f[1], hrBytes(num(f[3]))))
		}
	}
	if len(matched) > 0 {
		add(mytuner.Advice{ID: "workload.high-churn-fragmented", Level: mytuner.Warn, Title: "Fragmented high-churn tables",
			Message: fmt.Sprintf("%d of the tables with the most writes are fragmented.", len(matched)),
			Detail:  "Defragment them (OPTIMIZE TABLE) to reclaim the space of deleted and updated rows: " + strings.Join(matched, "; ") + "."})
	}
}
