package checks

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/internal/osinspect"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// LoadOptions are the inputs of Load besides the connection.
type LoadOptions struct {
	OS          osinspect.Inspector
	Local       bool    // the connection reaches this host
	ForceMem    float64 // bytes; 0 = read the host
	ForceSwap   float64
	SchemaLimit int
	// Host is the server process and its memory budget, nil when mytuner did not find the process.
	Host *mytuner.Host
	// Root is the root of the file system of the server, such as /proc/123/root for a container.
	// Empty means the file system of mytuner.
	Root string
}

var engineLine = regexp.MustCompile(`^([a-zA-Z_]+)\s+(\S+)`)

// Load reads variables, status, engines and replication state, applies the defaults of
// get_all_vars, reads the host memory (os_setup), detects the flavor and topology and runs
// calculations. It fails only when SHOW GLOBAL VARIABLES or SHOW GLOBAL STATUS fails.
func Load(ctx context.Context, db Querier, ver my.Version, o LoadOptions) (*Probe, error) {
	p := &Probe{DB: db, Ver: ver, OS: o.OS, Calc: map[string]float64{}, Repl: map[string]string{}, Replicas: map[string]string{}, SchemaLimit: o.SchemaLimit, Host: o.Host, Root: o.Root}
	if p.OS == nil {
		p.OS = osinspect.NoopInspector{}
	}
	var err error
	if p.Var, err = db.KV(ctx, "SHOW GLOBAL VARIABLES"); err != nil {
		return nil, fmt.Errorf("read variables: %w", err)
	}
	p.RealVar = make(map[string]string, len(p.Var))
	for k, v := range p.Var {
		p.RealVar[k] = v
	}
	if p.Stat, err = db.KV(ctx, "SHOW GLOBAL STATUS"); err != nil {
		return nil, fmt.Errorf("read status: %w", err)
	}
	p.applyVarDefaults(ctx)
	p.loadReplication(ctx)
	p.Local = o.Local && o.OS != nil && !isNoop(o.OS)
	p.loadMemory(o)
	p.Flavor = detectFlavor(p)
	p.Topology = detectTopology(ctx, p)
	p.calculations(ctx)
	return p, nil
}

func isNoop(i osinspect.Inspector) bool { _, ok := i.(osinspect.NoopInspector); return ok }

// applyVarDefaults is the part of get_all_vars after the two SHOW commands.
func (p *Probe) applyVarDefaults(ctx context.Context) {
	if !p.VHas("innodb_support_xa") {
		p.Var["innodb_support_xa"] = "ON"
	}
	if p.SN("Uptime") <= 0 {
		p.Stat["Uptime"] = "1"
	}
	p.Var["have_galera"] = "NO"
	if p.V("wsrep_provider_options") != "" && p.V("wsrep_on") != "OFF" {
		p.Var["have_galera"] = "YES"
	}
	if p.V("ignore_builtin_innodb") == "ON" {
		p.Var["have_innodb"] = "NO"
	}
	if p.V("gtid_current_pos") != "" {
		p.Var["gtid_mode"] = "ON"
	}
	p.Var["have_threadpool"] = "NO"
	if th := p.V("thread_handling"); th == "pool-of-threads" || th == "loaded-dynamically" {
		p.Var["have_threadpool"] = "YES"
	}
	// have_* for engines comes from SHOW ENGINES.
	if r, err := p.DB.Query(ctx, "SHOW ENGINES"); err == nil {
		for _, row := range r.Rows {
			if len(row) < 2 {
				continue
			}
			m := engineLine.FindStringSubmatch(row[0] + "\t" + row[1])
			if m == nil {
				continue
			}
			e := strings.ToLower(m[1])
			switch e {
			case "federated", "blackhole":
				e += "_engine"
			case "berkeleydb":
				e = "bdb"
			}
			v := m[2]
			if v == "DEFAULT" {
				v = "YES"
			}
			p.Var["have_"+e] = v
		}
	}
	if !p.VHas("have_innodb") {
		p.Var["have_innodb"] = "NO"
	}
	// InnoDB transactions.
	if p.V("have_innodb") == "YES" {
		if s, err := p.DB.One(ctx, "SELECT COUNT(*) FROM information_schema.INNODB_TRX"); err == nil {
			p.Calc["innodb_active_transactions"] = num(s)
		}
		if s, err := p.DB.One(ctx, "SELECT IFNULL(MAX(TIMESTAMPDIFF(SECOND, trx_started, NOW())),0) FROM information_schema.INNODB_TRX"); err == nil {
			p.Calc["innodb_longest_transaction_duration"] = num(s)
		}
	}
	// Loopback only?
	if p.V("skip_networking") == "ON" {
		p.LocalOnly = true
	} else if b := p.V("bind_address"); b != "" {
		all := true
		for _, a := range strings.Split(b, ",") {
			a = strings.TrimSpace(a)
			if a != "127.0.0.1" && a != "::1" && a != "localhost" && !strings.HasSuffix(strings.ToLower(a), ".local") && !strings.HasSuffix(strings.ToLower(a), ".localhost") {
				all = false
				break
			}
		}
		p.LocalOnly = all
	}
}

