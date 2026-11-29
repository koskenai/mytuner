package checks

// Ported from get_replication_status, check_replication_advanced and discover_cluster_topology of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

const (
	docReplication = "https://dev.mysql.com/doc/refman/8.4/en/replication.html"
	docGroupRepl   = "https://dev.mysql.com/doc/refman/8.4/en/group-replication.html"
	docMariaDBPar  = "https://mariadb.com/kb/en/parallel-replication/"
)

var (
	replNumber      = regexp.MustCompile(`^\d+(?:\.\d+)?$`)
	replGTIDRange   = regexp.MustCompile(`^\d+(?:-\d+)?$`)
	replWriteQuery  = regexp.MustCompile(`(?i)^\s*(INSERT|UPDATE|DELETE|CREATE|DROP|ALTER|REPLACE|TRUNCATE)`)
	replWhitespaces = regexp.MustCompile(`\s+`)
)

// replFirst is the Perl chain $h{a} // $h{b} // ...: the first key that exists.
func replFirst(m map[string]string, keys ...string) (string, string, bool) {
	for _, k := range keys {
		if v, ok := m[k]; ok {
			return v, k, true
		}
	}
	return "", "", false
}

// replIsTrue is is_mysql_true.
func replIsTrue(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "1", "ON", "YES", "TRUE", "ENABLE", "ENABLED":
		return true
	}
	return false
}

// replGTIDGap reports whether one member of a GTID set (uuid:range[:range...]) has more
// than one interval for the same tag, and returns the uuid and the interval text.
func replGTIDGap(member string) (uuid string, ranges []string, gap bool) {
	parts := strings.Split(member, ":")
	if len(parts) < 2 {
		return "", nil, false
	}
	uuid = parts[0]
	perTag := map[string]int{}
	tag := ""
	for _, x := range parts[1:] {
		if !replGTIDRange.MatchString(x) {
			tag = x
			continue
		}
		perTag[tag]++
		if perTag[tag] > 1 {
			gap = true
		}
	}
	return uuid, parts[1:], gap
}

// galeraCoversNode reports whether the galera check runs its full set of checks on this
// server (have_galera YES and wsrep_on ON), so this check can leave the overlap to it.
func galeraCoversNode(p *Probe) bool {
	return p.V("have_galera") == "YES" && p.V("wsrep_on") == "ON"
}

// ReplicationCheck reports the replication role, replica health, GTID, binary log and
// checksum settings, Group Replication health and MySQL Router traffic.
type ReplicationCheck struct{}

func init() { register(ReplicationCheck{}) }

func (ReplicationCheck) Name() string { return "replication" }

func (ReplicationCheck) Run(ctx context.Context, p *Probe) []mytuner.Advice {
	const section = "Replication"
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}

	replTopology(p, add)
	isReplica := replStatus(p, add)
	if p.LocalOnly {
		add(mytuner.Advice{ID: "replication.advanced-skipped-local-only", Level: mytuner.Info,
			Title:   "Advanced replication checks skipped",
			Message: "The server listens on loopback addresses only, so the advanced replication checks did not run.",
			DocRef:  p.docVar("bind_address")})
		return out
	}
	if isReplica {
		replReplicaAdvanced(ctx, p, add, section)
	}
	replAllNodes(p, add)
	replGroupReplication(ctx, p, add, section)
	replRouter(ctx, p, add, section)
	return out
}

// replTopology is discover_cluster_topology.
func replTopology(p *Probe, add func(mytuner.Advice)) {
	switch {
	case replIsTrue(p.V("wsrep_on")):
		name := "Unnamed Cluster"
		if p.VHas("wsrep_cluster_name") {
			name = p.V("wsrep_cluster_name")
		}
		size := 1
		if p.SHas("wsrep_cluster_size") {
			size = int(p.SN("wsrep_cluster_size"))
		}
		add(mytuner.Advice{ID: "replication.topology-galera", Level: mytuner.OK,
			Title:   "Galera cluster",
			Message: fmt.Sprintf("This server is a node of the Galera cluster %q with %d nodes.", name, size)})
		// perl: the galera check flags an even cluster size too; report it here only when that check does not run.
		if size == 2 && !galeraCoversNode(p) {
			add(mytuner.Advice{ID: "replication.galera-two-nodes", Level: mytuner.Bad,
				Title:   "Two-node Galera cluster",
				Message: "The Galera cluster has only 2 nodes and no arbitrator. A network partition can cause a split brain.",
				Detail:  "Deploy a third Galera node or the garbd arbitrator to prevent split-brain conditions."})
		}
	case p.V("group_replication_group_name") != "":
		mode := "multi-primary"
		if replIsTrue(p.V("group_replication_single_primary_mode")) {
			mode = "single-primary"
		}
		add(mytuner.Advice{ID: "replication.topology-group-replication", Level: mytuner.OK,
			Title:   "Group Replication",
			Message: fmt.Sprintf("This server is a member of a Group Replication group in %s mode.", mode), DocRef: docGroupRepl})
	case replReplicaByLag(p):
		src := p.Repl["Source_Host"]
		if port := p.Repl["Source_Port"]; port != "" {
			src += ":" + port
		}
		add(mytuner.Advice{ID: "replication.topology-replica", Level: mytuner.OK,
			Title:   "Replica",
			Message: fmt.Sprintf("This server is a replica of %s.", dash(src)), DocRef: docReplication})
	case replIsTrue(p.V("log_bin")):
		add(mytuner.Advice{ID: "replication.topology-source", Level: mytuner.OK,
			Title:   "Binary log on",
			Message: "The binary log is ON, so this server can act as a replication source.", DocRef: p.docVar("log_bin")})
	default:
		// perl: prints "Topology Detected: Standalone MySQL Instance"; the replication summary says the same.
	}
}

