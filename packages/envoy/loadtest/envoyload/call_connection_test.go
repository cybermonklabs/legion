package envoyload

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func lostCall(ctx context.Context, t *testing.T, work *loadWorkload, target string) LoadError {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, target, strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	answer, err := work.opts.HTTP.Do(request)
	if err == nil {
		_ = answer.Body.Close()
		t.Fatalf("the call was answered %s, want it lost", answer.Status)
	}
	failed, _ := new(outages).keep(LoadError{Action: actionWebhook, Program: programListener, ScheduledAt: started, StartedAt: started, EndedAt: time.Now()}, err, false)
	if failed.Connection == nil {
		t.Fatalf("the load error has no connection: %v", err)
	}
	row := work.answers[len(work.answers)-1]
	if !reflect.DeepEqual(row.Connection, failed.Connection) {
		t.Errorf("the answer row's connection is %s, want the load error's %s", workloadRaw(row.Connection), workloadRaw(failed.Connection))
	}
	return failed
}

func resetConn(t *testing.T, conn net.Conn) {
	if err := errors.Join(conn.(*net.TCPConn).SetLinger(0), conn.Close()); err != nil {
		t.Error(err)
	}
}

type resetBeforeWrite struct {
	net.Conn
	reset func()
}

func (c resetBeforeWrite) Write(p []byte) (int, error) {
	c.reset()
	_, _ = io.Copy(io.Discard, c.Conn)
	return c.Conn.Write(p)
}

type writeUntilClosed struct {
	net.Conn
	closed chan struct{}
	once   sync.Once
}

func (c *writeUntilClosed) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	<-c.closed
	return n, err
}

func (c *writeUntilClosed) Close() error {
	c.once.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

// A listener's reset reads the same in the client's error whether the request had left or not, and
// whether the connection was new or not. The record tells them apart.
func TestAResetCallRecordsWhatItsConnectionHadDone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		carried, beforeWrite bool
		answer               string
		slowWrite            bool
	}{
		{name: "before the write", beforeWrite: true},
		{name: "after the write"},
		{name: "after the write, on a connection that had carried a request", carried: true},
		{name: "within the answer", answer: "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{"},
		{name: "within an answer that came before the write returned", answer: "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\n{", slowWrite: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			var served sync.WaitGroup
			t.Cleanup(func() {
				_ = listener.Close()
				served.Wait()
			})
			accepted, port, answering := make(chan net.Conn, 1), make(chan int, 1), make(chan struct{})
			served.Go(func() {
				conn, err := listener.Accept()
				if err != nil {
					t.Error(err)
					return
				}
				port <- conn.RemoteAddr().(*net.TCPAddr).Port
				if row.beforeWrite {
					accepted <- conn
					return
				}
				defer resetConn(t, conn)
				requests := bufio.NewReader(conn)
				answers := []string{row.answer}
				if row.carried {
					answers = []string{"HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n", ""}
				}
				for _, answer := range answers {
					request, err := http.ReadRequest(requests)
					if err != nil {
						t.Error(err)
						return
					}
					if _, err := io.Copy(io.Discard, request.Body); err != nil {
						t.Error(err)
					}
					if _, err := io.WriteString(conn, answer); err != nil {
						t.Error(err)
					}
				}
				if row.answer != "" {
					select {
					case <-answering:
					case <-t.Context().Done():
					}
				}
			})
			work := workloadWithNoPhase(t)
			if row.beforeWrite || row.slowWrite {
				transport := work.opts.HTTP.Transport.(workloadTransport).base.(*http.Transport)
				dial := transport.DialContext
				transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
					conn, err := dial(ctx, network, address)
					if err != nil {
						return nil, err
					}
					counted := conn.(*countedConn)
					if row.slowWrite {
						counted.Conn = &writeUntilClosed{Conn: counted.Conn, closed: make(chan struct{})}
						return counted, nil
					}
					counted.Conn = resetBeforeWrite{counted.Conn, func() { resetConn(t, <-accepted) }}
					return counted, nil
				}
			}
			target := "http://" + listener.Addr().String() + "/webhook/github"
			if row.carried {
				answer, err := work.opts.HTTP.Post(target, "application/json", strings.NewReader("{}"))
				if err != nil {
					t.Fatal(err)
				}
				_ = answer.Body.Close()
			}
			failed := lostCall(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{GotFirstResponseByte: sync.OnceFunc(func() { close(answering) })}), t, work, target)
			if failed.Status != loadReset {
				t.Errorf("the load error's status is %q, want %q: %s", failed.Status, loadReset, failed.Error)
			}
			got := *failed.Connection
			if (got.IdleMS != nil) != row.carried || (got.FirstResponseByteAt != nil) != (row.answer != "") {
				t.Errorf("the connection is %s, want an idle time where it had carried a request and a first response byte where an answer began", workloadRaw(got))
			}
			got.IdleMS, got.FirstResponseByteAt = nil, nil
			if want := (CallConnection{LocalPort: <-port, Reused: row.carried, CarriedRequest: row.carried, RequestWritten: !row.beforeWrite}); got != want {
				t.Errorf("the connection is %s, want %s", workloadRaw(got), workloadRaw(want))
			}
			for def, record := range map[string]any{"load_error": failed, "request_answer": work.answers[len(work.answers)-1]} {
				value, err := jsonschema.UnmarshalJSON(bytes.NewReader(workloadRaw(record)))
				if err != nil {
					t.Fatal(err)
				}
				if err := resultsSchema(t, "#/$defs/"+def).Validate(value); err != nil {
					t.Errorf("the %s violates its schema: %v", def, err)
				}
			}
		})
	}
}

