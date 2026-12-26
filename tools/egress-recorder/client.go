package main

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	clientDaemon  = "daemon"
	clientOther   = "other"
	clientUnknown = "unknown"
)

type clients struct {
	proc    string
	pidFile string
	wait    time.Duration
}

func (c clients) of(conn net.Conn) string {
	peer, peerOK := addrPortOf(conn.RemoteAddr())
	own, ownOK := addrPortOf(conn.LocalAddr())
	if !peerOK || !ownOK {
		return clientUnknown
	}
	inode, found, err := c.socketInode(peer, own)
	if err != nil || !found {
		return clientUnknown
	}
	pid, err := c.daemonPID()
	if err != nil {
		return clientUnknown
	}
	held, err := c.holds(pid, inode)
	switch {
	case err != nil:
		return clientUnknown
	case held:
		return clientDaemon
	}
	return clientOther
}

func addrPortOf(addr net.Addr) (netip.AddrPort, bool) {
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return netip.AddrPort{}, false
	}
	held := tcp.AddrPort()
	return netip.AddrPortFrom(held.Addr().Unmap(), held.Port()), true
}

func (c clients) socketInode(local, remote netip.AddrPort) (string, bool, error) {
	for _, table := range []string{"net/tcp", "net/tcp6"} {
		data, err := os.ReadFile(filepath.Join(c.proc, table))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", false, err
		}
		for row := range strings.Lines(string(data)) {
			fields := strings.Fields(row)
			if len(fields) < 10 || fields[9] == "0" {
				continue
			}
			from, fromOK := procAddress(fields[1])
			to, toOK := procAddress(fields[2])
			if fromOK && toOK && from == local && to == remote {
				return fields[9], true, nil
			}
		}
	}
	return "", false, nil
}

func procAddress(field string) (netip.AddrPort, bool) {
	address, portText, ok := strings.Cut(field, ":")
	if !ok {
		return netip.AddrPort{}, false
	}
	port, err := strconv.ParseUint(portText, 16, 16)
	if err != nil {
		return netip.AddrPort{}, false
	}
	raw, err := hex.DecodeString(address)
	if err != nil || (len(raw) != 4 && len(raw) != 16) {
		return netip.AddrPort{}, false
	}
	for i := 0; i < len(raw); i += 4 {
		binary.NativeEndian.PutUint32(raw[i:i+4], binary.BigEndian.Uint32(raw[i:i+4]))
	}
	addr, ok := netip.AddrFromSlice(raw)
	if !ok {
		return netip.AddrPort{}, false
	}
	return netip.AddrPortFrom(addr.Unmap(), uint16(port)), true
}

func (c clients) daemonPID() (int, error) {
	deadline := time.Now().Add(c.wait)
	for {
		data, err := os.ReadFile(c.pidFile)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid > 0 {
			return pid, nil
		}
		if time.Now().After(deadline) {
			return 0, fmt.Errorf("%s names no process", c.pidFile)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (c clients) holds(pid int, inode string) (bool, error) {
	dir := filepath.Join(c.proc, strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, err
	}
	want := "socket:[" + inode + "]"
	for _, entry := range entries {
		if target, err := os.Readlink(filepath.Join(dir, entry.Name())); err == nil && target == want {
			return true, nil
		}
	}
	return false, nil
}