// replReplicaByLag is the replica test of discover_cluster_topology.
func replReplicaByLag(p *Probe) bool {
	r := p.Repl
	if v, ok := r["Seconds_Behind_Source"]; ok && v != "NULL" {
		return true
	}
	if v, ok := r["Seconds_Behind_Master"]; ok && v != "NULL" {
		return true
	}
	if v, ok := r["Replica_IO_Running"]; ok && v != "" {
		return true
	}
	if v, ok := r["Slave_IO_Running"]; ok && v != "" {
		return true
	}
	return false
}

// replIsReplica is the $is_replica test of check_replication_advanced.
func replIsReplica(p *Probe) bool {
	r := p.Repl
	for _, k := range []string{"Seconds_Behind_Source", "Seconds_Behind_Replica", "Seconds_Behind_Master"} {
		if _, ok := r[k]; ok {
			return true
		}
	}
	for _, k := range []string{"Replica_IO_Running", "Slave_IO_Running", "Replica_SQL_Running", "Slave_SQL_Running"} {
		if v, ok := r[k]; ok && v != "" {
			return true
		}
	}
	return false
}

// replStatus is get_replication_status. It returns whether the advanced replica checks apply.
func replStatus(p *Probe, add func(mytuner.Advice)) bool {
	semi := func(keys ...string) string {
		if v, _, ok := replFirst(p.Var, keys...); ok {
			return v
		}
		return "Not Activated"
	}
	detail := strings.Join([]string{
		"Galera synchronous replication: " + dash(p.V("have_galera")),
		fmt.Sprintf("Replicas registered: %d", len(p.Replicas)),
		"Binary log: " + dash(p.V("log_bin")),
		"Binlog format: " + dash(p.V("binlog_format")),
		"XA support: " + dash(p.V("innodb_support_xa")),
		"Semi-synchronous replication, source side: " + semi("rpl_semi_sync_master_enabled", "rpl_semi_sync_source_enabled"),
		"Semi-synchronous replication, replica side: " + semi("rpl_semi_sync_slave_enabled", "rpl_semi_sync_replica_enabled"),
	}, ". ") + "."
	var msg string
	switch {
	case len(p.Repl) == 0 && len(p.Replicas) == 0:
		msg = "This server has no replication source and no replicas."
	case len(p.Repl) == 0:
		msg = fmt.Sprintf("This server is a source (replicas registered: %d). It does not replicate from a source.", len(p.Replicas))
	default:
		msg = fmt.Sprintf("This server replicates from %s (replicas registered: %d).", dash(p.Repl["Source_Host"]), len(p.Replicas))
	}
	add(mytuner.Advice{ID: "replication.summary", Level: mytuner.Info, Title: "Replication summary", Message: msg, Detail: detail})
	if len(p.Repl) == 0 {
		return false
	}

	advanced := !p.LocalOnly && replIsReplica(p)
	yes := func(s string) bool { return strings.Contains(strings.ToLower(s), "yes") }
	channels := p.ReplChannels
	if len(channels) == 0 {
		channels = []map[string]string{p.Repl}
	}
	// perl: rates the first channel only. Each channel is rated here, so a stopped channel
	// is reported. The channel name goes in the message when there is more than one.
	anyRunning := false
	for _, ch := range channels {
		label := ""
		if len(channels) > 1 {
			label = fmt.Sprintf(" Channel: %q.", ch["Channel_Name"])
		}
		replChannelStatus(p, add, ch, label, advanced)
		if yes(ch["Replica_IO_Running"]) && yes(ch["Replica_SQL_Running"]) {
			anyRunning = true
		}
	}
	if anyRunning {
		if p.V("read_only") == "OFF" {
			add(mytuner.Advice{ID: "replication.replica-read-only-off", Level: mytuner.Warn,
				Title:   "Replica accepts writes",
				Message: "This replica runs with read_only OFF.",
				Detail:  "Set read_only = ON so that clients cannot write to the replica.", DocRef: p.docVar("read_only")})
		} else {
			add(mytuner.Advice{ID: "replication.replica-read-only-on", Level: mytuner.OK,
				Title: "Replica is read-only", Message: "This replica runs with read_only ON.", DocRef: p.docVar("read_only")})
		}
	}

	// Parallel replication, MariaDB only.
	if p.MariaDB() {
		threads, tname, ok := replFirst(p.Var, "slave_parallel_threads", "replica_parallel_threads")
		if !ok {
			threads, tname = "0", "slave_parallel_threads"
		}
		if num(threads) > 1 {
			add(mytuner.Advice{ID: "replication.mariadb-parallel-on", Level: mytuner.OK,
				Title:   "Parallel replication on",
				Message: fmt.Sprintf("Parallel replication is enabled with %s threads (%s).", threads, tname),
				Detail:  "Make sure that the source uses binlog_format = ROW, so that parallel replication works well.", DocRef: docMariaDBPar})
			if p.GE(10, 5, 0) {
				mode, mname, ok := replFirst(p.Var, "slave_parallel_mode", "replica_parallel_mode")
				if !ok {
					mname = "replica_parallel_mode"
				}
				if mode == "optimistic" {
					add(mytuner.Advice{ID: "replication.mariadb-parallel-mode-optimistic", Level: mytuner.OK,
						Title: "Parallel mode optimistic", Message: fmt.Sprintf("%s is optimistic.", mname), DocRef: docMariaDBPar})
				} else {
					add(mytuner.Advice{ID: "replication.mariadb-parallel-mode", Level: mytuner.Warn,
						Title:   "Parallel mode not optimistic",
						Message: fmt.Sprintf("%s is %s. MariaDB 10.5 and later work best with optimistic.", mname, dash(mode)),
						Detail:  fmt.Sprintf("Set %s = optimistic.", mname), DocRef: docMariaDBPar})
				}
			}
		} else {
			add(mytuner.Advice{ID: "replication.mariadb-parallel-off", Level: mytuner.Warn,
				Title:   "Parallel replication off",
				Message: fmt.Sprintf("Parallel replication is disabled (%s is %s).", tname, threads),
				Detail:  fmt.Sprintf("Set %s to the number of vCPUs.", tname), DocRef: docMariaDBPar})
		}
	}
	return advanced
}