// net/http calls a pooled connection reused even where no request ever went out on it, as one that
// a listener closes at its header limit.
func TestALostCallSaysThatItsPooledConnectionHadCarriedNoRequest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		work, end := workloadWithAnUnusedConnection(t, &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/webhook/lost" {
				panic(http.ErrAbortHandler)
			}
		})})
		time.Sleep(2 * time.Second)
		got := *lostCall(t.Context(), t, work, "http://127.0.0.1/webhook/lost").Connection
		if want := (CallConnection{Reused: true, IdleMS: new(2000.0), RequestWritten: true}); !reflect.DeepEqual(got, want) {
			t.Errorf("the connection is %s, want %s", workloadRaw(got), workloadRaw(want))
		}
		end()
	})
}

// net/http puts a connection back in its pool before the caller has the answer, so the client's own
// idle limit can close it under a call that the listener answered.
func TestACallLostToItsClientsIdleLimitRecordsThatAnAnswerBegan(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		work, end := workloadOverPipes(t, &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})}, func() {})
		postOverPipes(t, work, "/webhook/github")
		time.Sleep(2 * time.Second)
		sent := time.Now()
		returned := make(chan struct{})
		pooledAgain := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{PutIdleConn: func(error) { <-returned }})
		failed := func() LoadError {
			defer close(returned)
			return lostCall(pooledAgain, t, work, "http://127.0.0.1/webhook/github")
		}()
		if !strings.Contains(failed.Error, "http: idle connection timeout") {
			t.Errorf("the call ended with %q, want its client's idle limit", failed.Error)
		}
		if want := (&CallConnection{Reused: true, CarriedRequest: true, IdleMS: new(2000.0), RequestWritten: true, FirstResponseByteAt: new(sent.UTC())}); !reflect.DeepEqual(failed.Connection, want) {
			t.Errorf("the connection is %s, want %s", workloadRaw(failed.Connection), workloadRaw(want))
		}
		end()
	})
}

func TestALostCallThatTimedOutStaysATimeout(t *testing.T) {
	t.Parallel()
	err := &url.Error{Op: "Post", URL: "http://127.0.0.1/webhook/github", Err: &callError{error: &net.OpError{Op: "read", Net: "tcp", Err: syscall.ETIMEDOUT}}}
	if got := loadErrorStatus(err); got != loadTimeout {
		t.Errorf("a timed-out read is recorded as %q, want %q", got, loadTimeout)
	}
}
