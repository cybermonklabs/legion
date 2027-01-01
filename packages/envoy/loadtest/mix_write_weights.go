package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	mixCommentRoute         = "POST /api/v1/issues/{key}/comments"
	mixCommentEditRoute     = "PATCH /api/v1/comments/{id}"
	mixIssueUploadRoute     = "POST /api/v1/issues/{key}/artifacts"
	mixProjectUploadRoute   = "POST /api/v1/projects/{key}/artifacts"
	mixIssueChangeRoute     = "PATCH /api/v1/issues/{key}"
	mixAnswerRoute          = "POST /api/v1/asks/{id}/answer"
	mixMarkdownRoute        = "POST /api/v1/markdown/round-trip"
	mixFileMarkdownRoute    = "POST /api/v1/markdown/file-round-trip"
	mixDocumentEditRoute    = "POST /api/v1/artifacts/{id}/edits"
	mixKindRowLimit         = 1000
	mixKindTextBytes        = 16 << 20
	mixNewDocumentLimit     = 2000
	mixNewDocumentBytes     = 24 << 20
	mixConvertedLimit       = 1000
	mixConvertedBytes       = 16 << 20
	mixKindNamedAbove       = 0.01
	mixSmallKinds           = "kinds under 1% each"
	mixUploadWalkBytes      = 128 << 20
	mixPicksOf              = `to_jsonb((array_agg(q.pick order by q.at, q.pick))[1:16])::text`
	mixNoTargetHeld         = "the copy holds no target for it"
	mixNoDayText            = "the copy holds no text of that day for it"
	mixUnmarkedArtifactName = `a.name !~ 'lgm[0-9]+x'`
)

type mixWeighedKind struct {
	name          string
	day           int64
	notSent       string
	pool          *mixTargetPool
	spec          mixTargetSpec
	byPerson      bool
	write         func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any
	drawn, unsent atomic.Int64
}

type mixKindDraw []*mixWeighedKind

func (kinds mixKindDraw) sentAs(person bool) mixKindDraw {
	return slices.DeleteFunc(slices.Clone(kinds), func(kind *mixWeighedKind) bool { return kind.byPerson && !person })
}

func (kinds mixKindDraw) pick(r *rand.Rand) *mixWeighedKind {
	var total int64
	for _, kind := range kinds {
		if kind.notSent == "" {
			total += kind.day
		}
	}
	if total <= 0 {
		return nil
	}
	x := r.Int64N(total)
	for _, kind := range kinds {
		if kind.notSent != "" {
			continue
		}
		if x < kind.day {
			return kind
		}
		x -= kind.day
	}
	return nil
}

type mixWriteKind struct {
	Kind           string  `json:"kind"`
	Day            int64   `json:"day"`
	Share          float64 `json:"share"`
	Drawn          int64   `json:"drawn"`
	Unsent         int64   `json:"unsent,omitempty"`
	NotSentBecause string  `json:"not_sent_because,omitempty"`
}

func (kinds mixKindDraw) record() []mixWriteKind {
	var total int64
	for _, kind := range kinds {
		total += kind.day
	}
	out := make([]mixWriteKind, 0, len(kinds))
	for _, kind := range kinds {
		out = append(out, mixWriteKind{Kind: kind.name, Day: kind.day, Share: float64(kind.day) / float64(max(1, total)),
			Drawn: kind.drawn.Load(), Unsent: kind.unsent.Load(), NotSentBecause: kind.notSent})
	}
	return out
}

type mixWriteWeights struct {
	kinds        map[string]mixKindDraw
	people       []string
	converted    []string
	changes      *mixChangeDifferences
	commentTexts int
}

func (w *mixWriteWeights) of(mount string) mixKindDraw {
	if w == nil {
		return nil
	}
	return w.kinds[mount]
}

func (w *mixWriteWeights) record() map[string][]mixWriteKind {
	if w == nil || len(w.kinds) == 0 {
		return nil
	}
	out := map[string][]mixWriteKind{}
	for mount, kinds := range w.kinds {
		out[mount] = kinds.record()
	}
	return out
}

