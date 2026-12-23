//go:build !linux || android

package loopbackclaim

import "net"

// ClaimFrom is 127.0.0.1 off Linux, including on Android, as Claim is: it draws no address, so draw
// is never called, and it claims nothing in dir.
func ClaimFrom(dir string, owner int, draw func() net.IP) (string, error) {
	return "127.0.0.1", nil
}

// Release removes nothing and returns nil here, since Claim claims nothing on this platform.
func Release(dir, host string, owner int) error {
	return nil
}
