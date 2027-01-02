package onesource

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/signin"
)

// Pacing is how often the program asks for a list and makes a write beside the load.
type Pacing struct {
	List, Write, Five, Warm, Hour time.Duration
	Processors                    float64
}

type known struct {
	tap        *Tap
	statements map[string][]string
	fixed      []Sent
	like       Sent
	newer      Newer
	asked      []Asked
	takes      map[string]Taken
}

func (s *Station) learn(ctx context.Context, build Build) (_ *known, err error) {
	if known := s.known[build]; known != nil {
		return known, nil
	}
	o, err := s.open(ctx, build)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, o.close(ctx)) }()
	k := &known{tap: o.tap, statements: map[string][]string{}, takes: map[string]Taken{}, like: o.like}
	note := func(name Word, sent []Sent, plans map[string]Plan) {
		k.fixed = append(k.fixed, sent...)
		for id := range plans {
			if !slices.Contains(k.statements[string(name)], id) {
				k.statements[string(name)] = append(k.statements[string(name)], id)
			}
		}
		slices.Sort(k.statements[string(name)])
	}
	routeOf := func(call Call) Route {
		if s.Family == nil {
			return Route{}
		}
		return s.Family(call.Method, call.Path)
	}
	parts := map[string][]Taken{}
	adds := func(one Asked, got Seen) error {
		taken, err := o.TakesRead(ctx, one, got)
		if err != nil {
			return err
		}
		if one.List.Statement == "" {
			taken.Route = routeOf(one.List.Request(one.Target, s.chosen.Times))
		}
		parts[string(one.List.Name)] = append(parts[string(one.List.Name)], taken)
		return nil
	}
	k.asked, _ = s.comparable()
	answers, err := o.shop.Answered(ctx, 1)
	if err != nil {
		return nil, err
	}
	asked := withRuns(o.shop.Person, k.asked, answers)
	seen, err := o.See(ctx, asked)
	if err != nil {
		return nil, err
	}
	for _, one := range asked {
		got := seen[one.key()]
		note(one.List.Name, got.Sent, got.Plans)
		if err := adds(one, got); err != nil {
			return nil, err
		}
	}
	for _, list := range Others(s.chosen.Reader) {
		mine := slices.DeleteFunc(slices.Clone(s.chosen.Others), func(one Asked) bool { return one.List.Name != list.Name })
		seen, silent, err := o.seeOthers(ctx, mine)
		if err != nil {
			s.Log.Say("nobody knows what this route of the load sends, so each statement of the hour speaks for its family", Name("route", list.Name), Failure("why", err))
			continue
		}
		if silent == len(mine) {
			s.Log.Say("a request of this route sends the database nothing, also right after a restart of the server", Name("route", list.Name))
		}
		for _, one := range mine {
			if got, sends := seen[one.key()]; !sends {
				parts[string(list.Name)] = append(parts[string(list.Name)], Taken{Route: routeOf(one.List.Request(one.Target, s.chosen.Times)), Calls: map[string]float64{}})
			} else if err := adds(one, got); err != nil {
				return nil, err
			}
		}
	}
	for name, all := range parts {
		taken := together(all, slices.Repeat([]float64{1 / float64(len(all))}, len(all)))
		taken.Route = all[0].Route
		k.takes[name] = taken
	}
	for _, write := range Writes() {
		sent, explained, left, err := o.look(ctx, o.shop, write)
		if err != nil {
			return nil, err
		}
		plans := byID(explained)
		note(write.Name, sent, plans)
		taken, err := o.Takes(ctx, plans, o.sends(o.shop, left))
		if err != nil {
			return nil, Fail(write.Name, err)
		}
		taken.Route = routeOf(left[0])
		k.takes[string(write.Name)] = taken
	}
	newer, err := s.newerSent(ctx, o)
	if err != nil {
		return nil, err
	}
	passes, err := s.passesSent(ctx, build, o)
	if err != nil {
		return nil, err
	}
	for name, sent := range map[Word][]Sent{newerAnswer: {newer.sent}, overduePass: passes} {
		explained, err := o.Tap.Explain(ctx, sent)
		if err != nil {
			return nil, Fail(name, err)
		}
		note(name, sent, byID(explained))
		k.takes[string(name)] = Seen{Plans: byID(explained), Calls: callsIn(explained)}.takes()
	}
	k.newer = newer
	if _, err := o.shop.Clean(ctx); err != nil {
		s.Log.Say("some of what the writes made is left", Failure("why", err))
	}
	if s.known == nil {
		s.known = map[Build]*known{}
	}
	s.known[build] = k
	return k, nil
}

