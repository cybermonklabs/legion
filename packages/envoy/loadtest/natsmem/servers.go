package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	clusterSize       = 3
	serverReadyWithin = 2 * time.Minute
	serverStopWithin  = 2 * time.Minute
	serverPoll        = 250 * time.Millisecond
	loopbackHost      = "127.0.0.1"
)

type serverProcess struct {
	name   string
	cmd    *exec.Cmd
	exited chan struct{}
	err    error
}

type localCluster struct {
	dir     string
	procs   []*serverProcess
	urls    []string
	servers []ServerConfig
}

func startCluster(ctx context.Context, binary, parent string, output io.Writer) (*localCluster, error) {
	dir, err := os.MkdirTemp(parent, "natsmem-")
	if err != nil {
		return nil, fmt.Errorf("make the servers' directory: %w", err)
	}
	c := &localCluster{dir: dir}
	ports, err := freePorts(4 * clusterSize)
	if err != nil {
		return nil, errors.Join(err, c.stop())
	}
	routes := make([]string, clusterSize)
	for i := range routes {
		routes[i] = strconv.Quote("nats-route://" + loopback(ports[4*i+1]))
	}
	for i := range clusterSize {
		name := "n" + strconv.Itoa(i+1)
		client, route, monitor, profile := ports[4*i], ports[4*i+1], ports[4*i+2], ports[4*i+3]
		config := filepath.Join(dir, name+".conf")
		text := fmt.Sprintf("server_name: %s\nlisten: %q\nhttp: %q\nprof_port: %d\njetstream {\n  store_dir: %q\n}\ncluster {\n  name: natsmem\n  listen: %q\n  routes: [%s]\n}\n",
			name, loopback(client), loopback(monitor), profile, filepath.Join(dir, name), loopback(route), strings.Join(routes, ", "))
		if err := os.WriteFile(config, []byte(text), 0o600); err != nil {
			return nil, errors.Join(fmt.Errorf("write %s: %w", config, err), c.stop())
		}
		p, err := startServer(name, binary, config, output)
		if err != nil {
			return nil, errors.Join(err, c.stop())
		}
		c.procs = append(c.procs, p)
		c.urls = append(c.urls, "nats://"+loopback(client))
		c.servers = append(c.servers, ServerConfig{MonitorURL: "http://" + loopback(monitor), ProfileURL: "http://" + loopback(profile)})
	}
	if err := c.awaitReady(ctx); err != nil {
		return nil, errors.Join(err, c.stop())
	}
	return c, nil
}

func loopback(port int) string {
	return net.JoinHostPort(loopbackHost, strconv.Itoa(port))
}

func freePorts(n int) ([]int, error) {
	listeners := make([]net.Listener, 0, n)
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	ports := make([]int, 0, n)
	for range n {
		listener, err := net.Listen("tcp", loopback(0))
		if err != nil {
			return nil, fmt.Errorf("find a free port for the servers: %w", err)
		}
		listeners = append(listeners, listener)
		ports = append(ports, listener.Addr().(*net.TCPAddr).Port)
	}
	return ports, nil
}

func startServer(name, binary, config string, output io.Writer) (*serverProcess, error) {
	cmd := exec.Command(binary, "-c", config)
	cmd.Stdout, cmd.Stderr = output, output
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", name, err)
	}
	p := &serverProcess{name: name, cmd: cmd, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

func (c *localCluster) awaitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, serverReadyWithin)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second}
	for i, p := range c.procs {
		address := c.servers[i].MonitorURL + "/healthz"
		for !healthy(ctx, client, address) {
			select {
			case <-p.exited:
				return fmt.Errorf("%s exited before it served: %v", p.name, p.err)
			case <-ctx.Done():
				return fmt.Errorf("%s answered %s with no 200 within %s: %w", p.name, address, serverReadyWithin, ctx.Err())
			case <-time.After(serverPoll):
			}
		}
	}
	return nil
}

func healthy(ctx context.Context, client *http.Client, address string) bool {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return false
	}
	response, err := client.Do(request)
	if err != nil {
		return false
	}
	_ = response.Body.Close()
	return response.StatusCode == http.StatusOK
}

func (c *localCluster) stop() error {
	var errs []error
	for _, p := range c.procs {
		if err := p.cmd.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
			errs = append(errs, fmt.Errorf("stop %s: %w", p.name, err))
		}
	}
	for _, p := range c.procs {
		select {
		case <-p.exited:
			if p.err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", p.name, p.err))
			}
		case <-time.After(serverStopWithin):
			_ = p.cmd.Process.Kill()
			<-p.exited
			errs = append(errs, fmt.Errorf("%s did not stop within %s of an interrupt, so it was killed", p.name, serverStopWithin))
		}
	}
	if err := os.RemoveAll(c.dir); err != nil {
		errs = append(errs, fmt.Errorf("remove %s: %w", c.dir, err))
	}
	return errors.Join(errs...)
}
