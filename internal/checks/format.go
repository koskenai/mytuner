package checks

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// pct is percentage() of the Perl MySQLTuner: value*100/total, 100 when total is 0.
func pct(value, total float64) float64 {
	if total == 0 {
		return 100
	}
	return value * 100 / total
}

// pctS formats pct with two decimals, as percentage() returns it.
func pctS(value, total float64) string { return strconv.FormatFloat(pct(value, total), 'f', 2, 64) }

// hrBytes is hr_bytes: 1.5G, 512.0M, 4.0K or 100B.
func hrBytes(n float64) string {
	switch {
	case n == 0:
		return "0B"
	case n >= 1<<30:
		return fmt.Sprintf("%.1fG", n/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1fM", n/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fK", n/(1<<10))
	default:
		return fmt.Sprintf("%.0fB", n)
	}
}

// hrBytesRnd is hr_bytes_rnd: whole units.
func hrBytesRnd(n float64) string {
	switch {
	case n == 0:
		return "0B"
	case n >= 1<<30:
		return fmt.Sprintf("%dG", int64(n/(1<<30)))
	case n >= 1<<20:
		return fmt.Sprintf("%dM", int64(n/(1<<20)))
	case n >= 1<<10:
		return fmt.Sprintf("%dK", int64(n/(1<<10)))
	default:
		return fmt.Sprintf("%.0fB", n)
	}
}

// hrNum is hr_num: 12K, 3M, 1B.
func hrNum(n float64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%dB", int64(n/1e9))
	case n >= 1e6:
		return fmt.Sprintf("%dM", int64(n/1e6))
	case n >= 1e3:
		return fmt.Sprintf("%dK", int64(n/1e3))
	default:
		return strconv.FormatFloat(n, 'f', -1, 64)
	}
}

// prettyUptime is pretty_uptime: "3d 4h 5m 6s".
func prettyUptime(sec float64) string {
	s := int64(sec)
	d, h, m := s/86400, (s/3600)%24, (s/60)%60
	s %= 60
	switch {
	case d > 0:
		return fmt.Sprintf("%dd %dh %dm %ds", d, h, m, s)
	case h > 0:
		return fmt.Sprintf("%dh %dm %ds", h, m, s)
	case m > 0:
		return fmt.Sprintf("%dm %ds", m, s)
	default:
		return fmt.Sprintf("%ds", s)
	}
}

// queryFailed builds the Unknown advice a check returns when a query fails.
func queryFailed(id, section, what string, err error) mytuner.Advice {
	return mytuner.Advice{
		ID:      id,
		Level:   mytuner.Unknown,
		Section: section,
		Title:   "Could not read " + what,
		Message: fmt.Sprintf("The query for %s failed: %v.", what, err),
		Detail:  "The account of mytuner may not have a necessary privilege. mytuner needs SELECT, PROCESS, SHOW DATABASES and REPLICATION CLIENT. It also needs SELECT on performance_schema, sys and mysql.",
	}
}

// dash returns "-" for an empty value, so a message never prints an empty quote.
func dash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

// Documentation roots for DocRef.
const (
	docMySQLVars   = "https://dev.mysql.com/doc/refman/8.4/en/server-system-variables.html"
	docMySQLStatus = "https://dev.mysql.com/doc/refman/8.4/en/server-status-variables.html"
	docInnoDB      = "https://dev.mysql.com/doc/refman/8.4/en/innodb-parameters.html"
	docMariaDBVars = "https://mariadb.com/kb/en/server-system-variables/"
)

// docVar returns the documentation link of a system variable for this server.
func (p *Probe) docVar(name string) string {
	if p.MariaDB() {
		return docMariaDBVars + "#" + strings.ReplaceAll(name, "_", "_")
	}
	if strings.HasPrefix(name, "innodb_") {
		return docInnoDB + "#sysvar_" + name
	}
	return docMySQLVars + "#sysvar_" + name
}