// replChannelStatus rates the IO and SQL threads and the lag of one replication channel.
// label is empty, or a sentence that names the channel.
func replChannelStatus(p *Probe, add func(mytuner.Advice), ch map[string]string, label string, advanced bool) {
	io, sql := ch["Replica_IO_Running"], ch["Replica_SQL_Running"]
	yes := func(s string) bool { return strings.Contains(strings.ToLower(s), "yes") }

	// The IO and SQL threads. check_replication_advanced names the stopped thread. The
	// generic message of get_replication_status is kept for the cases it does not cover.
	stopped := false
	if advanced {
		if io != "" && strings.ToUpper(io) != "YES" {
			stopped = true
			add(mytuner.Advice{ID: "replication.io-thread-stopped", Level: mytuner.Bad,
				Title:   "Replica IO thread stopped",
				Message: fmt.Sprintf("The replica IO thread is stopped or unhealthy (Replica_IO_Running is %s).", io) + label,
				Detail:  "Check the network and the availability of the source.", DocRef: docReplication})
		}
		if sql != "" && strings.ToUpper(sql) != "YES" {
			stopped = true
			add(mytuner.Advice{ID: "replication.sql-thread-stopped", Level: mytuner.Bad,
				Title:   "Replica SQL thread stopped",
				Message: fmt.Sprintf("The replica SQL thread is stopped or unhealthy (Replica_SQL_Running is %s).", sql) + label,
				Detail:  "Check the replication errors in SHOW REPLICA STATUS and the error log.", DocRef: docReplication})
		}
	}
	if (!yes(io) || !yes(sql)) && !stopped {
		add(mytuner.Advice{ID: "replication.replica-not-running", Level: mytuner.Bad,
			Title:   "Replica not running",
			Message: fmt.Sprintf("Replication is configured but not running (Replica_IO_Running is %s, Replica_SQL_Running is %s).", dash(io), dash(sql)) + label,
			Detail:  "Check SHOW REPLICA STATUS and the error log.", DocRef: docReplication})
	}
	if !yes(io) || !yes(sql) {
		return
	}
	sbr, ok := ch["Seconds_Behind_Replica"]
	if !ok {
		sbr = "1000000"
	}
	switch {
	case !replNumber.MatchString(sbr):
		add(mytuner.Advice{ID: "replication.replica-lag-unknown", Level: mytuner.Warn,
			Title:   "Replica lag unknown",
			Message: fmt.Sprintf("The replica lag is unknown (Seconds_Behind_Source is %s).", sbr) + label,
			Detail:  "Check the replica thread status.", DocRef: docReplication})
	case num(sbr) > 0:
		a := mytuner.Advice{ID: "replication.replica-lagging", Level: mytuner.Warn,
			Title:   "Replica lagging",
			Message: fmt.Sprintf("This replica is %s seconds behind its source.", sbr) + label, DocRef: docReplication}
		if advanced {
			a.Detail = "The lag is likely SQL-bound. The applier thread is the bottleneck."
		}
		add(a)
	default:
		add(mytuner.Advice{ID: "replication.replica-in-sync", Level: mytuner.OK,
			Title: "Replica up to date", Message: "This replica is up to date with its source." + label})
	}
}

