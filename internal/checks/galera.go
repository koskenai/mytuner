package checks

// Ported from mariadb_galera, get_wsrep_options, get_wsrep_option and get_gcache_memory of MySQLTuner-perl.

import (
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

const docGalera = "https://galeracluster.com/library/documentation/galera-parameters.html"
const docGaleraStatus = "https://galeracluster.com/library/documentation/galera-status-variables.html"

var (
	galeraSize   = regexp.MustCompile(`(?i)^(\d+(?:\.\d+)?)([KMG])$`)
	galeraDigits = regexp.MustCompile(`^\d+$`)
	galeraNumber = regexp.MustCompile(`^[\d.]+$`)
	// perl: expects min/avg/max/stddev. Galera adds /sample_size, so the 5 fields of
	// wsrep_evs_repl_latency never matched.
	galeraEVS = regexp.MustCompile(`^([\d.]+)/([\d.]+)/([\d.]+)/([\d.]+)(?:/(\d+))?$`)
)

// galeraOptions is get_wsrep_options: the entries of wsrep_provider_options.
func galeraOptions(p *Probe) []string {
	var out []string
	for _, o := range strings.Split(p.V("wsrep_provider_options"), ";") {
		o = strings.TrimSuffix(o, "\n")
		if strings.TrimSpace(o) == "" {
			continue
		}
		out = append(out, o)
	}
	return out
}

// galeraOption is get_wsrep_option: the value of one provider option, and whether it is set.
func galeraOption(p *Probe, key string) (string, bool) {
	re := regexp.MustCompile(`\s*` + regexp.QuoteMeta(key) + ` =`)
	for _, o := range galeraOptions(p) {
		if re.MatchString(o) {
			i := strings.LastIndex(o, "=")
			return strings.TrimLeft(o[i+1:], " \t"), true
		}
	}
	return "", false
}

// galeraSizeBytes is parse_size_bytes: 128M, 1.5G, 4096.
func galeraSizeBytes(s string) float64 {
	s = strings.Join(strings.Fields(s), "")
	if m := galeraSize.FindStringSubmatch(s); m != nil {
		v := num(m[1])
		switch strings.ToUpper(m[2]) {
		case "K":
			return v * 1024
		case "M":
			return v * 1024 * 1024
		default:
			return v * 1024 * 1024 * 1024
		}
	}
	if galeraDigits.MatchString(s) {
		return num(s)
	}
	return 0
}

// galeraCPUCores is cpu_cores: physical ids times core ids in /proc/cpuinfo, else the
// CPU count. It returns 0 when the server is not on this host.
func galeraCPUCores(p *Probe) int {
	if !p.Local {
		return 0
	}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		cpus, cores := map[string]bool{}, map[string]bool{}
		for _, l := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(l, ":")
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
	}
	if n, _, err := p.OS.EffectiveCPUs(); err == nil && n > 0 {
		return int(math.Ceil(n))
	}
	return 0
}

// GaleraCheck rates the Galera (wsrep) settings and the health of the node in its cluster.
type GaleraCheck struct{}

func init() { register(GaleraCheck{}) }

func (GaleraCheck) Name() string { return "galera" }

