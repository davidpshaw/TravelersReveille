package discovery

import (
	"context"
	"math/rand/v2"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// mdnsGroup is the multicast address and port that mDNS (Bonjour) uses.
var mdnsGroup = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}

// servicesMeta is the special name that lists every service type on the network.
const servicesMeta = "_services._dns-sd._udp.local"

// commonServiceTypes are asked for directly, in case a device doesn't answer
// the service-list query. Each is a common Bonjour service on home networks.
var commonServiceTypes = []string{
	"_workstation._tcp.local", "_device-info._tcp.local", "_companion-link._tcp.local",
	"_airplay._tcp.local", "_raop._tcp.local", "_googlecast._tcp.local",
	"_ipp._tcp.local", "_printer._tcp.local", "_pdl-datastream._tcp.local",
	"_smb._tcp.local", "_afpovertcp._tcp.local", "_ssh._tcp.local", "_sftp-ssh._tcp.local",
	"_http._tcp.local", "_hap._tcp.local", "_homekit._tcp.local",
	"_spotify-connect._tcp.local", "_sonos._tcp.local", "_amzn-wplay._tcp.local",
	"_rdlink._tcp.local", "_adisk._tcp.local", "_matter._tcp.local",
}

// mdnsInstance gathers what is known about one advertised service instance,
// e.g. "Living Room._airplay._tcp.local".
type mdnsInstance struct {
	label   string            // the friendly part, e.g. "Living Room"
	svcType string            // e.g. "_airplay._tcp"
	target  string            // host name the service runs on (lower case)
	port    uint16            //
	txt     map[string]string // TXT key/value pairs
	src     net.IP            // who sent the record, used if the host has no A record
}

// mdnsCollector pieces together mDNS records that may arrive in different
// packets: a PTR names an instance, its SRV names a host, and the host's A
// record gives the IP.
type mdnsCollector struct {
	hosts     map[string][]net.IP      // lower-case host name -> addresses
	hostNames map[string]string        // lower-case host name -> name as sent
	instances map[string]*mdnsInstance // lower-case full instance name -> details
	types     map[string]bool          // service types seen in the service list
}

// newMDNSCollector creates an empty collector.
//
// Parameters: none.
//
// Returns:
//   - *mdnsCollector: ready to add packets to.
func newMDNSCollector() *mdnsCollector {
	return &mdnsCollector{
		hosts:     map[string][]net.IP{},
		hostNames: map[string]string{},
		instances: map[string]*mdnsInstance{},
		types:     map[string]bool{},
	}
}

// instance returns the record for a full instance name, creating it if needed.
//
// Parameters:
//   - labels: the instance's full name as labels, e.g. ["Living Room", "_airplay", "_tcp", "local"].
//   - src: the packet's sender, remembered as a fallback address.
//
// Returns:
//   - *mdnsInstance: the (possibly new) record.
func (c *mdnsCollector) instance(labels []string, src net.IP) *mdnsInstance {
	key := joinName(labels)
	in, ok := c.instances[key]
	if !ok {
		in = &mdnsInstance{txt: map[string]string{}, src: src}
		if len(labels) > 0 {
			in.label = labels[0]
		}
		if len(labels) > 1 {
			in.svcType = strings.TrimSuffix(joinName(labels[1:]), ".local")
		}
		c.instances[key] = in
	}
	return in
}

// add folds one mDNS packet into the collector.
//
// Parameters:
//   - msg: the parsed packet.
//   - src: the sender's IP address.
//
// Returns:
//   - []string: service types this packet revealed for the first time, so
//     the caller can ask for their instances.
func (c *mdnsCollector) add(msg dnsMessage, src net.IP) []string {
	var newTypes []string
	for _, rr := range msg.Records {
		if rr.ttlExpiry {
			continue // a "goodbye" record: the device is withdrawing it
		}
		owner := joinName(rr.Name)
		switch rr.Type {
		case typeA:
			if rr.A != nil {
				c.hosts[owner] = appendIP(c.hosts[owner], rr.A)
				c.hostNames[owner] = strings.Join(rr.Name, ".")
			}
		case typePTR:
			if owner == servicesMeta {
				t := joinName(rr.Target)
				if !c.types[t] {
					c.types[t] = true
					newTypes = append(newTypes, t)
				}
			} else if len(rr.Target) > 2 {
				c.instance(rr.Target, src)
			}
		case typeSRV:
			in := c.instance(rr.Name, src)
			in.target = joinName(rr.Target)
			in.port = rr.Port
		case typeTXT:
			in := c.instance(rr.Name, src)
			for _, kv := range rr.TXT {
				k, v, _ := strings.Cut(kv, "=")
				if k != "" && len(in.txt) < 16 {
					if len(v) > 64 {
						v = v[:64]
					}
					in.txt[strings.ToLower(k)] = v
				}
			}
		}
	}
	return newTypes
}

