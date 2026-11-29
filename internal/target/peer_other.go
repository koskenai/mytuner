//go:build !linux

package target

import "net"

// PeerPID returns 0: only Linux gives the peer of a Unix socket.
func PeerPID(net.Conn) int { return 0 }
