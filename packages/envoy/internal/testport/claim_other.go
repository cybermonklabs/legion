//go:build !unix

package testport

import "net"

// Claim is 127.0.0.1 on a platform that is not Unix, the address LoopbackIP gives there, and
// nothing is claimed: every server there shares it, as on Unix off Linux.
func Claim(dir string, owner int) (string, error) {
	return ClaimFrom(dir, owner, LoopbackIP)
}

// ClaimFrom is 127.0.0.1 here, as Claim is: it draws no address, so draw is never called, and
// it claims nothing in dir.
func ClaimFrom(dir string, owner int, draw func() net.IP) (string, error) {
	return "127.0.0.1", nil
}

// Release removes nothing and returns nil here, since Claim claims nothing on this platform.
func Release(dir, host string, owner int) error {
	return nil
}
