package discovery

import (
	"encoding/binary"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// packetBuilder writes a DNS response by hand, so the parser can be tested
// against a known packet (including a compressed name).
type packetBuilder struct {
	b       []byte
	records int
}

// name appends a domain name as length-prefixed labels.
//
// Parameters:
//   - n: the dotted name.
//
// Returns: nothing.
func (p *packetBuilder) name(n string) {
	for _, l := range strings.Split(n, ".") {
		p.b = append(p.b, byte(len(l)))
		p.b = append(p.b, l...)
	}
	p.b = append(p.b, 0)
}

// record appends one resource record whose owner name is written in full.
//
// Parameters:
//   - owner: the owner name.
//   - typ: the record type.
//   - data: the record data, already encoded.
//
// Returns: nothing.
func (p *packetBuilder) record(owner string, typ uint16, data []byte) {
	p.name(owner)
	p.b = binary.BigEndian.AppendUint16(p.b, typ)
	p.b = binary.BigEndian.AppendUint16(p.b, 0x8001) // cache-flush bit + IN
	p.b = binary.BigEndian.AppendUint32(p.b, 120)
	p.b = binary.BigEndian.AppendUint16(p.b, uint16(len(data)))
	p.b = append(p.b, data...)
	p.records++
}

// bytes returns the finished packet with its header.
//
// Parameters: none.
//
// Returns:
//   - []byte: the packet.
func (p *packetBuilder) bytes() []byte {
	h := make([]byte, 12)
	binary.BigEndian.PutUint16(h[2:], 0x8400) // response, authoritative
	binary.BigEndian.PutUint16(h[6:], uint16(p.records))
	return append(h, p.b...)
}

// encodeName returns a name encoded as labels, for use inside record data.
//
// Parameters:
//   - n: the dotted name.
//
// Returns:
//   - []byte: the encoded name.
func encodeName(n string) []byte {
	var pb packetBuilder
	pb.name(n)
	return pb.b
}

// TestMDNSCollector checks that a typical Bonjour answer (PTR, SRV, TXT and A
// records) becomes a host-name observation and an instance observation with
// the service and its TXT details, both tied to the right IP.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestMDNSCollector(t *testing.T) {
	var p packetBuilder
	p.record("_airplay._tcp.local", typePTR, encodeName("Living Room._airplay._tcp.local"))
	srv := []byte{0, 0, 0, 0, 0x1b, 0x58} // priority, weight, port 7000
	srv = append(srv, encodeName("Apple-TV.local")...)
	p.record("Living Room._airplay._tcp.local", typeSRV, srv)
	p.record("Living Room._airplay._tcp.local", typeTXT, append([]byte{12}, "model=AppleT"...))
	p.record("Apple-TV.local", typeA, []byte{192, 168, 4, 31})
	pkt := p.bytes()

	// Add a compressed name: a second A record whose owner points back at
	// "Apple-TV.local" (offset of its first byte in the packet).
	off := strings.Index(string(pkt), "\x08Apple-TV\x05local")
	extra := []byte{0xc0 | byte(off>>8), byte(off)}
	extra = binary.BigEndian.AppendUint16(extra, typeA)
	extra = binary.BigEndian.AppendUint16(extra, 1)
	extra = binary.BigEndian.AppendUint32(extra, 120)
	extra = binary.BigEndian.AppendUint16(extra, 4)
	extra = append(extra, 192, 168, 7, 31)
	pkt = append(pkt, extra...)
	binary.BigEndian.PutUint16(pkt[6:], uint16(p.records+1))

	msg, err := parseMessage(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if !msg.Response || len(msg.Records) != 5 {
		t.Fatalf("want a response with 5 records, got %+v", msg)
	}

	col := newMDNSCollector()
	col.add(msg, net.IPv4(192, 168, 4, 31))
	obs := col.observations()

	var foundHost, foundInstance bool
	for _, o := range obs {
		if o.IP.Equal(net.IPv4(192, 168, 4, 31)) && len(o.Names) == 1 && o.Names[0].Source == "mdns-host" && o.Names[0].Name == "Apple-TV.local" {
			foundHost = true
		}
		if o.IP.Equal(net.IPv4(192, 168, 4, 31)) && len(o.Services) == 1 {
			s := o.Services[0]
			if s.Type != "_airplay._tcp" || s.Port != 7000 || s.Details["model"] != "AppleT" {
				t.Fatalf("bad service: %+v", s)
			}
			if o.Names[0].Name != "Living Room" {
				t.Fatalf("bad instance name: %+v", o.Names)
			}
			foundInstance = true
		}
	}
	if !foundHost || !foundInstance {
		t.Fatalf("missing observations: %+v", obs)
	}
}

// TestParseMessageRejectsLoops checks that a name pointing at itself is
// refused instead of looping forever.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestParseMessageRejectsLoops(t *testing.T) {
	pkt := make([]byte, 12)
	binary.BigEndian.PutUint16(pkt[6:], 1)
	pkt = append(pkt, 0xc0, 12) // pointer to itself
	if _, err := parseMessage(pkt); err == nil {
		t.Fatal("expected an error for a pointer loop")
	}
	if _, err := parseMessage([]byte{1, 2, 3}); err == nil {
		t.Fatal("expected an error for a short packet")
	}
}

