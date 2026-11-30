package discovery

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// ssdpGroup is the multicast address and port that SSDP (UPnP) uses.
var ssdpGroup = &net.UDPAddr{IP: net.IPv4(239, 255, 255, 250), Port: 1900}

// ssdpMX is how many seconds devices may wait before answering a search.
// Each device picks a random delay up to this, so the listening window must
// be longer than MX or late answers are lost.
const ssdpMX = 3

// ssdpReply is the useful part of one SSDP search answer or NOTIFY message.
type ssdpReply struct {
	ip       net.IP
	location string // URL of the device's XML description
	server   string // e.g. "Linux/3.14 UPnP/1.0 Sonos/80.1"
	st       string // service or device type advertised
}

// buildMSearch makes an SSDP search request.
//
// Parameters:
//   - st: the "search target", e.g. "ssdp:all" or "upnp:rootdevice".
//
// Returns:
//   - []byte: the request, ready to send to the SSDP group.
func buildMSearch(st string) []byte {
	return []byte("M-SEARCH * HTTP/1.1\r\n" +
		"HOST: 239.255.255.250:1900\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: " + strconv.Itoa(ssdpMX) + "\r\n" +
		"ST: " + st + "\r\n" +
		"USER-AGENT: reveille/1 UPnP/1.1\r\n\r\n")
}

// parseSSDP reads an SSDP message (a search answer or a NOTIFY).
// Both look like HTTP headers, so the headers are parsed the same way.
//
// Parameters:
//   - b: the raw packet.
//   - ip: the sender's address.
//
// Returns:
//   - ssdpReply: the useful headers.
//   - bool: false if the packet isn't SSDP, or is a "byebye" notice.
func parseSSDP(b []byte, ip net.IP) (ssdpReply, bool) {
	r := bufio.NewReader(bytes.NewReader(b))
	first, err := r.ReadString('\n')
	if err != nil {
		return ssdpReply{}, false
	}
	first = strings.ToUpper(first)
	if !strings.HasPrefix(first, "HTTP/1.1 200") && !strings.HasPrefix(first, "NOTIFY") {
		return ssdpReply{}, false
	}
	h := http.Header{}
	for {
		line, err := r.ReadString('\n')
		line = strings.TrimSpace(line)
		if k, v, ok := strings.Cut(line, ":"); ok {
			h.Add(strings.TrimSpace(k), strings.TrimSpace(v))
		}
		if err != nil || line == "" {
			break
		}
	}
	if strings.EqualFold(h.Get("NTS"), "ssdp:byebye") {
		return ssdpReply{}, false
	}
	st := h.Get("ST")
	if st == "" {
		st = h.Get("NT")
	}
	return ssdpReply{ip: ip, location: h.Get("LOCATION"), server: h.Get("SERVER"), st: st}, true
}

// upnpDescription is the part of a UPnP device description XML we use.
type upnpDescription struct {
	Device struct {
		DeviceType   string `xml:"deviceType"`
		FriendlyName string `xml:"friendlyName"`
		Manufacturer string `xml:"manufacturer"`
		ModelName    string `xml:"modelName"`
		ModelNumber  string `xml:"modelNumber"`
	} `xml:"device"`
}

// descCache remembers fetched descriptions for an hour, so repeated scans
// and NOTIFY messages don't fetch the same XML again and again.
type descCache struct {
	mu      sync.Mutex
	entries map[string]descEntry
	client  *http.Client
}

// descEntry is one cached description and when it was fetched.
type descEntry struct {
	desc    upnpDescription
	ok      bool
	fetched time.Time
}

