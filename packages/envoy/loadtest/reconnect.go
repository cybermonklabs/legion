package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"math/rand/v2"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
)

const staleBacklog = 12600

const dashboardCaller = "browser"

const (
	reconnectLastID = "last_id"
	reconnectStale  = "stale"
	reconnectNoID   = "no_id"
)

var reconnectKinds = []string{reconnectLastID, reconnectStale, reconnectNoID}

const (
	reconnectSpread    = 2 * time.Second
	baseReconnectDelay = time.Second
	maxReconnectDelay  = 30 * time.Second
)

func reconnectDelay(attempt int, r *rand.Rand) time.Duration {
	if attempt <= 0 {
		return time.Duration(r.Float64() * float64(reconnectSpread))
	}
	ceiling := maxReconnectDelay
	if attempt < 5 {
		ceiling = baseReconnectDelay << attempt
	}
	return ceiling/2 + time.Duration(r.Float64()*float64(ceiling/2))
}

func refetchRoutes(m routeMix) []route {
	var out []route
	for _, r := range m.Routes {
		if r.Caller == dashboardCaller && !r.Conditional {
			out = append(out, r)
		}
	}
	return out
}

type reconnectRec struct {
	Socket         int         `json:"socket"`
	Kind           string      `json:"kind"`
	At             time.Time   `json:"at"`
	AfterRestart   bool        `json:"after_restart"`
	Since          int64       `json:"since"`
	Head           int64       `json:"head"`
	FailedAttempts int         `json:"failed_attempts"`
	GapMs          float64     `json:"gap_ms"`
	StartMs        float64     `json:"start_ms"`
	Complete       bool        `json:"complete"`
	ReplayFrames   int         `json:"replay_frames"`
	ReplayBytes    int64       `json:"replay_bytes"`
	ReplayMs       float64     `json:"replay_ms"`
	Refetch        *refetchRec `json:"refetch,omitempty"`
}

type refetchRec struct {
	Requests  int       `json:"requests"`
	Failures  int       `json:"failures"`
	Bytes     int64     `json:"bytes"`
	LatencyMs []float64 `json:"latency_ms"`
}

type replayTally struct {
	head   int64
	frames int
	bytes  int64
	last   int64
}

func (t *replayTally) add(f liveFrame) bool {
	if f.id > t.head {
		return false
	}
	t.frames++
	t.bytes += f.bytes
	t.last = f.at
	return true
}

type eventHead struct {
	url  string
	mu   sync.Mutex
	conn *pgx.Conn
}

func (h *eventHead) read(ctx context.Context) (int64, error) {
	var id int64
	err := h.query(ctx, `select coalesce(max(id), 0) from events`, nil, &id)
	return id, err
}

func (h *eventHead) readStale(ctx context.Context, rows int) (head, since int64, err error) {
	err = h.query(ctx, `select coalesce((select max(id) from events), 0),
		coalesce((select id from events order by id desc offset $1 limit 1), 0)`, []any{rows}, &head, &since)
	return head, since, err
}

func (h *eventHead) query(ctx context.Context, sql string, args []any, into ...any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn == nil {
		c, err := pgx.Connect(ctx, h.url)
		if err != nil {
			return err
		}
		h.conn = c
	}
	if err := h.conn.QueryRow(ctx, sql, args...).Scan(into...); err != nil {
		h.conn.Close(context.Background())
		h.conn = nil
		return err
	}
	return nil
}

func (h *eventHead) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn != nil {
		h.conn.Close(context.Background())
		h.conn = nil
	}
}

func checkStaleBacklog(ctx context.Context, pgURL string) error {
	conn, err := pgx.Connect(ctx, pgURL)
	if err != nil {
		return fmt.Errorf("-live-stale: count the event log: %w", err)
	}
	defer conn.Close(context.Background())
	var rows int64
	if err := conn.QueryRow(ctx, `select count(*) from events`).Scan(&rows); err != nil {
		return fmt.Errorf("-live-stale: count the event log: %w", err)
	}
	if rows <= staleBacklog {
		return fmt.Errorf("-live-stale: the event log holds %d rows; more than %d are needed to resume with %d rows above the cursor; extend the seed with stack.sh seed --min-events 13000", rows, staleBacklog, staleBacklog)
	}
	return nil
}

type refetcher struct {
	a         *api
	routes    []route
	issues    []seedIssue
	eventHead string
}

