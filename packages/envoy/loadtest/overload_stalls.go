package main

import (
	"bufio"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	stallCommits  = "commits"
	stallDatabase = "database"

	overloadStallsFile = "overload-stalls.json"
	stallStandbyName   = "loadgen_stall"
)

// overloadStall is one stall of the database during a run, from its place in the window on.
type overloadStall struct {
	Kind  string        `json:"kind"`
	At    time.Duration `json:"-"`
	For   time.Duration `json:"-"`
	From  time.Time     `json:"from,omitzero"`
	To    time.Time     `json:"to,omitzero"`
	Error string        `json:"error,omitempty"`
}

func (s overloadStall) String() string { return fmt.Sprintf("%s=%s@%s", s.Kind, s.For, s.At) }

func parseOverloadStalls(text string) ([]overloadStall, error) {
	if text == "" {
		return nil, nil
	}
	var out []overloadStall
	var last time.Duration
	for item := range strings.SplitSeq(text, ",") {
		kind, rest, named := strings.Cut(strings.TrimSpace(item), "=")
		length, at, placed := strings.Cut(rest, "@")
		if !named || !placed || kind != stallCommits && kind != stallDatabase {
			return nil, fmt.Errorf("-stall: %q is not %s=<length>@<place in the window> or %s=<length>@<place>", item, stallCommits, stallDatabase)
		}
		span, err := time.ParseDuration(length)
		if err != nil || span <= 0 {
			return nil, fmt.Errorf("-stall: %q is no length", length)
		}
		place, err := time.ParseDuration(at)
		if err != nil || place < 0 {
			return nil, fmt.Errorf("-stall: %q is no place in the window", at)
		}
		if place < last {
			return nil, fmt.Errorf("-stall: %q begins before the stall before it has ended", item)
		}
		last = place + span
		out = append(out, overloadStall{Kind: kind, At: place, For: span})
	}
	return out, nil
}

type stallControl struct {
	begin, end func(ctx context.Context) error
}

func inOrder(first, second func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error { return errors.Join(first(ctx), second(ctx)) }
}

// commitStall has each commit wait for a standby that does not exist. The setting is read again by a
// reload, so no server restarts. PostgreSQL ends such a wait, and keeps the commit, when the session
// gets a cancel request. A disk that stalls ends no commit for a cancel, so the proxy holds the
// cancel requests back for as long as the stall lasts.
func commitStall(pgURL string, cancels stallControl) stallControl {
	set := func(ctx context.Context, sql string) error {
		conn, err := pgx.Connect(ctx, pgURL)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(ctx, sql); err != nil {
			return err
		}
		_, err = conn.Exec(ctx, `select pg_reload_conf()`)
		return err
	}
	return stallControl{
		begin: inOrder(cancels.begin, func(ctx context.Context) error {
			return set(ctx, `alter system set synchronous_standby_names = '`+stallStandbyName+`'`)
		}),
		end: inOrder(func(ctx context.Context) error {
			return set(ctx, `alter system reset synchronous_standby_names`)
		}, cancels.end),
	}
}

const (
	freezeAll     = "all"
	freezeCancels = "cancels"
	freezePools   = "pools"

	poolShared = "shared"
)

// frozenProxy has loadgen proxy pass nothing on and close nothing, through its control address: of
// every connection, or of the cancel requests alone.
func frozenProxy(control, what string, span time.Duration) stallControl {
	return frozenProxyOf(control, url.Values{"what": {what}}, span)
}

// heldPools has loadgen proxy hold back the connections of the named pools alone, the new ones too.
func heldPools(control string, pools []string, span time.Duration) stallControl {
	return frozenProxyOf(control, url.Values{"what": {freezePools}, "pools": {strings.Join(pools, ",")}}, span)
}

func frozenProxyOf(control string, query url.Values, span time.Duration) stallControl {
	call := func(ctx context.Context, path string) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(control, "/")+path, nil)
		if err != nil {
			return err
		}
		resp, err := shortClient.Do(req)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("the proxy answered %s with HTTP %d", path, resp.StatusCode)
		}
		return nil
	}
	return stallControl{
		begin: func(ctx context.Context) error {
			frozen := maps.Clone(query)
			frozen.Set("for", (span + time.Minute).String())
			return call(ctx, "/freeze?"+frozen.Encode())
		},
		end: func(ctx context.Context) error { return call(ctx, "/thaw?"+query.Encode()) },
	}
}

func (st *step) runStalls(ctx context.Context) error {
	o := st.cfg.overload
	if o == nil || len(o.stalls) == 0 {
		return nil
	}
	done := make([]overloadStall, 0, len(o.stalls))
	var failed error
	for _, s := range o.stalls {
		if !sleepUntil(ctx, st.winStart.Add(s.At)) {
			failed = ctx.Err()
			break
		}
		control := frozenProxy(o.proxyControl, freezeAll, s.For)
		if s.Kind == stallCommits {
			control = commitStall(st.cfg.ep.pg, frozenProxy(o.proxyControl, freezeCancels, s.For))
		}
		s.From = time.Now().UTC()
		err := control.begin(ctx)
		if err == nil {
			st.lg.Printf("stall: %s begins, for %s", s.Kind, s.For)
			sleepUntil(ctx, s.From.Add(s.For))
		}
		endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		err = errors.Join(err, control.end(endCtx))
		cancel()
		s.To = time.Now().UTC()
		if err != nil {
			s.Error = err.Error()
			failed = errors.Join(failed, fmt.Errorf("stall %s: %w", s, err))
		}
		st.lg.Printf("stall: %s ended after %s", s.Kind, s.To.Sub(s.From).Round(time.Millisecond))
		done = append(done, s)
	}
	writeJSONFile(filepath.Join(st.cfg.out, overloadStallsFile), done, 0o644, st.lg)
	return failed
}

