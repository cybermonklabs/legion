package telemetrytest

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/fsnotify/fsnotify"
)

type nativeRelay struct {
	listener *net.TCPListener
	mu       sync.Mutex
	links    map[*net.TCPConn]*net.TCPConn
	workers  sync.WaitGroup
}

func startNativeRelay(t testing.TB, target string) *nativeRelay {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatalf("start native relay for %s: %v", target, err)
	}
	r := &nativeRelay{listener: listener, links: make(map[*net.TCPConn]*net.TCPConn)}
	ctx, cancel := context.WithCancel(t.Context())
	r.workers.Go(func() { r.serve(ctx, target) })
	t.Cleanup(func() {
		cancel()
		_ = listener.Close()
		r.closeConnections()
		r.workers.Wait()
	})
	return r
}

func (r *nativeRelay) address() string { return r.listener.Addr().String() }

func (r *nativeRelay) connected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, server := range r.links {
		if server != nil {
			return true
		}
	}
	return false
}

func (r *nativeRelay) closeConnections() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	closed := 0
	for client, server := range r.links {
		_ = client.Close()
		if server != nil {
			_ = server.Close()
			closed++
		}
	}
	clear(r.links)
	return closed
}

func (r *nativeRelay) serve(ctx context.Context, target string) {
	for {
		client, err := r.listener.AcceptTCP()
		if err != nil {
			return
		}
		r.mu.Lock()
		if ctx.Err() != nil {
			r.mu.Unlock()
			_ = client.Close()
			return
		}
		r.links[client] = nil
		r.mu.Unlock()
		r.workers.Go(func() { r.forward(ctx, client, target) })
	}
}

func (r *nativeRelay) forward(ctx context.Context, client *net.TCPConn, target string) {
	defer func() {
		_ = client.Close()
		r.mu.Lock()
		delete(r.links, client)
		r.mu.Unlock()
	}()
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "tcp", target)
	if err != nil {
		return
	}
	server := conn.(*net.TCPConn)
	defer server.Close()
	r.mu.Lock()
	_, active := r.links[client]
	if active {
		r.links[client] = server
	}
	r.mu.Unlock()
	if !active {
		return
	}
	copyHalf := func(dst, src *net.TCPConn) {
		writer := io.Writer(dst)
		if dst == server {
			writer = nativePlantWriter{writer}
		}
		if _, err := io.Copy(writer, src); err == nil {
			_ = dst.CloseWrite()
			return
		}
		_ = dst.Close()
		_ = src.Close()
	}
	var directions sync.WaitGroup
	directions.Go(func() { copyHalf(server, client) })
	copyHalf(client, server)
	directions.Wait()
}

type nativeShutdown struct {
	log     *os.File
	watcher *fsnotify.Watcher
}

func watchNativeShutdown(path string) (*nativeShutdown, error) {
	log, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		_ = log.Close()
		return nil, err
	}
	shutdown := &nativeShutdown{log: log, watcher: watcher}
	if err := watcher.Add(path); err != nil {
		shutdown.close()
		return nil, err
	}
	if _, err := log.Seek(0, io.SeekEnd); err != nil {
		shutdown.close()
		return nil, err
	}
	return shutdown, nil
}

func (s *nativeShutdown) close() {
	_ = s.watcher.Close()
	_ = s.log.Close()
}

func (s *nativeShutdown) wait(ctx context.Context) error {
	reader := bufio.NewReader(s.log)
	var partial string
	done := ctx.Done()
	for {
		part, err := reader.ReadString('\n')
		partial += part
		if err == nil {
			if replicaListenersClosed(partial) {
				return nil
			}
			partial = ""
			continue
		}
		if err != io.EOF {
			return err
		}
		if done == nil {
			return fmt.Errorf("%s reported no listener closure: %w", s.log.Name(), ctx.Err())
		}
		select {
		case event, ok := <-s.watcher.Events:
			if !ok || event.Has(fsnotify.Remove) || event.Has(fsnotify.Rename) {
				return fmt.Errorf("stopped watching the running replica's log %s", s.log.Name())
			}
		case err, ok := <-s.watcher.Errors:
			if !ok {
				return fmt.Errorf("stopped watching the running replica's log %s", s.log.Name())
			}
			return err
		case <-done:
			done = nil
		}
	}
}

func replicaListenersClosed(line string) bool {
	const marker = "Closed all listening sockets."
	_, message, found := strings.Cut(line, "> Application: ")
	return found && (message == marker+"\n" ||
		strings.HasPrefix(message, marker+" Waiting for ") && strings.HasSuffix(message, " outstanding connections.\n"))
}

type nativeWritePlant struct {
	state   string
	altered atomic.Bool
}

var armedNativeWrite atomic.Pointer[nativeWritePlant]

// PlantNativeWrite changes the state ID of sequence 1 in the one-replica case's actual insert.
func PlantNativeWrite(state string) {
	armedNativeWrite.Store(&nativeWritePlant{state: state})
}

type nativePlantWriter struct {
	writer io.Writer
}

func (w nativePlantWriter) Write(data []byte) (int, error) {
	plant := armedNativeWrite.Load()
	if plant != nil && !plant.altered.Load() {
		for _, prefix := range []string{`"stateId":"`, `\"stateId\":\"`} {
			var after string
			if prefix[0] == '\\' {
				after = `\",\"firstSeq\":1,\"seq\":1,`
			} else {
				after = `","firstSeq":1,"seq":1,`
			}
			needle := []byte(prefix + plant.state + after)
			index := bytes.Index(data, needle)
			if index < 0 || !plant.altered.CompareAndSwap(false, true) {
				continue
			}
			data = bytes.Clone(data)
			at := index + len(prefix)
			if data[at] == '0' {
				data[at] = '1'
			} else {
				data[at] = '0'
			}
			n, err := w.writer.Write(data)
			if n >= index+len(needle) {
				fmt.Fprintf(os.Stderr, "native loss plant changed one write: state %s sequence 1 became state %s without changing its length\n", plant.state, data[at:at+len(plant.state)])
			}
			return n, err
		}
	}
	return w.writer.Write(data)
}
