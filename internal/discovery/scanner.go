package discovery

import (
	"context"
	"log/slog"
	"net"
	"os"
	"sync"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/events"
	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// Listening windows for each protocol during a scan. All protocols run at
// the same time, so a scan takes about as long as the slowest one.
const (
	arpGap      = 4 * time.Millisecond // pause between ARP probes
	mdnsWindow  = 4 * time.Second
	ssdpWindow  = (ssdpMX + 2) * time.Second
	scanTimeout = 60 * time.Second // hard limit for one whole scan
	passiveTick = 3 * time.Second  // how often passive sightings are saved
)

// Status describes the most recent scan, for the UI.
type Status struct {
	Running   bool      `json:"running"`
	LastStart time.Time `json:"last_start"`
	LastEnd   time.Time `json:"last_end"`
	LastFound int       `json:"last_found"`
	LastError string    `json:"last_error"`
	NextScan  time.Time `json:"next_scan"`
}

// Scanner runs scans on a timer or on demand, keeps the passive listeners
// going, and saves everything it learns.
type Scanner struct {
	store  *store.Store
	ifaces []netinfo.Interface
	oui    OUI
	hub    *events.Hub
	log    *slog.Logger
	descs  *descCache

	trigger chan struct{}
	passive chan Observation

	mu     sync.Mutex
	status Status
}

// NewScanner creates a scanner. Call Run to start it.
//
// Parameters:
//   - st: where to save devices.
//   - ifaces: the interfaces to scan.
//   - oui: the MAC-vendor table (may be empty).
//   - hub: where to publish live updates.
//   - log: where to log.
//
// Returns:
//   - *Scanner: ready to Run.
func NewScanner(st *store.Store, ifaces []netinfo.Interface, oui OUI, hub *events.Hub, log *slog.Logger) *Scanner {
	return &Scanner{
		store: st, ifaces: ifaces, oui: oui, hub: hub, log: log,
		descs:   newDescCache(),
		trigger: make(chan struct{}, 1),
		passive: make(chan Observation, 512),
	}
}

// Run scans immediately, then again every scan interval (read from the
// settings each time, so changes apply without a restart) or whenever
// TriggerScan is called. It also runs the passive listeners. It returns when
// ctx is cancelled.
//
// Parameters:
//   - ctx: stops everything when cancelled.
//
// Returns: nothing.
func (s *Scanner) Run(ctx context.Context) {
	for _, ifc := range s.ifaces {
		go s.keepListening(ctx, "mDNS", ifc, func() error { return listenMDNS(ctx, ifc, s.passive) })
		go s.keepListening(ctx, "SSDP", ifc, func() error { return listenSSDP(ctx, ifc, s.descs, s.passive) })
	}
	go s.passiveLoop(ctx)

	for {
		s.scan(ctx)

		interval := 15 * time.Minute
		if st, err := s.store.GetSettings(ctx); err == nil {
			interval = time.Duration(st.ScanIntervalMinutes) * time.Minute
		}
		s.mu.Lock()
		s.status.NextScan = time.Now().Add(interval)
		s.mu.Unlock()

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		case <-s.trigger:
			timer.Stop()
		}
	}
}

// TriggerScan asks Run to start a scan now.
//
// Parameters: none.
//
// Returns:
//   - bool: false if a scan is already running or already requested.
func (s *Scanner) TriggerScan() bool {
	if s.Status().Running {
		return false
	}
	select {
	case s.trigger <- struct{}{}:
		return true
	default:
		return false
	}
}

// Status returns a copy of the current scan status.
//
// Parameters: none.
//
// Returns:
//   - Status: the latest scan's details.
func (s *Scanner) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Interfaces returns the interfaces this scanner covers.
//
// Parameters: none.
//
// Returns:
//   - []netinfo.Interface: the interfaces.
func (s *Scanner) Interfaces() []netinfo.Interface {
	return s.ifaces
}