func pattern(items int) []int {
	weights := []int{1, 3, 7, 14}
	for len(weights) > items && len(weights) > 1 {
		last := len(weights) - 1
		weights[last-1] += weights[last]
		weights = weights[:last]
	}
	var total int
	for _, weight := range weights {
		total += weight
	}
	have, turns := make([]int, len(weights)), make([]int, total)
	for turn := range turns {
		best := 0
		for i, weight := range weights {
			if have[i] += weight; have[i] > have[best] {
				best = i
			}
		}
		have[best] -= total
		turns[turn] = best
	}
	return turns
}

type lending chan *Direct

func (l lending) ask(ctx context.Context, do func(*Direct) error) (time.Duration, error) {
	began := time.Now()
	select {
	case direct := <-l:
		defer func() { l <- direct }()
		err := do(direct)
		return time.Since(began), err
	case <-ctx.Done():
		return time.Since(began), Fail("a statement", ctx.Err())
	}
}

func (n Newer) pace(shop *Shop, direct lending, every time.Duration) Pace {
	return Pace{Name: newerAnswer, Limits: readLimits, Every: every, Ready: func(context.Context) (Timed, error) {
		return func(ctx context.Context) (time.Duration, error) {
			run, _, err := shop.going(ctx)
			if err != nil {
				return 0, err
			}
			return direct.ask(ctx, func(d *Direct) error { _, err := n.Ask(ctx, d, run); return err })
		}, nil
	}}
}

const lent = 4

const closedIssue = "ISSUE_CLOSED"

func leftOut(err error) error {
	if no := (refused{}); errors.As(err, &no) && no.code == closedIssue {
		return ErrLeftOut
	}
	return err
}

const longestRunning = `select coalesce(a.query_id::text, ''), extract(epoch from clock_timestamp() - a.query_start)::float8,
		coalesce((select string_agg(distinct c.relname::text, ' ' order by c.relname::text) from pg_locks l join pg_class c on c.oid = l.relation
			where l.pid = a.pid and l.locktype = 'relation' and l.database = (select oid from pg_database where datname = current_database()) and c.relkind in ('r', 'p', 'm')), '')
	from pg_stat_activity a where a.datname = current_database() and a.backend_type = 'client backend' and a.state = 'active' and a.pid <> pg_backend_pid()
	order by a.query_start limit 1`

func (s *Station) watched(ctx context.Context) func() []Field {
	looking, stop := context.WithCancel(ctx)
	var last []Field
	var looks sync.WaitGroup
	looks.Go(func() {
		for {
			_ = onDatabase(looking, s.Database, func(db *pgx.Conn) error {
				var id, tables string
				var seconds float64
				if err := db.QueryRow(looking, longestRunning).Scan(&id, &seconds, &tables); err != nil {
					return err
				}
				last = []Field{ID("statement", id), Count("seconds", seconds), Name("tables", Word(tables))}
				return nil
			})
			if pause(looking, watchEvery) != nil {
				return
			}
		}
	})
	return func() []Field {
		stop()
		looks.Wait()
		return last
	}
}

func (s *Station) begun(ctx context.Context, load Load, name, base string, pacing Pacing) (Window, <-chan error, Hour, error) {
	began := s.Now()
	longest := s.watched(ctx)
	window, cut, err := load.Start(ctx, name, base, pacing.Warm, pacing.Hour)
	slow := longest()
	if err != nil {
		late := errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil
		if late {
			s.Log.Say("the load was not ready in time, and this statement ran longest", slow...)
		}
		return Window{}, nil, Hour{Late: late}, Fail("starting the load", err)
	}
	return window, cut, Hour{Readied: max(0, window.From.Add(-pacing.Warm).Sub(began)).Seconds()}, nil
}