// loadReplication reads SHOW REPLICA STATUS (or SHOW SLAVE STATUS) and the list of replicas.
// Every channel goes in p.ReplChannels. p.Repl is the first channel, as %myrepl in Perl.
func (p *Probe) loadReplication(ctx context.Context) {
	newSyntaxMySQL := !p.MariaDB() && p.GE(8, 0, 22)
	newSyntaxMaria := p.MariaDB() && p.GE(10, 5, 1)
	q := "SHOW SLAVE STATUS"
	if newSyntaxMySQL || newSyntaxMaria {
		q = "SHOW REPLICA STATUS"
	}
	// perl: reads one row only. On MariaDB SHOW REPLICA STATUS shows the default connection
	// only, so the ALL form gives every named connection. A stopped channel is then reported.
	var r *my.Result
	var err error
	if p.MariaDB() {
		all := "SHOW ALL SLAVES STATUS"
		if newSyntaxMaria {
			all = "SHOW ALL REPLICAS STATUS"
		}
		r, err = p.DB.Query(ctx, all)
	}
	if r == nil || err != nil {
		r, err = p.DB.Query(ctx, q)
	}
	if err == nil {
		for _, row := range r.Rows {
			ch := make(map[string]string, len(r.Cols))
			for i, c := range r.Cols {
				ch[c] = row[i]
			}
			fill := func(dst string, srcs ...string) {
				if _, ok := ch[dst]; ok {
					return
				}
				for _, s := range srcs {
					if v, ok := ch[s]; ok {
						ch[dst] = v
						return
					}
				}
			}
			fill("Seconds_Behind_Replica", "Seconds_Behind_Source", "Seconds_Behind_Master")
			fill("Replica_IO_Running", "Slave_IO_Running")
			fill("Replica_SQL_Running", "Slave_SQL_Running")
			fill("Source_Host", "Master_Host")
			fill("Source_Port", "Master_Port")
			fill("Source_Server_Id", "Master_Server_Id")
			fill("Channel_Name", "Connection_name")
			p.ReplChannels = append(p.ReplChannels, ch)
		}
		if len(p.ReplChannels) > 0 {
			p.Repl = p.ReplChannels[0]
		}
	}
	q = "SHOW SLAVE HOSTS"
	switch {
	case newSyntaxMySQL:
		q = "SHOW REPLICAS"
	case newSyntaxMaria:
		q = "SHOW REPLICA HOSTS"
	}
	if lines, err := p.DB.Lines(ctx, q); err == nil {
		for _, l := range lines {
			f := strings.Split(l, "\t")
			if len(f) > 0 && f[0] != "" {
				p.Replicas[f[0]] = l
			}
		}
	}
}

// loadMemory is os_setup: -forcemem wins, else the host memory when the server is local
// and OS inspection is on.
func (p *Probe) loadMemory(o LoadOptions) {
	if o.ForceMem > 0 {
		p.PhysicalMemory, p.SwapMemory, p.MemoryKnown = o.ForceMem, o.ForceSwap, true
		return
	}
	// The OS memory is the memory of this host, so it applies only to a local server.
	if p.OS == nil || !p.Local {
		return
	}
	// With the server process known, the size is its budget: the cgroup limit of the server,
	// less the other processes on a shared host.
	if h := p.Host; h != nil && h.MemTotal > 0 {
		p.PhysicalMemory, p.MemoryKnown = float64(h.Budget), true
		if m, err := p.OS.Memory(); err == nil {
			p.SwapMemory = float64(m.SwapBytes)
		}
		return
	}
	m, err := p.OS.Memory()
	if err != nil || m.TotalBytes == 0 {
		return
	}
	p.PhysicalMemory, p.SwapMemory, p.MemoryKnown = float64(m.TotalBytes), float64(m.SwapBytes), true
	if lim, constrained, err := p.OS.EffectiveMemoryBytes(); err == nil && constrained && lim > 0 {
		p.PhysicalMemory = float64(lim)
	}
}