// replReplicaAdvanced is the replica part of check_replication_advanced after the lag
// analysis, which replStatus merges with the lag checks of get_replication_status.
func replReplicaAdvanced(ctx context.Context, p *Probe, add func(mytuner.Advice), section string) {
	// GTID gap analysis.
	gtidSet, ok := p.Repl["Executed_Gtid_Set"]
	if !ok {
		gtidSet = p.V("gtid_executed")
	}
	gtidSet = replWhitespaces.ReplaceAllString(gtidSet, "")
	var gaps []string
	for _, m := range strings.Split(gtidSet, ",") {
		// perl: counts every part after the uuid as a range, so a tagged GTID set of MySQL 8.4
		// (uuid:tag:1-5) looked like a gap. Here a gap is two intervals for the same tag.
		if uuid, ranges, gap := replGTIDGap(m); gap {
			gaps = append(gaps, fmt.Sprintf("%s (ranges: %s)", uuid, strings.Join(ranges, ", ")))
		}
	}
	if len(gaps) > 0 {
		add(mytuner.Advice{ID: "replication.gtid-gap", Level: mytuner.Warn,
			Title:   "GTID gaps",
			Message: fmt.Sprintf("The executed GTID set has gaps (source UUIDs with gaps: %d).", len(gaps)),
			Detail:  "Check replication consistency. " + strings.Join(gaps, ", ") + ".", DocRef: p.docVar("gtid_executed")})
	} else if gtidSet != "" && gtidSet != "NULL" {
		add(mytuner.Advice{ID: "replication.gtid-contiguous", Level: mytuner.OK,
			Title: "GTID set contiguous", Message: "The executed GTID set has no gaps."})
	}

	// Multi-source channels. Load reads every channel, on MariaDB with SHOW ALL REPLICAS STATUS.
	if len(p.ReplChannels) > 1 {
		add(mytuner.Advice{ID: "replication.multi-source", Level: mytuner.OK,
			Title: "Multi-source replication", Message: fmt.Sprintf("Multi-source replication is active with %d channels.", len(p.ReplChannels))})
	}

	// perl: on MariaDB get_replication_status already rates slave_parallel_threads (and says
	// "disabled" for 1 thread while this part said "active"), so this part runs on MySQL only.
	if !p.MariaDB() {
		workers, wname, ok := replFirst(p.Var, "replica_parallel_workers", "slave_parallel_workers", "slave_parallel_threads")
		if !ok {
			workers, wname = "0", "replica_parallel_workers"
		}
		if num(workers) > 0 {
			add(mytuner.Advice{ID: "replication.parallel-applier-on", Level: mytuner.OK,
				Title: "Parallel applier on", Message: fmt.Sprintf("The parallel replication applier runs %s worker threads (%s).", workers, wname),
				DocRef: p.docVar(wname)})
		} else {
			add(mytuner.Advice{ID: "replication.parallel-applier-off", Level: mytuner.Info,
				Title:   "Single-threaded applier",
				Message: fmt.Sprintf("The replication applier is single-threaded (%s is %s). Consider enabling parallel replication.", wname, workers),
				DocRef:  p.docVar(wname)})
		}
	}
	if mode, ok := p.Var["slave_parallel_mode"]; ok && mode == "none" {
		// perl: get_replication_status already flags any mode but optimistic on MariaDB 10.5+ with parallel threads.
		covered := p.MariaDB() && p.GE(10, 5, 0) && func() bool {
			t, _, _ := replFirst(p.Var, "slave_parallel_threads", "replica_parallel_threads")
			return num(t) > 1
		}()
		if !covered {
			add(mytuner.Advice{ID: "replication.parallel-mode-none", Level: mytuner.Warn,
				Title:   "Parallel mode none",
				Message: "slave_parallel_mode is none. MariaDB recommends optimistic or conservative.",
				Detail:  "Set slave_parallel_mode = optimistic or conservative to enable parallel replication.", DocRef: docMariaDBPar})
		}
	}
}