// Hour runs the load on the servers at base and measures each list and each write beside it.
func (s *Station) Hour(ctx context.Context, build Build, name, base string, load Load, pacing Pacing, journal io.Writer) (_ Hour, err error) {
	k, err := s.learn(ctx, build)
	if err != nil {
		return Hour{}, Fail("what the build sends", err)
	}
	db, err := pgx.ConnectConfig(ctx, s.Database)
	if err != nil {
		return Hour{}, Fail("connecting to the database", err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	client := NewClient(base, s.Agent, s.people())
	shop, err := OpenShop(ctx, db, client, s.chosen.Reader, s.chosen.Stock)
	if err != nil {
		return Hour{}, err
	}
	direct := make(lending, lent)
	for range lent {
		one, err := k.tap.Direct(ctx, k.like)
		if err != nil {
			return Hour{}, err
		}
		defer one.Close(context.WithoutCancel(ctx))
		direct <- one
	}
	replay, err := k.tap.Replay(ctx, k.fixed)
	if err != nil {
		return Hour{}, err
	}
	defer replay.Close(context.WithoutCancel(ctx))
	streams := &ended{}
	if err := streams.add(ctx, shop); err != nil {
		return Hour{}, err
	}

	window, cut, ready, err := s.begun(ctx, load, name, base, pacing)
	if err != nil {
		return ready, err
	}
	beside := &Beside{
		Log: s.Log, Database: s.Database, Paces: s.paces(k, client, shop, direct, streams, pacing), Statements: k.statements, Every: true,
		Passes: []string{string(overduePass)}, Processors: pacing.Processors, Five: pacing.Five, Journal: journal, Now: s.Now, Cut: cut,
		Plans: func(ctx context.Context) ([]Explained, error) { return replay.Run(ctx, false) },
	}
	var adding sync.WaitGroup
	beside.Mark = func(ctx context.Context) error {
		adding.Go(func() {
			if err := streams.add(ctx, shop); err != nil {
				s.Log.Say("no new short answer for the streams", Failure("why", err))
			}
		})
		return shop.StillOpen(ctx, db)
	}
	hour, err := beside.Run(ctx, window.From, window.To)
	adding.Wait()
	err = errors.Join(err, Untaken(ctx, s.Log, db))
	hour.Build, hour.Readied = string(build), ready.Readied
	hour.Requests = k.takes
	hour.finished(ctx, s.Log, load, s.Family)
	if left, err := shop.Clean(ctx); err != nil {
		s.Log.Say("some of what the writes made is left", Failure("why", err), Count("left", left))
	}
	return hour, err
}

func (h *Hour) finished(ctx context.Context, log *Log, load Load, family func(method, path string) Route) {
	judged, err := load.Finish(ctx)
	h.With(log, judged, family)
	h.endedBy(ctx, "the load and its judge", err)
}

func (h *Hour) endedBy(ctx context.Context, what Word, failed error) {
	if failed != nil && h.Broken == "" && ctx.Err() == nil {
		h.Broken = said(Fail(what, failed))
	}
}

func (s *Station) toOwn(base string) *Client {
	if slices.ContainsFunc(s.Settings, func(one string) bool { return strings.HasPrefix(one, "DISPATCH_IDENTITY=header:") }) {
		return NewClient(base, s.Agent, &signin.People{})
	}
	return NewClient(base, s.Agent, s.people())
}

func (s *Station) people() *signin.People {
	if s.People == nil {
		return &signin.People{}
	}
	return s.People
}

type ended struct {
	mu  sync.Mutex
	all []Target
}

func (e *ended) add(ctx context.Context, shop *Shop) error {
	targets, err := shop.Answered(ctx, 1)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.all = append(e.all, targets...)
	return err
}

func (e *ended) last() Target {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.all[len(e.all)-1]
}

func (s *Station) paces(k *known, client *Client, shop *Shop, direct lending, streams *ended, pacing Pacing) []Pace {
	var paces []Pace
	request := func(call Call) Timed {
		return func(ctx context.Context) (time.Duration, error) {
			answer, err := client.Do(ctx, call)
			return answer.Took, err
		}
	}
	statement := func(sent Sent) Timed {
		return func(ctx context.Context) (time.Duration, error) {
			return direct.ask(ctx, func(d *Direct) error { _, _, err := d.Ask(ctx, sent); return err })
		}
	}
	for _, list := range Lists(s.chosen.Reader) {
		var items []Asked
		for _, one := range k.asked {
			if one.List.Name == list.Name {
				items = append(items, one)
			}
		}
		turns, turn := pattern(len(items)), 0
		paces = append(paces, Pace{Name: list.Name, Limits: readLimits, Every: pacing.List, Ready: func(context.Context) (Timed, error) {
			if list.Ranked == ofRuns {
				return request(list.Request(streams.last(), s.chosen.Times)), nil
			}
			if len(items) == 0 || list.Without(s.chosen.Times, s.Now()) != "" {
				return nil, ErrLeftOut
			}
			one := items[turns[turn%len(turns)]]
			turn++
			if one.List.Statement != "" {
				return statement((&Direct{}).Sent(one.List.Statement, one.Target.ID)), nil
			}
			return request(one.List.Request(one.Target, s.chosen.Times)), nil
		}})
	}
	paces = append(paces, k.newer.pace(shop, direct, pacing.Write))
	for _, write := range Writes() {
		paces = append(paces, Pace{Name: write.Name, Limits: writeLimits, Every: pacing.Write, Ready: func(ctx context.Context) (Timed, error) { return shop.beside(ctx, write) }})
	}
	return paces
}
