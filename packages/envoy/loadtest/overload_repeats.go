package main

import (
	"bufio"
	"context"
	cryptorand "crypto/rand"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	attemptsFile = "attempts.tsv"

	commandTries          = 3
	commandDefaultWait    = time.Second
	commandWaitJitter     = 250 * time.Millisecond
	commandSendReserve    = time.Second
	commandDeadline       = 60 * time.Second
	commandReadSilence    = 10 * time.Second
	commandWriteSilence   = 20 * time.Second
	commandWriteWithin    = 30 * time.Second
	commandQueueWithin    = 48 * time.Second
	commandInFlightWithin = 55 * time.Second
	commandInFlightPause  = 3 * time.Second
	commandRunPause       = 10 * time.Second
	commandRunWithin      = 11 * time.Minute
	commandUploadFrom     = 1 << 20

	pageReadTries     = 3
	pageReadWait      = 500 * time.Millisecond
	pageReadDeadline  = 30 * time.Second
	pageRetryCeiling  = 30 * time.Second
	pageWriteDeadline = 15 * time.Second
	pageFirstBackoff  = time.Second
	pageMaxBackoff    = 30 * time.Second
)

var commandWritePauses = []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second}

const (
	codeOverloaded     = "OVERLOADED"
	codeDatabaseBusy   = "DATABASE_BUSY"
	codeRequestTimeout = "REQUEST_TIMEOUT"
	codeEditQueueFull  = "EDIT_QUEUE_FULL"
)

// repeatClient is the client that a request of the mix stands for: the dispatch command, or the page
// in a browser. Each sends a refused or unanswered request again by its own rule
// (packages/envoy-client/src/dispatch-http.ts, packages/dispatch/web/src/api/query-client.ts and
// features/writes/keyed-write.ts).
type repeatClient struct {
	page, write, keyed bool
	// storesNothing and upload are the two keyed writes for which the command does not wait for a run
	// that may still go on: a call that stores nothing, and a body of 1 MiB or more.
	storesNothing, upload bool
}

// commandStoresNothing are the routes that the command calls with a key although they store nothing
// (packages/envoy-client/src/dispatch-write-rows.ts, storesNothing).
var commandStoresNothing = map[string]bool{
	"/api/v1/markdown/round-trip": true, "/api/v1/markdown/file-round-trip": true, "/api/v1/issues/{key}/results/dry-run": true, "/api/v1/projects/{key}/related": true,
}

func (c repeatClient) name() string {
	if c.page {
		return "page"
	}
	return "command"
}

func (c repeatClient) tryTimeout() time.Duration {
	switch {
	case c.page && c.keyed:
		return pageWriteDeadline
	case c.page:
		return pageReadDeadline
	case c.keyed:
		return commandWriteSilence
	}
	return commandDeadline
}

type repeatState struct {
	client  repeatClient
	started time.Time
	try     int
	backoff time.Duration
	random  func() float64

	inFlight    bool
	mayRunSince time.Time
	runUntil    time.Time
}

func waitedOut(method string, res callResult) bool {
	switch res.status {
	case http.StatusTooManyRequests:
		return res.code == codeOverloaded || res.code == codeEditQueueFull
	case http.StatusServiceUnavailable:
		return method == http.MethodGet && (res.code == codeDatabaseBusy || res.code == codeRequestTimeout)
	}
	return false
}

func openWrite(res callResult) bool {
	return res.err != nil || res.status/100 == 5 || res.status == http.StatusTooManyRequests || res.code == contracts.IdempotencyKeyInFlight
}

func (r callResult) silent() bool {
	return r.connFailure == responseTimeout || r.connFailure == connectTimeout
}

