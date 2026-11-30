// Package tuner runs a full tuning analysis and returns a Report.
package tuner

import (
	"context"
	"fmt"
	"regexp"
	"runtime"
	"strconv"

	"github.com/koskenai/mytuner/internal/checks"
	"github.com/koskenai/mytuner/internal/my"
	"github.com/koskenai/mytuner/internal/osinspect"
	"github.com/koskenai/mytuner/internal/target"
	"github.com/koskenai/mytuner/pkg/mytuner"
)

// Analyze connects to the server, runs the checks, and returns a Report.
func Analyze(ctx context.Context, o mytuner.Options) (*mytuner.Report, error) {
	for _, p := range o.Ignore {
		if err := mytuner.ValidateIDPattern(p); err != nil {
			return nil, err
		}
	}
	// Validate the check names before any connection, so a typo fails fast.
	all, err := checks.Default().Select(o.Only, o.Skip)
	if err != nil {
		return nil, err
	}
	var ctr *target.Container
	if o.Container != "" {
		c, err := openContainer(ctx, &o)
		if err != nil {
			return nil, err
		}
		ctr = &c
	}
	password := ""
	if ctr != nil && o.ContainerAuth && o.DSN == "" {
		pw, ok := ctr.RootPassword()
		if !ok {
			return nil, fmt.Errorf("container %s has no root password variable: set MARIADB_ROOT_PASSWORD, MYSQL_ROOT_PASSWORD or their _FILE form, or connect without -container-auth", ctr.Name)
		}
		password = pw
		if o.User == "" {
			o.User = "root"
		}
	}
	conn, err := my.Connect(ctx, my.Options{Password: password, DSN: o.DSN, Host: o.Host, Port: o.Port, Socket: o.Socket, User: o.User, DefaultsFile: o.DefaultsFile, StatementTimeout: o.StatementTimeout})
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	defer conn.Close()

	var inspector osinspect.Inspector = osinspect.NoopInspector{}
	if o.OSInspect && runtime.GOOS == "linux" {
		inspector = osinspect.LocalInspector{}
	}
	pid := conn.PID
	if ctr != nil {
		// The server is in the container, so its files and its memory are on this host.
		conn.Local = true
		if pid == 0 {
			pid = ctr.PID
		}
	}
	var host *mytuner.Host
	root := ""
	if pid > 0 && o.OSInspect && runtime.GOOS == "linux" && conn.Local {
		host = describeHost(pid, ctr, inspector)
		if target.OtherMountNS(pid) {
			root = target.Proc(pid)
		}
	}
	probe, err := checks.Load(ctx, conn, conn.Version, checks.LoadOptions{
		Host: host, Root: root,
		OS: inspector, Local: conn.Local, ForceMem: float64(o.ForceMem), ForceSwap: float64(o.ForceSwap), SchemaLimit: o.SchemaLimit,
	})
	if err != nil {
		return nil, err
	}
	probe.Now = o.Now
	probe.Verbose = o.Verbose
	if probe.SN("Questions") < 1 {
		return nil, fmt.Errorf("the server has not answered any queries yet, so there is nothing to analyze")
	}

	advice := all.RunAll(ctx, probe)
	advice = checks.AdaptToEnvironment(advice, probe.Var, probe.Flavor)
	port, _ := strconv.Atoi(probe.V("port"))
	if port == 0 {
		port = 3306
	}
	advice = adaptContainerExposure(advice, host, port, myExposureIDs, "In a container, keep bind_address at 0.0.0.0 or *: the other containers connect over the network of the container.")
	advice, ignored := mytuner.FilterIgnored(advice, o.Ignore)
	setSources(ctx, conn, advice)

	rep := mytuner.NewReport(conn.Version.String(), advice)
	rep.Topology = &probe.Topology
	rep.Flavor = &probe.Flavor
	rep.Ignored = ignored
	rep.Host = host
	rep.Sizes = readSizes(ctx, probe)
	rep.Settings = checks.Settings(ctx, conn, probe)
	rep.Score, rep.Health = healthScore(probe, advice)
	rep.GradeLetter = gradeFor(rep.Score)
	return rep, nil
}

// reVarName is a server variable name that may go into a query.
var reVarName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// setSources gives each setting change the source of its current value, from
// performance_schema.variables_info (MySQL 8.0+). When the table is not readable, the source
// stays empty.
// src: https://dev.mysql.com/doc/refman/8.0/en/performance-schema-variables-info-table.html
func setSources(ctx context.Context, conn *my.Conn, advice []mytuner.Advice) {
	for i := range advice {
		c := advice[i].Change
		if c == nil || c.Kind != mytuner.FixSetting || !reVarName.MatchString(c.Setting) {
			continue
		}
		src, err := conn.One(ctx, "SELECT VARIABLE_SOURCE FROM performance_schema.variables_info WHERE VARIABLE_NAME = '"+c.Setting+"'")
		if err != nil {
			return
		}
		c.Source = src
	}
}

// reMySQLSocket matches the socket file of mysqld or mariadbd.
var reMySQLSocket = regexp.MustCompile(`/(?:mysqld?|mariadb)\.sock$`)

// openContainer reads the container of o.Container and, when no other address is given, sets
// o.Socket to the socket of the server inside it.
func openContainer(ctx context.Context, o *mytuner.Options) (target.Container, error) {
	if runtime.GOOS != "linux" {
		return target.Container{}, fmt.Errorf("-container works only on Linux")
	}
	sock := o.DockerSocket
	if sock == "" {
		sock = "/var/run/docker.sock"
	}
	c, err := target.Docker(ctx, sock, o.Container)
	if err != nil {
		return c, err
	}
	if o.DSN == "" && o.Host == "" && o.Socket == "" {
		s := target.Sockets(c.PID, reMySQLSocket)
		if len(s) == 0 {
			return c, fmt.Errorf("container %s has no MySQL socket file. The server can listen on TCP only, or skip_networking can be off with no socket", c.Name)
		}
		o.Socket = s[0]
	}
	return c, nil
}

// describeHost reads the cgroup of the server process, the other processes and the memory budget.
func describeHost(pid int, c *target.Container, os osinspect.Inspector) *mytuner.Host {
	m, err := os.Memory()
	if err != nil || m.TotalBytes == 0 {
		return nil
	}
	cg, ver := target.Cgroup(pid)
	h := &mytuner.Host{PID: pid, Cgroup: cg, MemTotal: m.TotalBytes, MemLimit: target.MemLimit(cg, ver), CPULimit: target.CPULimit(cg, ver)}
	if c != nil {
		h.Container, h.Image, h.Ports = c.Name, c.Image, c.Ports
		if c.MemLimit > 0 && (h.MemLimit == 0 || c.MemLimit < h.MemLimit) {
			h.MemLimit = c.MemLimit
		}
	}
	u := target.Others(cg, pid)
	h.OtherRSS = u.Total
	for _, g := range u.Top(5) {
		h.Others = append(h.Others, mytuner.Consumer{Name: g.Name, RSS: g.RSS})
	}
	h.Budget, h.Dedicated = target.Budget(h.MemTotal, h.MemLimit, h.OtherRSS)
	return h
}
