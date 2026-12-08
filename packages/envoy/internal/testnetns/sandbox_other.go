//go:build !linux

package testnetns

import "errors"

// addSandboxIPv4 gives no address off Linux: the closed network namespace of block-network, and
// the route netlink that gives it an address (sandbox_linux.go), are Linux's alone, so a Bazel
// test here on a machine with no IPv4 address off loopback fails, naming this.
func addSandboxIPv4() error {
	return errors.New("no step gives a machine that is not Linux an IPv4 address off loopback")
}