// next is how long the client waits before it sends the request again, and false where it ends with
// the answer it has. The try that has just ended was sent at sent.
func (s *repeatState) next(now, sent time.Time, method string, res callResult) (time.Duration, bool) {
	asked := res.retryAfter
	switch {
	case s.client.page && s.client.keyed:
		if !openWrite(res) {
			return 0, false
		}
		busy := res.status == http.StatusTooManyRequests || res.status == http.StatusServiceUnavailable && (res.code == codeDatabaseBusy || res.code == codeRequestTimeout)
		if res.err == nil && asked > 0 && busy || res.code == contracts.IdempotencyKeyInFlight {
			return max(asked, pageFirstBackoff), true
		}
		wait := max(s.backoff, pageFirstBackoff)
		s.backoff = min(2*wait, pageMaxBackoff)
		return wait, true
	case s.client.page:
		if s.client.write || s.try >= pageReadTries || !openWrite(res) || res.code == "REFERENCES_TIMEOUT" || res.code == "SEARCH_TIMEOUT" {
			return 0, false
		}
		if asked > 0 {
			asked = min(asked, pageRetryCeiling)
			return asked + time.Duration(s.random()*float64(asked)), true
		}
		return pageReadWait, true
	case s.client.keyed:
		if !openWrite(res) {
			return 0, false
		}
		runs := res.code == contracts.IdempotencyKeyInFlight
		if !runs || s.mayRunSince.IsZero() {
			s.mayRunSince = sent
		}
		lastAsk := s.started.Add(commandInFlightWithin)
		if (runs || res.silent()) && !s.client.upload {
			if s.client.storesNothing {
				s.inFlight = true
			} else if s.runUntil.IsZero() {
				s.runUntil = s.mayRunSince.Add(commandRunWithin)
			}
		}
		var pause, within time.Duration
		paced := s.try <= len(commandWritePauses)
		if paced {
			pause = commandWritePauses[s.try-1]
		}
		inFlightPause := commandInFlightPause
		if paced {
			inFlightPause = min(pause, commandInFlightPause)
		}
		switch {
		case !s.runUntil.IsZero():
			if pause = inFlightPause; !now.Before(lastAsk) {
				pause = commandRunPause
			}
			if left := s.runUntil.Sub(now); left > 0 {
				pause = min(pause, left)
			}
			within = s.runUntil.Sub(s.started)
		case s.inFlight:
			pause, within = inFlightPause, commandInFlightWithin
		case res.code == codeEditQueueFull:
			if !paced {
				pause = commandWritePauses[len(commandWritePauses)-1]
			}
			within = commandQueueWithin
		case !paced:
			return 0, false
		default:
			within = commandWriteWithin
		}
		wait := max(pause, asked)
		return wait, now.Add(wait).Sub(s.started) <= within
	}
	if s.try >= commandTries || !waitedOut(method, res) {
		return 0, false
	}
	wait := asked
	if wait == 0 {
		wait = commandDefaultWait
	}
	wait += time.Duration(s.random() * float64(commandWaitJitter))
	return wait, now.Add(wait+commandSendReserve).Sub(s.started) < commandDeadline
}

type attemptLog struct {
	mu    sync.Mutex
	file  *os.File
	out   *bufio.Writer
	err   error
	ids   atomic.Int64
	agent string
	until atomic.Int64
}

var attemptColumns = []string{"id", "try", "client", "keyed", "method", "route", "sent_ns", "ms", "status", "code", "failure", "again", "user_agent"}

func newAttemptLog(dir, agent string) (*attemptLog, error) {
	f, err := os.Create(filepath.Join(dir, attemptsFile))
	if err != nil {
		return nil, err
	}
	l := &attemptLog{file: f, out: bufio.NewWriterSize(f, 1<<20), agent: agent}
	_, err = l.out.WriteString(strings.Join(attemptColumns, "\t") + "\n")
	return l, err
}

func (l *attemptLog) close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return errors.Join(l.err, l.out.Flush(), l.file.Close())
}

