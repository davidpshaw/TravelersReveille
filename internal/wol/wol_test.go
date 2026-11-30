package wol

import (
	"bytes"
	"net"
	"testing"
)

// TestBuildMagicPacket checks the packet layout: 6 x 0xFF, then the MAC 16
// times, then the optional SecureOn password.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestBuildMagicPacket(t *testing.T) {
	mac, _ := net.ParseMAC("aa:bb:cc:dd:ee:ff")
	p, err := BuildMagicPacket(mac, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p) != 102 || !bytes.Equal(p[:6], bytes.Repeat([]byte{0xFF}, 6)) {
		t.Fatalf("bad header or length %d", len(p))
	}
	for i := range 16 {
		if !bytes.Equal(p[6+i*6:12+i*6], mac) {
			t.Fatalf("repeat %d is wrong", i)
		}
	}
	pw := []byte{1, 2, 3, 4, 5, 6}
	if p, _ := BuildMagicPacket(mac, pw); len(p) != 108 || !bytes.Equal(p[102:], pw) {
		t.Fatal("SecureOn password not appended")
	}
	if _, err := BuildMagicPacket(mac[:4], nil); err == nil {
		t.Fatal("short MAC should fail")
	}
}

// TestParseMAC checks the accepted MAC spellings.
//
// Parameters:
//   - t: the running test.
//
// Returns: nothing.
func TestParseMAC(t *testing.T) {
	for _, in := range []string{"AA:BB:CC:DD:EE:FF", "aa-bb-cc-dd-ee-ff", "aabbccddeeff", " aa:bb:cc:dd:ee:ff "} {
		hw, err := ParseMAC(in)
		if err != nil || hw.String() != "aa:bb:cc:dd:ee:ff" {
			t.Errorf("%q: got %v %v", in, hw, err)
		}
	}
	for _, bad := range []string{"", "aa:bb:cc", "zz:bb:cc:dd:ee:ff", "aa:bb:cc:dd:ee:ff:00:11"} {
		if _, err := ParseMAC(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}