var mixWeighedWrites = map[string]bool{
	mixCommentRoute:       true,
	mixIssueUploadRoute:   true,
	mixProjectUploadRoute: true,
	mixIssueChangeRoute:   true,
	mixMarkdownRoute:      true,
	mixFileMarkdownRoute:  true,
}

type mixWeighedLoad struct {
	conn       *pgx.Conn
	pools      *mixPools
	weights    *mixWriteWeights
	converting *sync.Mutex
	setup      *mixSetup
	entry      *mixEntry
	from, to   time.Time
}

func (l *mixWeighedLoad) day(column string) string { return mixWithin(column, l.from, l.to) }

// dayIDs is the common table expression made: each id that the day's events of one type name in a
// field of their payload, once, with the number of those events. The planner has no size for a join
// through such a field, and a join on public.events itself reads the day again for each row of the
// other side.
func (l *mixWeighedLoad) dayIDs(event, field, where string) string {
	return `made as materialized (select (e.payload->>'` + field + `')::uuid as id, count(*) as events from public.events e
		where e.type = '` + event + `' and ` + l.day("e.created_at") + where + ` group by 1)`
}

// mixLookUp joins the rows of a table that where finds by a key of the rows before it. Its offset
// keeps the planner from reading the two sides in the other order, which costs one pass over made
// for each row of the table.
func mixLookUp(table, alias, where string) string {
	return ` cross join lateral (select ` + alias + `.* from public.` + table + ` ` + alias + ` where ` + where + ` offset 0) ` + alias
}

func (l *mixWeighedLoad) targets(ctx context.Context, kind *mixWeighedKind, spec mixTargetSpec) error {
	spec.noRefusal, spec.writeKind = true, kind.name
	pool, err := loadMixTargetPool(ctx, l.conn, l.pools, l.setup, l.entry, spec, max(1, mixPoolLimit/max(1, l.setup.copy.Multiple)))
	if err != nil {
		return fmt.Errorf("the targets of its %s: %w", kind.name, err)
	}
	kind.pool, kind.spec = pool, spec
	if pool == nil && kind.notSent == "" {
		kind.notSent = mixNoTargetHeld
	}
	return nil
}

var mixKindReads = map[string]func(l *mixWeighedLoad, ctx context.Context) (mixKindDraw, error){
	mixCommentRoute:       (*mixWeighedLoad).comments,
	mixCommentEditRoute:   (*mixWeighedLoad).commentEdits,
	mixIssueUploadRoute:   func(l *mixWeighedLoad, ctx context.Context) (mixKindDraw, error) { return l.uploads(ctx, false) },
	mixProjectUploadRoute: func(l *mixWeighedLoad, ctx context.Context) (mixKindDraw, error) { return l.uploads(ctx, true) },
	mixIssueChangeRoute:   (*mixWeighedLoad).issueChanges,
	mixAnswerRoute:        (*mixWeighedLoad).answers,
	mixMarkdownRoute:      func(l *mixWeighedLoad, ctx context.Context) (mixKindDraw, error) { return l.conversions(ctx, false) },
	mixFileMarkdownRoute:  func(l *mixWeighedLoad, ctx context.Context) (mixKindDraw, error) { return l.conversions(ctx, true) },
}

func (w *mixWriteWeights) reads(p *mixPools, s *mixSetup) []mixListRead {
	_, from, to := s.uploadWindow()
	converting := &sync.Mutex{}
	var reads []mixListRead
	mounts, entries := s.entriesByMount(func(e *mixEntry) bool { return !e.oneProject && mixKindReads[e.Method+" "+e.Route] != nil })
	for _, mount := range mounts {
		name := "the kinds of a day's " + mount
		reads = append(reads, mixListRead{name, func(ctx context.Context, conn *pgx.Conn) (func(), error) {
			for _, e := range entries[mount] {
				done := s.listing(name)
				kinds, err := mixKindReads[mount](&mixWeighedLoad{conn: conn, pools: p, weights: w, converting: converting, setup: s, entry: e, from: from, to: to}, ctx)
				if err != nil {
					return nil, fmt.Errorf("the weights of the writes: %s: %w", mount, err)
				}
				done(len(kinds))
				if len(kinds) > 0 {
					return func() {
						p.holdKinds(mount, kinds)
						w.kinds[mount] = kinds
					}, nil
				}
			}
			return nil, nil
		}})
	}
	return reads
}

