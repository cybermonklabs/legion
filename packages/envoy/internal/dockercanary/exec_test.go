package dockercanary

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/docker/errdefs"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/testcontainers/testcontainers-go"
)

type execFixtureCase string

const (
	execRefused     execFixtureCase = "refused"
	execReachable   execFixtureCase = "reachable"
	execHostname    execFixtureCase = "hostname"
	execNoSocket    execFixtureCase = "no-socket"
	execTimedOut    execFixtureCase = "timed-out"
	execStreamError execFixtureCase = "stream-error"
)

func (c execFixtureCase) script() string {
	switch c {
	case execRefused, execReachable, execTimedOut:
		return "wget -T 2 -q -O /dev/null http://1.1.1.1:443/"
	case execHostname:
		return "test -s /runner-hostname"
	case execNoSocket:
		return "test -S /job-docker.sock"
	case execStreamError:
		return "printf 'output from the container'"
	default:
		panic("unknown exec fixture case")
	}
}

func (c execFixtureCase) exitCode() int {
	switch c {
	case execRefused, execNoSocket, execTimedOut:
		return 1
	case execReachable, execHostname, execStreamError:
		return 0
	default:
		panic("unknown exec fixture case")
	}
}

type execEngine struct {
	fixture    execFixtureCase
	ctx        context.Context
	cancel     context.CancelFunc
	drained    chan struct{}
	started    chan struct{}
	finish     chan struct{}
	streamDone chan struct{}
	drainOnce  sync.Once
	mu         sync.Mutex
	created    bool
	attached   bool
	running    bool
	exited     bool
	events     []string
	stream     net.Conn
	client     net.Conn
	stopping   bool
	workerDone <-chan struct{}
}

