package runner

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Readiness is what one look at the run's Apalache server showed. Its zero value is Unknown, so a
// look that decided nothing never reads as readiness.
type Readiness int

const (
	// Unknown: a read of the server's descriptors or tables failed, so whether it owns a port is
	// unknown.
	Unknown Readiness = iota
	// Unowned: the reads succeeded, and the server owns no LISTEN socket, owns LISTEN sockets on
	// more than one port, or owns none on the port its start saw.
	Unowned
	// Refused: the server owns LISTEN sockets on exactly one port, and a dial there failed.
	Refused
	// Ready: the server owns LISTEN sockets on exactly one port, and a dial there connected.
	Ready
	// Exited: the server's process has exited.
	Exited
	// Ended: the look's context ended before it decided.
	Ended
)

// Observation is one look at the server: what it showed, the port it owns where it is Ready, and,
// where it is Unknown, Unowned or Refused, what the look saw, which a diagnostic names.
type Observation struct {
	State  Readiness
	Port   int
	Detail string
}

type procReader interface {
	links(pid int) ([]string, error)
	table(pid int, name string) ([]byte, error)
}

type procfs string

func (root procfs) links(pid int) ([]string, error) {
	return root.linksWith(pid, os.Readlink)
}

func (root procfs) linksWith(pid int, readlink func(name string) (string, error)) ([]string, error) {
	dir := filepath.Join(string(root), strconv.Itoa(pid), "fd")
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	entries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	targets := make([]string, 0, len(entries))
	for _, entry := range entries {
		target, err := readlink(filepath.Join(dir, entry.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func (root procfs) table(pid int, name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(string(root), strconv.Itoa(pid), "net", name))
}

func listening(r procReader, pid int) ([]int, int, error) {
	targets, err := r.links(pid)
	if err != nil {
		return nil, 0, err
	}
	owned := map[string]bool{}
	for _, target := range targets {
		if inode, ok := strings.CutPrefix(target, "socket:["); ok && strings.HasSuffix(inode, "]") {
			owned[strings.TrimSuffix(inode, "]")] = true
		}
	}
	ports := map[int]bool{}
	for _, name := range []string{"tcp", "tcp6"} {
		data, err := r.table(pid, name)
		if err == nil {
			err = listenRows(data, owned, ports)
		}
		if err != nil {
			return nil, len(owned), fmt.Errorf("pid %d's %s table: %w", pid, name, err)
		}
	}
	return slices.Sorted(maps.Keys(ports)), len(owned), nil
}

func listenRows(data []byte, owned map[string]bool, ports map[int]bool) error {
	header := false
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 0:
			continue
		case fields[0] == "sl":
			header = true
			continue
		case len(fields) < 10:
			return fmt.Errorf("row %q has %d fields, want at least 10", strings.TrimSpace(line), len(fields))
		}
		at := strings.LastIndexByte(fields[1], ':')
		port, err := strconv.ParseUint(fields[1][at+1:], 16, 16)
		if at < 0 || err != nil {
			return fmt.Errorf("row %q has no port in its local address %q", strings.TrimSpace(line), fields[1])
		}
		if fields[3] == "0A" && owned[fields[9]] {
			ports[int(port)] = true
		}
	}
	if !header {
		return fmt.Errorf("no header line in %d bytes", len(data))
	}
	return nil
}

const startupCadence = 50 * time.Millisecond

type child interface {
	Pid() int
	Done() <-chan struct{}
	Exited() bool
	Exit() string
	Tail() string
	Stop() *time.Duration
}

type apalacheProcess struct {
	child
	requested, port int
	proc            procReader
	dial            func(ctx context.Context, addr string) error
}

func (p *apalacheProcess) Port() int { return p.port }

func (p *apalacheProcess) String() string {
	return fmt.Sprintf("pid %d (started with --port=%d)", p.Pid(), p.requested)
}

// Observe looks once, within ctx, at whether p's process owns LISTEN sockets on exactly one port,
// on p.port once its start has seen that port, and accepts a dial there. It reads that the process
// has not exited before it reads its sockets, after, and again before it reports Ready.
func (p *apalacheProcess) Observe(ctx context.Context) Observation {
	if p.Exited() {
		return Observation{State: Exited}
	}
	if ctx.Err() != nil {
		return Observation{State: Ended}
	}
	ports, sockets, err := listening(p.proc, p.Pid())
	switch {
	case p.Exited():
		return Observation{State: Exited}
	case err != nil:
		return Observation{State: Unknown, Detail: err.Error()}
	case len(ports) == 0 && sockets == 0:
		return Observation{State: Unowned, Detail: "no socket"}
	case len(ports) == 0:
		return Observation{State: Unowned, Detail: fmt.Sprintf("%d sockets, none listening", sockets)}
	case len(ports) > 1:
		return Observation{State: Unowned, Detail: "listening on ports " + joinPorts(ports)}
	case p.port != 0 && ports[0] != p.port:
		return Observation{State: Unowned, Detail: fmt.Sprintf("listening on port %d, not on its port %d", ports[0], p.port)}
	}
	port := ports[0]
	if err := p.dial(ctx, net.JoinHostPort("localhost", strconv.Itoa(port))); err != nil {
		switch {
		case p.Exited():
			return Observation{State: Exited}
		case ctx.Err() != nil:
			return Observation{State: Ended}
		}
		return Observation{State: Refused, Detail: fmt.Sprintf("listening on port %d, where a dial failed: %v", port, err)}
	}
	if p.Exited() {
		return Observation{State: Exited}
	}
	return Observation{State: Ready, Port: port}
}

func joinPorts(ports []int) string {
	parts := make([]string, len(ports))
	for i, port := range ports {
		parts[i] = strconv.Itoa(port)
	}
	return strings.Join(parts, ", ")
}

func awaitPort(ctx context.Context, p *apalacheProcess) (Server, error) {
	var seen observations
	var next *time.Timer
	defer func() {
		if next != nil {
			next.Stop()
		}
	}()
look:
	for {
		o := p.Observe(ctx)
		switch o.State {
		case Ready:
			p.port = o.Port
			return p, nil
		case Exited:
			break look
		case Unknown, Unowned, Refused:
			seen.add(o.Detail)
		}
		if next == nil {
			next = time.NewTimer(startupCadence)
		} else {
			next.Reset(startupCadence)
		}
		select {
		case <-p.Done():
			break look
		case <-ctx.Done():
			p.Stop()
			return nil, fmt.Errorf("%s did not serve: %w; observed: %s", p, ctx.Err(), &seen)
		case <-next.C:
		}
	}
	return nil, fmt.Errorf("%s exited (%s) before it served; observed: %s; output: %s", p, p.Exit(), &seen, p.Tail())
}

type observations struct {
	order  []string
	counts map[string]int
}

func (o *observations) add(detail string) {
	if o.counts == nil {
		o.counts = map[string]int{}
	}
	if o.counts[detail] == 0 {
		o.order = append(o.order, detail)
	}
	o.counts[detail]++
}

func (o *observations) String() string {
	if len(o.order) == 0 {
		return "nothing"
	}
	parts := make([]string, 0, len(o.order))
	for _, detail := range o.order {
		if n := o.counts[detail]; n > 1 {
			detail = fmt.Sprintf("%s (%d times)", detail, n)
		}
		parts = append(parts, detail)
	}
	return strings.Join(parts, "; ")
}

func dialTCP(ctx context.Context, addr string) error {
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "tcp", addr)
	if err == nil {
		conn.Close()
	}
	return err
}
