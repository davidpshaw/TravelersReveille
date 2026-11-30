// Package wol sends Wake-on-LAN "magic packets" and optionally checks that
// the device actually woke up.
package wol

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/events"
	"github.com/davidpshaw/TravelersReveille/internal/icmp"
	"github.com/davidpshaw/TravelersReveille/internal/netinfo"
	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// How a wake is sent and verified.
const (
	sendRepeats    = 3                      // packets per wake; UDP has no delivery guarantee
	repeatGap      = 100 * time.Millisecond // pause between repeats
	verifyEvery    = 5 * time.Second        // how often to check if the device is up
	verifyFor      = 3 * time.Minute        // give up after this long
	defaultWOLPort = 9
)

// ParseMAC reads a MAC address written with colons, dashes or no separators.
//
// Parameters:
//   - s: e.g. "AA:BB:CC:DD:EE:FF", "aa-bb-cc-dd-ee-ff" or "aabbccddeeff".
//
// Returns:
//   - net.HardwareAddr: the 6-byte address.
//   - error: non-nil if s is not a 6-byte MAC address.
func ParseMAC(s string) (net.HardwareAddr, error) {
	s = strings.TrimSpace(s)
	if len(s) == 12 && !strings.ContainsAny(s, ":-.") {
		var b strings.Builder
		for i := 0; i < 12; i += 2 {
			if i > 0 {
				b.WriteByte(':')
			}
			b.WriteString(s[i : i+2])
		}
		s = b.String()
	}
	hw, err := net.ParseMAC(s)
	if err != nil {
		return nil, fmt.Errorf("invalid MAC %q: %w", s, err)
	}
	if len(hw) != 6 {
		return nil, fmt.Errorf("invalid MAC %q: must be 6 bytes", s)
	}
	return hw, nil
}

// BuildMagicPacket creates the Wake-on-LAN "magic packet" for one device.
//
// The packet is 6 bytes of 0xFF followed by the device's MAC address repeated
// 16 times (102 bytes). A network card with Wake-on-LAN enabled powers the
// machine on when it sees this pattern, even while the computer is asleep or
// off. Some cards also require a 6-byte "SecureOn" password appended.
//
// Parameters:
//   - mac: the target device's 6-byte hardware address.
//   - secureOn: the optional SecureOn password (6 bytes), or nil.
//
// Returns:
//   - []byte: the packet (102 bytes, or 108 with a password).
//   - error: non-nil if mac or secureOn is not exactly 6 bytes.
func BuildMagicPacket(mac net.HardwareAddr, secureOn []byte) ([]byte, error) {
	if len(mac) != 6 {
		return nil, errors.New("MAC address must be 6 bytes")
	}
	if secureOn != nil && len(secureOn) != 6 {
		return nil, errors.New("SecureOn password must be 6 bytes")
	}
	packet := bytes.Repeat([]byte{0xFF}, 6)
	for range 16 {
		packet = append(packet, mac...)
	}
	return append(packet, secureOn...), nil
}

// Request says what to wake and how.
type Request struct {
	// DeviceID wakes a known device. Leave 0 to wake by MAC.
	DeviceID int64
	// MAC wakes a device by address when DeviceID is 0.
	MAC string
	// Trigger is recorded in the history: "manual", "schedule" or "api".
	Trigger string
	// Verify pings the device afterwards to see if it came up.
	Verify bool
}

// Waker sends wake packets and tracks whether they worked.
type Waker struct {
	store  *store.Store
	ifaces []netinfo.Interface
	pinger *icmp.Pinger
	hub    *events.Hub
	log    *slog.Logger
	ctx    context.Context // background work (verification) stops when this ends
}

// NewWaker creates a Waker.
//
// Parameters:
//   - ctx: verification goroutines stop when this is cancelled.
//   - st: the store, for device details and the wake history.
//   - ifaces: the host interfaces packets can go out of.
//   - pinger: used to check whether a device came up.
//   - hub: where to publish wake results.
//   - log: where to log.
//
// Returns:
//   - *Waker: ready to use.
func NewWaker(ctx context.Context, st *store.Store, ifaces []netinfo.Interface, pinger *icmp.Pinger, hub *events.Hub, log *slog.Logger) *Waker {
	return &Waker{store: st, ifaces: ifaces, pinger: pinger, hub: hub, log: log, ctx: ctx}
}

// target is where one wake packet goes.
type target struct {
	from net.IP       // host address to send from (nil = let the OS choose)
	to   *net.UDPAddr // broadcast address and port
}

