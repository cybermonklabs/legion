package runner

import (
	"context"
	"fmt"
	"net"
	"sync"
)

// The socket is only a probe: the Apalache server owns the port. Keep an in-process reservation
// until the server exits so another probe cannot reuse that port.
var tlcPorts endpoints

type endpoints struct {
	mu    sync.Mutex
	held  map[int]bool
	probe func() (int, error)
}

func probePort() (int, error) {
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	return port, listener.Close()
}

func (e *endpoints) reserve(ctx context.Context) (int, func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	probe := e.probe
	if probe == nil {
		probe = probePort
	}
	for ctx.Err() == nil {
		port, err := probe()
		if err != nil {
			return 0, nil, err
		}
		if e.held[port] {
			continue
		}
		if e.held == nil {
			e.held = make(map[int]bool)
		}
		e.held[port] = true
		return port, func() {
			e.mu.Lock()
			delete(e.held, port)
			e.mu.Unlock()
		}, nil
	}
	return 0, nil, fmt.Errorf("interrupted")
}
