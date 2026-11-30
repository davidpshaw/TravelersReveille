package netinfo

import (
	"net"
	"testing"
)

// iface builds a test Interface for a CIDR and host address.
//
// Parameters:
//   - t: the running test.
//   - ip: the host address.
//   - cidr: the subnet.
//
// Returns:
//   - Interface: the interface.
func iface(t *testing.T, ip, cidr string) Interface {
	t.Helper()
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		t.Fatal(err)
	}
	return Interface{Name: "eth0", IP: net.ParseIP(ip).To4(), Net: n, Broadcast: BroadcastAddr(n)}
}

// TestHosts checks the sweep list skips the network, broadcast and own
// addresses, and that huge subnets are cut down to a /22.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestHosts(t *testing.T) {
	ifc := iface(t, "192.168.4.10", "192.168.4.0/24")
	hosts := Hosts(ifc)
	if len(hosts) != 253 {
		t.Fatalf("want 253 hosts, got %d", len(hosts))
	}
	if hosts[0].String() != "192.168.4.1" || hosts[len(hosts)-1].String() != "192.168.4.254" {
		t.Fatalf("bad range %s - %s", hosts[0], hosts[len(hosts)-1])
	}
	for _, h := range hosts {
		if h.Equal(ifc.IP) {
			t.Fatal("own address should be skipped")
		}
	}
	if ifc.Broadcast.String() != "192.168.4.255" {
		t.Fatalf("broadcast: %s", ifc.Broadcast)
	}

	big := iface(t, "10.1.200.5", "10.0.0.0/8")
	if n := len(Hosts(big)); n > MaxSweepHosts {
		t.Fatalf("a /8 should be cut to a /22, got %d hosts", n)
	}
}

// TestRandomizedMAC checks the locally-administered bit test.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestRandomizedMAC(t *testing.T) {
	random, _ := net.ParseMAC("da:a1:19:00:00:01")
	vendor, _ := net.ParseMAC("a4:83:e7:00:00:01")
	if !IsRandomizedMAC(random) || IsRandomizedMAC(vendor) {
		t.Fatal("locally-administered bit misread")
	}
}