// keepListening runs a passive listener and restarts it a minute after it
// fails, logging the first failure (later ones are usually the same).
//
// Parameters:
//   - ctx: stops the loop when cancelled.
//   - proto: the protocol name, for logging.
//   - ifc: the interface, for logging.
//   - listen: starts the listener and blocks until it ends.
//
// Returns: nothing.
func (s *Scanner) keepListening(ctx context.Context, proto string, ifc netinfo.Interface, listen func() error) {
	warned := false
	for ctx.Err() == nil {
		if err := listen(); err != nil && !warned {
			s.log.Warn("passive listener unavailable; scans still work", "protocol", proto, "interface", ifc.Name, "err", err)
			warned = true
		}
		sleepCtx(ctx, time.Minute)
	}
}

// setStatus updates the status under the lock and publishes it.
//
// Parameters:
//   - change: edits the status in place.
//
// Returns: nothing.
func (s *Scanner) setStatus(change func(*Status)) {
	s.mu.Lock()
	change(&s.status)
	st := s.status
	s.mu.Unlock()
	s.hub.Publish("scan", st)
}

// scan runs one full scan: every enabled protocol on every interface in
// parallel, then reverse DNS, then one save, then marks devices that didn't
// answer as offline.
//
// Parameters:
//   - parent: cancels the scan.
//
// Returns: nothing; results go to the store and the status.
func (s *Scanner) scan(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, scanTimeout)
	defer cancel()

	settings, err := s.store.GetSettings(ctx)
	if err != nil {
		settings = store.DefaultSettings()
	}
	start := time.Now().Truncate(time.Second)
	s.setStatus(func(st *Status) { st.Running, st.LastStart, st.LastError = true, start, "" })

	var mu sync.Mutex
	var obs []Observation
	var errs []string
	collect := func(name string, o []Observation, err error) {
		mu.Lock()
		defer mu.Unlock()
		obs = append(obs, o...)
		if err != nil {
			errs = append(errs, name+": "+err.Error())
		}
	}

	var wg sync.WaitGroup
	for _, ifc := range s.ifaces {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o, err := arpSweep(ctx, ifc, arpGap)
			collect("arp "+ifc.Name, o, err)
		}()
		if settings.MDNS {
			wg.Add(1)
			go func() {
				defer wg.Done()
				o, err := mdnsScan(ctx, ifc, mdnsWindow)
				collect("mdns "+ifc.Name, o, err)
			}()
		}
		if settings.SSDP {
			wg.Add(1)
			go func() {
				defer wg.Done()
				o, err := ssdpScan(ctx, ifc, ssdpWindow, s.descs)
				collect("ssdp "+ifc.Name, o, err)
			}()
		}
	}
	wg.Wait()
	for _, ifc := range s.ifaces {
		obs = append(obs, s.selfObservation(ifc))
	}

	if settings.RDNS {
		seen := map[string]bool{}
		var ips []net.IP
		for _, o := range obs {
			if k := o.IP.String(); !seen[k] {
				seen[k] = true
				ips = append(ips, o.IP)
			}
		}
		obs = append(obs, reverseDNS(ctx, ips)...)
	}

	sightings := s.merge(ctx, obs)
	changed, err := s.store.ApplySightings(parent, sightings)
	if err != nil {
		errs = append(errs, "saving: "+err.Error())
	}
	var subnets []string
	for _, ifc := range s.ifaces {
		subnets = append(subnets, ifc.CIDR())
	}
	offline, err := s.store.MarkOffline(parent, subnets, start)
	if err != nil {
		errs = append(errs, "marking offline: "+err.Error())
	}

	for _, e := range errs {
		s.log.Warn("scan problem", "detail", e)
	}
	s.log.Info("scan finished", "devices", len(sightings), "changed", len(changed), "went_offline", len(offline), "took", time.Since(start).Round(time.Millisecond))
	s.setStatus(func(st *Status) {
		st.Running, st.LastEnd, st.LastFound = false, time.Now(), len(sightings)
		if len(errs) > 0 {
			st.LastError = errs[0]
		}
	})
	if len(changed) > 0 || len(offline) > 0 {
		s.hub.Publish("devices", map[string]any{"changed": changed, "offline": offline})
	}
}

