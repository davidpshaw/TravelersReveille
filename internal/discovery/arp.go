package discovery

import (
	"bufio"
	"context"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
)

// arpTablePath is where Linux shows its ARP (IP to MAC) table. With Docker
// host networking this is the host's own table.
var arpTablePath = "/proc/net/arp"

// arpEntry is one complete row of the kernel's ARP table.
type arpEntry struct {
	IP     string
	MAC    string // lower case, colon separated
	Device string // interface name
}

// readARPTable returns every complete entry in the kernel's ARP table.
// Incomplete entries (the kernel asked but nobody answered) are left out.
//
// Parameters: none.
//
// Returns:
//   - []arpEntry: the complete entries.
//   - error: non-nil if the table can't be read.
func readARPTable() ([]arpEntry, error) {
	f, err := os.Open(arpTablePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []arpEntry
	sc := bufio.NewScanner(f)
	sc.Scan() // header line
	for sc.Scan() {
		// IP address  HW type  Flags  HW address  Mask  Device
		fields := strings.Fields(sc.Text())
		if len(fields) < 6 {
			continue
		}
		flags, err := strconv.ParseUint(strings.TrimPrefix(fields[2], "0x"), 16, 32)
		if err != nil || flags&0x2 == 0 {
			continue // 0x2 = ATF_COM, the entry is complete
		}
		mac := strings.ToLower(fields[3])
		if mac == "00:00:00:00:00:00" {
			continue
		}
		out = append(out, arpEntry{IP: fields[0], MAC: mac, Device: fields[5]})
	}
	return out, sc.Err()
}

// arpLookup builds an IP-to-MAC map from the current ARP table.
//
// Parameters: none.
//
// Returns:
//   - map[string]string: MAC addresses keyed by IP (empty if the table can't be read).
func arpLookup() map[string]string {
	out := map[string]string{}
	entries, _ := readARPTable()
	for _, e := range entries {
		out[e.IP] = e.MAC
	}
	return out
}

// arpProbe asks the kernel to resolve the MAC address of each IP by sending
// it one tiny UDP packet (to the "discard" port, 9).
//
// Sending any packet to a neighbour makes the kernel send an ARP request
// first, and the answer lands in the ARP table. ARP works below the
// firewall, so even hosts that drop the UDP packet still answer it. This
// needs no special permissions, unlike crafting ARP packets by hand.
//
// Parameters:
//   - ctx: stops the probe early if cancelled.
//   - ifc: the interface to send from.
//   - ips: the addresses to probe.
//   - gap: the pause between packets, so the network isn't flooded.
//
// Returns:
//   - error: non-nil only if the socket can't be opened.
func arpProbe(ctx context.Context, ifc netinfo.Interface, ips []net.IP, gap time.Duration) error {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: ifc.IP})
	if err != nil {
		return err
	}
	defer conn.Close()
	t := time.NewTicker(gap)
	defer t.Stop()
	for _, ip := range ips {
		_, _ = conn.WriteToUDP([]byte{0}, &net.UDPAddr{IP: ip, Port: 9})
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
	return nil
}

// arpSweep finds every device on an interface's subnet.
//
// It probes every address, waits for answers, then probes the silent ones a
// second time, since a busy or sleepy device can miss the first request.
// The time taken is about 2 seconds plus gap for each address.
//
// Parameters:
//   - ctx: stops the sweep early if cancelled.
//   - ifc: the interface whose subnet to sweep.
//   - gap: the pause between probes (4 ms by default).
//
// Returns:
//   - []Observation: one per device that answered, with IP and MAC set.
//   - error: non-nil if probing fails outright.
func arpSweep(ctx context.Context, ifc netinfo.Interface, gap time.Duration) ([]Observation, error) {
	hosts := netinfo.Hosts(ifc)
	if err := arpProbe(ctx, ifc, hosts, gap); err != nil {
		return nil, err
	}
	sleepCtx(ctx, 1500*time.Millisecond)

	known := arpLookup()
	var retry []net.IP
	for _, ip := range hosts {
		if _, ok := known[ip.String()]; !ok {
			retry = append(retry, ip)
		}
	}
	if len(retry) > 0 && ctx.Err() == nil {
		if err := arpProbe(ctx, ifc, retry, gap); err != nil {
			return nil, err
		}
		sleepCtx(ctx, 1*time.Second)
	}

	entries, err := readARPTable()
	if err != nil {
		return nil, err
	}
	var out []Observation
	for _, e := range entries {
		ip := net.ParseIP(e.IP)
		if ip == nil || !ifc.Net.Contains(ip) {
			continue
		}
		out = append(out, Observation{IP: ip.To4(), MAC: e.MAC, Source: "arp"})
	}
	return out, nil
}

// sleepCtx waits for d or until ctx is cancelled, whichever comes first.
//
// Parameters:
//   - ctx: cancels the wait early.
//   - d: how long to wait.
//
// Returns: nothing.
func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
