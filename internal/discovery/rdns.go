package discovery

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/davidpshaw/TravelersReveille/internal/store"
)

// rdnsTimeout limits each reverse-DNS lookup.
const rdnsTimeout = 2 * time.Second

// rdnsWorkers is how many lookups run at once.
const rdnsWorkers = 16

// reverseDNS looks up a hostname for each IP using the system resolver
// (your router, Pi-hole, etc.).
//
// Parameters:
//   - ctx: stops the lookups if cancelled.
//   - ips: the addresses to look up.
//
// Returns:
//   - []Observation: one per address that has a name.
func reverseDNS(ctx context.Context, ips []net.IP) []Observation {
	jobs := make(chan net.IP)
	var mu sync.Mutex
	var out []Observation
	var wg sync.WaitGroup
	for range rdnsWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ip := range jobs {
				if name := lookupName(ctx, ip); name != "" {
					mu.Lock()
					out = append(out, Observation{IP: ip, Source: "rdns", Names: []store.Name{{Source: "rdns", Name: name}}})
					mu.Unlock()
				}
			}
		}()
	}
	for _, ip := range ips {
		if ctx.Err() != nil {
			break
		}
		jobs <- ip
	}
	close(jobs)
	wg.Wait()
	return out
}

// lookupName does one reverse-DNS lookup with a timeout.
//
// Parameters:
//   - ctx: the parent context.
//   - ip: the address to look up.
//
// Returns:
//   - string: the first name found, without the trailing dot, or "" if none.
func lookupName(ctx context.Context, ip net.IP) string {
	ctx, cancel := context.WithTimeout(ctx, rdnsTimeout)
	defer cancel()
	names, err := net.DefaultResolver.LookupAddr(ctx, ip.String())
	if err != nil || len(names) == 0 {
		return ""
	}
	name := strings.TrimSuffix(names[0], ".")
	if name == ip.String() {
		return ""
	}
	return name
}