// replAllNodes is the part of check_replication_advanced that applies to every server:
// GTID, binary log, semi-sync and checksum settings.
func replAllNodes(p *Probe, add func(mytuner.Advice)) {
	// A server with no source and no replicas does not replicate yet: these settings matter
	// when replication is added, so they are Todo there, not Warn. A server with log_bin ON
	// can be a source whose replicas are down, or feed change data capture, so it keeps Warn.
	if p.Topology.Role == "standalone" && !replIsTrue(p.V("log_bin")) {
		orig := add
		add = func(a mytuner.Advice) {
			if a.Level == mytuner.Warn {
				a.Level = mytuner.Todo
				a.Detail = strings.TrimSpace(a.Detail + " This server does not replicate yet. The setting is important when you add a replica.")
			}
			orig(a)
		}
	}
	gtidMode := p.V("gtid_mode")
	if gtidMode == "ON" {
		add(mytuner.Advice{ID: "replication.gtid-on", Level: mytuner.OK,
			Title: "GTID on", Message: "gtid_mode is ON.", DocRef: p.docVar("gtid_mode")})
	} else if gtidMode != "" {
		add(mytuner.Advice{ID: "replication.gtid-off", Level: mytuner.Warn,
			Title:   "GTID not on",
			Message: fmt.Sprintf("gtid_mode is %s. The recommended value is ON.", gtidMode),
			Detail:  "Set gtid_mode = ON to enable global transaction identifier replication.", DocRef: p.docVar("gtid_mode")})
	}
	if v := p.V("enforce_gtid_consistency"); v != "ON" && v != "" {
		add(mytuner.Advice{ID: "replication.enforce-gtid-consistency-off", Level: mytuner.Warn,
			Title:   "GTID consistency not enforced",
			Message: fmt.Sprintf("enforce_gtid_consistency is %s. The recommended value is ON.", v),
			Detail:  "Set enforce_gtid_consistency = ON to prevent unsafe replication operations.", DocRef: p.docVar("enforce_gtid_consistency")})
	}
	// perl: the galera check also requires ROW on a Galera node; report it there only.
	if v := p.V("binlog_format"); v != "ROW" && v != "" && !galeraCoversNode(p) {
		add(mytuner.Advice{ID: "replication.binlog-format-not-row", Level: mytuner.Warn,
			Title:   "Binary log format not ROW",
			Message: fmt.Sprintf("binlog_format is %s. The recommended value is ROW.", v),
			Detail:  "Set binlog_format = ROW for better GTID and replication consistency.", DocRef: p.docVar("binlog_format")})
	}
	if v, ok := p.Var["binlog_transaction_dependency_tracking"]; ok && v == "COMMIT_ORDER" {
		add(mytuner.Advice{ID: "replication.dependency-tracking-commit-order", Level: mytuner.Warn,
			Title:   "Dependency tracking COMMIT_ORDER",
			Message: "binlog_transaction_dependency_tracking is COMMIT_ORDER. WRITESET gives more parallel throughput.",
			Detail:  "Set binlog_transaction_dependency_tracking = WRITESET to improve parallel replication throughput.",
			DocRef:  p.docVar("binlog_transaction_dependency_tracking")})
	}
	if v, ok := p.Var["binlog_transaction_compression"]; ok && v != "ON" {
		add(mytuner.Advice{ID: "replication.binlog-compression-off", Level: mytuner.Todo,
			Title:   "Binary log compression off",
			Message: fmt.Sprintf("binlog_transaction_compression is %s. ON saves network and disk space.", v),
			Detail:  "Enable binlog_transaction_compression = ON to reduce the replication stream size.",
			DocRef:  p.docVar("binlog_transaction_compression")})
	}

	if use := p.SN("Binlog_cache_use"); use > 0 {
		disk := p.SN("Binlog_cache_disk_use")
		// perl: divides by Binlog_cache_use + Binlog_cache_disk_use, but Binlog_cache_use already
		// counts the transactions that spilled to disk.
		if ratio := disk / use; ratio > 0.05 {
			add(mytuner.Advice{ID: "replication.binlog-cache-disk-spills", Level: mytuner.Warn,
				Title:   "Binary log cache spills to disk",
				Message: fmt.Sprintf("%.2f%% of the transactions that used the binary log cache spilled to disk (%.0f of %.0f).", ratio*100, disk, use),
				Detail:  "Increase binlog_cache_size to reduce disk spills for binary log transactions.", DocRef: p.docVar("binlog_cache_size")})
		}
	}

	semi, _, _ := replFirst(p.Var, "rpl_semi_sync_master_enabled", "rpl_semi_sync_source_enabled")
	if semi == "ON" || semi == "1" {
		wait, wname, _ := replFirst(p.Var, "rpl_semi_sync_master_wait_point", "rpl_semi_sync_source_wait_point")
		if wait == "AFTER_COMMIT" {
			add(mytuner.Advice{ID: "replication.semi-sync-after-commit", Level: mytuner.Warn,
				Title:   "Semi-sync waits after commit",
				Message: fmt.Sprintf("%s is AFTER_COMMIT. The recommended value is AFTER_SYNC.", wname),
				Detail:  fmt.Sprintf("Set %s = AFTER_SYNC to avoid phantom reads after a crash.", wname), DocRef: p.docVar(wname)})
		}
	}

	if v, ok := p.Var["innodb_checksums"]; ok && v != "ON" && v != "1" {
		add(mytuner.Advice{ID: "replication.innodb-checksums-off", Level: mytuner.Bad,
			Title:   "InnoDB checksums off",
			Message: "innodb_checksums is disabled. The server may not detect page corruption.",
			Detail:  "Enable innodb_checksums = ON to protect against InnoDB page corruption.", DocRef: p.docVar("innodb_checksums")})
	}
	if algo, ok := p.Var["innodb_checksum_algorithm"]; ok {
		// perl: also flagged strict_crc32 and strict_full_crc32, the strict forms of the recommended values.
		if p.MariaDB() && p.GE(10, 5, 0) {
			if algo != "full_crc32" && algo != "strict_full_crc32" {
				add(mytuner.Advice{ID: "replication.innodb-checksum-algorithm", Level: mytuner.Warn,
					Title:   "InnoDB checksum algorithm",
					Message: fmt.Sprintf("innodb_checksum_algorithm is %s. The recommended value is full_crc32.", algo),
					Detail:  "Set innodb_checksum_algorithm = full_crc32 for better performance and integrity.", DocRef: p.docVar("innodb_checksum_algorithm")})
			}
		} else if !p.MariaDB() && p.GE(8, 0, 0) {
			if algo != "crc32" && algo != "full_crc32" && algo != "strict_crc32" {
				add(mytuner.Advice{ID: "replication.innodb-checksum-algorithm", Level: mytuner.Warn,
					Title:   "InnoDB checksum algorithm",
					Message: fmt.Sprintf("innodb_checksum_algorithm is %s. The recommended value is crc32.", algo),
					Detail:  "Set innodb_checksum_algorithm = crc32.", DocRef: p.docVar("innodb_checksum_algorithm")})
			}
		}
	}
	if v, ok := p.Var["innodb_log_checksums"]; ok && v != "ON" && v != "1" {
		add(mytuner.Advice{ID: "replication.innodb-log-checksums-off", Level: mytuner.Bad,
			Title:   "Redo log checksums off",
			Message: "innodb_log_checksums is disabled. Crash recovery may not detect corruption.",
			Detail:  "Enable innodb_log_checksums = ON.", DocRef: p.docVar("innodb_log_checksums")})
	}
	if v, ok := p.Var["innodb_doublewrite"]; ok && (v == "OFF" || v == "0") {
		add(mytuner.Advice{ID: "replication.innodb-doublewrite-off", Level: mytuner.Bad,
			Title:   "Doublewrite buffer off",
			Message: "The InnoDB doublewrite buffer is disabled. A torn page write can corrupt data unless the storage has atomic writes.",
			Detail:  "Enable innodb_doublewrite = ON unless the storage guarantees atomic writes.", DocRef: p.docVar("innodb_doublewrite")})
	}
	if v, ok := p.Var["binlog_checksum"]; ok && v == "NONE" {
		add(mytuner.Advice{ID: "replication.binlog-checksum-none", Level: mytuner.Warn,
			Title:   "Binary log checksum off",
			Message: "binlog_checksum is NONE. The recommended value is CRC32.",
			Detail:  "Set binlog_checksum = CRC32.", DocRef: p.docVar("binlog_checksum")})
	}
	if v, name, _ := replFirst(p.Var, "source_verify_checksum", "master_verify_checksum"); v == "OFF" || v == "0" {
		add(mytuner.Advice{ID: "replication.source-verify-checksum-off", Level: mytuner.Warn,
			Title:   "Source does not check checksums",
			Message: fmt.Sprintf("%s is OFF. The recommended value is ON.", name),
			Detail:  fmt.Sprintf("Set %s = ON so the source checks the checksums of the binary log events.", name), DocRef: p.docVar(name)})
	}
	if v, name, _ := replFirst(p.Var, "replica_sql_verify_checksum", "slave_sql_verify_checksum"); v == "OFF" || v == "0" {
		add(mytuner.Advice{ID: "replication.replica-verify-checksum-off", Level: mytuner.Warn,
			Title:   "Replica does not check checksums",
			Message: fmt.Sprintf("%s is OFF. The recommended value is ON.", name),
			Detail:  fmt.Sprintf("Set %s = ON.", name), DocRef: p.docVar(name)})
	}
	if v, name, _ := replFirst(p.Var, "replica_skip_verify_binlog_checksum", "slave_skip_verify_binlog_checksum"); v == "ON" || v == "1" {
		add(mytuner.Advice{ID: "replication.replica-skip-verify-checksum", Level: mytuner.Warn,
			Title:   "Replica skips the checksum check",
			Message: fmt.Sprintf("%s is ON. The recommended value is OFF.", name),
			Detail:  fmt.Sprintf("Set %s = OFF so the replica checks the binary log checksums.", name), DocRef: p.docVar(name)})
	}
}

