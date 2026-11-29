package checks

// Ported from mariadb_threadpool of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

const docThreadPool = "https://mariadb.com/kb/en/thread-pool-in-mariadb/"

// ThreadPoolCheck says whether MariaDB or Percona Server should use the thread pool, and
// whether thread_pool_size suits the CPU count.
type ThreadPoolCheck struct{}

func init() { register(ThreadPoolCheck{}) }

func (ThreadPoolCheck) Name() string { return "threadpool" }

func (ThreadPoolCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "Thread pool"
	percona := false
	for _, s := range []string{p.V("version"), p.V("version_comment"), p.RealVar["version"]} {
		if strings.Contains(strings.ToLower(s), "percona") {
			percona = true
		}
	}
	if !p.MariaDB() && !percona {
		return nil
	}
	handling := "one-thread-per-connection"
	if p.VHas("thread_handling") {
		handling = p.V("thread_handling")
	}
	used := p.SN("Max_used_connections")
	var out []mytuner.Advice
	if handling != "pool-of-threads" {
		if used >= 512 {
			out = append(out, mytuner.Advice{ID: "threadpool.recommend-enable", Level: mytuner.Warn, Section: section,
				Title:   "Thread pool off with many connections",
				Message: fmt.Sprintf("The thread pool is off and Max_used_connections is %s (512 or more).", p.S("Max_used_connections")),
				Detail:  fmt.Sprintf("Set thread_handling=pool-of-threads. The thread pool is the recommended choice for servers with max_connections >= 512 (now %s).", dash(p.V("max_connections"))),
				DocRef:  docThreadPool})
		}
		return out
	}

	out = append(out, mytuner.Advice{ID: "threadpool.enabled", Level: mytuner.Info, Section: section, Title: "Thread pool on",
		Message: fmt.Sprintf("The thread pool is on with thread_pool_size %s.", dash(p.V("thread_pool_size"))), DocRef: docThreadPool})
	if used < 512 {
		out = append(out, mytuner.Advice{ID: "threadpool.low-connections", Level: mytuner.Warn, Section: section,
			Title:   "Thread pool with few connections",
			Message: fmt.Sprintf("The thread pool is on, but Max_used_connections is %s (below 512).", dash(p.S("Max_used_connections"))),
			Detail:  "The thread pool is usually only efficient for servers with max_connections >= 512.", DocRef: docThreadPool})
	}
	// perl: logical_cpu_cores counts the CPUs of the host that runs the tool even for a
	// remote server; here the range test runs only for a local server.
	np := statsLogicalCPUs(p)
	if np <= 0 {
		return out
	}
	// One active thread per CPU; the efficient range is [NCPU, NCPU*1.5].
	minTPS, maxTPS := float64(np), float64(int(float64(np)*1.5))
	size := p.VN("thread_pool_size")
	if size >= minTPS && size <= maxTPS {
		out = append(out, mytuner.Advice{ID: "threadpool.size-optimal", Level: mytuner.OK, Section: section, Title: "thread_pool_size",
			Message: fmt.Sprintf("thread_pool_size (%s) suits the %d CPUs (range %.0f - %.0f).", p.V("thread_pool_size"), np, minTPS, maxTPS)})
	} else {
		out = append(out, mytuner.Advice{ID: "threadpool.size-out-of-range", Level: mytuner.Warn, Section: section, Title: "thread_pool_size out of range",
			Message: fmt.Sprintf("thread_pool_size (%s) is outside the recommended range [%.0f, %.0f] for %d CPUs.", dash(p.V("thread_pool_size")), minTPS, maxTPS, np),
			Detail:  fmt.Sprintf("Set thread_pool_size between %.0f and %.0f.", minTPS, maxTPS), DocRef: p.docVar("thread_pool_size")})
	}
	return out
}
