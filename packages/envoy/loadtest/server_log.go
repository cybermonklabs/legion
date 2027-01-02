package main

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	serverLogStoppedExit  = 74
	serverLogChunk        = 1 << 16
	serverLogMostSpare    = 4 << 20
	serverLogLongestLine  = 1 << 20
	serverLogLeastParts   = 4
	serverLogPipeRest     = 2 * time.Second
	serverLogReadersWait  = 5 * time.Second
	serverLogSegmentBytes = 64 << 20
	serverLogStuckAfter   = 30 * time.Second
	serverLogMarkWait     = time.Second
)

type serverLogConfig struct {
	dir                 string
	run                 string
	segmentBytes, limit int64
	queueBytes          int64
	holdUnread          time.Duration
	stuckAfter          time.Duration
	command             []string
	stdout              io.Writer
	create              func(string) (*os.File, error)
	signals             <-chan os.Signal
}

func runServerLog(args []string) error {
	c := serverLogConfig{stdout: os.Stdout, create: createServerLogFile, stuckAfter: serverLogStuckAfter}
	fs := newCommandFlagSet("server-log", "-dir <dir> -limit-bytes <n> [-run <run>] [-hold-unread <d>] -- <command> [argument...]",
		"Runs a server and keeps what it writes, unchanged, in files below -dir that loadgen server-log-read prints. With -run it\n"+
			"writes one line for each answer of a search route to standard output. It passes signals to the server and ends with the\n"+
			"server's exit status, or with 128 and the signal's number. It stops the server and exits "+fmt.Sprint(serverLogStoppedExit)+" where it cannot keep a line.")
	fs.StringVar(&c.dir, "dir", "", "the directory of the log, which outlives a restart of the container (required)")
	fs.StringVar(&c.run, "run", "", "the run that each search answer's line names, "+serverLogRunForm.String()+" (default: no such lines)")
	fs.Int64Var(&c.limit, "limit-bytes", 0, "the most bytes that the log takes; past it the oldest go, but for the first part and what a reader has yet to print (required)")
	fs.Int64Var(&c.segmentBytes, "segment-bytes", serverLogSegmentBytes, "how many bytes a file of the log takes")
	fs.Int64Var(&c.queueBytes, "queue-bytes", 64<<20, "how many bytes wait in memory for a slow disk before the server waits too")
	fs.DurationVar(&c.holdUnread, "hold-unread", 0, "how long to wait, once the server has ended, for a reader that prints the log to its end")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	c.command = fs.Args()
	switch {
	case c.dir == "":
		return errors.New("-dir is required: the directory of the log")
	case c.run != "" && !serverLogRunForm.MatchString(c.run):
		return fmt.Errorf("-run %q does not have the form %s", c.run, serverLogRunForm)
	case c.segmentBytes < 1:
		return fmt.Errorf("-segment-bytes must be above 0, not %d", c.segmentBytes)
	case c.limit < serverLogLeastParts*c.segmentBytes:
		return fmt.Errorf("-limit-bytes %d must be at least %d times -segment-bytes %d", c.limit, serverLogLeastParts, c.segmentBytes)
	case c.queueBytes < serverLogChunk:
		return fmt.Errorf("-queue-bytes must be at least %d, not %d", serverLogChunk, c.queueBytes)
	case c.holdUnread < 0:
		return fmt.Errorf("-hold-unread must not be below 0, not %s", c.holdUnread)
	case len(c.command) == 0:
		return errors.New("name the server's command after --")
	}
	signals := make(chan os.Signal, 16)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2)
	defer signal.Stop(signals)
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	c.signals = signals
	status, err := serveServerLog(c)
	if status != 0 {
		return exitStatusError{status, cmp.Or(err, fmt.Errorf("the server ended with status %d", status))}
	}
	return err
}