// holdKinds names the kinds of a route's writes for which the lists of other reads hold nothing.
func (p *mixPools) holdKinds(mount string, kinds mixKindDraw) {
	switch {
	case mixUploads[mount] && len(p.uploadSizes) == 0:
		kinds[0].notSent = "the copy holds no file version of that day"
	case mount == mixAnswerRoute:
		pool := p.targets[mount]
		for _, kind := range kinds {
			if pool == nil || !slices.ContainsFunc(pool.held, kind.spec.fit) {
				kind.notSent = mixNoTargetHeld
			}
		}
	}
}

func (d *mixDrawer) correlateWeighed(r *rand.Rand, e *mixEntry, req *mixRequest) (*mixTarget, map[string]string, map[string]string, int, string) {
	kind := d.s.pools.weights.of(e.Method + " " + e.Route).pick(r)
	if kind == nil || kind.pool == nil {
		vals, srcs, remapped, issueKey := d.correlate(r, e)
		t := &mixTarget{}
		d.weigh(kind, t)
		return t, vals, srcs, remapped, issueKey
	}
	spec := kind.spec
	person := req.caller == mixPersonKind || req.caller == accesslog.KindToken
	spec.caller = req.caller
	spec.writerUnproven = !person && req.credential != accesslog.KindBrokerToken
	spec.personalToken = req.credential == accesslog.KindToken
	t, source, remapped, ok := d.drawPooled(r, e, kind.pool, spec, person)
	if !ok {
		return nil, nil, nil, 0, ""
	}
	d.weigh(kind, &t)
	issueKey := t.id
	if spec.project {
		issueKey = ""
	}
	return &t, map[string]string{"key": t.id}, map[string]string{"key": source}, remapped, issueKey
}

func (d *mixDrawer) weigh(kind *mixWeighedKind, t *mixTarget) {
	if kind == nil || t == nil || t.refused {
		return
	}
	held := *t
	t.write = func(r *rand.Rand, in mixBodyIn) any {
		body := kind.write(d, r, in, held)
		if body != nil {
			kind.drawn.Add(1)
		}
		return body
	}
}

func (in mixBodyIn) weighed(r *rand.Rand) any {
	if in.target == nil || in.target.write == nil {
		return nil
	}
	return in.target.write(r, in)
}

type mixHeldWrite interface {
	write(ctx context.Context, call func(body any) callResult) (callResult, bool)
}

type mixTypedWrite interface {
	eventType() string
}

func (req mixRequest) eventType() string {
	if typed, ok := req.body.(mixTypedWrite); ok {
		return typed.eventType()
	}
	return req.entry.eventType()
}

func decodePicks(t *mixTarget, extra string) error {
	if err := json.Unmarshal([]byte(extra), &t.picks); err != nil {
		return fmt.Errorf("not a JSON array of what a write names: %w", err)
	}
	return nil
}

func (t mixTarget) picked(r *rand.Rand) string { return t.picks[r.IntN(len(t.picks))] }

func (d *mixDrawer) kindOf(r *rand.Rand, mount string, spec *mixTargetSpec, person bool) *mixWeighedKind {
	kind := d.s.pools.weights.of(mount).sentAs(person).pick(r)
	if kind != nil {
		spec.fit = kind.spec.fit
	}
	return kind
}

func mixKindsText(kinds map[string][]mixWriteKind) string {
	if len(kinds) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(" The kinds of these writes take the shares of the same day on the copy:")
	for i, mount := range sortedKeys(kinds) {
		if i > 0 {
			b.WriteByte(';')
		}
		fmt.Fprintf(&b, " `%s`", mount)
		for j, kind := range kinds[mount] {
			if j > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, " %s %.1f%%", kind.Kind, 100*kind.Share)
			if kind.NotSentBecause != "" {
				fmt.Fprintf(&b, " (not sent: %s)", kind.NotSentBecause)
			}
		}
	}
	b.WriteByte('.')
	return b.String()
}
