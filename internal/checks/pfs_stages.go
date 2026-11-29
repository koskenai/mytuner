package checks

// Ported from audit_pfs_stage_profiling of MySQLTuner-perl, with the two performance_schema
// queries that mysql_pfs runs to feed it.

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

const pfsStagesSection = "Performance schema stages"

type pfsEvent struct {
	count, ms float64
}

// PFSStagesCheck looks at the temporary table and sort stages and at the InnoDB mutex and
// data file waits that performance_schema records.
type PFSStagesCheck struct{}

func init() { register(PFSStagesCheck{}) }

func (PFSStagesCheck) Name() string { return "pfs_stages" }

func (PFSStagesCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	if p.V("performance_schema") != "ON" {
		return nil
	}
	var out []mytuner.Advice
	read := func(q string) (map[string]pfsEvent, error) {
		lines, err := p.Lines(ctx, q)
		if err != nil {
			return nil, err
		}
		m := map[string]pfsEvent{}
		for _, l := range lines {
			f := strings.Split(l, "\t")
			if f[0] == "" {
				continue
			}
			var e pfsEvent
			if len(f) > 1 {
				e.count = num(f[1])
			}
			if len(f) > 2 {
				e.ms = num(f[2])
			}
			m[f[0]] = e
		}
		return m, nil
	}
	stages, err := read("SELECT event_name, count_star, ROUND(sum_timer_wait/1000000000, 2) " +
		"FROM performance_schema.events_stages_summary_global_by_event_name " +
		"WHERE event_name IN ('stage/sql/Creating tmp table', 'stage/sql/Sorting result')")
	if err != nil {
		out = append(out, queryFailed("pfs_stages.stages-query-failed", pfsStagesSection, "performance_schema.events_stages_summary_global_by_event_name", err))
	}
	waits, err := read("SELECT event_name, count_star, ROUND(sum_timer_wait/1000000000, 2) " +
		"FROM performance_schema.events_waits_summary_global_by_event_name " +
		"WHERE event_name LIKE 'wait/synch/mutex/innodb%' " +
		"   OR event_name LIKE 'wait/io/file/innodb/innodb_data_file%'")
	if err != nil {
		out = append(out, queryFailed("pfs_stages.waits-query-failed", pfsStagesSection, "performance_schema.events_waits_summary_global_by_event_name", err))
	}

	if e, ok := stages["stage/sql/Creating tmp table"]; ok && e.count > 1000 && e.ms > 5000 {
		out = append(out, mytuner.Advice{ID: "pfs_stages.tmp-table-latency", Level: mytuner.Warn, Section: pfsStagesSection,
			Title:   "Slow temporary table creation",
			Message: fmt.Sprintf("The temporary table creation stage is slow: %.0f executions took %.2f ms.", e.count, e.ms),
			Detail:  "Review the queries that create temporary tables, or raise tmp_table_size and max_heap_table_size.",
			DocRef:  p.docVar("tmp_table_size")})
	}
	if e, ok := stages["stage/sql/Sorting result"]; ok && e.count > 5000 && e.ms > 10000 {
		out = append(out, mytuner.Advice{ID: "pfs_stages.sort-latency", Level: mytuner.Warn, Section: pfsStagesSection,
			Title:   "Slow sorting",
			Message: fmt.Sprintf("The sorting stage is slow: %.0f sort operations took %.2f ms.", e.count, e.ms),
			Detail:  "Avoid filesorts with composite indexes that match the ORDER BY, or adjust sort_buffer_size.",
			DocRef:  p.docVar("sort_buffer_size")})
	}

	// The Perl prints one line per event; here each kind of finding is one advice
	// that lists its events, worst first.
	var mutex, dataIO []string
	var mutexMax, ioMax float64
	names := make([]string, 0, len(waits))
	for k := range waits {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool {
		if waits[names[i]].ms != waits[names[j]].ms {
			return waits[names[i]].ms > waits[names[j]].ms
		}
		return names[i] < names[j]
	})
	for _, ev := range names {
		e := waits[ev]
		switch {
		case strings.HasPrefix(ev, "wait/synch/mutex/innodb") && e.ms > 10000:
			mutex = append(mutex, fmt.Sprintf("%s: %.2f ms over %.0f waits", ev, e.ms, e.count))
			mutexMax = max(mutexMax, e.ms)
		case strings.HasPrefix(ev, "wait/io/file/innodb/innodb_data_file") && e.ms > 50000:
			dataIO = append(dataIO, fmt.Sprintf("%s: %.2f ms over %.0f waits", ev, e.ms, e.count))
			ioMax = max(ioMax, e.ms)
		}
	}
	if len(mutex) > 0 {
		out = append(out, mytuner.Advice{ID: "pfs_stages.innodb-mutex-contention", Level: mytuner.Warn, Section: pfsStagesSection,
			Title:   "InnoDB mutex contention",
			Message: fmt.Sprintf("InnoDB has mutex contention on %d event(s). The worst event waited %.2f ms in total.", len(mutex), mutexMax),
			Detail:  pfsDetail("Consider raising innodb_buffer_pool_instances or tuning thread concurrency (innodb_thread_concurrency).", mutex),
			DocRef:  p.docVar("innodb_buffer_pool_instances")})
	}
	if len(dataIO) > 0 {
		out = append(out, mytuner.Advice{ID: "pfs_stages.innodb-data-file-io-wait", Level: mytuner.Warn, Section: pfsStagesSection,
			Title:   "Slow InnoDB data file IO",
			Message: fmt.Sprintf("The InnoDB data file IO wait latency is high on %d event(s). The worst event waited %.2f ms in total.", len(dataIO), ioMax),
			Detail:  pfsDetail("Check the IOPS capacity of the disk, or tune innodb_io_capacity and innodb_io_capacity_max.", dataIO),
			DocRef:  p.docVar("innodb_io_capacity")})
	}
	return out
}
