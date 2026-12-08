// Package testnetns supplies a local IPv4 address off loopback for tests of listener bindings
// and remote-address checks.
//
// In a Bazel test's closed block-network namespace, OffLoopbackIPv4 adds a documentation-range
// address over netlink. The target must also carry requires-fakeroot for CAP_NET_ADMIN.
// Outside Bazel it changes no network.
package testnetns

import (
	"errors"
	"fmt"
	"net"
	"os"
)

// ErrNoAddress means this machine has no IPv4 address off loopback outside Bazel.
// Under Bazel, a missing address triggers setup instead; setup failures do not wrap ErrNoAddress.
var ErrNoAddress = errors.New("this machine holds no IPv4 address off loopback")

// OffLoopbackIPv4 returns the first non-loopback IPv4 address from net.InterfaceAddrs.
// If none exists under Bazel (TEST_SRCDIR), it sets up an address once per test binary.
// Outside Bazel, a missing address returns an error wrapping ErrNoAddress.
func OffLoopbackIPv4() (net.IP, error) {
	ip, addrs, err := firstOffLoopbackIPv4()
	if ip != nil || err != nil {
		return ip, err
	}
	if os.Getenv("TEST_SRCDIR") == "" {
		return nil, fmt.Errorf("%w: its interface addresses are %v", ErrNoAddress, addrs)
	}
	if err := addSandboxIPv4(); err != nil {
		return nil, fmt.Errorf("this Bazel test's network namespace holds no IPv4 address off loopback (its interface addresses are %v), and %w", addrs, err)
	}
	ip, addrs, err = firstOffLoopbackIPv4()
	if ip == nil && err == nil {
		err = fmt.Errorf("this Bazel test's network namespace holds no IPv4 address off loopback after its setup: its interface addresses are %v", addrs)
	}
	return ip, err
}

// firstOffLoopbackIPv4 is the first IPv4 address of net.InterfaceAddrs that is not loopback, nil
// where there is none, with every address it read.
func firstOffLoopbackIPv4() (net.IP, []net.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, nil, fmt.Errorf("listing this machine's interface addresses: %w", err)
	}
	for _, addr := range addrs {
		ipnet, ok := addr.(*net.IPNet)
		if !ok {
			continue
		}
		if ip := ipnet.IP.To4(); ip != nil && !ip.IsLoopback() {
			return ip, addrs, nil
		}
	}
	return nil, addrs, nil
}
