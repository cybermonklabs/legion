package dispatchstack

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// How long each kind of service may take to give its readiness answer, from its start. A fake, an
// issuer and cipherd answer in well under a second on a quiet machine, and their 90 s holds a
// start that a loaded machine slows many times over. Dispatch migrates its database at boot, and
// Postgres reads its data directory and runs its own recovery first, so each has longer; a
// JetStream server reads an empty store.
const (
	fakeBound     = 90 * time.Second
	issuerBound   = 90 * time.Second
	cipherdBound  = 90 * time.Second
	dispatchBound = 180 * time.Second
	postgresBound = 120 * time.Second
	busBound      = 30 * time.Second
)

// readyPace is how long awaitReady leaves between two asks of a service that has not answered
// yet. It bounds nothing: the service's bound is the wait's deadline, and an end the service
// reports cuts the wait at once.
const readyPace = 100 * time.Millisecond

// lastLineCount is how many of a service's last lines a failed start names.
const lastLineCount = 20

// readiness is one started service as awaitReady waits for it.
type readiness struct {
	// service is what the failure calls it: "stack 0's fake Envoy".
	service string
	// waitsFor is the answer it is waited for, as the failure says it: "answer GET
	// http://127.0.0.1:41234/healthz with 200".
	waitsFor string
	// bound is how long it may take, from the wait's start.
	bound time.Duration
	// probe asks the service once: whether it gave its readiness answer, and what it answered
	// otherwise, which the failure quotes as its last read. ctx ends at the bound and at the
	// service's end, so a probe the service never answers ends with the wait.
	probe func(ctx context.Context) (ready bool, reading string)
	// ended, closed, says the service has ended: its process exited, or its server in this process
	// stopped serving. Nil for a service nothing reports the end of.
	ended <-chan struct{}
	// howEnded says how it ended, read once ended is closed. Nil for no more than that it did.
	howEnded func() string
	// lastLines is its last lines of output, read when the wait fails. Nil for a service with no
	// output of its own.
	lastLines func() string
}

// awaitReady waits for r's service to give its readiness answer, asking at readyPace, and returns
// nil once it has. It fails, naming the service, the answer it waited for, its last read and its
// last lines, at the service's bound, and at once when the service reports its end, without
// waiting out the bound. ctx is the launcher's own stop: it ends the wait with ctx's error. This
// is the one wait for a started service the launcher has, a started Dispatch's among them.
func awaitReady(ctx context.Context, r readiness) error {
	wait, cancel := context.WithTimeout(ctx, r.bound)
	defer cancel()
	ask, cancelAsk := context.WithCancel(wait)
	defer cancelAsk()
	if r.ended != nil {
		go func() {
			select {
			case <-r.ended:
				cancelAsk()
			case <-ask.Done():
			}
		}()
	}
	pace := time.NewTimer(0)
	defer pace.Stop()
	reading := "nothing: it was not asked"
	for {
		select {
		case <-r.ended:
			return r.failure("ended before it was ready ("+r.how()+"), while the launcher waited for it to "+r.waitsFor, reading)
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("%s: the launcher stopped while it waited for it to %s: %w", r.service, r.waitsFor, err)
			}
			return r.failure(fmt.Sprintf("did not %s within %s", r.waitsFor, r.bound), reading)
		case <-pace.C:
		}
		ready, read := r.probe(ask)
		if ready {
			return nil
		}
		reading = read
		pace.Reset(readyPace)
	}
}

// how is how r's service ended, as its failure says it.
func (r readiness) how() string {
	if r.howEnded == nil {
		return "it reported its end"
	}
	return r.howEnded()
}

// failure is r's service's failed start: what happened, its last read and its last lines.
func (r readiness) failure(happened, reading string) error {
	text := r.service + " " + happened + "; last read: " + reading
	if r.lastLines != nil {
		text += "; its last lines:\n" + r.lastLines()
	}
	return errors.New(text)
}

// fixtureClient is the launcher's HTTP client for the services a run starts and the file store it
// is given: each HTTP readiness question, and stackBucket's PUT of a stack's bucket. It takes no
// proxy from the environment, and shares no connection with any other client: each request is a
// connection of its own.
var fixtureClient = &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}