// Wake sends the magic packet for a device and records it in the history.
// If verification is asked for and the device's IP is known, a background
// check then pings it every 5 seconds for up to 3 minutes.
//
// Parameters:
//   - ctx: cancels the send.
//   - req: what to wake.
//
// Returns:
//   - store.WakeEntry: the history entry (Result is "sent" or "waiting").
//   - error: non-nil if the device doesn't exist, the MAC is invalid, or
//     no packet could be sent.
func (w *Waker) Wake(ctx context.Context, req Request) (store.WakeEntry, error) {
	var dev store.Device
	var err error
	if req.DeviceID != 0 {
		dev, err = w.store.GetDevice(ctx, req.DeviceID)
		if err != nil {
			return store.WakeEntry{}, err
		}
	} else {
		hw, err := ParseMAC(req.MAC)
		if err != nil {
			return store.WakeEntry{}, err
		}
		dev.MAC = hw.String()
		if known, err := w.store.DeviceByMAC(ctx, dev.MAC); err == nil {
			dev = known
		}
	}

	hw, err := ParseMAC(dev.MAC)
	if err != nil {
		return store.WakeEntry{}, err
	}
	var secureOn []byte
	if dev.WOL.SecureOn != "" {
		if secureOn, err = ParseMAC(dev.WOL.SecureOn); err != nil {
			return store.WakeEntry{}, fmt.Errorf("SecureOn password: %w", err)
		}
	}
	packet, err := BuildMagicPacket(hw, secureOn)
	if err != nil {
		return store.WakeEntry{}, err
	}

	targets, err := w.targets(dev)
	if err != nil {
		return store.WakeEntry{}, err
	}
	if err := send(ctx, packet, targets); err != nil {
		return store.WakeEntry{}, err
	}

	verify := req.Verify && dev.IP != ""
	result := "sent"
	if verify {
		result = "waiting"
	}
	trigger := req.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	id, err := w.store.LogWake(ctx, dev.ID, dev.MAC, trigger, result)
	if err != nil {
		return store.WakeEntry{}, err
	}
	entry := store.WakeEntry{ID: id, DeviceID: dev.ID, MAC: dev.MAC, Trigger: trigger, SentAt: time.Now().UTC(), Result: result}
	w.log.Info("wake sent", "mac", dev.MAC, "device", dev.ID, "trigger", trigger, "targets", len(targets))
	w.hub.Publish("wake", entry)

	if verify {
		go w.verify(entry, dev)
	}
	return entry, nil
}

// targets works out where to send the packet for a device.
//
// A per-device broadcast address wins. Otherwise the packet goes to the
// broadcast address of the subnet the device was last seen on. A device on
// no known subnet (e.g. woken by raw MAC) gets a packet on every interface.
//
// Parameters:
//   - dev: the device.
//
// Returns:
//   - []target: one or more destinations.
//   - error: non-nil if a custom broadcast address is invalid.
func (w *Waker) targets(dev store.Device) ([]target, error) {
	port := dev.WOL.Port
	if port <= 0 || port > 65535 {
		port = defaultWOLPort
	}
	if dev.WOL.Broadcast != "" {
		ip := net.ParseIP(dev.WOL.Broadcast).To4()
		if ip == nil {
			return nil, fmt.Errorf("invalid broadcast address %q", dev.WOL.Broadcast)
		}
		t := target{to: &net.UDPAddr{IP: ip, Port: port}}
		if ifc, ok := netinfo.ForIP(w.ifaces, ip); ok {
			t.from = ifc.IP
		}
		return []target{t}, nil
	}
	if ip := net.ParseIP(dev.IP); ip != nil {
		if ifc, ok := netinfo.ForIP(w.ifaces, ip); ok {
			return []target{{from: ifc.IP, to: &net.UDPAddr{IP: ifc.Broadcast, Port: port}}}, nil
		}
	}
	var out []target
	for _, ifc := range w.ifaces {
		out = append(out, target{from: ifc.IP, to: &net.UDPAddr{IP: ifc.Broadcast, Port: port}})
	}
	return out, nil
}

// send writes the packet to every target, sendRepeats times each.
//
// Parameters:
//   - ctx: cancels the repeats.
//   - packet: the magic packet.
//   - targets: where to send it.
//
// Returns:
//   - error: non-nil only if no packet could be sent at all.
func send(ctx context.Context, packet []byte, targets []target) error {
	var lastErr error
	sent := 0
	for _, t := range targets {
		conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: t.from})
		if err != nil {
			lastErr = err
			continue
		}
		for i := range sendRepeats {
			if _, err := conn.WriteToUDP(packet, t.to); err != nil {
				lastErr = err
			} else {
				sent++
			}
			if i < sendRepeats-1 {
				select {
				case <-ctx.Done():
				case <-time.After(repeatGap):
				}
			}
		}
		conn.Close()
	}
	if sent == 0 {
		return fmt.Errorf("could not send wake packet: %w", lastErr)
	}
	return nil
}

// verify checks every few seconds whether a woken device has come up and
// records the outcome. When it comes up, the device is also marked online
// straight away instead of waiting for the next scan.
//
// Parameters:
//   - entry: the history entry to update.
//   - dev: the device that was woken (its last IP is pinged).
//
// Returns: nothing.
func (w *Waker) verify(entry store.WakeEntry, dev store.Device) {
	ctx, cancel := context.WithTimeout(w.ctx, verifyFor)
	defer cancel()
	ip := net.ParseIP(dev.IP)
	t := time.NewTicker(verifyEvery)
	defer t.Stop()
	for {
		if w.pinger.Alive(ctx, ip) {
			now := time.Now().UTC()
			entry.CameOnlineAt, entry.Result = now, "online"
			if err := w.store.FinishWake(w.ctx, entry.ID, now, "online"); err != nil {
				w.log.Warn("recording wake result failed", "err", err)
			}
			if ifc, ok := netinfo.ForIP(w.ifaces, ip); ok {
				_, _ = w.store.ApplySightings(w.ctx, []store.Sighting{{MAC: dev.MAC, IP: dev.IP, Subnet: ifc.CIDR(), Interface: ifc.Name, At: now}})
				w.hub.Publish("devices", map[string]any{"changed": []int64{dev.ID}})
			}
			w.hub.Publish("wake", entry)
			return
		}
		select {
		case <-ctx.Done():
			if w.ctx.Err() == nil {
				entry.Result = "no response"
				if err := w.store.FinishWake(w.ctx, entry.ID, time.Time{}, "no response"); err != nil {
					w.log.Warn("recording wake result failed", "err", err)
				}
				w.hub.Publish("wake", entry)
			}
			return
		case <-t.C:
		}
	}
}