func serveServerLog(c serverLogConfig) (status int, err error) {
	store, err := openServerLogStore(c.dir, time.Now(), c.segmentBytes, c.limit, c.create)
	var stopped *serverLogStop
	if errors.As(err, &stopped) {
		return serverLogStoppedExit, fmt.Errorf("%w, so the server is not started again", stopped)
	}
	if err != nil {
		return serverLogStoppedExit, fmt.Errorf("the server's log could not be opened, so the server was not started: %w", err)
	}
	from, to, err := os.Pipe()
	if err != nil {
		return serverLogStoppedExit, err
	}
	defer func() { _ = from.Close() }()
	growServerLogPipe(to)
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	server := exec.Command(c.command[0], c.command[1:]...)
	server.Stdout, server.Stderr, server.SysProcAttr = to, to, serverLogProcess()
	if err := errors.Join(server.Start(), to.Close()); err != nil {
		return serverLogStoppedExit, fmt.Errorf("the server was not started: %w", err)
	}
	ended, last := make(chan struct{}), make(chan struct{})
	go passServerSignals(c.signals, server.Process, ended, last)

	f := &serverLogFilter{store: store, extracts: searchExtracts{run: c.run, start: store.start}, unlisted: map[string]bool{},
		queue: newServerLogQueue(c.queueBytes), out: make(chan []byte, 1024), outFailed: make(chan struct{})}
	go f.take(from)
	written, kept := make(chan struct{}), make(chan error, 1)
	go func() { defer close(written); f.write(c.stdout) }()
	go func() {
		err := f.keep()
		if err != nil {
			f.queue.close()
			_ = server.Process.Kill()
		}
		kept <- err
		close(kept)
	}()
	finished := make(chan struct{})
	defer close(finished)
	stuck := f.watch(c.stuckAfter, finished)
	go func() {
		select {
		case <-stuck:
			_ = server.Process.Kill()
		case <-finished:
		}
	}()
	waited := server.Wait()
	close(ended)
	_ = from.SetReadDeadline(time.Now().Add(serverLogPipeRest))
	var stop error
	select {
	case stop = <-kept:
	case <-stuck:
		return serverLogStoppedExit, f.stuck(kept)
	}
	if stop == nil {
		stop = f.say(f.summary())
	}
	close(f.out)
	select {
	case <-written:
	case <-stuck:
		return serverLogStoppedExit, f.stuck(kept)
	}
	select {
	case <-f.outFailed:
		stop = cmp.Or(stop, error(&serverLogStop{word: serverLogStopOut}))
	default:
	}
	if errors.As(stop, &stopped) {
		return serverLogStoppedExit, errors.Join(fmt.Errorf("%w, so the server was stopped", stopped), store.stop(stopped.word))
	}
	if err := store.end(); err != nil {
		return serverLogStoppedExit, errors.Join(fmt.Errorf("%w, so its end is not kept", &serverLogStop{word: serverLogStopDisk}), err)
	}
	if err := holdServerLog(store.life, c.holdUnread, last); err != nil {
		return serverLogStoppedExit, err
	}
	return serverStatus(server.ProcessState, waited)
}

func serverStatus(state *os.ProcessState, waited error) (int, error) {
	if state == nil {
		return serverLogStoppedExit, waited
	}
	if how, ok := state.Sys().(syscall.WaitStatus); ok && how.Signaled() {
		return 128 + int(how.Signal()), fmt.Errorf("the server was ended by %s", how.Signal())
	}
	return state.ExitCode(), nil
}

func passServerSignals(signals <-chan os.Signal, server *os.Process, ended <-chan struct{}, last chan<- struct{}) {
	for s := range signals {
		select {
		case <-ended:
			close(last)
			return
		default:
			_ = server.Signal(s)
		}
	}
}

func holdServerLog(life string, unread time.Duration, last <-chan struct{}) error {
	began := time.Now()
	for {
		readers, err := liveServerLogReaders(life)
		if err != nil {
			return err
		}
		_, wasRead := os.Stat(filepath.Join(life, serverLogWasRead))
		waits := len(readers) > 0 && time.Since(began) < max(serverLogReadersWait, unread) ||
			wasRead != nil && time.Since(began) < unread
		if !waits {
			return nil
		}
		select {
		case <-last:
			return nil
		case <-time.After(serverLogPoll / 2):
		}
	}
}