func (r refetcher) do(ctx context.Context, socket int) *refetchRec {
	is := r.issues[socket%len(r.issues)]
	out := &refetchRec{Requests: len(r.routes)}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, rt := range r.routes {
		wg.Go(func() {
			res := rt.call(ctx, r.a, rt.render(is, is.Project, nil, r.eventHead), who{person: viewerName(socket)}, "")
			mu.Lock()
			defer mu.Unlock()
			out.Bytes += int64(len(res.body))
			out.LatencyMs = append(out.LatencyMs, float64(res.end-res.arrival())/1e6)
			if !res.ok() {
				out.Failures++
			}
		})
	}
	wg.Wait()
	return out
}

func viewerName(socket int) string { return "viewer-" + strconv.Itoa(socket) }

type liveSockets struct {
	url          string
	dialer       websocket.Dialer
	marked       sync.Once
	nonce        int64
	retry        time.Duration
	seed         uint64
	resume       bool
	pages        *livePages
	stale        int
	head         func(context.Context) (int64, error)
	staleHead    func(ctx context.Context, rows int) (head, since int64, err error)
	refetch      func(ctx context.Context, socket int) *refetchRec
	restartBegun func() bool
	frame        func(liveFrame)
	bytes        atomic.Int64
	open         atomic.Int64
	reconnected  atomic.Int64
	standing     int
	mu           sync.Mutex
	recs         []reconnectRec
	socks        []*liveSocket
	conns        map[*websocket.Conn]bool
}

type liveSocket struct {
	life   liveLife
	close  context.CancelFunc
	sent   func()
	dialed func(start, end int64, status int, err error)
	opened func(closed int)
}

type liveLife struct {
	subscribed, closed int64
}

type upgradeWriteMark struct{}

func markUpgradeWrites(d *websocket.Dialer) {
	tcp := &net.Dialer{}
	tlsDialer := &tls.Dialer{NetDialer: tcp, Config: d.TLSClientConfig}
	mark := func(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			wrote, _ := ctx.Value(upgradeWriteMark{}).(*atomic.Bool)
			if err != nil || wrote == nil {
				return conn, err
			}
			return writeMarkedConn{Conn: conn, wrote: wrote}, nil
		}
	}
	d.NetDialContext = mark(tcp.DialContext)
	d.NetDialTLSContext = mark(tlsDialer.DialContext)
}

type writeMarkedConn struct {
	net.Conn
	wrote *atomic.Bool
}

func (c writeMarkedConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if err == nil {
		c.wrote.Store(true)
	}
	return n, err
}

func (s *liveSockets) stand(ctx context.Context, wg *sync.WaitGroup) {
	s.start(ctx, wg, &liveSocket{})
}

func (s *liveSockets) replace(ctx context.Context, wg *sync.WaitGroup, sent func(), dialed func(start, end int64, status int, err error), opened func(closed int)) {
	s.start(ctx, wg, &liveSocket{sent: sent, dialed: dialed, opened: opened})
}

func (s *liveSockets) start(ctx context.Context, wg *sync.WaitGroup, sock *liveSocket) {
	sockCtx, cancel := context.WithCancel(ctx)
	sock.close = cancel
	s.mu.Lock()
	i := len(s.socks)
	s.socks = append(s.socks, sock)
	s.mu.Unlock()
	wg.Go(func() {
		defer cancel()
		s.run(sockCtx, i)
	})
}

func (s *liveSockets) viewer(i int) int {
	if s.standing == 0 {
		return i
	}
	return i % s.standing
}

func (s *liveSockets) socket(i int) *liveSocket {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < len(s.socks) {
		return s.socks[i]
	}
	return nil
}

func (s *liveSockets) subscribed(i int, at int64) {
	s.mu.Lock()
	sock := s.socks[i]
	if sock.life.closed != 0 {
		s.mu.Unlock()
		return
	}
	sock.life.subscribed = at
	var ends []context.CancelFunc
	closed := 0
	if sock.opened != nil {
		now := time.Now().UnixNano()
		for j := i - s.standing; j >= 0 && s.socks[j].life.closed == 0; j -= s.standing {
			old := s.socks[j]
			old.life.closed = now
			ends = append(ends, old.close)
			if old.life.subscribed != 0 {
				closed++
			}
		}
	}
	s.mu.Unlock()
	if sock.opened != nil {
		sock.opened(closed)
	}
	for _, end := range ends {
		end()
	}
}

func (s *liveSockets) lives() []liveLife {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]liveLife, len(s.socks))
	for i, sock := range s.socks {
		out[i] = sock.life
	}
	return out
}

func (s *liveSockets) reconnects() []reconnectRec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]reconnectRec(nil), s.recs...)
}