func (GaleraCheck) Run(_ context.Context, p *Probe) []mytuner.Advice {
	const section = "Galera"
	var out []mytuner.Advice
	add := func(a mytuner.Advice) {
		a.Section = section
		out = append(out, a)
	}
	// perl: prints "Galera is disabled." The replication summary already says that Galera is off.
	if p.V("have_galera") != "YES" {
		return nil
	}
	if p.V("wsrep_on") != "ON" {
		add(mytuner.Advice{ID: "galera.wsrep-off", Level: mytuner.Info, Title: "Galera disabled",
			Message: fmt.Sprintf("The Galera provider is loaded but wsrep_on is %s.", dash(p.V("wsrep_on"))), DocRef: p.docVar("wsrep_on")})
		return out
	}

	var facts []string
	memSize, ok := galeraOption(p, "gcache.mem_size")
	if !ok {
		memSize = "0"
	}
	facts = append(facts, "GCache memory: "+hrBytesRnd(galeraSizeBytes(memSize)))
	cores := galeraCPUCores(p)
	if cores > 0 {
		facts = append(facts, fmt.Sprintf("CPU cores: %d", cores))
	} else {
		facts = append(facts, "CPU cores: unknown (the server is not on this host or OS inspection is off)")
	}
	tname := "wsrep_slave_threads"
	if p.VHas("wsrep_applier_threads") {
		tname = "wsrep_applier_threads"
	}
	threads := p.VN(tname)
	if threads == 0 {
		threads = 1
	}
	facts = append(facts, fmt.Sprintf("%s: %.0f", tname, threads))

	// perl: compared the threads with 0 cores when cpu_cores found none; here the comparison needs the core count.
	if cores > 0 {
		c := float64(cores)
		if threads > c*4 || threads < c*2 {
			add(mytuner.Advice{ID: "galera.applier-threads-vs-cpus", Level: mytuner.Warn,
				Title:   "Applier threads and CPUs",
				Message: fmt.Sprintf("%s is %.0f, not between 2 and 4 times the %d CPU cores.", tname, threads, cores),
				Detail:  fmt.Sprintf("Set %s = %d.", tname, cores*4), DocRef: p.docVar(tname)})
		} else {
			add(mytuner.Advice{ID: "galera.applier-threads-ok", Level: mytuner.OK,
				Title:   "Applier threads and CPUs",
				Message: fmt.Sprintf("%s is %.0f, between 2 and 4 times the %d CPU cores.", tname, threads, cores), DocRef: p.docVar(tname)})
		}
	}

	if threads > 1 {
		add(mytuner.Advice{ID: "galera.parallel-applier-risk", Level: mytuner.Info,
			Title:   "Parallel appliers",
			Message: fmt.Sprintf("%s is %.0f. Parallel wsrep appliers can cause inconsistency crashes.", tname, threads),
			Detail:  fmt.Sprintf("Set %s to 1 if the node crashes with HA_ERR_FOUND_DUPP_KEY.", tname), DocRef: p.docVar(tname)})
		// perl: read wsrep_slave_FK_checks from wsrep_provider_options, where it never is: it is a
		// server variable (wsrep_slave_fk_checks on MariaDB).
		fk, fkName, fkOK := replFirst(p.Var, "wsrep_slave_FK_checks", "wsrep_slave_fk_checks")
		if !fkOK {
			fk, _ = galeraOption(p, "wsrep_slave_FK_checks")
			fkName = "wsrep_slave_FK_checks"
		}
		if fk == "OFF" {
			add(mytuner.Advice{ID: "galera.fk-checks-off", Level: mytuner.Warn,
				Title:   "Foreign key checks off",
				Message: fmt.Sprintf("%s is OFF. It must be ON with parallel appliers.", fkName),
				Detail:  fmt.Sprintf("Set %s = ON when the node uses parallel appliers.", fkName), DocRef: p.docVar(fkName)})
		}
		if p.VN("innodb_autoinc_lock_mode") != 2 {
			add(mytuner.Advice{ID: "galera.autoinc-lock-mode", Level: mytuner.Warn,
				Title:   "Auto-increment lock mode",
				Message: fmt.Sprintf("innodb_autoinc_lock_mode is %s. Parallel appliers need 2.", dash(p.V("innodb_autoinc_lock_mode"))),
				Detail:  "Set innodb_autoinc_lock_mode = 2 when the node uses parallel appliers.", DocRef: p.docVar("innodb_autoinc_lock_mode")})
		}
	}

	optNum := func(key string) float64 {
		v, _ := galeraOption(p, key)
		if v != "" && galeraNumber.MatchString(v) {
			return num(v)
		}
		return 0
	}
	if fcLimit, want := optNum("gcs.fc_limit"), threads*5; fcLimit != want {
		add(mytuner.Advice{ID: "galera.fc-limit", Level: mytuner.Warn,
			Title:   "Flow control limit",
			Message: fmt.Sprintf("gcs.fc_limit is %g. It should be 5 times %s (%g).", fcLimit, tname, want),
			Detail:  fmt.Sprintf("Set gcs.fc_limit = %g in wsrep_provider_options.", want), DocRef: docGalera + "#gcs-fc-limit"})
	} else {
		add(mytuner.Advice{ID: "galera.fc-limit-ok", Level: mytuner.OK,
			Title: "Flow control limit", Message: fmt.Sprintf("gcs.fc_limit is 5 times %s (%g).", tname, fcLimit), DocRef: docGalera + "#gcs-fc-limit"})
	}
	if fcFactor := optNum("gcs.fc_factor"); fcFactor != 0.8 {
		add(mytuner.Advice{ID: "galera.fc-factor", Level: mytuner.Warn,
			Title:   "Flow control factor",
			Message: fmt.Sprintf("gcs.fc_factor is %g. It should be 0.8.", fcFactor),
			Detail:  "Set gcs.fc_factor = 0.8 in wsrep_provider_options.", DocRef: docGalera + "#gcs-fc-factor"})
	} else {
		add(mytuner.Advice{ID: "galera.fc-factor-ok", Level: mytuner.OK,
			Title: "Flow control factor", Message: "gcs.fc_factor is 0.8.", DocRef: docGalera + "#gcs-fc-factor"})
	}

	// perl: checks wsrep_flow_control_paused twice (> 0.02, then > 0.05 with a recommendation); one advice here.
	paused := 0.0
	if v := p.S("wsrep_flow_control_paused"); v != "" && galeraNumber.MatchString(v) {
		paused = num(v)
	}
	switch {
	case paused > 0.05:
		add(mytuner.Advice{ID: "galera.flow-control-throttled", Level: mytuner.Warn,
			Title:   "Node throttled by flow control",
			Message: fmt.Sprintf("Flow control paused the replication on this node %.2f%% of the time (wsrep_flow_control_paused is %s).", paused*100, p.S("wsrep_flow_control_paused")),
			Detail:  "Check the slower nodes of the cluster that trigger flow control.", DocRef: docGaleraStatus + "#wsrep-flow-control-paused"})
	case paused > 0.02:
		add(mytuner.Advice{ID: "galera.flow-control-paused", Level: mytuner.Warn,
			Title:   "Flow control pauses",
			Message: fmt.Sprintf("wsrep_flow_control_paused is %s, above 0.02.", p.S("wsrep_flow_control_paused")), DocRef: docGaleraStatus + "#wsrep-flow-control-paused"})
	default:
		add(mytuner.Advice{ID: "galera.flow-control-ok", Level: mytuner.OK,
			Title: "Flow control", Message: "wsrep_flow_control_paused is 0.02 or less.", DocRef: docGaleraStatus + "#wsrep-flow-control-paused"})
	}

	if v, ok := p.Var["binlog_format"]; ok && v != "ROW" {
		add(mytuner.Advice{ID: "galera.binlog-format-not-row", Level: mytuner.Warn,
			Title:   "Binary log format not ROW",
			Message: fmt.Sprintf("binlog_format is %s. Galera needs ROW.", dash(v)),
			Detail:  "Set binlog_format = ROW.", DocRef: p.docVar("binlog_format")})
	} else {
		add(mytuner.Advice{ID: "galera.binlog-format-row", Level: mytuner.OK,
			Title: "Binary log format ROW", Message: "binlog_format is ROW.", DocRef: p.docVar("binlog_format")})
	}
	if v, ok := p.Var["innodb_flush_log_at_trx_commit"]; ok && num(v) != 0 {
		add(mytuner.Advice{ID: "galera.flush-log-at-commit", Level: mytuner.Warn,
			Title:   "Log flushed at each commit",
			Message: fmt.Sprintf("innodb_flush_log_at_trx_commit is %s. On a Galera node, the cluster gives durability. Thus you can disable the flush at each commit.", v),
			Detail:  "Set innodb_flush_log_at_trx_commit = 0.", DocRef: p.docVar("innodb_flush_log_at_trx_commit")})
	} else {
		add(mytuner.Advice{ID: "galera.flush-log-at-commit-off", Level: mytuner.OK,
			Title: "Log flush at commit off", Message: "innodb_flush_log_at_trx_commit is 0.", DocRef: p.docVar("innodb_flush_log_at_trx_commit")})
	}

	if v, ok := p.Var["wsrep_causal_reads"]; ok && v != "" {
		facts = append(facts, "Read consistency mode: "+v)
	} else if v, ok := p.Var["wsrep_sync_wait"]; ok {
		facts = append(facts, "Sync wait mode: "+v)
	}

	size := strings.TrimSpace(p.S("wsrep_cluster_size"))
	sizeN := num(size)
	even := p.SHas("wsrep_cluster_size") && sizeN > 0 && math.Mod(sizeN, 2) == 0
	if p.VHas("wsrep_cluster_name") {
		if addr := strings.TrimSpace(p.V("wsrep_cluster_address")); addr != "" {
			nodes := len(strings.Split(p.V("wsrep_cluster_address"), ","))
			facts = append(facts, "Cluster address: "+p.V("wsrep_cluster_address"), fmt.Sprintf("Nodes in wsrep_cluster_address: %d", nodes))
			// perl: also flags an even size here; the even-size advice below covers it.
			if sizeN != 3 && sizeN != 5 && !even {
				add(mytuner.Advice{ID: "galera.cluster-size", Level: mytuner.Warn,
					Title:   "Cluster size",
					Message: fmt.Sprintf("wsrep_cluster_size is %s. The preferred cluster size is 3 or 5 nodes.", dash(size)),
					Detail:  "If possible, use a cluster of 3 or 5 nodes.", DocRef: docGaleraStatus + "#wsrep-cluster-size"})
			} else if !even {
				add(mytuner.Advice{ID: "galera.cluster-size-ok", Level: mytuner.OK,
					Title: "Cluster size", Message: fmt.Sprintf("wsrep_cluster_size is %s.", size), DocRef: docGaleraStatus + "#wsrep-cluster-size"})
			}
			if float64(nodes) > sizeN {
				add(mytuner.Advice{ID: "galera.nodes-missing", Level: mytuner.Warn,
					Title:   "Cluster nodes missing",
					Message: fmt.Sprintf("wsrep_cluster_address lists %d nodes but wsrep_cluster_size is %s. Not every node is in the cluster.", nodes, dash(size)),
					DocRef:  docGaleraStatus + "#wsrep-cluster-size"})
			} else {
				add(mytuner.Advice{ID: "galera.nodes-all-detected", Level: mytuner.OK,
					Title: "All nodes detected", Message: fmt.Sprintf("All %d nodes of wsrep_cluster_address are in the cluster.", nodes)})
			}
		} else {
			add(mytuner.Advice{ID: "galera.cluster-address-unset", Level: mytuner.Warn,
				Title:   "Cluster address not set",
				Message: "wsrep_cluster_address is empty.",
				Detail:  "Set wsrep_cluster_address for Galera replication.", DocRef: p.docVar("wsrep_cluster_address")})
		}
	}
	// perl: when wsrep_cluster_name does not exist it printed "Galera WsREP is disabled" although
	// wsrep_on is ON; the missing name is the fault, so it is reported as such.
	if strings.TrimSpace(p.V("wsrep_cluster_name")) != "" {
		add(mytuner.Advice{ID: "galera.cluster-name-set", Level: mytuner.OK,
			Title: "Cluster name set", Message: fmt.Sprintf("wsrep_cluster_name is %s.", p.V("wsrep_cluster_name")), DocRef: p.docVar("wsrep_cluster_name")})
	} else {
		add(mytuner.Advice{ID: "galera.cluster-name-unset", Level: mytuner.Warn,
			Title:   "Cluster name not set",
			Message: "wsrep_cluster_name is not set.",
			Detail:  "Set wsrep_cluster_name for Galera replication.", DocRef: p.docVar("wsrep_cluster_name")})
	}
	if p.VHas("wsrep_cluster_name") {
		if strings.TrimSpace(p.V("wsrep_node_name")) != "" {
			add(mytuner.Advice{ID: "galera.node-name-set", Level: mytuner.OK,
				Title: "Node name set", Message: fmt.Sprintf("wsrep_node_name is %s.", p.V("wsrep_node_name")), DocRef: p.docVar("wsrep_node_name")})
		} else {
			add(mytuner.Advice{ID: "galera.node-name-unset", Level: mytuner.Warn,
				Title:   "Node name not set",
				Message: "wsrep_node_name is not set.",
				Detail:  "Set wsrep_node_name for Galera replication.", DocRef: p.docVar("wsrep_node_name")})
		}
		if strings.TrimSpace(p.V("wsrep_notify_cmd")) != "" {
			add(mytuner.Advice{ID: "galera.notify-cmd-set", Level: mytuner.OK,
				Title: "Notify command set", Message: "wsrep_notify_cmd is set.", DocRef: p.docVar("wsrep_notify_cmd")})
		} else {
			add(mytuner.Advice{ID: "galera.notify-cmd-unset", Level: mytuner.Warn,
				Title:   "Notify command not set",
				Message: "wsrep_notify_cmd is not set, so the node sends no notification when the node or cluster state changes.",
				Detail:  "Set wsrep_notify_cmd to receive these notifications.", DocRef: p.docVar("wsrep_notify_cmd")})
		}
		sst := strings.TrimSpace(p.V("wsrep_sst_method"))
		if !strings.HasPrefix(sst, "xtrabackup") && !strings.HasPrefix(sst, "mariabackup") {
			add(mytuner.Advice{ID: "galera.sst-method", Level: mytuner.Warn,
				Title:   "SST method",
				Message: fmt.Sprintf("wsrep_sst_method is %s. This method does not use xtrabackup or mariabackup.", dash(sst)),
				Detail:  "Set wsrep_sst_method to xtrabackup-v2 or mariabackup.", DocRef: p.docVar("wsrep_sst_method")})
		} else {
			add(mytuner.Advice{ID: "galera.sst-method-ok", Level: mytuner.OK,
				Title: "SST method", Message: fmt.Sprintf("wsrep_sst_method is %s.", sst), DocRef: p.docVar("wsrep_sst_method")})
		}
		osu, osuName, _ := replFirst(p.Var, "wsrep_OSU_method", "wsrep_osu_method")
		if osuName == "" {
			osuName = "wsrep_OSU_method"
		}
		if strings.TrimSpace(osu) == "TOI" {
			add(mytuner.Advice{ID: "galera.osu-method-toi", Level: mytuner.OK,
				Title: "Schema changes replicated", Message: fmt.Sprintf("%s is TOI, so schema changes replicate to every node.", osuName), DocRef: p.docVar(osuName)})
		} else {
			add(mytuner.Advice{ID: "galera.osu-method", Level: mytuner.Warn,
				Title:   "Schema changes not replicated",
				Message: fmt.Sprintf("%s is %s, so the cluster does not replicate schema changes automatically.", osuName, dash(osu)),
				Detail:  fmt.Sprintf("Set %s = TOI.", osuName), DocRef: p.docVar(osuName)})
		}
		facts = append(facts, "Max write-set size: "+hrBytes(p.VN("wsrep_max_ws_size")))
	}

	if p.S("wsrep_connected") == "ON" {
		add(mytuner.Advice{ID: "galera.node-connected", Level: mytuner.OK, Title: "Node connected", Message: "The node is connected to the cluster."})
	} else {
		add(mytuner.Advice{ID: "galera.node-disconnected", Level: mytuner.Bad, Title: "Node disconnected",
			Message: fmt.Sprintf("The node is not connected to the cluster (wsrep_connected is %s).", dash(p.S("wsrep_connected"))), DocRef: docGaleraStatus + "#wsrep-connected"})
	}
	if p.S("wsrep_ready") == "ON" {
		add(mytuner.Advice{ID: "galera.node-ready", Level: mytuner.OK, Title: "Node ready", Message: "The node is ready to accept queries."})
	} else {
		add(mytuner.Advice{ID: "galera.node-not-ready", Level: mytuner.Bad, Title: "Node not ready",
			Message: fmt.Sprintf("The node does not accept queries (wsrep_ready is %s).", dash(p.S("wsrep_ready"))), DocRef: docGaleraStatus + "#wsrep-ready"})
	}
	if p.S("wsrep_cluster_status") == "Primary" {
		add(mytuner.Advice{ID: "galera.cluster-primary", Level: mytuner.OK, Title: "Cluster primary",
			Message: "The cluster status is Primary. The cluster is consistent and ready for operations."})
	} else {
		add(mytuner.Advice{ID: "galera.cluster-not-primary", Level: mytuner.Bad, Title: "Cluster not primary",
			Message: fmt.Sprintf("The cluster status is %s, not Primary. The cluster is not consistent and ready.", dash(p.S("wsrep_cluster_status"))),
			DocRef:  docGaleraStatus + "#wsrep-cluster-status"})
	}
	local, lok := p.Stat["wsrep_local_state_uuid"]
	cluster, cok := p.Stat["wsrep_cluster_state_uuid"]
	if lok && cok && local == cluster {
		add(mytuner.Advice{ID: "galera.state-uuid-match", Level: mytuner.OK, Title: "Node at cluster state",
			Message: fmt.Sprintf("The node and the cluster are at the same state %s.", cluster)})
	} else {
		add(mytuner.Advice{ID: "galera.state-uuid-mismatch", Level: mytuner.Bad, Title: "Node not at cluster state",
			Message: "The node and the cluster are not at the same state.",
			Detail:  fmt.Sprintf("Node state UUID: %s. Cluster state UUID: %s.", dash(local), dash(cluster)), DocRef: docGaleraStatus + "#wsrep-local-state-uuid"})
	}
	if p.S("wsrep_local_state_comment") == "Synced" {
		add(mytuner.Advice{ID: "galera.node-synced", Level: mytuner.OK, Title: "Node synced", Message: "The node is synced with the cluster."})
	} else {
		add(mytuner.Advice{ID: "galera.node-not-synced", Level: mytuner.Warn, Title: "Node not synced",
			Message: fmt.Sprintf("The node is not synced. Its state is %s.", dash(p.S("wsrep_local_state_comment"))), DocRef: docGaleraStatus + "#wsrep-local-state-comment"})
	}

	// perl: reports certification failures twice (any, then more than 50 together with
	// brute-force aborts) and printed "0 failures" as a fault when the counter was missing.
	bfAborts, certFail := p.SN("wsrep_local_bf_aborts"), p.SN("wsrep_local_cert_failures")
	switch {
	case bfAborts > 50 || certFail > 50:
		add(mytuner.Advice{ID: "galera.certification-conflicts", Level: mytuner.Warn, Title: "Many certification conflicts",
			Message: fmt.Sprintf("The cluster has many certification conflicts: %.0f brute-force aborts and %.0f certification failures.", bfAborts, certFail),
			Detail:  "Reduce write concurrency, add indexes to hot-spot tables or make the application transactions smaller.", DocRef: docGaleraStatus + "#wsrep-local-cert-failures"})
	case p.SHas("wsrep_local_cert_failures") && certFail == 0:
		add(mytuner.Advice{ID: "galera.certification-ok", Level: mytuner.OK, Title: "No certification failures", Message: "The node has no certification failures."})
	case p.SHas("wsrep_local_cert_failures"):
		add(mytuner.Advice{ID: "galera.certification-failures", Level: mytuner.Warn, Title: "Certification failures",
			Message: fmt.Sprintf("The node has %s certification failures.", p.S("wsrep_local_cert_failures")), DocRef: docGaleraStatus + "#wsrep-local-cert-failures"})
	}

	if writes := p.SN("wsrep_streaming_log_writes"); writes > 0 {
		add(mytuner.Advice{ID: "galera.streaming-replication", Level: mytuner.Warn, Title: "Streaming replication",
			Message: fmt.Sprintf("Galera uses streaming replication: %.0f fragment writes, %.0f reads.", writes, p.SN("wsrep_streaming_log_reads")),
			Detail:  "Review wsrep_trx_fragment_size. Make sure that the storage can handle the I/O of the fragment log.", DocRef: p.docVar("wsrep_trx_fragment_size")})
	}

	if gs, ok := galeraOption(p, "gcache.size"); ok && gs != "" {
		if gb := galeraSizeBytes(gs); gb > 0 {
			target := 128.0 * 1024 * 1024
			if p.MemoryKnown && p.PhysicalMemory*0.05 > target {
				target = p.PhysicalMemory * 0.05
			}
			if gb < target {
				add(mytuner.Advice{ID: "galera.gcache-small", Level: mytuner.Warn, Title: "GCache too small",
					Message: fmt.Sprintf("gcache.size is %s. The recommended minimum is %s.", gs, hrBytes(target)),
					Detail:  "Increase gcache.size in wsrep_provider_options. Then a node that joins again receives an incremental state transfer, not a full state transfer.",
					DocRef:  docGalera + "#gcache-size"})
			}
		}
	}

	if sent := p.SN("wsrep_flow_control_sent"); sent > 0 {
		add(mytuner.Advice{ID: "galera.flow-control-sent", Level: mytuner.Warn, Title: "Node triggers flow control",
			Message: fmt.Sprintf("This node sent %.0f flow control pause events. These events make the cluster slower.", sent),
			Detail:  "Check the disk write latency, the CPU load and the swap use of this node.", DocRef: docGaleraStatus + "#wsrep-flow-control-sent"})
	}

	if m := galeraEVS.FindStringSubmatch(p.S("wsrep_evs_repl_latency")); m != nil {
		if avg := num(m[2]); avg > 0.1 {
			add(mytuner.Advice{ID: "galera.replication-latency", Level: mytuner.Warn, Title: "High replication latency",
				Message: fmt.Sprintf("The average group communication latency is %.2fms.", avg*1000),
				Detail:  "Reduce the network latency between the nodes.", DocRef: docGaleraStatus + "#wsrep-evs-repl-latency"})
		}
		if sd := num(m[4]); sd > 0.05 {
			add(mytuner.Advice{ID: "galera.replication-jitter", Level: mytuner.Warn, Title: "High replication jitter",
				Message: fmt.Sprintf("The group communication latency has a standard deviation of %.2fms.", sd*1000),
				Detail:  "Review the stability of the network between the nodes and the quality of WAN links.", DocRef: docGaleraStatus + "#wsrep-evs-repl-latency"})
		}
	}

	if deps := p.SN("wsrep_cert_deps_distance"); deps > 4 && threads == 1 {
		add(mytuner.Advice{ID: "galera.applier-concurrency", Level: mytuner.Todo, Title: "Room for parallel appliers",
			Message: fmt.Sprintf("The average write-set dependency distance is %.2f with 1 applier thread.", deps),
			Detail:  fmt.Sprintf("Consider increasing %s to apply write-sets in parallel.", tname), DocRef: p.docVar(tname)})
	}

	percona := strings.Contains(strings.ToLower(p.V("version_comment")), "percona") || strings.Contains(strings.ToLower(p.V("version")), "percona")
	if mode, ok := p.Var["pxc_strict_mode"]; percona && ok && mode != "ENFORCING" && mode != "MASTER" {
		add(mytuner.Advice{ID: "galera.pxc-strict-mode", Level: mytuner.Warn, Title: "PXC strict mode",
			Message: fmt.Sprintf("pxc_strict_mode is %s. The recommended value is ENFORCING.", mode),
			Detail:  "Set pxc_strict_mode = ENFORCING to prevent unsafe operations on Percona XtraDB Cluster.",
			DocRef:  "https://docs.percona.com/percona-xtradb-cluster/8.0/strict-mode.html"})
	}

	if sq, rq := p.SN("wsrep_local_send_queue_avg"), p.SN("wsrep_local_recv_queue_avg"); sq > 0.05 || rq > 0.05 {
		add(mytuner.Advice{ID: "galera.queues-elevated", Level: mytuner.Warn, Title: "Long Galera queues",
			Message: fmt.Sprintf("The Galera queues are long: send average %.3f, receive average %.3f.", sq, rq),
			Detail:  "Check the network bandwidth and the storage latency of the slower nodes.", DocRef: docGaleraStatus + "#wsrep-local-recv-queue-avg"})
	}

	// perl: read wsrep_certify_non_pk, which no server has; the variable is wsrep_certify_nonPK
	// (wsrep_certify_nonpk on MariaDB).
	if v, name, ok := replFirst(p.Var, "wsrep_certify_nonPK", "wsrep_certify_nonpk", "wsrep_certify_non_pk"); ok && v == "OFF" {
		add(mytuner.Advice{ID: "galera.certify-nonpk-off", Level: mytuner.Warn, Title: "Tables without primary key not certified",
			Message: fmt.Sprintf("%s is OFF. Tables without a primary key can cause replication inconsistencies.", name),
			Detail:  fmt.Sprintf("Set %s = ON to generate primary keys for certification automatically.", name), DocRef: p.docVar(name)})
	}

	if even {
		add(mytuner.Advice{ID: "galera.cluster-size-even", Level: mytuner.Bad, Title: "Even cluster size",
			Message: fmt.Sprintf("The cluster has an even number of nodes (%s). A network partition can cause a split brain without an arbitrator.", size),
			Detail:  "Use an odd number of nodes (3 or 5) or deploy the Galera Arbitrator (garbd).", DocRef: docGaleraStatus + "#wsrep-cluster-size"})
	}

	// The facts the Perl prints as it goes come first, in one advice.
	summary := mytuner.Advice{ID: "galera.summary", Level: mytuner.Info, Section: section, Title: "Galera status",
		Message: fmt.Sprintf("Galera is enabled. The cluster status is %s.", dash(p.S("wsrep_cluster_status"))),
		Detail:  strings.Join(facts, ". ") + "."}
	return append([]mytuner.Advice{summary}, out...)
}
