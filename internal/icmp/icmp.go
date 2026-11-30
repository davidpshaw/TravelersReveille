// Package icmp checks whether a host is up, using ICMP echo ("ping") and
// falling back to TCP connection attempts when ICMP isn't allowed.
//
// Sending ICMP needs either a raw socket (CAP_NET_RAW) or the kernel's
// unprivileged "ping socket". Open is called once at start-up, while the app
// may still be root, so a raw socket can be opened and kept even after the
// app drops to a normal user.
package icmp

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// tcpProbePorts are tried when ICMP is unavailable or unanswered. A host
// that accepts or refuses a connection on any of them is up.
var tcpProbePorts = []int{22, 80, 443, 445, 3389, 5357, 62078, 8080}

// Pinger sends ICMP echo requests over one shared socket and matches the
// replies to their callers.
type Pinger struct {
	conn    net.PacketConn // nil when ICMP is unavailable
	raw     bool           // true for a raw socket, false for a ping socket
	id      uint16
	seq     atomic.Uint32
	mu      sync.Mutex
	waiters map[uint16]chan struct{}
}

// Open creates a Pinger, trying a raw ICMP socket first and the kernel's
// unprivileged ping socket second. If neither works, the Pinger still works
// but only uses TCP probes.
//
// Parameters: none.
//
// Returns:
//   - *Pinger: ready to use.
//   - error: non-nil (but the Pinger is still usable) if ICMP is unavailable,
//     so the caller can log why.
func Open() (*Pinger, error) {
	p := &Pinger{id: uint16(os.Getpid() & 0xffff), waiters: map[uint16]chan struct{}{}}
	conn, rawErr := net.ListenPacket("ip4:icmp", "0.0.0.0")
	if rawErr == nil {
		p.conn, p.raw = conn, true
	} else {
		conn, err := openPingSocket()
		if err != nil {
			return p, errors.Join(rawErr, err)
		}
		p.conn = conn
	}
	go p.readLoop()
	return p, nil
}

// openPingSocket opens an unprivileged ICMP "ping socket"
// (SOCK_DGRAM + IPPROTO_ICMP). Linux allows these for groups listed in the
// net.ipv4.ping_group_range sysctl.
//
// Parameters: none.
//
// Returns:
//   - net.PacketConn: the socket.
//   - error: non-nil if the kernel refuses.
func openPingSocket() (net.PacketConn, error) {
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, syscall.IPPROTO_ICMP)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), "icmp-ping")
	defer f.Close() // FilePacketConn duplicates the descriptor
	return net.FilePacketConn(f)
}

// Mode describes how this Pinger checks hosts, for the settings screen.
//
// Parameters: none.
//
// Returns:
//   - string: "icmp (raw socket)", "icmp (ping socket)" or "tcp only".
func (p *Pinger) Mode() string {
	switch {
	case p.conn == nil:
		return "tcp only"
	case p.raw:
		return "icmp (raw socket)"
	default:
		return "icmp (ping socket)"
	}
}

// readLoop reads ICMP replies forever and wakes the matching waiter.
//
// Parameters: none.
//
// Returns: nothing (it stops when the socket is closed).
func (p *Pinger) readLoop() {
	buf := make([]byte, 1500)
	for {
		n, _, err := p.conn.ReadFrom(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		// Type 0 = echo reply. Go strips the IPv4 header from raw reads.
		if n < 8 || buf[0] != 0 {
			continue
		}
		if p.raw && binary.BigEndian.Uint16(buf[4:]) != p.id {
			continue // another program's ping
		}
		seq := binary.BigEndian.Uint16(buf[6:])
		p.mu.Lock()
		if ch, ok := p.waiters[seq]; ok {
			close(ch)
			delete(p.waiters, seq)
		}
		p.mu.Unlock()
	}
}

// echo sends one ICMP echo request and waits for its reply.
//
// Parameters:
//   - ctx: cancels the wait.
//   - ip: the host to ping.
//   - timeout: how long to wait for the reply.
//
// Returns:
//   - bool: true if the host replied in time.
func (p *Pinger) echo(ctx context.Context, ip net.IP, timeout time.Duration) bool {
	if p.conn == nil {
		return false
	}
	seq := uint16(p.seq.Add(1))
	ch := make(chan struct{})
	p.mu.Lock()
	p.waiters[seq] = ch
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		delete(p.waiters, seq)
		p.mu.Unlock()
	}()

	msg := make([]byte, 16)
	msg[0] = 8 // echo request
	binary.BigEndian.PutUint16(msg[4:], p.id)
	binary.BigEndian.PutUint16(msg[6:], seq)
	copy(msg[8:], "reveille!")
	binary.BigEndian.PutUint16(msg[2:], checksum(msg))

	var dst net.Addr = &net.IPAddr{IP: ip}
	if !p.raw {
		dst = &net.UDPAddr{IP: ip}
	}
	if _, err := p.conn.WriteTo(msg, dst); err != nil {
		return false
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
	case <-ctx.Done():
	}
	return false
}

// checksum computes the Internet checksum used by ICMP.
//
// Parameters:
//   - b: the message with its checksum field set to zero.
//
// Returns:
//   - uint16: the checksum to store in bytes 2-3.
func checksum(b []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(b); i += 2 {
		sum += uint32(b[i])<<8 | uint32(b[i+1])
	}
	if len(b)%2 == 1 {
		sum += uint32(b[len(b)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// Alive reports whether a host is up: first by ICMP echo, then by trying a
// few common TCP ports. Any reply, even "connection refused", means up.
//
// Parameters:
//   - ctx: cancels the checks.
//   - ip: the host to check.
//
// Returns:
//   - bool: true if the host answered either check.
func (p *Pinger) Alive(ctx context.Context, ip net.IP) bool {
	if p.echo(ctx, ip, time.Second) {
		return true
	}
	return tcpAlive(ctx, ip, time.Second)
}

// tcpAlive tries to connect to a few common ports at once.
//
// Parameters:
//   - ctx: cancels the attempts.
//   - ip: the host to check.
//   - timeout: how long each attempt may take.
//
// Returns:
//   - bool: true if any port accepted or actively refused the connection.
func tcpAlive(ctx context.Context, ip net.IP, timeout time.Duration) bool {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	result := make(chan bool, len(tcpProbePorts))
	for _, port := range tcpProbePorts {
		go func() {
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp4", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
			if err == nil {
				c.Close()
				result <- true
				return
			}
			result <- errors.Is(err, syscall.ECONNREFUSED)
		}()
	}
	for range tcpProbePorts {
		if <-result {
			return true
		}
	}
	return false
}