// detectFlavor is mysql_cloud_discovery plus the product name.
func detectFlavor(p *Probe) mytuner.Flavor {
	c := p.V("version_comment")
	f := mytuner.Flavor{Packaging: c}
	low := strings.ToLower(c)
	add := func(name string, managed bool, ev string) {
		f.Name, f.Managed = name, managed
		f.Evidence = append(f.Evidence, ev)
	}
	switch {
	case strings.Contains(low, "aurora") || p.VHas("aurora_version"):
		add("aurora", true, "aurora_version or version_comment")
	case strings.Contains(low, "rds") || strings.Contains(p.V("basedir"), "/rdsdbbin/"):
		add("rds", true, "version_comment or basedir /rdsdbbin/")
	case strings.Contains(low, "google") || p.VHas("cloudsql_instance_id") || strings.Contains(p.V("socket"), "/cloudsql/"):
		add("cloudsql", true, "Cloud SQL marks")
	case strings.Contains(low, "azure") || strings.Contains(low, "msft") || p.VHas("azure.tenant_id"):
		add("azure", true, "version_comment Azure")
	case strings.Contains(low, "digitalocean"):
		add("digitalocean", true, "version_comment DigitalOcean")
	case strings.Contains(strings.ToLower(p.V("version")), "tidb"):
		add("tidb", false, "version TiDB")
	case p.MariaDB():
		add("mariadb", false, "version MariaDB")
	case p.Ver.Percona:
		add("percona", false, "version_comment Percona")
	default:
		add("mysql", false, "version")
	}
	return f
}

// detectTopology fills the replication role from the replica status, the replica list,
// Galera and Group Replication.
func detectTopology(ctx context.Context, p *Probe) mytuner.Topology {
	t := mytuner.Topology{Role: "standalone", ServerID: p.V("server_id"), ServerUUID: p.V("server_uuid"), GTIDMode: p.V("gtid_mode")}
	t.ReadOnly = p.VOn("read_only") || p.VOn("super_read_only")
	if len(p.Repl) > 0 {
		n := &mytuner.Node{Host: p.Repl["Source_Host"], ServerID: p.Repl["Source_Server_Id"], IORunning: p.Repl["Replica_IO_Running"], SQLRunning: p.Repl["Replica_SQL_Running"]}
		n.Port, _ = strconv.Atoi(p.Repl["Source_Port"])
		if s := p.Repl["Seconds_Behind_Replica"]; s != "" && s != "NULL" {
			if v, err := strconv.ParseInt(s, 10, 64); err == nil {
				n.LagSeconds = &v
			}
		}
		t.Upstream = n
		t.Role = "replica"
	}
	for _, l := range p.Replicas {
		f := strings.Split(l, "\t")
		n := mytuner.Node{ServerID: f[0]}
		if len(f) > 1 {
			n.Host = f[1]
		}
		if len(f) > 2 {
			n.Port, _ = strconv.Atoi(f[2])
		}
		t.Downstream = append(t.Downstream, n)
	}
	if len(t.Downstream) > 0 {
		if t.Role == "replica" {
			t.Role = "source_replica"
		} else {
			t.Role = "source"
		}
	}
	if p.V("have_galera") == "YES" {
		t.Role = "galera_node"
		c := &mytuner.Cluster{Kind: "galera", Name: p.V("wsrep_cluster_name"), State: p.S("wsrep_local_state_comment")}
		c.Size = int(p.SN("wsrep_cluster_size"))
		if inc := p.S("wsrep_incoming_addresses"); inc != "" {
			c.Members = strings.Split(inc, ",")
		}
		t.Cluster = c
	} else if c := groupReplicationCluster(ctx, p); c != nil {
		t.Cluster = c
		// A replication channel or registered replicas keep their role.
		if t.Role == "standalone" {
			t.Role = "group_member"
		}
	}
	return t
}

// groupReplicationCluster returns the Group Replication group of this server, or nil when
// this server is not an ONLINE member. The plugin can be installed with the member OFFLINE.
func groupReplicationCluster(ctx context.Context, p *Probe) *mytuner.Cluster {
	uuid := p.V("server_uuid")
	if p.MariaDB() || uuid == "" {
		return nil
	}
	r, err := p.DB.Query(ctx, "SELECT MEMBER_ID, MEMBER_HOST, MEMBER_PORT, MEMBER_STATE FROM performance_schema.replication_group_members")
	if err != nil {
		return nil
	}
	c := &mytuner.Cluster{Kind: "group_replication", Name: p.V("group_replication_group_name")}
	online := false
	for _, row := range r.Rows {
		if len(row) < 4 || row[1] == "" || row[1] == "NULL" {
			continue
		}
		m := row[1]
		if row[2] != "" && row[2] != "NULL" {
			m += ":" + row[2]
		}
		c.Members = append(c.Members, m)
		if row[0] == uuid {
			c.State = row[3]
			online = row[3] == "ONLINE"
		}
	}
	if !online {
		return nil
	}
	c.Size = len(c.Members)
	return c
}