// replGroupReplication is the InnoDB Cluster and Group Replication part of check_replication_advanced.
func replGroupReplication(ctx context.Context, p *Probe, add func(mytuner.Advice), section string) {
	if !p.VHas("group_replication_group_name") && !p.VHas("group_replication_single_primary_mode") {
		return
	}
	singlePrimary := func() bool {
		v := "ON"
		if p.VHas("group_replication_single_primary_mode") {
			v = p.V("group_replication_single_primary_mode")
		}
		return v == "ON" || v == "1"
	}()

	if p.V("performance_schema") == "ON" {
		// MEMBER_ROLE and MEMBER_VERSION exist from MySQL 8.0.2.
		mq := "SELECT MEMBER_HOST, MEMBER_PORT, MEMBER_STATE FROM performance_schema.replication_group_members"
		if !p.MariaDB() && p.GE(8, 0, 2) {
			mq = "SELECT MEMBER_HOST, MEMBER_PORT, MEMBER_STATE, MEMBER_ROLE, MEMBER_VERSION FROM performance_schema.replication_group_members"
		}
		members, err := p.Lines(ctx, mq)
		if err != nil {
			add(queryFailed("replication.group-members-query-failed", section, "the Group Replication members", err))
		} else if len(members) > 0 {
			var primary, secondary, online int
			var notOnline []string
			versions := map[string]bool{}
			var verList []string
			for _, m := range members {
				f := strings.Split(m, "\t")
				for len(f) < 5 {
					f = append(f, "")
				}
				host, port, state, role, ver := f[0], f[1], f[2], f[3], f[4]
				if state == "ONLINE" {
					online++
				} else {
					notOnline = append(notOnline, fmt.Sprintf("%s:%s is %s", host, port, state))
				}
				switch role {
				case "PRIMARY":
					primary++
				case "SECONDARY":
					secondary++
				}
				if ver != "" && ver != "NULL" && !versions[ver] {
					versions[ver] = true
					verList = append(verList, ver)
				}
			}
			if len(notOnline) > 0 {
				add(mytuner.Advice{ID: "replication.group-member-not-online", Level: mytuner.Bad,
					Title:   "Group members not ONLINE",
					Message: fmt.Sprintf("Not every group member is ONLINE (%d of %d are not): %s.", len(notOnline), len(members), strings.Join(notOnline, ", ")),
					Detail:  "Check the member status and the error log of each member.", DocRef: docGroupRepl})
			}
			add(mytuner.Advice{ID: "replication.group-members", Level: mytuner.OK,
				Title:   "InnoDB Cluster members",
				Message: fmt.Sprintf("%d of %d members are ONLINE: %d PRIMARY, %d SECONDARY.", online, len(members), primary, secondary), DocRef: docGroupRepl})
			if singlePrimary {
				if primary != 1 {
					add(mytuner.Advice{ID: "replication.group-primary-count", Level: mytuner.Bad,
						Title:   "Wrong number of primaries",
						Message: fmt.Sprintf("The group runs in single-primary mode but has %d primary members.", primary),
						Detail:  "Examine the member roles. Single-primary mode requires exactly 1 primary member.", DocRef: docGroupRepl})
				}
			} else {
				add(mytuner.Advice{ID: "replication.group-multi-primary", Level: mytuner.OK,
					Title: "Multi-primary mode", Message: "Group Replication runs in multi-primary mode.", DocRef: docGroupRepl})
			}
			if len(verList) > 1 {
				add(mytuner.Advice{ID: "replication.group-mixed-versions", Level: mytuner.Warn,
					Title:   "Mixed member versions",
					Message: fmt.Sprintf("The group members run different MySQL versions: %s.", strings.Join(verList, ", ")),
					Detail:  "Run the same MySQL version on all group members to keep replication compatible.", DocRef: docGroupRepl})
			}
		}

		// Flow control and certification conflicts of this member.
		if uuid := p.V("server_uuid"); uuid != "" {
			q := "SELECT CONCAT_WS('|', COUNT_TRANSACTIONS_IN_QUEUE, COUNT_TRANSACTIONS_REMOTE_IN_APPLIER_QUEUE, COUNT_TRANSACTIONS_LOCAL_PROPOSED, COUNT_TRANSACTIONS_LOCAL_ROLLBACK) FROM performance_schema.replication_group_member_stats WHERE MEMBER_ID = " + my.QuoteLiteral(uuid)
			stats, err := p.One(ctx, q)
			if err != nil {
				add(queryFailed("replication.group-stats-query-failed", section, "the Group Replication member statistics", err))
			} else if stats != "" && stats != "NULL" {
				f := strings.Split(stats, "|")
				for len(f) < 4 {
					f = append(f, "0")
				}
				certQ, applierQ, proposed, rollbacks := num(f[0]), num(f[1]), num(f[2]), num(f[3])
				thresh := func(name string) float64 {
					if p.VHas(name) {
						return p.VN(name)
					}
					return 25000
				}
				if t := thresh("group_replication_flow_control_certifier_threshold"); certQ > t {
					add(mytuner.Advice{ID: "replication.group-certifier-queue", Level: mytuner.Warn,
						Title:   "Certification queue over threshold",
						Message: fmt.Sprintf("The certification queue holds %.0f transactions, over the flow control threshold of %.0f.", certQ, t),
						Detail:  "Increase group_replication_flow_control_period or tune the certifier settings for the transaction load.", DocRef: docGroupRepl})
				}
				if t := thresh("group_replication_flow_control_applier_threshold"); applierQ > t {
					add(mytuner.Advice{ID: "replication.group-applier-queue", Level: mytuner.Warn,
						Title:   "Applier queue over threshold",
						Message: fmt.Sprintf("The applier queue holds %.0f transactions, over the flow control threshold of %.0f.", applierQ, t),
						Detail:  "Add replication applier threads or check the disk I/O of the slower members.", DocRef: docGroupRepl})
				}
				// perl: divides by proposed + rollbacks, but COUNT_TRANSACTIONS_LOCAL_PROPOSED already
				// counts the transactions the group rolled back.
				if proposed > 0 {
					ratio := rollbacks / proposed
					limit := 0.02
					rec := "The multi-primary conflict rate is high. Consider single-primary mode, or tune group_replication_flow_control_period."
					if singlePrimary {
						limit = 0.05
						rec = "Reduce write concurrency or the size of the transactions."
					}
					if ratio > limit {
						add(mytuner.Advice{ID: "replication.group-rollback-ratio", Level: mytuner.Warn,
							Title:   "High certification rollbacks",
							Message: fmt.Sprintf("Certification rolled back %.2f%% of the local transactions (threshold %.1f%%).", ratio*100, limit*100),
							Detail:  rec, DocRef: docGroupRepl})
					}
				}
			}
		}
	}

	cache := 1073741824.0
	if p.VHas("group_replication_message_cache_size") {
		cache = p.VN("group_replication_message_cache_size")
	}
	if p.MemoryKnown && p.PhysicalMemory > 0 {
		if r := cache / p.PhysicalMemory; r > 0.3 {
			add(mytuner.Advice{ID: "replication.group-message-cache-large", Level: mytuner.Warn,
				Title:   "Message cache too large",
				Message: fmt.Sprintf("group_replication_message_cache_size is %s, %.1f%% of the system memory.", hrBytes(cache), r*100),
				Detail:  "Reduce group_replication_message_cache_size to prevent out-of-memory errors.", DocRef: docGroupRepl})
		}
	}
	if uptime := p.SN("Uptime"); uptime > 0 && (p.SHas("Bytes_sent") || p.SHas("Bytes_received")) {
		rate := (p.SN("Bytes_sent") + p.SN("Bytes_received")) / uptime
		if rate > 102400 {
			retention := int64(cache / rate)
			if retention < 60 {
				add(mytuner.Advice{ID: "replication.group-message-cache-retention", Level: mytuner.Warn,
					Title:   "Short message cache retention",
					Message: fmt.Sprintf("group_replication_message_cache_size (%s) holds only about %ds of traffic at the current load (%s/s).", hrBytes(cache), retention, hrBytes(rate)),
					Detail:  "Increase group_replication_message_cache_size so a short network partition does not force a full state transfer.",
					DocRef:  docGroupRepl})
			} else {
				add(mytuner.Advice{ID: "replication.group-message-cache-retention-ok", Level: mytuner.OK,
					Title:   "Message cache retention",
					Message: fmt.Sprintf("group_replication_message_cache_size holds about %ds of traffic at the current load (%s/s).", retention, hrBytes(rate)),
					DocRef:  docGroupRepl})
			}
		}
	}
	if p.VN("group_replication_unreachable_majority_timeout") == 0 {
		add(mytuner.Advice{ID: "replication.group-unreachable-majority-timeout", Level: mytuner.Warn,
			Title:   "No majority loss timeout",
			Message: "group_replication_unreachable_majority_timeout is 0. A member that loses the majority waits forever.",
			Detail:  "Set group_replication_unreachable_majority_timeout to a positive value, for example 10, so the member leaves the group by itself.",
			DocRef:  docGroupRepl})
	}
}

