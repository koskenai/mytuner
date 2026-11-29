// Package target finds the database server process on this host. It reads the cgroup limits of
// the process, the memory of the other processes and, for a Docker container, the process and
// the Unix socket of the server.
package target

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// SharedShare is the part of the RAM that other processes can use on a dedicated host.
const SharedShare = 0.15

// Proc is the root of the file system of the process pid: the path of a file in a container,
// as mytuner on the host sees it.
func Proc(pid int) string { return "/proc/" + strconv.Itoa(pid) + "/root" }

// Container is what the Docker API gives about one container.
type Container struct {
	// Secrets holds the password variables of the container, such as MARIADB_ROOT_PASSWORD. Use
	// it only to connect. Never print it.
	Secrets  map[string]string
	Name     string
	Image    string
	PID      int
	Env      map[string]string
	Ports    []string
	MemLimit uint64
}

// envKeys are the variables of a container that mytuner reads. They name users and ports,
// never passwords.
var envKeys = map[string]bool{"POSTGRES_USER": true, "POSTGRES_DB": true, "PGPORT": true, "PGDATA": true, "MYSQL_TCP_PORT": true, "MARIADB_TCP_PORT": true}

// secretKeys are the root password variables of the official MySQL, MariaDB and Percona images.
// A _FILE variable names a file in the container, such as a Docker secret.
var secretKeys = map[string]bool{"MARIADB_ROOT_PASSWORD": true, "MYSQL_ROOT_PASSWORD": true, "MARIADB_ROOT_PASSWORD_FILE": true, "MYSQL_ROOT_PASSWORD_FILE": true, "MARIADB_ALLOW_EMPTY_ROOT_PASSWORD": true, "MYSQL_ALLOW_EMPTY_PASSWORD": true}

// RootPassword returns the root password of a MySQL or MariaDB container from its variables. ok is
// false when the container has no known root password, for example with a random password.
func (c Container) RootPassword() (pw string, ok bool) {
	for _, k := range []string{"MARIADB_ROOT_PASSWORD", "MYSQL_ROOT_PASSWORD"} {
		if v := c.Secrets[k]; v != "" {
			return v, true
		}
	}
	for _, k := range []string{"MARIADB_ROOT_PASSWORD_FILE", "MYSQL_ROOT_PASSWORD_FILE"} {
		if f := c.Secrets[k]; strings.HasPrefix(f, "/") {
			if b, err := os.ReadFile(Resolve(Proc(c.PID), f)); err == nil {
				return strings.TrimRight(string(b), "\r\n"), true
			}
		}
	}
	for _, k := range []string{"MARIADB_ALLOW_EMPTY_ROOT_PASSWORD", "MYSQL_ALLOW_EMPTY_PASSWORD"} {
		switch strings.ToLower(c.Secrets[k]) {
		case "1", "yes", "true":
			return "", true
		}
	}
	return "", false
}