type serverLogQueue struct {
	mu      sync.Mutex
	changed *sync.Cond
	most    int64
	pending []byte
	closed  bool
	longest time.Duration
}

func newServerLogQueue(most int64) *serverLogQueue {
	q := &serverLogQueue{most: most}
	q.changed = sync.NewCond(&q.mu)
	return q
}

func (q *serverLogQueue) put(b []byte) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	began := time.Now()
	for !q.closed && int64(len(q.pending)) >= q.most {
		q.changed.Wait()
	}
	q.longest = max(q.longest, time.Since(began))
	q.pending = append(q.pending, b...)
	q.changed.Broadcast()
	return !q.closed
}

func (q *serverLogQueue) take(spare []byte) ([]byte, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for !q.closed && len(q.pending) == 0 {
		q.changed.Wait()
	}
	taken := q.pending
	q.pending = nil
	if cap(spare) <= serverLogMostSpare {
		q.pending = spare[:0]
	}
	q.changed.Broadcast()
	return taken, len(taken) > 0
}

func (q *serverLogQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.changed.Broadcast()
}

type serverLogFilter struct {
	store     *serverLogStore
	extracts  searchExtracts
	unlisted  map[string]bool
	queue     *serverLogQueue
	out       chan []byte
	outFailed chan struct{}
	rest      []byte
	keeping   serverLogTask
	writing   serverLogTask
}

type serverLogTask struct{ since atomic.Int64 }

func (t *serverLogTask) begin() { t.since.Store(time.Now().UnixNano()) }

func (t *serverLogTask) end() { t.since.Store(0) }

func (t *serverLogTask) lasts(d time.Duration) bool {
	since := t.since.Load()
	return since != 0 && time.Since(time.Unix(0, since)) > d
}

func (f *serverLogFilter) watch(after time.Duration, finished <-chan struct{}) <-chan struct{} {
	stuck := make(chan struct{})
	go func() {
		ticker := time.NewTicker(after / 10)
		defer ticker.Stop()
		for {
			select {
			case <-finished:
				return
			case <-ticker.C:
				if f.keeping.lasts(after) || f.writing.lasts(after) {
					close(stuck)
					return
				}
			}
		}
	}()
	return stuck
}

func (f *serverLogFilter) stuck(kept <-chan error) error {
	f.queue.close()
	select {
	case <-kept:
	case <-time.After(serverLogMarkWait):
	}
	marked := make(chan error, 1)
	go func() { marked <- f.store.stop(serverLogStopStuck) }()
	select {
	case <-marked:
	case <-time.After(serverLogMarkWait):
	}
	return fmt.Errorf("%w, so the server was stopped", &serverLogStop{word: serverLogStopStuck})
}

func (f *serverLogFilter) take(from io.Reader) {
	defer f.queue.close()
	chunk := make([]byte, serverLogChunk)
	for {
		n, err := from.Read(chunk)
		if n > 0 && !f.queue.put(chunk[:n]) || err != nil {
			return
		}
	}
}

func (f *serverLogFilter) write(stdout io.Writer) {
	for b := range f.out {
		f.writing.begin()
		_, err := stdout.Write(b)
		f.writing.end()
		if err != nil {
			close(f.outFailed)
			return
		}
	}
}

func (f *serverLogFilter) say(b []byte) error {
	select {
	case f.out <- b:
		return nil
	case <-f.outFailed:
		return &serverLogStop{word: serverLogStopOut}
	}
}

func (f *serverLogFilter) keep() error {
	var batch []byte
	for {
		var more bool
		if batch, more = f.queue.take(batch); !more {
			break
		}
		f.keeping.begin()
		if err := f.store.append(batch); err != nil {
			return err
		}
		if err := f.lines(batch); err != nil {
			return err
		}
		f.keeping.end()
	}
	if len(f.rest) > 0 {
		return f.lines([]byte{'\n'})
	}
	return nil
}

