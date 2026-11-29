package tuner

import (
	"fmt"
	"strings"

	"github.com/koskenai/mytuner/pkg/mytuner"
)

// exposure says how a container publishes the port of the server to the host.
type exposure int

const (
	exposedNone     exposure = iota // the container publishes no port: only its Docker networks reach the server
	exposedLoopback                 // the container publishes the port on the loopback address only
	exposedNetwork                  // the container publishes the port on all or on other addresses of the host
)

// portExposure reads the published ports of a container (for example 0.0.0.0:5436->5432/tcp
// or 5432/tcp) for the port of the server. It gives the exposure, the bindings and the first
// host port.
func portExposure(ports []string, port int) (exposure, []string, string) {
	e := exposedNone
	var binds []string
	hostPort := ""
	suffix := fmt.Sprintf("->%d/tcp", port)
	for _, p := range ports {
		if !strings.HasSuffix(p, suffix) {
			continue
		}
		binds = append(binds, p)
		hostPart := strings.TrimSuffix(p, suffix)
		addr := ""
		if i := strings.LastIndex(hostPart, ":"); i >= 0 {
			addr, hostPart = hostPart[:i], hostPart[i+1:]
		}
		if hostPort == "" {
			hostPort = hostPart
		}
		switch strings.Trim(addr, "[]") {
		case "127.0.0.1", "::1", "localhost":
			if e == exposedNone {
				e = exposedLoopback
			}
		default:
			e = exposedNetwork
		}
	}
	return e, binds, hostPort
}

// adaptContainerExposure changes the findings about network exposure for a server in a Docker
// container. Inside the container the server listens on the address of the container, and the
// published ports of the container set what reaches it from outside. A container that
// publishes no port, or only on the loopback address, is reachable only from its Docker
// networks or from the host: these findings then become Info. When the container publishes
// the port on a network address, the findings keep their level and name the bindings.
// ids gives, for each finding, a short message without a claim about the exposure, or "" to
// keep the message.
func adaptContainerExposure(advice []mytuner.Advice, host *mytuner.Host, port int, ids map[string]string, keepListen string) []mytuner.Advice {
	if host == nil || host.Container == "" {
		return advice
	}
	e, binds, hostPort := portExposure(host.Ports, port)
	for i := range advice {
		a := &advice[i]
		short, ok := ids[a.ID]
		if !ok {
			continue
		}
		if short == "" {
			short = a.Message
		}
		switch e {
		case exposedNone:
			a.Level = mytuner.Info
			a.Message = short + fmt.Sprintf(" The container %s publishes no port to the host, so only the containers on its Docker networks reach the server.", host.Container)
			a.Detail = keepListen + fmt.Sprintf(" To encrypt the traffic between the containers, enable TLS with a certificate. To see the published ports, run docker port %s.", host.Container)
		case exposedLoopback:
			a.Level = mytuner.Info
			a.Message = short + fmt.Sprintf(" The container %s publishes the port only on the loopback address of the host (%s), so only the host and its containers reach the server.", host.Container, strings.Join(binds, ", "))
			a.Detail = keepListen + " To encrypt the traffic from the host, enable TLS with a certificate."
		case exposedNetwork:
			a.Message += fmt.Sprintf(" The container %s publishes the port on the network of the host (%s).", host.Container, strings.Join(binds, ", "))
			a.Detail = fmt.Sprintf("Publish the port on 127.0.0.1 only, for example 127.0.0.1:%s:%d, or enable TLS with a certificate. ", hostPort, port) + keepListen
		}
	}
	return advice
}

// myExposureIDs are the findings that rate the encryption of connections from the network.
var myExposureIDs = map[string]string{
	"ssl.server-ssl-disabled":          "The server does not support TLS.",
	"ssl.require-secure-transport-off": "require_secure_transport is OFF.",
	"ssl.remote-users-without-ssl":     "",
}
