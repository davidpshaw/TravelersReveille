// Package netinfo finds the host's network interfaces and the IPv4 subnets
// on them. Every other network package uses it to decide where to scan and
// which interface to send Wake-on-LAN packets from.
package netinfo

import (
	"encoding/binary"
	"fmt"
	"net"
	"strings"
)

// Interface is one usable IPv4 address on one network interface.
//
// An interface with two IPv4 addresses produces two Interface values.
type Interface struct {
	// Name is the OS name of the interface, e.g. "eth0".
	Name string
	// Index is the OS interface number, needed for some socket options.
	Index int
	// MAC is the interface's own hardware address.
	MAC net.HardwareAddr
	// IP is the host's address on this subnet.
	IP net.IP
	// Net is the subnet, e.g. 192.168.4.0/24.
	Net *net.IPNet
	// Broadcast is the subnet's broadcast address, e.g. 192.168.4.255.
	Broadcast net.IP
}

// CIDR returns the subnet in text form, e.g. "192.168.4.0/24".
//
// Parameters: none.
//
// Returns:
//   - string: the subnet in CIDR notation.
func (i Interface) CIDR() string {
	return i.Net.String()
}

// skipPrefixes lists interface-name prefixes that belong to Docker, VPNs and
// other virtual networks. They are skipped unless named explicitly.
var skipPrefixes = []string{"docker", "br-", "veth", "virbr", "tailscale", "tun", "tap", "wg", "zt", "lo", "kube", "cni", "flannel", "vnet"}

// List returns the interfaces reveille should use.
//
// With no names given, it picks every interface that is up, supports
// broadcast, is not a loopback or virtual interface, and has an IPv4 address.
// With names given, it uses exactly those interfaces and fails if one is
// missing, so a typo in INTERFACES is caught at start-up.
//
// Parameters:
//   - names: interface names to use, or nil for automatic selection.
//
// Returns:
//   - []Interface: one entry per usable IPv4 address.
//   - error: non-nil if a named interface is missing or has no IPv4 address,
//     or if no usable interface is found at all.
func List(names []string) ([]Interface, error) {
	all, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("listing interfaces: %w", err)
	}

	wanted := map[string]bool{}
	for _, n := range names {
		wanted[n] = true
	}

	var out []Interface
	for _, ifc := range all {
		if len(wanted) > 0 {
			if !wanted[ifc.Name] {
				continue
			}
		} else if !autoSelect(ifc) {
			continue
		}

		found, err := ipv4Addrs(ifc)
		if err != nil {
			return nil, err
		}
		if len(wanted) > 0 && len(found) == 0 {
			return nil, fmt.Errorf("interface %q has no IPv4 address", ifc.Name)
		}
		delete(wanted, ifc.Name)
		out = append(out, found...)
	}

	for missing := range wanted {
		return nil, fmt.Errorf("interface %q not found", missing)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no usable network interface found; set INTERFACES")
	}
	return out, nil
}

// autoSelect decides whether an interface should be used when the user did
// not name any.
//
// Parameters:
//   - ifc: the interface to check.
//
// Returns:
//   - bool: true if it is up, broadcast-capable, physical-looking and not loopback.
func autoSelect(ifc net.Interface) bool {
	if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagBroadcast == 0 {
		return false
	}
	for _, p := range skipPrefixes {
		if strings.HasPrefix(ifc.Name, p) {
			return false
		}
	}
	return true
}

// ipv4Addrs returns an Interface value for each IPv4 address on ifc.
//
// Link-local (169.254.x.x) addresses and single-host (/32) subnets are left
// out, since there is nothing to discover on them.
//
// Parameters:
//   - ifc: the interface to read addresses from.
//
// Returns:
//   - []Interface: one value per usable address (may be empty).
//   - error: non-nil if the OS can't list the interface's addresses.
func ipv4Addrs(ifc net.Interface) ([]Interface, error) {
	addrs, err := ifc.Addrs()
	if err != nil {
		return nil, fmt.Errorf("addresses of %s: %w", ifc.Name, err)
	}
	var out []Interface
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipn.IP.To4()
		if ip4 == nil || ip4.IsLinkLocalUnicast() {
			continue
		}
		ones, bits := ipn.Mask.Size()
		if bits != 32 || ones >= 31 {
			continue
		}
		subnet := &net.IPNet{IP: ip4.Mask(ipn.Mask), Mask: ipn.Mask}
		out = append(out, Interface{
			Name:      ifc.Name,
			Index:     ifc.Index,
			MAC:       ifc.HardwareAddr,
			IP:        ip4,
			Net:       subnet,
			Broadcast: BroadcastAddr(subnet),
		})
	}
	return out, nil
}

// BroadcastAddr works out the broadcast address of an IPv4 subnet.
//
// Parameters:
//   - n: the subnet, e.g. 192.168.7.0/24.
//
// Returns:
//   - net.IP: the broadcast address, e.g. 192.168.7.255.
func BroadcastAddr(n *net.IPNet) net.IP {
	ip := n.IP.To4()
	out := make(net.IP, 4)
	for i := range 4 {
		out[i] = ip[i] | ^n.Mask[i]
	}
	return out
}

// MaxSweepHosts is the largest number of addresses one sweep will probe.
// Bigger subnets are cut down to the /22 around the host's own address.
const MaxSweepHosts = 1024

// Hosts lists the addresses to probe on an interface's subnet: every address
// except the network address, the broadcast address and the host's own.
//
// Subnets with more than MaxSweepHosts addresses are narrowed to the /22 that
// contains the host's address, so one scan can't flood a large network.
//
// Parameters:
//   - ifc: the interface whose subnet to list.
//
// Returns:
//   - []net.IP: the addresses to probe, lowest first.
func Hosts(ifc Interface) []net.IP {
	n := ifc.Net
	ones, _ := n.Mask.Size()
	if 1<<(32-ones) > MaxSweepHosts+2 {
		mask := net.CIDRMask(22, 32)
		n = &net.IPNet{IP: ifc.IP.Mask(mask), Mask: mask}
		ones = 22
	}
	start := binary.BigEndian.Uint32(n.IP.To4())
	size := uint32(1) << (32 - ones)
	self := binary.BigEndian.Uint32(ifc.IP.To4())

	var out []net.IP
	for v := start + 1; v < start+size-1; v++ {
		if v == self {
			continue
		}
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, v)
		out = append(out, ip)
	}
	return out
}

// ForIP finds the interface whose subnet contains ip.
//
// Parameters:
//   - ifs: the interfaces to search.
//   - ip: the address to look for.
//
// Returns:
//   - Interface: the matching interface (zero value if none).
//   - bool: true if a match was found.
func ForIP(ifs []Interface, ip net.IP) (Interface, bool) {
	for _, i := range ifs {
		if i.Net.Contains(ip) {
			return i, true
		}
	}
	return Interface{}, false
}

// IsRandomizedMAC reports whether a MAC address is "locally administered",
// which is how phones and laptops mark their private, randomized addresses.
//
// Parameters:
//   - mac: the hardware address to check.
//
// Returns:
//   - bool: true if the locally-administered bit (0x02 of the first byte) is set.
func IsRandomizedMAC(mac net.HardwareAddr) bool {
	return len(mac) > 0 && mac[0]&0x02 != 0
}