func (f *serverLogFilter) lines(b []byte) error {
	if f.extracts.run == "" {
		return nil
	}
	var out bytes.Buffer
	for {
		end := bytes.IndexByte(b, '\n')
		if end < 0 {
			break
		}
		line := b[:end]
		if len(f.rest) > 0 {
			line = append(f.rest, line...)
			f.rest = f.rest[:0]
		}
		if err := f.line(line, &out); err != nil {
			return err
		}
		b = b[end+1:]
	}
	f.rest = append(f.rest, b...)
	if len(f.rest) > serverLogLongestLine {
		if bytes.Contains(f.rest, []byte(accesslog.Message)) {
			return &serverLogStop{word: serverLogStopForm}
		}
		f.rest = append(f.rest[:0], f.rest[len(f.rest)-len(accesslog.Message):]...)
	}
	if out.Len() == 0 {
		return nil
	}
	return f.say(out.Bytes())
}

func (f *serverLogFilter) line(text []byte, out *bytes.Buffer) error {
	line, kind := readServerLine(text)
	switch kind {
	case serverLineUnknown:
		return &serverLogStop{word: serverLogStopForm}
	case serverLineOther:
		return nil
	}
	extract, unlisted := f.extracts.next(line)
	for _, field := range unlisted {
		if !f.unlisted[field] {
			f.unlisted[field] = true
			_, _ = fmt.Fprintf(out, "loadtest: a search answer's %s is on no list, so the lines of the answers with it say %s\n", field, searchExtractUnlisted)
		}
	}
	if extract != "" {
		out.WriteString(extract + "\n")
	}
	return nil
}

func (f *serverLogFilter) summary() []byte {
	var used syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &used)
	cpu := time.Duration(used.Utime.Nano() + used.Stime.Nano())
	return fmt.Appendf(nil, "loadtest: server log ended lines=%d bytes=%d search_answers=%d longest_wait_ms=%.3f cpu_ms=%d\n",
		f.store.lines, f.store.bytes, f.extracts.seq, float64(f.queue.longest)/float64(time.Millisecond), cpu.Milliseconds())
}

type serverLineKind int

const (
	serverLineOther serverLineKind = iota
	serverLineRequest
	serverLineUnknown
)

func readServerLine(text []byte) (requestLine, serverLineKind) {
	if !bytes.Contains(text, []byte(accesslog.Message)) || otherRouteLine(text) {
		return requestLine{}, serverLineOther
	}
	fields, err := parseLineFields(strings.TrimSpace(string(text)))
	if err != nil {
		return requestLine{}, serverLineUnknown
	}
	line, err := requestLineOf(time.Time{}, fields)
	if err == nil {
		return line, serverLineRequest
	}
	if slices.ContainsFunc(fields, func(f lineField) bool { return f.Key == "msg" && f.Value != accesslog.Message }) {
		return requestLine{}, serverLineOther
	}
	return requestLine{}, serverLineUnknown
}

var otherRouteMembers = [][]byte{[]byte(`,"message":"` + accesslog.Message + `"`), []byte(`,"method":"`), []byte(`,"status":`)}

func otherRouteLine(text []byte) bool {
	if !bytes.HasPrefix(text, []byte(`{"time":"`)) || !bytes.HasSuffix(text, []byte("}")) {
		return false
	}
	for _, member := range otherRouteMembers {
		if !bytes.Contains(text, member) {
			return false
		}
	}
	_, rest, found := bytes.Cut(text, []byte(`,"route":"`))
	route, _, closed := bytes.Cut(rest, []byte{'"'})
	return found && closed && len(route) > 0 && !bytes.Contains(rest, []byte(`,"route":"`)) &&
		!slices.ContainsFunc(familyMounts(familySearch), func(m mountedRoute) bool { return m.Pattern == string(route) })
}