func (s *liveSockets) run(ctx context.Context, i int) {
	s.marked.Do(func() { markUpgradeWrites(&s.dialer) })
	var lastID int64
	var sockEnd time.Time
	opened, staleDue := false, i < s.stale
	attempt, failed := 0, 0
	jitter := s.jitter(i)
	sock := s.socket(i)
	once := sock != nil && sock.dialed != nil
	viewer := viewerName(s.viewer(i))
	for ctx.Err() == nil {
		reconnect := opened && s.resume
		rec := reconnectRec{Socket: i}
		if reconnect {
			stale := staleDue && s.restartBegun()
			var err error
			if stale {
				rec.Head, rec.Since, err = s.staleHead(ctx, staleBacklog)
			} else {
				rec.Head, err = s.head(ctx)
			}
			if err != nil {
				failed++
				sleepUntil(ctx, time.Now().Add(s.nextDelay(&attempt, jitter)))
				continue
			}
			switch {
			case stale:
				rec.Kind = reconnectStale
			case lastID > 0:
				rec.Kind, rec.Since = reconnectLastID, lastID
			default:
				rec.Kind = reconnectNoID
			}
		}
		header, err := personHeader(ctx, s.url, viewer)
		if err != nil {
			if once {
				if ctx.Err() == nil {
					now := time.Now().UnixNano()
					sock.dialed(now, now, 0, err)
				}
				return
			}
			failed++
			sleepUntil(ctx, time.Now().Add(s.nextDelay(&attempt, jitter)))
			continue
		}
		dialCtx, wrote := ctx, (*atomic.Bool)(nil)
		if once {
			wrote = new(atomic.Bool)
			dialCtx = context.WithValue(ctx, upgradeWriteMark{}, wrote)
		}
		start := time.Now()
		conn, resp, err := s.dialer.DialContext(dialCtx, s.url, header)
		if once && wrote.Load() {
			sock.sent()
		}
		if once && ctx.Err() == nil {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			sock.dialed(start.UnixNano(), time.Now().UnixNano(), status, err)
		}
		if err != nil {
			if resp != nil {
				_ = resp.Body.Close()
			}
			if once {
				return
			}
			if ctx.Err() == nil {
				status := 0
				if resp != nil {
					status = resp.StatusCode
				}
				s.pages.refusedUpgrade(status)
			}
			failed++
			sleepUntil(ctx, time.Now().Add(s.nextDelay(&attempt, jitter)))
			continue
		}
		connected := time.Now()
		var refetched chan *refetchRec
		started := false
		tally := replayTally{head: rec.Head}
		stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
		s.hold(conn, true)
		n, ended := readLive(conn, s.nonce, rec.Since, time.Now,
			func(at int64, replayComplete bool) {
				if started {
					return
				}
				started = true
				s.open.Add(1)
				s.pages.back(s.viewer(i), time.Unix(0, at).UTC())
				if opened {
					s.reconnected.Add(1)
				} else if sock != nil {
					s.subscribed(i, at)
				}
				if !reconnect {
					return
				}
				if rec.Kind == reconnectStale {
					staleDue = false
				}
				rec.At, rec.AfterRestart = start, s.restartBegun()
				rec.FailedAttempts, failed = failed, 0
				rec.GapMs = float64(at-sockEnd.UnixNano()) / 1e6
				rec.StartMs = float64(at-start.UnixNano()) / 1e6
				rec.Complete = replayComplete
				if !rec.Complete && s.refetch != nil {
					refetched = make(chan *refetchRec, 1)
					go func() { refetched <- s.refetch(ctx, s.viewer(i)) }()
				}
			},
			func(f liveFrame) {
				lastID = max(lastID, f.id)
				f.replay = tally.add(f)
				f.socket = i
				s.frame(f)
			})
		stop()
		s.hold(conn, false)
		_ = conn.Close()
		s.bytes.Add(n)
		sockEnd = time.Now()
		if started {
			s.open.Add(-1)
		}
		atOnce := ctx.Err() == nil && s.pages.closed(s.viewer(i), conn, connected, sockEnd, ended)
		if !started {
			if once {
				return
			}
			failed++
			if !atOnce {
				sleepUntil(ctx, time.Now().Add(s.nextDelay(&attempt, jitter)))
			}
			continue
		}
		once = false
		attempt = 0
		if reconnect {
			rec.ReplayFrames, rec.ReplayBytes = tally.frames, tally.bytes
			if tally.frames > 0 {
				rec.ReplayMs = float64(tally.last-start.UnixNano()) / 1e6
			}
			if refetched != nil {
				rec.Refetch = <-refetched
			}
			s.mu.Lock()
			s.recs = append(s.recs, rec)
			s.mu.Unlock()
		}
		opened = true
		if !atOnce {
			sleepUntil(ctx, time.Now().Add(s.nextDelay(&attempt, jitter)))
		}
	}
}