// httpReadiness is the readiness of the service at url, which answers GET url with 200 once it is
// ready: /healthz for a fake, Dispatch and cipherd, /.well-known/openid-configuration for an
// issuer.
func httpReadiness(service, url string, bound time.Duration) readiness {
	return readiness{
		service:  service,
		waitsFor: "answer GET " + url + " with 200",
		bound:    bound,
		probe: func(ctx context.Context) (bool, string) {
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return false, err.Error()
			}
			response, err := fixtureClient.Do(request)
			if err != nil {
				return false, err.Error()
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(response.Body, 512))
			if response.StatusCode == http.StatusOK {
				return true, ""
			}
			return false, fmt.Sprintf("%s: %s", response.Status, strings.TrimSpace(string(body)))
		},
	}
}

// The statements a Postgres server's readiness is asked with. A server that answers selectOne is
// up: it has read its data directory, run its own recovery and opened its socket. processOne
// answers the process id the server's postmaster.pid names, which is 1 only for an image's
// container's own server: the image's entrypoint first runs a server of its own on the same
// socket to make its database, stops it, and only then hands the container to the server it was
// given, so a server on the socket that answers before then is the entrypoint's.
const (
	selectOne  = "select 1"
	processOne = "select split_part(pg_read_file('postmaster.pid'), chr(10), 1)"
)

// postgresReadiness is the readiness of the Postgres server query asks, each ask one call of
// query: selectOne answered, and with pidOne also processOne answering 1, so that
// createStackDatabase runs on the container's own server and not on the entrypoint's.
func postgresReadiness(service string, query func(ctx context.Context, statements ...string) ([]string, error), pidOne bool) readiness {
	waitsFor := "answer " + selectOne
	statements := []string{selectOne}
	if pidOne {
		waitsFor += " from its container's process 1"
		statements = append(statements, processOne)
	}
	return readiness{
		service:  service,
		waitsFor: waitsFor,
		bound:    postgresBound,
		probe: func(ctx context.Context) (bool, string) {
			answers, err := query(ctx, statements...)
			if err != nil {
				return false, err.Error()
			}
			if !pidOne {
				return true, ""
			}
			pid := answers[1]
			if pid == "1" {
				return true, ""
			}
			return false, "the server that answers is process " + pid + ", the image's entrypoint's own, not process 1"
		},
	}
}

// queryAt answers statements in order on one connection of its own to the database url names,
// closed after them, each answer as text; the first statement that fails ends it with its error.
// A failure names no part of url but what pgx's own error names: the host, user and database,
// never a password.
func queryAt(url string) func(ctx context.Context, statements ...string) ([]string, error) {
	return func(ctx context.Context, statements ...string) ([]string, error) {
		conn, err := pgx.Connect(ctx, url)
		if err != nil {
			return nil, err
		}
		defer conn.Close(ctx)
		answers := make([]string, 0, len(statements))
		for _, statement := range statements {
			var answer any
			if err := conn.QueryRow(ctx, statement).Scan(&answer); err != nil {
				return nil, err
			}
			answers = append(answers, fmt.Sprint(answer))
		}
		return answers, nil
	}
}

// lineTail is a writer that keeps the last lastLineCount lines written through it, for a failed
// start to name, and passes every byte on to its writer.
type lineTail struct {
	to    io.Writer
	mu    sync.Mutex
	lines []string
	open  []byte
}

func newLineTail(to io.Writer) *lineTail { return &lineTail{to: to} }

func (t *lineTail) Write(p []byte) (int, error) {
	t.mu.Lock()
	t.open = append(t.open, p...)
	for {
		end := bytes.IndexByte(t.open, '\n')
		if end < 0 {
			break
		}
		t.lines = append(t.lines, string(t.open[:end]))
		t.open = t.open[end+1:]
	}
	if over := len(t.lines) - lastLineCount; over > 0 {
		t.lines = append(t.lines[:0], t.lines[over:]...)
	}
	t.mu.Unlock()
	return t.to.Write(p)
}

// String is the last lines written, a line still open included, or a note that there were none.
func (t *lineTail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := t.lines
	if len(t.open) > 0 {
		lines = append(lines[:len(lines):len(lines)], string(t.open))
	}
	if len(lines) == 0 {
		return "(it wrote nothing)"
	}
	return strings.Join(lines, "\n")
}

// fileTail is the last lastLineCount lines of the file at path, or why there are none.
func fileTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "(" + err.Error() + ")"
	}
	tail := newLineTail(io.Discard)
	_, _ = tail.Write(data)
	return tail.String()
}
