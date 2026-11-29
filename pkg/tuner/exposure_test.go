package tuner

import "testing"

func TestPortExposure(t *testing.T) {
	for _, c := range []struct {
		ports []string
		want  exposure
		host  string
	}{
		{[]string{"5432/tcp"}, exposedNone, ""},
		{nil, exposedNone, ""},
		{[]string{"127.0.0.1:5436->5432/tcp"}, exposedLoopback, "5436"},
		{[]string{"[::1]:5436->5432/tcp", "127.0.0.1:5436->5432/tcp"}, exposedLoopback, "5436"},
		{[]string{"0.0.0.0:5436->5432/tcp", "[::]:5436->5432/tcp"}, exposedNetwork, "5436"},
		{[]string{":5436->5432/tcp"}, exposedNetwork, "5436"},
		{[]string{"10.0.0.5:6000->5432/tcp"}, exposedNetwork, "6000"},
		{[]string{"0.0.0.0:8080->80/tcp", "5432/tcp"}, exposedNone, ""},
	} {
		got, _, host := portExposure(c.ports, 5432)
		if got != c.want || host != c.host {
			t.Errorf("%v: got %d %q, want %d %q", c.ports, got, host, c.want, c.host)
		}
	}
}