// freezer holds back what a proxy passes on. While it is frozen, no byte goes either way, no new
// connection reaches the target and none closes.
type freezer struct {
	mu    sync.Mutex
	thaw  chan struct{}
	timer *time.Timer
}

func (f *freezer) freeze(span time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.thaw == nil {
		f.thaw = make(chan struct{})
	}
	if f.timer != nil {
		f.timer.Stop()
	}
	f.timer = time.AfterFunc(span, f.release)
}

func (f *freezer) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.thaw != nil {
		close(f.thaw)
		f.thaw = nil
	}
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
}

func (f *freezer) wait() {
	for {
		f.mu.Lock()
		thaw := f.thaw
		f.mu.Unlock()
		if thaw == nil {
			return
		}
		<-thaw
	}
}

// proxyHold is what a proxy holds back: everything, the requests to cancel a statement, or the
// connections of some pools.
type proxyHold struct {
	all, cancels, pools freezer

	mu   sync.Mutex
	held []string
}

// heldConn is one connection of a proxy, and the pool that opened it.
type heldConn struct {
	hold *proxyHold
	pool string
}

func (c heldConn) waitToPass() {
	if c.hold == nil {
		return
	}
	c.hold.all.wait()
	c.hold.mu.Lock()
	held := slices.Contains(c.hold.held, c.pool)
	c.hold.mu.Unlock()
	if held {
		c.hold.pools.wait()
	}
}

const pgProtocolMajor = 3

// poolOf is the pool whose sessions have this application_name, which may end in the identity of
// their process.
func poolOf(application string) string {
	if at := len(application) - len(uuid.Nil.String()); at >= 0 && uuid.Validate(application[at:]) == nil {
		application = strings.TrimSpace(application[:at])
	}
	return cmp.Or(application, poolShared)
}

// startupPool is the pool that opens the connection whose first bytes stand in first, by the
// application_name of its startup message. It is empty for a connection that begins with anything else.
func startupPool(first *bufio.Reader) string {
	head, _ := first.Peek(8)
	if len(head) < 8 || binary.BigEndian.Uint32(head[4:])>>16 != pgProtocolMajor {
		return ""
	}
	message, err := first.Peek(int(binary.BigEndian.Uint32(head)))
	if err != nil {
		return ""
	}
	fields := strings.Split(string(message[8:]), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if name := fields[i+1]; fields[i] == "application_name" {
			return poolOf(name)
		}
	}
	return poolShared
}

func (h *proxyHold) of(what string) *freezer {
	switch what {
	case freezeAll:
		return &h.all
	case freezeCancels:
		return &h.cancels
	case freezePools:
		return &h.pools
	}
	return nil
}

const (
	pgCancelRequestLength = 16
	pgCancelRequestCode   = 80877102
)

// waitToDial reads the first bytes of a new connection and holds it where it is a cancel request and
// those are held, or where everything is.
func (h *proxyHold) waitToDial(first []byte) {
	if h == nil {
		return
	}
	if len(first) == 8 && binary.BigEndian.Uint32(first) == pgCancelRequestLength && binary.BigEndian.Uint32(first[4:]) == pgCancelRequestCode {
		h.cancels.wait()
	}
	h.all.wait()
}

func (h *proxyHold) handler() http.Handler {
	mux := http.NewServeMux()
	named := func(w http.ResponseWriter, r *http.Request) *freezer {
		f := h.of(r.URL.Query().Get("what"))
		if f == nil {
			http.Error(w, "what must be "+freezeAll+", "+freezeCancels+" or "+freezePools, http.StatusBadRequest)
		}
		return f
	}
	mux.HandleFunc("POST /freeze", func(w http.ResponseWriter, r *http.Request) {
		f := named(w, r)
		if f == nil {
			return
		}
		span, err := time.ParseDuration(r.URL.Query().Get("for"))
		if err != nil || span <= 0 {
			http.Error(w, "for must be a length above 0", http.StatusBadRequest)
			return
		}
		if f == &h.pools {
			h.mu.Lock()
			h.held = splitList(r.URL.Query().Get("pools"))
			h.mu.Unlock()
		}
		f.freeze(span)
		_ = json.NewEncoder(w).Encode(map[string]string{"frozen_for": span.String()})
	})
	mux.HandleFunc("POST /thaw", func(w http.ResponseWriter, r *http.Request) {
		f := named(w, r)
		if f == nil {
			return
		}
		f.release()
		_ = json.NewEncoder(w).Encode(map[string]bool{"frozen": false})
	})
	return mux
}
