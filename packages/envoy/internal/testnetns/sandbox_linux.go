package testnetns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sync"

	"golang.org/x/sys/unix"
)

// sandboxIPv4 is the address addSandboxIPv4 gives the closed network namespace of block-network,
// which holds 127.0.0.1/8 and ::1 alone: 192.0.2.1/24, of RFC 5737's documentation range, which no
// network routes, so it stands for the machine's own address and for no host a test could reach
// by mistake. It goes on sandboxIPv4Link, a dummy interface the step creates, or on lo where the
// kernel has no dummy interface to give.
var sandboxIPv4 = [4]byte{192, 0, 2, 1}

const (
	sandboxIPv4PrefixLen = 24
	sandboxIPv4Link      = "pod0"
)

// addSandboxIPv4 runs the netlink setup once per test binary.
// It refuses a namespace with a non-loopback interface up, rather than change that network.
// The target needs requires-fakeroot for CAP_NET_ADMIN in its own network namespace.
// The namespace and its added address disappear when the test action ends.
var addSandboxIPv4 = sync.OnceValue(func() error {
	address := fmt.Sprintf("%s/%d", net.IP(sandboxIPv4[:]), sandboxIPv4PrefixLen)
	if err := requireClosedNetwork(); err != nil {
		return fmt.Errorf("giving this network namespace %s: %w", address, err)
	}
	if err := giveSandboxIPv4(); err != nil {
		return fmt.Errorf("giving this network namespace %s failed: %w; each step takes CAP_NET_ADMIN over the namespace, which a Bazel test holds only when its target carries the tag requires-fakeroot", address, err)
	}
	return nil
})

// requireClosedNetwork refuses a namespace with a non-loopback interface up.
func requireClosedNetwork() error {
	ifaces, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("listing its interfaces: %w", err)
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp != 0 && iface.Flags&net.FlagLoopback == 0 {
			return fmt.Errorf("interface %s is up, so this is not the closed namespace of block-network; leaving its network unchanged", iface.Name)
		}
	}
	return nil
}

// giveSandboxIPv4 creates sandboxIPv4Link over route netlink, or takes lo where the create is
// refused as not supported (EOPNOTSUPP: the kernel has no dummy driver), brings that interface up
// and adds sandboxIPv4 to it. The create and the add are exclusive, so an interface or an address
// that is there already (EEXIST) ends it with an error, as every other refusal does: the one
// interface it changes that it did not make is lo.
func giveSandboxIPv4() error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return fmt.Errorf("opening a route netlink socket returned %s", errnoName(err))
	}
	defer func() { _ = unix.Close(fd) }()

	link := sandboxIPv4Link
	kind := netlinkAttr(unix.IFLA_INFO_KIND, []byte("dummy\x00"))
	err = rtnetlinkRequest(fd, 1, unix.RTM_NEWLINK, unix.NLM_F_CREATE|unix.NLM_F_EXCL,
		ifInfomsg(0, 0),
		netlinkAttr(unix.IFLA_IFNAME, []byte(link+"\x00")),
		netlinkAttr(unix.IFLA_LINKINFO|unix.NLA_F_NESTED, kind))
	switch {
	case errors.Is(err, unix.EOPNOTSUPP):
		link = "lo"
	case err != nil:
		return fmt.Errorf("creating the dummy interface %s (RTM_NEWLINK) returned %s", link, errnoName(err))
	}
	iface, err := net.InterfaceByName(link)
	if err != nil {
		return fmt.Errorf("reading the index of %s: %w", link, err)
	}
	if err := rtnetlinkRequest(fd, 2, unix.RTM_NEWLINK, 0, ifInfomsg(iface.Index, unix.IFF_UP)); err != nil {
		return fmt.Errorf("bringing %s up (RTM_NEWLINK) returned %s", link, errnoName(err))
	}
	// struct ifaddrmsg: family, prefix length, flags, scope and the interface index.
	addr := []byte{unix.AF_INET, sandboxIPv4PrefixLen, 0, unix.RT_SCOPE_UNIVERSE}
	addr = binary.NativeEndian.AppendUint32(addr, uint32(iface.Index))
	err = rtnetlinkRequest(fd, 3, unix.RTM_NEWADDR, unix.NLM_F_CREATE|unix.NLM_F_EXCL,
		addr,
		netlinkAttr(unix.IFA_LOCAL, sandboxIPv4[:]),
		netlinkAttr(unix.IFA_ADDRESS, sandboxIPv4[:]))
	if err != nil {
		return fmt.Errorf("adding the address to %s (RTM_NEWADDR) returned %s", link, errnoName(err))
	}
	return nil
}

// ifInfomsg is the struct ifinfomsg of a link request on the interface index (0 for a create),
// setting the flags of up and leaving every other flag as it is.
func ifInfomsg(index int, up uint32) []byte {
	b := []byte{unix.AF_UNSPEC, 0, 0, 0}
	b = binary.NativeEndian.AppendUint32(b, uint32(index))
	b = binary.NativeEndian.AppendUint32(b, up)
	return binary.NativeEndian.AppendUint32(b, up)
}

// netlinkAttr is one netlink attribute, padded to its alignment, so attributes append end to end.
func netlinkAttr(kind uint16, value []byte) []byte {
	b := binary.NativeEndian.AppendUint16(nil, uint16(unix.SizeofRtAttr+len(value)))
	b = binary.NativeEndian.AppendUint16(b, kind)
	b = append(b, value...)
	for len(b)%unix.RTA_ALIGNTO != 0 {
		b = append(b, 0)
	}
	return b
}

// rtnetlinkRequest sends one request of the kind and flags, its parts end to end after the header,
// asks for the kernel's acknowledgement and returns the errno it carries, nil for none.
func rtnetlinkRequest(fd int, seq uint32, kind uint16, flags uint16, parts ...[]byte) error {
	msg := make([]byte, unix.SizeofNlMsghdr)
	for _, part := range parts {
		msg = append(msg, part...)
	}
	binary.NativeEndian.PutUint32(msg[0:4], uint32(len(msg)))
	binary.NativeEndian.PutUint16(msg[4:6], kind)
	binary.NativeEndian.PutUint16(msg[6:8], flags|unix.NLM_F_REQUEST|unix.NLM_F_ACK)
	binary.NativeEndian.PutUint32(msg[8:12], seq)
	if err := unix.Sendto(fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	reply := make([]byte, 8192)
	n, _, err := unix.Recvfrom(fd, reply, 0)
	if err != nil {
		return err
	}
	for b := reply[:n]; len(b) >= unix.SizeofNlMsghdr; {
		length := int(binary.NativeEndian.Uint32(b[0:4]))
		if length < unix.SizeofNlMsghdr || length > len(b) {
			break
		}
		if binary.NativeEndian.Uint16(b[4:6]) == unix.NLMSG_ERROR && binary.NativeEndian.Uint32(b[8:12]) == seq && length >= unix.SizeofNlMsghdr+4 {
			if code := int32(binary.NativeEndian.Uint32(b[16:20])); code != 0 {
				return unix.Errno(-code)
			}
			return nil
		}
		length = (length + unix.NLMSG_ALIGNTO - 1) &^ (unix.NLMSG_ALIGNTO - 1)
		if length >= len(b) {
			break
		}
		b = b[length:]
	}
	return fmt.Errorf("the kernel's %d-byte reply to request %d holds no acknowledgement", n, seq)
}

// errnoName is err as its errno's name and text, such as "EPERM (operation not permitted)".
func errnoName(err error) string {
	var errno unix.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("%s (%v)", unix.ErrnoName(errno), errno)
	}
	return err.Error()
}