// Docker reads a running container from the Docker API on the Unix socket sock.
func Docker(ctx context.Context, sock, name string) (Container, error) {
	cl := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		}}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/containers/"+url.PathEscape(name)+"/json", nil)
	if err != nil {
		return Container{}, err
	}
	resp, err := cl.Do(req)
	if err != nil {
		return Container{}, fmt.Errorf("docker API on %s: %w", sock, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Container{}, fmt.Errorf("container %s not found", name)
	}
	if resp.StatusCode != http.StatusOK {
		return Container{}, fmt.Errorf("docker API: %s", resp.Status)
	}
	var c struct {
		Name  string
		State struct {
			Running bool
			Pid     int
		}
		Config struct {
			Image string
			Env   []string
		}
		HostConfig struct {
			Memory int64
		}
		NetworkSettings struct {
			Ports map[string][]struct{ HostIp, HostPort string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&c); err != nil {
		return Container{}, fmt.Errorf("docker API: %w", err)
	}
	if !c.State.Running || c.State.Pid <= 0 {
		return Container{}, fmt.Errorf("container %s is not running", name)
	}
	out := Container{Name: strings.TrimPrefix(c.Name, "/"), Image: c.Config.Image, PID: c.State.Pid, Env: map[string]string{}, Secrets: map[string]string{}}
	if c.HostConfig.Memory > 0 {
		out.MemLimit = uint64(c.HostConfig.Memory)
	}
	for _, e := range c.Config.Env {
		k, v, ok := strings.Cut(e, "=")
		switch {
		case !ok:
		case envKeys[k]:
			out.Env[k] = v
		case secretKeys[k]:
			out.Secrets[k] = v
		}
	}
	out.Ports = Ports(c.NetworkSettings.Ports)
	return out, nil
}

// Ports formats the port map of the Docker API as "0.0.0.0:3307->3306/tcp", sorted. A port that
// is not published shows as "3306/tcp".
func Ports(m map[string][]struct{ HostIp, HostPort string }) []string {
	var out []string
	for p, binds := range m {
		if len(binds) == 0 {
			out = append(out, p)
			continue
		}
		for _, b := range binds {
			out = append(out, net.JoinHostPort(b.HostIp, b.HostPort)+"->"+p)
		}
	}
	sort.Strings(out)
	return out
}

// Sockets returns the listening Unix sockets in the network namespace of pid that match re, as
// paths under the root of pid. A socket file that does not exist there is left out.
func Sockets(pid int, re *regexp.Regexp) []string {
	f, err := os.Open("/proc/" + strconv.Itoa(pid) + "/net/unix")
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	seen := map[string]bool{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		// Num RefCount Protocol Flags Type St Inode Path. Flags 00010000 is a listening socket.
		if len(fl) < 8 || fl[3] != "00010000" || !strings.HasPrefix(fl[7], "/") || !re.MatchString(fl[7]) || seen[fl[7]] {
			continue
		}
		seen[fl[7]] = true
		p := Resolve(Proc(pid), fl[7])
		if fi, err := os.Stat(p); err == nil && fi.Mode()&os.ModeSocket != 0 {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// Cgroup returns the cgroup path of pid and the cgroup version: the unified path on v2, the
// memory controller path on v1.
func Cgroup(pid int) (string, int) {
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cgroup")
	if err != nil {
		return "", 0
	}
	return parseCgroup(string(b))
}

func parseCgroup(s string) (string, int) {
	v1 := ""
	for _, l := range strings.Split(s, "\n") {
		parts := strings.SplitN(l, ":", 3)
		if len(parts) != 3 {
			continue
		}
		if parts[0] == "0" && parts[1] == "" {
			return parts[2], 2
		}
		for _, c := range strings.Split(parts[1], ",") {
			if c == "memory" {
				v1 = parts[2]
			}
		}
	}
	if v1 != "" {
		return v1, 1
	}
	return "", 0
}

// MemLimit returns the lowest memory limit of the cgroup and of its parents, 0 for no limit.
func MemLimit(cg string, version int) uint64 {
	var lim uint64
	walk(cg, func(dir string) {
		var raw string
		if version == 2 {
			raw = read("/sys/fs/cgroup" + dir + "/memory.max")
		} else {
			raw = read("/sys/fs/cgroup/memory" + dir + "/memory.limit_in_bytes")
		}
		n, err := strconv.ParseUint(raw, 10, 64)
		// cgroup v1 shows no limit as a value near 2^63.
		if err != nil || n == 0 || n >= 1<<62 {
			return
		}
		if lim == 0 || n < lim {
			lim = n
		}
	})
	return lim
}

// CPULimit returns the lowest CPU quota of the cgroup and of its parents in CPUs, 0 for no quota.
// On cgroup v1 the cpu controller can have another path than the memory controller, so only
// cgroup v2 is read.
func CPULimit(cg string, version int) float64 {
	if version != 2 {
		return 0
	}
	var lim float64
	walk(cg, func(dir string) {
		f := strings.Fields(read("/sys/fs/cgroup" + dir + "/cpu.max"))
		if len(f) != 2 || f[0] == "max" {
			return
		}
		q, e1 := strconv.ParseFloat(f[0], 64)
		p, e2 := strconv.ParseFloat(f[1], 64)
		if e1 != nil || e2 != nil || p <= 0 || q <= 0 {
			return
		}
		if c := q / p; lim == 0 || c < lim {
			lim = c
		}
	})
	return lim
}

// walk calls fn for the cgroup and each parent, without the root.
func walk(cg string, fn func(string)) {
	for d := path.Clean("/" + cg); d != "/" && d != "."; d = path.Dir(d) {
		fn(d)
	}
}

func read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Usage is the memory of the processes outside one cgroup.
type Usage struct {
	Total  uint64
	Groups map[string]uint64 // by cgroup name
}

// Others sums the resident memory of every process outside the server: not in the cgroup cg or
// below it, and not pid or a child of pid. Kernel threads, which have no command line, and
// mytuner itself do not count. A server in the root cgroup is told apart by its process tree only.
func Others(cg string, pid int) Usage {
	u := Usage{Groups: map[string]uint64{}}
	dirs, _ := os.ReadDir("/proc")
	page := uint64(os.Getpagesize())
	self := os.Getpid()
	useCg := cg != "" && cg != "/"
	prefix := strings.TrimSuffix(cg, "/") + "/"
	type proc struct {
		ppid int
		cg   string
		rss  uint64
	}
	procs := map[int]proc{}
	for _, d := range dirs {
		n, err := strconv.Atoi(d.Name())
		if err != nil || n == self {
			continue
		}
		base := "/proc/" + d.Name()
		if c, err := os.ReadFile(base + "/cmdline"); err != nil || len(c) == 0 {
			continue
		}
		pr := proc{ppid: statPPID(read(base + "/stat"))}
		if b, err := os.ReadFile(base + "/cgroup"); err == nil {
			pr.cg, _ = parseCgroup(string(b))
		}
		if f := strings.Fields(read(base + "/statm")); len(f) >= 2 {
			if r, err := strconv.ParseUint(f[1], 10, 64); err == nil {
				pr.rss = r * page
			}
		}
		procs[n] = pr
	}
	inTree := func(n int) bool {
		for i := 0; n > 1 && i < 64; i++ {
			if n == pid {
				return true
			}
			n = procs[n].ppid
		}
		return n == pid
	}
	for n, pr := range procs {
		if pr.rss == 0 || inTree(n) || (useCg && (pr.cg == cg || strings.HasPrefix(pr.cg, prefix))) {
			continue
		}
		u.Total += pr.rss
		u.Groups[GroupName(pr.cg)] += pr.rss
	}
	return u
}

// statPPID reads the parent process from /proc/<pid>/stat. The command name in brackets can hold
// spaces, so the fields start after the last ")".
func statPPID(s string) int {
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(f[1])
	return n
}

var reDockerScope = regexp.MustCompile(`^(?:docker-)?([0-9a-f]{64})(?:\.scope)?$`)

// GroupName gives a short name for a cgroup path: the unit name without .service, or
// "container <id>" for a Docker container.
func GroupName(cg string) string {
	b := path.Base(path.Clean("/" + cg))
	if m := reDockerScope.FindStringSubmatch(b); m != nil {
		return "container " + m[1][:12]
	}
	switch {
	case b == "/" || b == ".":
		return "other processes"
	case strings.HasSuffix(b, ".service"):
		return strings.TrimSuffix(b, ".service")
	}
	return b
}

// Budget returns the memory for the server: the cgroup limit or the RAM, minus the other
// processes when they use more than SharedShare of the RAM. dedicated tells the two apart.
func Budget(total, limit, other uint64) (budget uint64, dedicated bool) {
	budget = total
	if limit > 0 && limit < total {
		budget = limit
	}
	dedicated = float64(other) <= SharedShare*float64(total)
	if !dedicated && total > other && total-other < budget {
		budget = total - other
	}
	return budget, dedicated
}

// Group is a cgroup outside the server and its resident memory.
type Group struct {
	Name string
	RSS  uint64
}

// Top returns the n largest groups, largest first.
func (u Usage) Top(n int) []Group {
	out := make([]Group, 0, len(u.Groups))
	for k, v := range u.Groups {
		out = append(out, Group{k, v})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].RSS != out[j].RSS {
			return out[i].RSS > out[j].RSS
		}
		return out[i].Name < out[j].Name
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// OtherMountNS reports whether pid has another mount namespace than mytuner, as a process in a
// container has. Its files are then below Proc(pid).
func OtherMountNS(pid int) bool {
	a, err1 := os.Readlink("/proc/" + strconv.Itoa(pid) + "/ns/mnt")
	b, err2 := os.Readlink("/proc/self/ns/mnt")
	return err1 == nil && err2 == nil && a != b
}

// Resolve returns the path p of a container as a path below root, such as /proc/123/root. The
// kernel follows an absolute symbolic link below /proc/<pid>/root from the root of the caller,
// so Resolve follows each link itself, from root. A link that it cannot read stays as it is.
func Resolve(root, p string) string {
	if root == "" || !strings.HasPrefix(p, "/") {
		return p
	}
	parts := strings.Split(path.Clean(p), "/")[1:]
	cur := "/"
	for hops := 0; len(parts) > 0 && hops < 40; {
		next := path.Join(cur, parts[0])
		parts = parts[1:]
		fi, err := os.Lstat(root + next)
		if err != nil || fi.Mode()&os.ModeSymlink == 0 {
			cur = next
			continue
		}
		hops++
		l, err := os.Readlink(root + next)
		if err != nil {
			cur = next
			continue
		}
		if strings.HasPrefix(l, "/") {
			cur = "/"
		}
		parts = append(strings.Split(strings.Trim(path.Clean(l), "/"), "/"), parts...)
		if len(parts) == 1 && parts[0] == "" {
			parts = nil
		}
	}
	if len(parts) > 0 {
		cur = path.Join(append([]string{cur}, parts...)...)
	}
	return root + cur
}