func (s *liveSockets) hold(conn *websocket.Conn, open bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.conns == nil {
		s.conns = map[*websocket.Conn]bool{}
	}
	if open {
		s.conns[conn] = true
	} else {
		delete(s.conns, conn)
	}
}

// closeAll closes every open socket, so that each opens its next one after the page's own random
// delay.
func (s *liveSockets) closeAll() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		s.pages.ask(conn)
		_ = conn.Close()
	}
	return len(s.conns)
}

func (s *liveSockets) jitter(i int) *rand.Rand {
	return rand.New(rand.NewPCG(s.seed, instanceStream(socketJitterStreams, i)))
}

func (s *liveSockets) nextDelay(attempt *int, jitter *rand.Rand) time.Duration {
	if !s.resume {
		return s.retry
	}
	d := reconnectDelay(*attempt, jitter)
	*attempt++
	return d
}

type reconnectGroup struct {
	Reconnects        int   `json:"reconnects"`
	Complete          int   `json:"complete"`
	AfterRestart      int   `json:"after_restart"`
	FailedAttempts    int   `json:"failed_attempts"`
	GapMs             stat  `json:"gap_ms"`
	StartMs           stat  `json:"start_ms"`
	ReplayFrames      stat  `json:"replay_frames"`
	ReplayBytes       stat  `json:"replay_bytes"`
	ReplayMs          stat  `json:"replay_ms"`
	ReplayFramesTotal int   `json:"replay_frames_total"`
	ReplayBytesTotal  int64 `json:"replay_bytes_total"`
	Refetches         int   `json:"refetches"`
	RefetchRequests   int   `json:"refetch_requests"`
	RefetchFailures   int   `json:"refetch_failures"`
	RefetchBytes      int64 `json:"refetch_bytes"`
	RefetchMs         stat  `json:"refetch_ms"`
}

type reconnectSummary struct {
	Stale         int                       `json:"stale_sockets"`
	RefetchRoutes []string                  `json:"refetch_routes"`
	Groups        map[string]reconnectGroup `json:"groups"`
}

func summarizeReconnects(recs []reconnectRec, stale int, routes []route, inWindow func(time.Time) bool) *reconnectSummary {
	out := &reconnectSummary{Stale: stale, RefetchRoutes: []string{}, Groups: map[string]reconnectGroup{}}
	for _, r := range routes {
		out.RefetchRoutes = append(out.RefetchRoutes, r.Name)
	}
	type values struct{ gap, start, frames, bytes, replayMs, refetchMs []float64 }
	vals := map[string]*values{}
	for _, r := range recs {
		if !inWindow(r.At) {
			continue
		}
		for _, key := range []string{"all", r.Kind} {
			g, v := out.Groups[key], vals[key]
			if v == nil {
				v = &values{}
				vals[key] = v
			}
			g.Reconnects++
			if r.Complete {
				g.Complete++
			}
			if r.AfterRestart {
				g.AfterRestart++
			}
			g.FailedAttempts += r.FailedAttempts
			g.ReplayFramesTotal += r.ReplayFrames
			g.ReplayBytesTotal += r.ReplayBytes
			v.gap = append(v.gap, r.GapMs)
			v.start = append(v.start, r.StartMs)
			v.frames = append(v.frames, float64(r.ReplayFrames))
			v.bytes = append(v.bytes, float64(r.ReplayBytes))
			if r.ReplayFrames > 0 {
				v.replayMs = append(v.replayMs, r.ReplayMs)
			}
			if f := r.Refetch; f != nil {
				g.Refetches++
				g.RefetchRequests += f.Requests
				g.RefetchFailures += f.Failures
				g.RefetchBytes += f.Bytes
				v.refetchMs = append(v.refetchMs, f.LatencyMs...)
			}
			out.Groups[key] = g
		}
	}
	for key, g := range out.Groups {
		v := vals[key]
		g.GapMs, g.StartMs, g.ReplayFrames, g.ReplayBytes = mkStat(v.gap), mkStat(v.start), mkStat(v.frames), mkStat(v.bytes)
		g.ReplayMs, g.RefetchMs = mkStat(v.replayMs), mkStat(v.refetchMs)
		out.Groups[key] = g
	}
	return out
}