// TestBuildQuery checks a query round-trips through the parser.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestBuildQuery(t *testing.T) {
	q := buildQuery(7, typePTR, servicesMeta, "_ssh._tcp.local")
	if binary.BigEndian.Uint16(q[4:]) != 2 {
		t.Fatal("want 2 questions")
	}
	msg, err := parseMessage(q)
	if err != nil || msg.Response || msg.ID != 7 {
		t.Fatalf("round trip failed: %+v %v", msg, err)
	}
}

// TestParseSSDP checks search answers and NOTIFY messages are read, and
// "byebye" notices are ignored.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestParseSSDP(t *testing.T) {
	ip := net.IPv4(192, 168, 4, 50)
	answer := "HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=1800\r\nLOCATION: http://192.168.4.50:1400/xml/device_description.xml\r\n" +
		"SERVER: Linux UPnP/1.0 Sonos/80.1\r\nST: urn:schemas-upnp-org:device:ZonePlayer:1\r\nUSN: uuid:RINCON_1\r\n\r\n"
	r, ok := parseSSDP([]byte(answer), ip)
	if !ok || r.location != "http://192.168.4.50:1400/xml/device_description.xml" || !strings.Contains(r.st, "ZonePlayer") {
		t.Fatalf("bad parse: %+v", r)
	}
	notify := "NOTIFY * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\nNT: upnp:rootdevice\r\nNTS: ssdp:alive\r\nLOCATION: http://192.168.4.50/d.xml\r\n\r\n"
	if r, ok := parseSSDP([]byte(notify), ip); !ok || r.st != "upnp:rootdevice" {
		t.Fatalf("bad notify parse: %+v", r)
	}
	bye := strings.Replace(notify, "ssdp:alive", "ssdp:byebye", 1)
	if _, ok := parseSSDP([]byte(bye), ip); ok {
		t.Fatal("byebye should be ignored")
	}
	if _, ok := parseSSDP([]byte("M-SEARCH * HTTP/1.1\r\n\r\n"), ip); ok {
		t.Fatal("another device's search should be ignored")
	}
}

// TestDescCacheRefusesOtherHosts checks a device can't make reveille fetch a
// URL on a different host.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestDescCacheRefusesOtherHosts(t *testing.T) {
	c := newDescCache()
	if _, ok := c.get(t.Context(), "http://192.168.4.99/d.xml", net.IPv4(192, 168, 4, 50)); ok {
		t.Fatal("fetch for a different host should be refused")
	}
	if _, ok := c.get(t.Context(), "https://192.168.4.50/d.xml", net.IPv4(192, 168, 4, 50)); ok {
		t.Fatal("non-http scheme should be refused")
	}
}

// TestReadARPTable checks complete entries are read and incomplete ones skipped.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestReadARPTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "arp")
	os.WriteFile(path, []byte(`IP address       HW type     Flags       HW address            Mask     Device
192.168.4.1      0x1         0x2         AA:BB:CC:00:00:01     *        eth0
192.168.4.9      0x1         0x0         00:00:00:00:00:00     *        eth0
192.168.7.20     0x1         0x6         aa:bb:cc:00:00:02     *        eth1
`), 0o600)
	old := arpTablePath
	arpTablePath = path
	defer func() { arpTablePath = old }()

	entries, err := readARPTable()
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].MAC != "aa:bb:cc:00:00:01" || entries[1].Device != "eth1" {
		t.Fatalf("unexpected entries: %+v", entries)
	}
}

// TestOUI checks vendor lookups from a small IEEE-format file.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestOUI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "oui.csv")
	os.WriteFile(path, []byte("Registry,Assignment,Organization Name,Organization Address\nMA-L,A483E7,\"Apple, Inc.\",1 Infinite Loop\n"), 0o600)
	o, err := LoadOUI(path)
	if err != nil {
		t.Fatal(err)
	}
	if o.Vendor("a4:83:e7:12:34:56") != "Apple, Inc." {
		t.Fatalf("got %q", o.Vendor("a4:83:e7:12:34:56"))
	}
	if missing, err := LoadOUI(filepath.Join(t.TempDir(), "none.csv")); err != nil || len(missing) != 0 {
		t.Fatal("a missing file should give an empty table, not an error")
	}
}