// selfObservation describes the host itself, which never appears in its
// own ARP table.
//
// Parameters:
//   - ifc: the host interface.
//
// Returns:
//   - Observation: the host's IP, MAC and hostname on that interface.
func (s *Scanner) selfObservation(ifc netinfo.Interface) Observation {
	ob := Observation{IP: ifc.IP, MAC: ifc.MAC.String(), Source: "self"}
	if h, err := os.Hostname(); err == nil {
		ob.Names = []store.Name{{Source: "self", Name: h}}
	}
	return ob
}

// merge fills in missing MAC addresses and combines all observations for
// the same MAC into one sighting.
//
// Protocols other than ARP only know the IP address. Their MAC comes from
// the kernel's ARP table; for any IP not yet in the table, one probe is sent
// to put it there. Observations whose IP is not on a scanned subnet, or
// whose MAC still can't be found, are dropped.
//
// Parameters:
//   - ctx: cancels the extra probes.
//   - obs: everything the protocols reported.
//
// Returns:
//   - []store.Sighting: one per device.
func (s *Scanner) merge(ctx context.Context, obs []Observation) []store.Sighting {
	table := arpLookup()

	missing := map[string][]net.IP{} // interface name -> IPs needing a MAC
	for _, o := range obs {
		ifc, ok := netinfo.ForIP(s.ifaces, o.IP)
		if ok && o.MAC == "" && table[o.IP.String()] == "" && !o.IP.Equal(ifc.IP) {
			missing[ifc.Name] = append(missing[ifc.Name], o.IP)
		}
	}
	if len(missing) > 0 {
		for _, ifc := range s.ifaces {
			if ips := missing[ifc.Name]; len(ips) > 0 {
				_ = arpProbe(ctx, ifc, ips, time.Millisecond)
			}
		}
		sleepCtx(ctx, 800*time.Millisecond)
		table = arpLookup()
	}

	now := time.Now()
	byMAC := map[string]*store.Sighting{}
	var order []string
	for _, o := range obs {
		ifc, ok := netinfo.ForIP(s.ifaces, o.IP)
		if !ok {
			continue
		}
		mac := o.MAC
		if mac == "" && o.IP.Equal(ifc.IP) {
			mac = ifc.MAC.String() // the host itself, e.g. its own Bonjour name
		}
		if mac == "" {
			mac = table[o.IP.String()]
		}
		if mac == "" {
			continue
		}
		sg, ok := byMAC[mac]
		if !ok {
			hw, _ := net.ParseMAC(mac)
			sg = &store.Sighting{
				MAC: mac, IP: o.IP.String(), Subnet: ifc.CIDR(), Interface: ifc.Name,
				Vendor: s.oui.Vendor(mac), Randomized: netinfo.IsRandomizedMAC(hw), At: now,
			}
			byMAC[mac] = sg
			order = append(order, mac)
		}
		if o.Source == "arp" || o.Source == "self" {
			sg.IP = o.IP.String() // ARP's view of the current IP wins
		}
		sg.Names = append(sg.Names, o.Names...)
		sg.Services = append(sg.Services, o.Services...)
	}

	out := make([]store.Sighting, 0, len(order))
	for _, mac := range order {
		out = append(out, *byMAC[mac])
	}
	return out
}

// passiveLoop saves what the passive listeners hear, in batches every few
// seconds so a chatty network doesn't cause a write per packet.
//
// Parameters:
//   - ctx: stops the loop when cancelled.
//
// Returns: nothing.
func (s *Scanner) passiveLoop(ctx context.Context) {
	t := time.NewTicker(passiveTick)
	defer t.Stop()
	var buf []Observation
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-s.passive:
			buf = append(buf, o)
		case <-t.C:
			if len(buf) == 0 {
				continue
			}
			sightings := s.merge(ctx, buf)
			buf = buf[:0]
			changed, err := s.store.ApplySightings(ctx, sightings)
			if err != nil {
				s.log.Warn("saving passive sightings failed", "err", err)
				continue
			}
			if len(changed) > 0 {
				s.hub.Publish("devices", map[string]any{"changed": changed})
			}
		}
	}
}