// replRouter is the MySQL Router part of check_replication_advanced.
func replRouter(ctx context.Context, p *Probe, add func(mytuner.Advice), section string) {
	procs, err := p.Lines(ctx, "SELECT COMMAND, INFO FROM information_schema.processlist WHERE USER LIKE '%router%' OR HOST LIKE '%router%'")
	if err != nil {
		add(queryFailed("replication.router-query-failed", section, "the MySQL Router connections", err))
		return
	}
	if len(procs) == 0 {
		return
	}
	var active, sleeping, writes int
	for _, l := range procs {
		f := strings.SplitN(l, "\t", 2)
		cmd, info := f[0], ""
		if len(f) > 1 {
			info = f[1]
		}
		if cmd != "Sleep" {
			active++
			if replWriteQuery.MatchString(info) {
				writes++
			}
		} else {
			sleeping++
		}
	}
	add(mytuner.Advice{ID: "replication.router-connections", Level: mytuner.OK,
		Title:   "MySQL Router connections",
		Message: fmt.Sprintf("MySQL Router routes %d connections to this server: %d active, %d sleeping.", len(procs), active, sleeping)})
	// MariaDB has no Group Replication and no replication_group_members table.
	if !p.MariaDB() && p.V("performance_schema") == "ON" && writes > 0 {
		role, err := p.One(ctx, "SELECT MEMBER_ROLE FROM performance_schema.replication_group_members WHERE MEMBER_ID = @@server_uuid")
		if err != nil {
			add(queryFailed("replication.router-role-query-failed", section, "the Group Replication role of this member", err))
		} else if role == "SECONDARY" {
			add(mytuner.Advice{ID: "replication.router-writes-to-secondary", Level: mytuner.Warn,
				Title:   "Router sends writes to a SECONDARY member",
				Message: fmt.Sprintf("MySQL Router routes write queries to this SECONDARY member (%d seen).", writes),
				Detail:  "Check the Router destination ports, for example 6446 for read-write and 6447 for read-only.", DocRef: docGroupRepl})
		}
	}
}