func (l *attemptLog) write(id int64, try int, c repeatClient, method, route string, res callResult, again bool) {
	line := make([]byte, 0, 256)
	line = strconv.AppendInt(line, id, 10)
	line = append(line, '\t')
	line = strconv.AppendInt(line, int64(try), 10)
	line = append(line, '\t')
	line = append(line, c.name()...)
	line = append(line, '\t')
	line = strconv.AppendBool(line, c.keyed)
	line = append(line, '\t')
	line = append(line, method...)
	line = append(line, '\t')
	line = append(line, route...)
	line = append(line, '\t')
	line = strconv.AppendInt(line, res.arrival(), 10)
	line = append(line, '\t')
	line = strconv.AppendFloat(line, float64(res.end-res.arrival())/1e6, 'f', 3, 64)
	line = append(line, '\t')
	line = strconv.AppendInt(line, int64(res.status), 10)
	line = append(line, '\t')
	line = append(line, res.code...)
	line = append(line, '\t')
	line = append(line, res.connFailure...)
	line = append(line, '\t')
	line = strconv.AppendBool(line, again)
	line = append(line, '\t')
	line = append(line, l.tryAgent(id, try)...)
	line = append(line, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, err := l.out.Write(line); err != nil && l.err == nil {
		l.err = fmt.Errorf("write %s: %w", attemptsFile, err)
	}
}

func (l *attemptLog) tryAgent(id int64, try int) string {
	return l.agent + "/" + strconv.FormatInt(id, 10) + "." + strconv.Itoa(try)
}

// superseded marks a try whose client stopped listening because the other ask of the same read had
// answered. It is no failure of the server.
const superseded = "superseded"

type sentTry struct {
	res callResult
	try int
}

type repeatedRequest struct {
	log    *attemptLog
	id     int64
	client repeatClient
	method string
	route  string
	send   func(ctx context.Context, agent string) callResult
	sent   int
}

func (r *repeatedRequest) once(ctx context.Context, try int) callResult {
	ctx, cancel := context.WithTimeout(ctx, r.client.tryTimeout())
	defer cancel()
	return r.send(ctx, r.log.tryAgent(r.id, try))
}

func (r *repeatedRequest) record(got sentTry, again bool) {
	r.log.write(r.id, got.try, r.client, r.method, r.route, got.res, again)
}

// sendRepeated sends one request of the mix as its client does: again after a refusal, a failure or a
// silence, by the client's own rule. It answers the last try. Without an attempt log it sends once.
func (a *api) sendRepeated(ctx context.Context, req mixRequest, path, contentType string, payload []byte, key string, opts sendOptions) callResult {
	l := a.attempts
	if l == nil {
		return a.send(ctx, req.method, path, req.who, contentType, payload, key, opts)
	}
	client := repeatClient{page: req.browser, write: isWrite(req.method)}
	if client.write && key == "" {
		key = cryptorand.Text()
	}
	client.keyed = key != ""
	client.storesNothing, client.upload = commandStoresNothing[req.entry.Route], len(payload) >= commandUploadFrom
	r := &repeatedRequest{log: l, id: l.ids.Add(1), client: client, method: req.method, route: req.entry.Route,
		send: func(ctx context.Context, agent string) callResult {
			own := opts
			own.userAgent = agent
			return a.send(ctx, req.method, path, req.who, contentType, payload, key, own)
		}}
	res := r.run(ctx, time.Now, sleepUntil)
	if res.wrote == 0 {
		// The run counts what it wrote as sent and the rest as left out. A request whose tries got no
		// connection was not left out: its client asked, and each try stands in the attempts as a failure.
		res.wrote = res.start
	}
	return res
}

func (r *repeatedRequest) run(ctx context.Context, now func() time.Time, sleep func(context.Context, time.Time) bool) callResult {
	state := &repeatState{client: r.client, started: now(), random: rand.Float64}
	for {
		var got sentTry
		sent := now()
		if !r.client.page && !r.client.write && r.sent == 0 {
			got = r.askTwice(ctx, commandReadSilence)
		} else {
			r.sent++
			got = sentTry{r.once(ctx, r.sent), r.sent}
		}
		state.try++
		wait, again := state.next(now(), sent, r.method, got.res)
		at := now().Add(wait)
		again = again && ctx.Err() == nil && at.UnixNano() < r.log.until.Load()
		r.record(got, again)
		if !again || !sleep(ctx, at) {
			return got.res
		}
	}
}

// askTwice is the command's read: a second ask goes out beside the first once that has been silent
// for a while, or in its place once it has broken, and the first whole answer is the read's.
func (r *repeatedRequest) askTwice(ctx context.Context, silent time.Duration) sentTry {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	answers := make(chan sentTry, 2)
	running := 0
	ask := func() {
		r.sent++
		running++
		try := r.sent
		go func() { answers <- sentTry{r.once(ctx, try), try} }()
	}
	ask()
	silence := time.NewTimer(silent)
	defer silence.Stop()
	for {
		select {
		case <-silence.C:
			if r.sent == 1 {
				ask()
			}
		case got := <-answers:
			running--
			if got.res.err != nil && ctx.Err() == nil {
				if r.sent == 1 {
					r.record(got, true)
					ask()
					continue
				}
				if running > 0 {
					r.record(got, true)
					continue
				}
			}
			if running > 0 {
				cancel()
				other := <-answers
				if other.res.err != nil {
					other.res.connFailure = superseded
				}
				r.record(other, false)
			}
			return got
		}
	}
}
