package tuner

import (
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/internal/checks"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// healthScore ports calculate_health_score of MySQLTuner-perl: performance 40 points,
// security 30, resilience 30. The Perl counts the items of its recommendation lists
// (@secrec, @adjvars, @modeling). For security, the checks record in p.SecRec how many
// @secrec items each advice ID stands for, for example one per account in a list. For
// @adjvars and @modeling, the Warn, Bad and Todo findings of those checks stand in.
func healthScore(p *checks.Probe, advice []mytuner.Advice) (int, map[string]int) {
	d := map[string]int{}
	band := func(key string, ok bool, v float64, hi, mid float64, lower bool) {
		switch {
		case !ok:
			d[key] = 5
		case lower && v < hi, !lower && v > hi:
			d[key] = 10
		case lower && v < mid, !lower && v > mid:
			d[key] = 5
		default:
			d[key] = 0
		}
	}
	band("perf_bp", p.CHas("pct_read_efficiency"), p.C("pct_read_efficiency"), 99, 95, false)
	band("perf_temp", p.CHas("pct_temp_disk"), p.C("pct_temp_disk"), 10, 25, true)
	band("perf_thread", p.CHas("thread_cache_hit_rate"), p.C("thread_cache_hit_rate"), 90, 50, false)
	if p.CHas("pct_connections_used") {
		if p.C("pct_connections_used") < 80 {
			d["perf_conn"] = 10
		} else {
			d["perf_conn"] = 0
		}
	} else {
		d["perf_conn"] = 5
	}

	var sec, modeling int
	logs := false
	secSeen := map[string]bool{}
	for _, a := range advice {
		check, _, _ := strings.Cut(a.ID, ".")
		// A security check that could not read the accounts or TLS state cannot vouch for
		// them: it costs the same as a finding, so a user without privileges does not get an A.
		if a.Level == mytuner.Unknown && (check == "security" || check == "ssl") {
			sec++
			continue
		}
		if a.Level != mytuner.Warn && a.Level != mytuner.Bad && a.Level != mytuner.Todo {
			continue
		}
		switch check {
		case "security", "ssl":
			// p.SecRec has the total of an ID, so an ID that shows twice counts once.
			if !secSeen[a.ID] {
				secSeen[a.ID] = true
				sec += p.SecRec[a.ID]
			}
		case "naming", "foreign_keys", "modeling", "table_structures":
			modeling++
		case "innodb":
			if strings.Contains(a.Detail, "innodb_log_file_size") || strings.Contains(a.Detail, "innodb_redo_log_capacity") {
				logs = true
			}
		}
	}
	d["sec_total"] = max(0, 30-5*sec)

	// perl: rates the first channel only. Here the worst channel sets res_lag.
	d["res_lag"] = 10
	channels := p.ReplChannels
	if len(channels) == 0 && len(p.Repl) > 0 {
		channels = []map[string]string{p.Repl}
	}
	for _, ch := range channels {
		d["res_lag"] = min(d["res_lag"], channelLagPoints(ch))
	}
	d["res_logs"] = 10
	if logs {
		d["res_logs"] = 5
	}
	d["res_meta"] = 10
	if modeling > 5 {
		d["res_meta"] = 5
	}
	score := 0
	for _, v := range d {
		score += v
	}
	return score, d
}

// channelLagPoints is the res_lag part of calculate_health_score for one channel.
func channelLagPoints(ch map[string]string) int {
	io, sql := strings.ToUpper(ch["Replica_IO_Running"]), strings.ToUpper(ch["Replica_SQL_Running"])
	lag := ch["Seconds_Behind_Replica"]
	switch {
	case (io != "" && io != "YES") || (sql != "" && sql != "YES"):
		return 0
	case lag == "":
		return 10
	case lag == "NULL":
		return 0
	}
	switch l := checksNum(lag); {
	case l < 1:
		return 10
	case l < 60:
		return 5
	}
	return 0
}

// gradeFor maps the score to a letter with the thresholds of the pgtuner grade.
func gradeFor(score int) string {
	switch {
	case score >= 90:
		return "A"
	case score >= 80:
		return "B"
	case score >= 70:
		return "C"
	case score >= 60:
		return "D"
	default:
		return "F"
	}
}

func checksNum(s string) float64 {
	f, _ := strconv.ParseFloat(strings.TrimSpace(s), 64)
	return f
}