func newExecEngine(t *testing.T, fixture execFixtureCase) (*execEngine, *testcontainers.DockerContainer) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	engine := &execEngine{
		fixture:    fixture,
		ctx:        ctx,
		cancel:     cancel,
		drained:    make(chan struct{}),
		started:    make(chan struct{}),
		finish:     make(chan struct{}),
		streamDone: make(chan struct{}),
	}
	server := httptest.NewServer(http.HandlerFunc(engine.serveHTTP))
	t.Cleanup(func() {
		engine.stop()
		server.Close()
		engine.mu.Lock()
		attached := engine.attached
		workerDone := engine.workerDone
		engine.mu.Unlock()
		if attached {
			testwait.ReceiveInCleanup(t, "the exec stream handler", engine.streamDone)
		}
		if workerDone != nil {
			testwait.ReceiveInCleanup(t, "the canary helper worker", workerDone)
		}
		engine.mu.Lock()
		events := slices.Clone(engine.events)
		engine.mu.Unlock()
		t.Logf("exec lifecycle (%s): %s", fixture, strings.Join(events, " -> "))
	})
	var dialer net.Dialer
	cli, err := client.NewClientWithOpts(
		client.WithHTTPClient(&http.Client{Transport: &http.Transport{}}),
		client.WithHost("tcp://"+server.Listener.Addr().String()),
		client.WithVersion("1.51"),
		client.WithDialContext(func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dialer.DialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &execBarrierConn{Conn: conn, engine: engine}, nil
		}),
	)
	if err != nil {
		t.Fatalf("create the Docker client for the protocol fixture: %v", err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	provider := &testcontainers.DockerProvider{}
	provider.SetClient(cli)
	started := &testcontainers.DockerContainer{ID: "canary-container"}
	started.SetProvider(provider)
	return engine, started
}

type execBarrierConn struct {
	net.Conn
	engine     *execEngine
	header     []byte
	classified bool
	upgraded   bool
}

func (c *execBarrierConn) Read(p []byte) (int, error) {
	if c.upgraded {
		c.engine.drainOnce.Do(func() {
			c.engine.record("stream-read")
			close(c.engine.drained)
		})
	}
	n, err := c.Conn.Read(p)
	if !c.classified {
		c.header = append(c.header, p[:n]...)
		if bytes.Contains(c.header, []byte("\r\n\r\n")) {
			c.upgraded = bytes.HasPrefix(c.header, []byte("HTTP/1.1 101 "))
			c.classified = true
			c.header = nil
		}
		if c.upgraded {
			c.engine.mu.Lock()
			c.engine.client = c
			stopping := c.engine.stopping
			c.engine.mu.Unlock()
			if stopping {
				_ = c.Close()
			}
		}
	}
	return n, err
}

func (e *execEngine) record(event string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.events = append(e.events, event)
}

func (e *execEngine) stop() {
	e.cancel()
	e.mu.Lock()
	e.stopping = true
	stream, client := e.stream, e.client
	e.mu.Unlock()
	if stream != nil {
		_ = stream.Close()
	}
	if client != nil {
		_ = client.Close()
	}
}

func (e *execEngine) serveHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1.51/containers/canary-container/exec":
		var options container.ExecOptions
		if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if !slices.Equal(options.Cmd, []string{"sh", "-c", e.fixture.script()}) || !options.AttachStdout || !options.AttachStderr || options.Detach || options.Tty {
			e.record("reject-exec-options")
			http.Error(w, fmt.Sprintf("unexpected exec options: %+v", options), http.StatusBadRequest)
			return
		}
		e.mu.Lock()
		if e.created {
			e.mu.Unlock()
			http.Error(w, "the fixture accepts one exec", http.StatusConflict)
			return
		}
		e.created = true
		e.events = append(e.events, "create")
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"Id":"canary-process"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1.51/exec/canary-process/start":
		e.attach(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/v1.51/exec/canary-process/json":
		e.mu.Lock()
		if !e.attached {
			e.mu.Unlock()
			http.Error(w, "inspect before attach", http.StatusConflict)
			return
		}
		var code *int
		state := "created"
		if e.running {
			state = "running"
		}
		if e.exited {
			state = "exited"
			value := e.fixture.exitCode()
			code = &value
		}
		encodedCode := "null"
		if code != nil {
			encodedCode = fmt.Sprint(*code)
		}
		e.events = append(e.events, fmt.Sprintf("inspect:%s:Running=%t:ExitCode=%s", state, e.running, encodedCode))
		running := e.running
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ID": "canary-process", "ContainerID": "canary-container",
			"Running": running, "ExitCode": code, "Pid": 0,
			"CanRemove": false, "OpenStdin": false, "OpenStdout": true, "OpenStderr": true,
			"ProcessConfig": map[string]any{"entrypoint": "sh", "arguments": []string{"-c", e.fixture.script()}, "privileged": false, "tty": false, "user": ""},
		})
	default:
		http.Error(w, "unexpected Docker API request: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

func (e *execEngine) attach(w http.ResponseWriter, r *http.Request) {
	var options container.ExecAttachOptions
	if err := json.NewDecoder(r.Body).Decode(&options); err != nil || options.Detach || options.Tty {
		http.Error(w, "expected an attached non-TTY exec", http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	if !e.created || e.attached {
		e.mu.Unlock()
		http.Error(w, "attach requires one created exec", http.StatusConflict)
		return
	}
	e.attached = true
	e.events = append(e.events, "attach")
	e.mu.Unlock()
	defer close(e.streamDone)
	conn, buffer, err := w.(http.Hijacker).Hijack()
	if err != nil {
		e.record("hijack-error:" + err.Error())
		return
	}
	defer func() { _ = conn.Close() }()
	e.mu.Lock()
	e.stream = conn
	stopping := e.stopping
	e.mu.Unlock()
	if stopping {
		return
	}
	if _, err := buffer.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Type: application/vnd.docker.raw-stream\r\n\r\n"); err != nil {
		e.record("attach-error:" + err.Error())
		return
	}
	if err := buffer.Flush(); err != nil {
		e.record("attach-error:" + err.Error())
		return
	}
	select {
	case <-e.drained:
	case <-e.ctx.Done():
		return
	}
	e.mu.Lock()
	e.running = true
	e.events = append(e.events, "start")
	e.mu.Unlock()
	close(e.started)
	select {
	case <-e.finish:
	case <-e.ctx.Done():
		return
	}
	switch e.fixture {
	case execRefused:
		err = writeExecFrame(conn, 1, "probe completed\n")
		if err == nil {
			err = writeExecFrame(conn, 2, "wget: can't connect to remote host: Connection refused\n")
		}
	case execTimedOut:
		err = writeExecFrame(conn, 2, "wget: download timed out\n")
	}
	if err != nil {
		e.record("output-error:" + err.Error())
		return
	}
	e.mu.Lock()
	e.running = false
	e.exited = true
	e.events = append(e.events, fmt.Sprintf("exit:%d", e.fixture.exitCode()))
	e.mu.Unlock()
	if e.fixture == execStreamError {
		if err := writeExecFrame(conn, 3, "canary exec stream failed"); err != nil {
			e.record("output-error:" + err.Error())
			return
		}
		e.record("system-error-frame")
	}
	e.record("EOF")
}

func writeExecFrame(w io.Writer, stream byte, output string) error {
	var header [8]byte
	header[0] = stream
	binary.BigEndian.PutUint32(header[4:], uint32(len(output)))
	if _, err := w.Write(header[:]); err != nil {
		return err
	}
	_, err := io.WriteString(w, output)
	return err
}

type execShellResult struct {
	code   int
	output string
}

type fatalRecorder struct {
	testing.TB
	messages []string
	errors   []error
}

func (r *fatalRecorder) Helper() {}

func (r *fatalRecorder) record(message string, args []any) {
	r.messages = append(r.messages, message)
	for _, arg := range args {
		if err, ok := arg.(error); ok {
			r.errors = append(r.errors, err)
		}
	}
}

func (r *fatalRecorder) Fatal(args ...any) {
	r.record(fmt.Sprint(args...), args)
	runtime.Goexit()
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.record(fmt.Sprintf(format, args...), args)
	runtime.Goexit()
}

func afterExecEOF[T any](t *testing.T, engine *execEngine, run func(testing.TB) T) (T, *fatalRecorder) {
	t.Helper()
	recorder := &fatalRecorder{TB: t}
	var result T
	completed := false
	returned := make(chan struct{})
	engine.mu.Lock()
	engine.workerDone = returned
	engine.mu.Unlock()
	go func() {
		defer close(returned)
		result = run(recorder)
		completed = true
	}()
	waitFor := func(what string, barrier <-chan struct{}) bool {
		select {
		case <-returned:
			return false
		default:
		}
		select {
		case <-barrier:
			return true
		case <-returned:
			return false
		case <-engine.ctx.Done():
			t.Fatalf("wait for %s: %v", what, engine.ctx.Err())
			return false
		}
	}
	finishing := false
	if waitFor("the exec stream reader", engine.drained) && waitFor("the exec process start", engine.started) {
		select {
		case <-returned:
		default:
			close(engine.finish)
			finishing = true
		}
	}
	select {
	case <-returned:
	case <-engine.ctx.Done():
		t.Fatalf("wait for the canary helper return: %v", engine.ctx.Err())
	}
	if finishing {
		select {
		case <-engine.streamDone:
		case <-engine.ctx.Done():
			t.Fatalf("wait for the exec stream handler: %v", engine.ctx.Err())
		}
	} else if len(recorder.messages) == 0 {
		t.Fatal("the canary helper returned before the process exited or its output reached EOF")
	}
	if !completed && len(recorder.messages) == 0 {
		t.Fatal("the canary helper stopped without returning a result or recording a fatal error")
	}
	return result, recorder
}

func TestShellWaitsForExecCompletion(t *testing.T) {
	for _, tc := range []struct {
		name       string
		fixture    execFixtureCase
		wantCode   int
		wantOutput string
	}{
		{"nonzero_with_complete_output", execRefused, 1, "probe completed\nwget: can't connect to remote host: Connection refused"},
		{"positive_bind_control", execHostname, 0, ""},
		{"absent_job_docker_socket", execNoSocket, 1, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine, started := newExecEngine(t, tc.fixture)
			got, recorder := afterExecEOF(t, engine, func(tb testing.TB) execShellResult {
				code, output := shell(tb, started)(tc.fixture.script())
				return execShellResult{code, output}
			})
			if len(recorder.messages) != 0 {
				t.Fatalf("shell failed: %v", recorder.messages)
			}
			if got.code != tc.wantCode {
				t.Errorf("shell returned exit %d, want the completed process's exit %d", got.code, tc.wantCode)
			}
			if got.output != tc.wantOutput {
				t.Errorf("shell output = %q, want complete stdout and stderr %q", got.output, tc.wantOutput)
			}
		})
	}
}

func TestRefusedInUsesCompletedExecStatus(t *testing.T) {
	for _, tc := range []struct {
		fixture execFixtureCase
		want    string
	}{
		{execRefused, ""},
		{execReachable, "reached 1.1.1.1:443"},
		{execTimedOut, "1.1.1.1:443 was not refused (exit 1): wget: download timed out"},
	} {
		t.Run(string(tc.fixture), func(t *testing.T) {
			engine, started := newExecEngine(t, tc.fixture)
			got, recorder := afterExecEOF(t, engine, func(tb testing.TB) string {
				return refusedIn(shell(tb, started), "1.1.1.1:443")
			})
			if len(recorder.messages) != 0 {
				t.Fatalf("shell failed: %v", recorder.messages)
			}
			if got != tc.want {
				t.Errorf("refusedIn = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestShellReportsExecStreamError(t *testing.T) {
	engine, started := newExecEngine(t, execStreamError)
	_, recorder := afterExecEOF(t, engine, func(tb testing.TB) execShellResult {
		code, output := shell(tb, started)(execStreamError.script())
		return execShellResult{code, output}
	})
	if len(recorder.messages) != 1 || len(recorder.errors) != 1 || !strings.Contains(recorder.errors[0].Error(), "canary exec stream failed") {
		t.Fatalf("shell did not report the injected Docker stream error: %v", recorder.messages)
	}
	engine.mu.Lock()
	events := slices.Clone(engine.events)
	engine.mu.Unlock()
	frame := slices.Index(events, "system-error-frame")
	eof := slices.Index(events, "EOF")
	if frame < 0 || eof <= frame {
		t.Errorf("the stream-error frame was not delivered before EOF: %v", events)
	}
}

func TestShellReportsExecCreateError(t *testing.T) {
	engine, started := newExecEngine(t, execHostname)
	_, recorder := afterExecEOF(t, engine, func(tb testing.TB) execShellResult {
		code, output := shell(tb, started)("test -s /not-the-fixture-command")
		return execShellResult{code, output}
	})
	if len(recorder.messages) != 1 || len(recorder.errors) != 1 || !errdefs.IsInvalidParameter(recorder.errors[0]) {
		t.Fatalf("shell did not report the engine's exec-create rejection: %v", recorder.messages)
	}
	if engine.ctx.Err() != nil {
		t.Fatalf("the exec-create error was not propagated before the failure bound: %v", engine.ctx.Err())
	}
	engine.mu.Lock()
	events := slices.Clone(engine.events)
	engine.mu.Unlock()
	if !slices.Contains(events, "reject-exec-options") || slices.Contains(events, "attach") {
		t.Errorf("the exec-create rejection did not precede attach: %v", events)
	}
	select {
	case <-engine.drained:
		t.Error("the rejected exec reached the stream-read barrier")
	default:
	}
}
