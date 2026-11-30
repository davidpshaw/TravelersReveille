package discovery

import (
	"encoding/binary"
	"errors"
	"net"
	"strings"
)

// DNS record types used by mDNS discovery.
const (
	typeA   uint16 = 1
	typePTR uint16 = 12
	typeTXT uint16 = 16
	typeSRV uint16 = 33
	typeANY uint16 = 255
)

// classIN is the Internet class. In mDNS the top bit of the class is a flag
// (cache-flush in answers, unicast-response in questions), so it is masked off.
const classIN uint16 = 1

// errShort means a DNS message ended before a field it promised.
var errShort = errors.New("dns: message too short")

// dnsRecord is one resource record from a DNS answer.
type dnsRecord struct {
	Name  []string // owner name as labels, e.g. ["MyMac", "_ssh", "_tcp", "local"]
	Type  uint16
	Class uint16
	// Parsed data, filled according to Type:
	A         net.IP   // typeA
	Target    []string // typePTR (pointed-to name) and typeSRV (host name)
	Port      uint16   // typeSRV
	TXT       []string // typeTXT, each "key=value" string
	ttlExpiry bool     // true when TTL is 0, meaning "this record is going away"
}

// dnsMessage is a parsed DNS message: its flags and every record in the
// answer, authority and additional sections.
type dnsMessage struct {
	ID       uint16
	Response bool
	Records  []dnsRecord
}

// joinName turns labels into a dotted, lower-case name for map keys,
// e.g. ["_ssh", "_tcp", "local"] becomes "_ssh._tcp.local".
//
// Parameters:
//   - labels: the name's labels.
//
// Returns:
//   - string: the dotted name in lower case.
func joinName(labels []string) string {
	return strings.ToLower(strings.Join(labels, "."))
}

// buildQuery makes a DNS query message asking each question for the given
// record type.
//
// Parameters:
//   - id: the message ID; mDNS uses 0 for multicast queries.
//   - qtype: the record type to ask for (e.g. typePTR).
//   - names: the dotted names to ask about, e.g. "_services._dns-sd._udp.local".
//
// Returns:
//   - []byte: the encoded query, ready to send.
func buildQuery(id uint16, qtype uint16, names ...string) []byte {
	b := make([]byte, 12, 512)
	binary.BigEndian.PutUint16(b[0:], id)
	binary.BigEndian.PutUint16(b[4:], uint16(len(names)))
	for _, n := range names {
		for _, label := range strings.Split(strings.TrimSuffix(n, "."), ".") {
			if len(label) > 63 {
				label = label[:63]
			}
			b = append(b, byte(len(label)))
			b = append(b, label...)
		}
		b = append(b, 0)
		b = binary.BigEndian.AppendUint16(b, qtype)
		b = binary.BigEndian.AppendUint16(b, classIN)
	}
	return b
}

// parseMessage decodes a DNS message. Questions are skipped; answer,
// authority and additional records are all returned together, since mDNS
// responders spread useful records across all three.
//
// Parameters:
//   - b: the raw packet.
//
// Returns:
//   - dnsMessage: the decoded message.
//   - error: non-nil if the packet is malformed.
func parseMessage(b []byte) (dnsMessage, error) {
	var m dnsMessage
	if len(b) < 12 {
		return m, errShort
	}
	m.ID = binary.BigEndian.Uint16(b[0:])
	m.Response = binary.BigEndian.Uint16(b[2:])&0x8000 != 0
	qd := int(binary.BigEndian.Uint16(b[4:]))
	rrs := int(binary.BigEndian.Uint16(b[6:])) + int(binary.BigEndian.Uint16(b[8:])) + int(binary.BigEndian.Uint16(b[10:]))

	off := 12
	for range qd {
		_, next, err := readName(b, off)
		if err != nil {
			return m, err
		}
		off = next + 4 // type + class
		if off > len(b) {
			return m, errShort
		}
	}
	for range rrs {
		rr, next, err := readRecord(b, off)
		if err != nil {
			return m, err
		}
		off = next
		m.Records = append(m.Records, rr)
	}
	return m, nil
}

// readRecord decodes one resource record starting at off.
//
// Parameters:
//   - b: the whole message (needed for name compression pointers).
//   - off: where the record starts.
//
// Returns:
//   - dnsRecord: the decoded record.
//   - int: the offset just after the record.
//   - error: non-nil if the record is malformed.
func readRecord(b []byte, off int) (dnsRecord, int, error) {
	var rr dnsRecord
	name, off, err := readName(b, off)
	if err != nil {
		return rr, 0, err
	}
	if off+10 > len(b) {
		return rr, 0, errShort
	}
	rr.Name = name
	rr.Type = binary.BigEndian.Uint16(b[off:])
	rr.Class = binary.BigEndian.Uint16(b[off+2:]) & 0x7fff
	rr.ttlExpiry = binary.BigEndian.Uint32(b[off+4:]) == 0
	rdlen := int(binary.BigEndian.Uint16(b[off+8:]))
	start := off + 10
	end := start + rdlen
	if end > len(b) {
		return rr, 0, errShort
	}

	switch rr.Type {
	case typeA:
		if rdlen == 4 {
			rr.A = net.IPv4(b[start], b[start+1], b[start+2], b[start+3]).To4()
		}
	case typePTR:
		rr.Target, _, err = readName(b, start)
	case typeSRV:
		if rdlen >= 7 {
			rr.Port = binary.BigEndian.Uint16(b[start+4:])
			rr.Target, _, err = readName(b, start+6)
		}
	case typeTXT:
		for p := start; p < end; {
			l := int(b[p])
			p++
			if p+l > end {
				break
			}
			if l > 0 {
				rr.TXT = append(rr.TXT, string(b[p:p+l]))
			}
			p += l
		}
	}
	return rr, end, err
}

// readName decodes a possibly-compressed domain name.
//
// DNS compresses names by replacing a repeated suffix with a 2-byte pointer
// to where it appeared earlier. A hop limit stops malicious pointer loops.
//
// Parameters:
//   - b: the whole message.
//   - off: where the name starts.
//
// Returns:
//   - []string: the name's labels.
//   - int: the offset just after the name in the original position.
//   - error: non-nil if the name is malformed or loops.
func readName(b []byte, off int) ([]string, int, error) {
	var labels []string
	end := -1
	for hops := 0; ; hops++ {
		if hops > 64 || off >= len(b) {
			return nil, 0, errShort
		}
		l := int(b[off])
		switch {
		case l == 0:
			if end < 0 {
				end = off + 1
			}
			return labels, end, nil
		case l&0xc0 == 0xc0:
			if off+1 >= len(b) {
				return nil, 0, errShort
			}
			if end < 0 {
				end = off + 2
			}
			off = int(binary.BigEndian.Uint16(b[off:]) & 0x3fff)
		case l&0xc0 != 0:
			return nil, 0, errors.New("dns: unsupported label type")
		default:
			if off+1+l > len(b) {
				return nil, 0, errShort
			}
			labels = append(labels, string(b[off+1:off+1+l]))
			off += 1 + l
		}
	}
}
