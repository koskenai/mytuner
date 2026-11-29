package target

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCgroup(t *testing.T) {
	if p, v := parseCgroup("0::/system.slice/mariadb.service\n"); p != "/system.slice/mariadb.service" || v != 2 {
		t.Fatalf("v2: %q %d", p, v)
	}
	if p, v := parseCgroup("12:cpu,cpuacct:/docker/abc\n4:memory:/docker/abc\n1:name=systemd:/docker/abc\n"); p != "/docker/abc" || v != 1 {
		t.Fatalf("v1: %q %d", p, v)
	}
}

func TestStatPPID(t *testing.T) {
	if n := statPPID("123 (my (odd) name) S 45 123 123 0"); n != 45 {
		t.Fatal(n)
	}
}

func TestGroupName(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	for in, want := range map[string]string{
		"/system.slice/docker-" + id + ".scope": "container 0123456789ab",
		"/docker/" + id:                         "container 0123456789ab",
		"/system.slice/nginx.service":           "nginx",
		"/":                                     "other processes",
		"/user.slice/user-1000.slice":           "user-1000.slice",
	} {
		if got := GroupName(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestBudget(t *testing.T) {
	const g = 1 << 30
	cases := []struct {
		total, limit, other, budget uint64
		dedicated                   bool
	}{
		{16 * g, 0, 1 * g, 16 * g, true},       // dedicated: the whole RAM
		{16 * g, 4 * g, 1 * g, 4 * g, true},    // a container limit
		{16 * g, 0, 6 * g, 10 * g, false},      // shared: the RAM less the others
		{16 * g, 4 * g, 6 * g, 4 * g, false},   // shared, the limit is lower
		{16 * g, 12 * g, 6 * g, 10 * g, false}, // shared, the rest is lower than the limit
	}
	for _, c := range cases {
		b, d := Budget(c.total, c.limit, c.other)
		if b != c.budget || d != c.dedicated {
			t.Errorf("%+v: %d %v", c, b/g, d)
		}
	}
}

func TestPorts(t *testing.T) {
	got := Ports(map[string][]struct{ HostIp, HostPort string }{
		"3306/tcp":  {{"0.0.0.0", "3307"}, {"::", "3307"}},
		"33060/tcp": nil,
	})
	want := []string{"0.0.0.0:3307->3306/tcp", "33060/tcp", "[::]:3307->3306/tcp"}
	if len(got) != len(want) {
		t.Fatal(got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatal(got)
		}
	}
}

// An absolute link in the container resolves from the root of the container, as /var/run -> /run
// in the Debian images.
func TestResolve(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "run/db"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "var"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/run", filepath.Join(root, "var/run")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../run/db", filepath.Join(root, "var/db")); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		"/var/run/db/s.sock": "/run/db/s.sock",
		"/var/db/s.sock":     "/run/db/s.sock",
		"/etc/x":             "/etc/x",
	} {
		if got := Resolve(root, in); got != root+want {
			t.Errorf("%s: %s", in, got)
		}
	}
	if got := Resolve("", "/var/run/x"); got != "/var/run/x" {
		t.Error(got)
	}
}