// newDescCache creates an empty cache with a short-timeout HTTP client.
//
// Parameters: none.
//
// Returns:
//   - *descCache: ready to use.
func newDescCache() *descCache {
	return &descCache{
		entries: map[string]descEntry{},
		client: &http.Client{
			Timeout: 3 * time.Second,
			// Never follow redirects: a description must come from the device itself.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// get returns the description at location, fetching it if not cached.
//
// Only plain-HTTP URLs on the device's own IP address are fetched, so a
// device can't make reveille request arbitrary other hosts.
//
// Parameters:
//   - ctx: cancels the fetch.
//   - location: the URL from the SSDP message.
//   - ip: the device's address, which the URL must point at.
//
// Returns:
//   - upnpDescription: the parsed description.
//   - bool: false if it couldn't be fetched or parsed.
func (c *descCache) get(ctx context.Context, location string, ip net.IP) (upnpDescription, bool) {
	u, err := url.Parse(location)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).Equal(ip) {
		return upnpDescription{}, false
	}
	c.mu.Lock()
	e, hit := c.entries[location]
	c.mu.Unlock()
	if hit && time.Since(e.fetched) < time.Hour {
		return e.desc, e.ok
	}

	var d upnpDescription
	ok := false
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err == nil {
		if resp, err := c.client.Do(req); err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
			resp.Body.Close()
			ok = resp.StatusCode == http.StatusOK && xml.Unmarshal(body, &d) == nil
		}
	}
	c.mu.Lock()
	c.entries[location] = descEntry{desc: d, ok: ok, fetched: time.Now()}
	c.mu.Unlock()
	return d, ok
}

// toObservation turns an SSDP message into an Observation, fetching the
// device's description for its friendly name and model.
//
// Parameters:
//   - ctx: cancels the description fetch.
//   - r: the parsed SSDP message.
//
// Returns:
//   - Observation: the device's IP, its friendly name and a service entry.
func (c *descCache) toObservation(ctx context.Context, r ssdpReply) Observation {
	ob := Observation{IP: r.ip, Source: "ssdp"}
	details := map[string]string{}
	if r.server != "" {
		details["server"] = r.server
	}
	svcType := r.st
	port := 0
	if u, err := url.Parse(r.location); err == nil {
		port, _ = strconv.Atoi(u.Port())
	}
	if d, ok := c.get(ctx, r.location, r.ip); ok {
		if d.Device.FriendlyName != "" {
			ob.Names = []store.Name{{Source: "ssdp", Name: d.Device.FriendlyName}}
		}
		if d.Device.DeviceType != "" {
			svcType = d.Device.DeviceType
		}
		for k, v := range map[string]string{"manufacturer": d.Device.Manufacturer, "model": d.Device.ModelName, "model_number": d.Device.ModelNumber} {
			if v != "" {
				details[k] = v
			}
		}
	}
	if svcType != "" {
		ob.Services = []store.Service{{Protocol: "ssdp", Type: svcType, Port: port, Details: details}}
	}
	return ob
}

// ssdpScan sends SSDP searches on one interface and collects the answers.
//
// Parameters:
//   - ctx: stops the scan early if cancelled.
//   - ifc: the interface to search through.
//   - window: how long to listen; must be longer than ssdpMX seconds.
//   - cache: the description cache.
//
// Returns:
//   - []Observation: one per answering device (and per advertised type).
//   - error: non-nil if the socket can't be opened.
func ssdpScan(ctx context.Context, ifc netinfo.Interface, window time.Duration, cache *descCache) ([]Observation, error) {
	conn, err := multicastSender(ifc, 4)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	for _, st := range []string{"ssdp:all", "upnp:rootdevice"} {
		_, _ = conn.WriteToUDP(buildMSearch(st), ssdpGroup)
	}
	resentAt := time.Now().Add(time.Second)
	resent := false

	// Keep one reply per location: a device answers once per service it offers.
	replies := map[string]ssdpReply{}
	deadline := time.Now().Add(window)
	buf := make([]byte, 4096)
	for time.Now().Before(deadline) && ctx.Err() == nil {
		if !resent && time.Now().After(resentAt) {
			_, _ = conn.WriteToUDP(buildMSearch("ssdp:all"), ssdpGroup)
			resent = true
		}
		_ = conn.SetReadDeadline(time.Now().Add(250 * time.Millisecond))
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		r, ok := parseSSDP(buf[:n], src.IP.To4())
		if !ok {
			continue
		}
		key := r.location
		if key == "" {
			key = r.ip.String() + "|" + r.st
		}
		if old, seen := replies[key]; !seen || strings.HasPrefix(r.st, "urn:") && !strings.HasPrefix(old.st, "urn:") {
			replies[key] = r
		}
	}

	var out []Observation
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, r := range replies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ob := cache.toObservation(ctx, r)
			mu.Lock()
			out = append(out, ob)
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out, nil
}

// listenSSDP watches for SSDP "alive" announcements on one interface until
// ctx is cancelled, sending what it learns to out.
//
// Parameters:
//   - ctx: stops the listener when cancelled.
//   - ifc: the interface to listen on.
//   - cache: the description cache.
//   - out: where to send observations.
//
// Returns:
//   - error: non-nil if the listener can't start.
func listenSSDP(ctx context.Context, ifc netinfo.Interface, cache *descCache, out chan<- Observation) error {
	nif, err := net.InterfaceByIndex(ifc.Index)
	if err != nil {
		return err
	}
	conn, err := net.ListenMulticastUDP("udp4", nif, ssdpGroup)
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		conn.Close()
	}()
	// Devices repeat their announcements every few minutes; only pass each
	// location on once per 10 minutes to keep database writes low.
	lastSent := map[string]time.Time{}
	buf := make([]byte, 4096)
	for {
		n, src, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		if !ifc.Net.Contains(src.IP) {
			continue
		}
		r, ok := parseSSDP(buf[:n], src.IP.To4())
		if !ok || r.location == "" {
			continue
		}
		if t, ok := lastSent[r.location]; ok && time.Since(t) < 10*time.Minute {
			continue
		}
		lastSent[r.location] = time.Now()
		select {
		case out <- cache.toObservation(ctx, r):
		case <-ctx.Done():
			return nil
		}
	}
}
