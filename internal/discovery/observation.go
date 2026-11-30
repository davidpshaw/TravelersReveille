// Package discovery finds devices on the local network and records them in
// the store.
//
// Each protocol (ARP, mDNS, SSDP, reverse DNS) produces Observations: what
// it learned about one IP address. The Scanner gathers them, fills in MAC
// addresses from the kernel's ARP table, merges everything known about each
// MAC into one store.Sighting, and saves the lot in one write.
//
// Everything here uses only Go's standard library.
package discovery

import (
	"net"

	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// Observation is what one protocol learned about one IP address.
type Observation struct {
	// IP is the device's IPv4 address. Required.
	IP net.IP
	// MAC is filled by ARP; other protocols leave it empty and the scanner
	// looks it up.
	MAC string
	// Source is the protocol that produced it: "arp", "mdns", "ssdp", "rdns", "self".
	Source string
	// Names and Services are what the protocol reported.
	Names    []store.Name
	Services []store.Service
}
