package discovery

import (
	"context"
	"fmt"
	"net"
	"syscall"

	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
)

// multicastSender opens a UDP socket bound to one interface's address, set
// up to send multicast out of that interface.
//
// Without IP_MULTICAST_IF, Linux sends multicast out of whichever interface
// the routing table picks, so on a host with two subnets every query would
// go to the same one. Replies to the queries come back to this socket.
//
// Parameters:
//   - ifc: the interface to send from.
//   - ttl: the multicast TTL; mDNS requires 255, SSDP commonly uses 2-4.
//
// Returns:
//   - *net.UDPConn: the socket; the caller closes it.
//   - error: non-nil if the socket can't be created or configured.
func multicastSender(ifc netinfo.Interface, ttl int) (*net.UDPConn, error) {
	var sockErr error
	lc := net.ListenConfig{
		Control: func(_, _ string, c syscall.RawConn) error {
			err := c.Control(func(fd uintptr) {
				var addr [4]byte
				copy(addr[:], ifc.IP.To4())
				if sockErr = syscall.SetsockoptInet4Addr(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_IF, addr); sockErr != nil {
					return
				}
				if sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_TTL, ttl); sockErr != nil {
					return
				}
				sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_IP, syscall.IP_MULTICAST_LOOP, 0)
			})
			if err != nil {
				return err
			}
			return sockErr
		},
	}
	pc, err := lc.ListenPacket(context.Background(), "udp4", net.JoinHostPort(ifc.IP.String(), "0"))
	if err != nil {
		return nil, fmt.Errorf("socket on %s: %w", ifc.Name, err)
	}
	return pc.(*net.UDPConn), nil
}