// appendIP adds ip to list unless it is already there.
//
// Parameters:
//   - list: the existing addresses.
//   - ip: the address to add.
//
// Returns:
//   - []net.IP: the list with ip included once.
func appendIP(list []net.IP, ip net.IP) []net.IP {
	for _, x := range list {
		if x.Equal(ip) {
			return list
		}
	}
	return append(list, ip)
}

// observations turns everything collected into one Observation per
// (address, fact): host names from A records, and instance names plus
// services from PTR/SRV/TXT records.
//
// Parameters: none.
//
// Returns:
//   - []Observation: what was learned, keyed by IP.
func (c *mdnsCollector) observations() []Observation {
	var out []Observation
	for key, ips := range c.hosts {
		for _, ip := range ips {
			out = append(out, Observation{IP: ip, Source: "mdns",
				Names: []store.Name{{Source: "mdns-host", Name: c.hostNames[key]}}})
		}
	}

	keys := make([]string, 0, len(c.instances))
	for k := range c.instances {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		in := c.instances[k]
		ips := c.hosts[in.target]
		if len(ips) == 0 && in.src != nil {
			ips = []net.IP{in.src}
		}
		ob := Observation{Source: "mdns",
			Services: []store.Service{{Protocol: "mdns", Type: in.svcType, Port: int(in.port), Details: in.txt}}}
		// Sleep-proxy and similar records describe another device, so their
		// instance names would mislabel this one.
		if in.label != "" && !strings.HasPrefix(in.svcType, "_sleep-proxy") {
			ob.Names = []store.Name{{Source: "mdns", Name: in.label}}
		}
		for _, ip := range ips {
			o := ob
			o.IP = ip
			out = append(out, o)
		}
	}
	return out
}

// mdnsScan asks the network which Bonjour services exist and who offers
// them, listening for answers for window.
//
// It first asks for the service list and a set of common service types. As
// answers reveal new service types, it asks for those too. Queries come from
// a random port, which tells devices to answer this socket directly
// ("legacy unicast" in the mDNS standard).
//
// Parameters:
//   - ctx: stops the scan early if cancelled.
//   - ifc: the interface to scan through.
//   - window: how long to listen (4 seconds by default).
//
// Returns:
//   - []Observation: what was learned.
//   - error: non-nil if the socket can't be opened.
func mdnsScan(ctx context.Context, ifc netinfo.Interface, window time.Duration) ([]Observation, error) {
	conn, err := multicastSender(ifc, 255)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	id := uint16(rand.IntN(0xfffe) + 1)
	send := func(qtype uint16, names ...string) {
		for len(names) > 0 {
			n := min(len(names), 8)
			_, _ = conn.WriteToUDP(buildQuery(id, qtype, names[:n]...), mdnsGroup)
			names = names[n:]
		}
	}
	initial := func() {
		send(typePTR, servicesMeta)
		send(typePTR, commonServiceTypes...)
	}
	initial()

	col := newMDNSCollector()
	asked := map[string]bool{}
	for _, t := range commonServiceTypes {
		asked[t] = true
	}
	deadline := time.Now().Add(window)
	resent := false
	buf := make([]byte, 9000)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if !resent && time.Until(deadline) < window-time.Second {
			initial() // one repeat, for devices that missed the first query
			resent = true
		}
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		msg, err := parseMessage(buf[:n])
		if err != nil || !msg.Response {
			continue
		}
		var fresh []string
		for _, t := range col.add(msg, src.IP.To4()) {
			if !asked[t] {
				asked[t] = true
				fresh = append(fresh, t)
			}
		}
		if len(fresh) > 0 {
			send(typePTR, fresh...)
		}
	}
	return col.observations(), nil
}

// listenMDNS watches for mDNS announcements on one interface until ctx is
// cancelled, sending what it learns to out. Devices announce themselves when
// they join the network or change, so this catches them between scans.
//
// Parameters:
//   - ctx: stops the listener when cancelled.
//   - ifc: the interface to listen on.
//   - out: where to send observations.
//
// Returns:
//   - error: non-nil if the listener can't start (e.g. the port is taken
//     by another mDNS program that doesn't share it).
func listenMDNS(ctx context.Context, ifc netinfo.Interface, out chan<- Observation) error {
	nif, err := net.InterfaceByIndex(ifc.Index)
	if err != nil {
		return err
	}
	conn, err := net.ListenMulticastUDP("udp4", nif, mdnsGroup)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	buf := make([]byte, 9000)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		if !ifc.Net.Contains(src.IP) {
			continue // the same group arrives on every interface's socket
		}
		msg, err := parseMessage(buf[:n])
		if err != nil || !msg.Response {
			continue
		}
		col := newMDNSCollector()
		col.add(msg, src.IP.To4())
		for _, ob := range col.observations() {
			select {
			case out <- ob:
			case <-ctx.Done():
				return nil
			}
		}
	}
}
