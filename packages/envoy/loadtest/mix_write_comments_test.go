package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func (c targetCopy) weighed(t *testing.T, caller string, mounts ...string) (*mixRun, *mixDrawer) {
	t.Helper()
	var routes []mixRoute
	for _, mount := range mounts {
		routes = append(routes, targetRoute(mount, caller, landing))
	}
	day := mixSource{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)}
	mr, d := c.drawerOn(t, mixDocument{Schema: mixSchema, Source: day, Routes: routes}, copyRecord{Multiple: 1, ProjectSpans: []copyProjectSpan{{Project: "ED", Issues: 3}},
		Census: copyCensus{Sizes: copySizes{Copy: copySizeDistributions{IssueBytes: copyDistribution{P50: 100, Max: 1000}}}}})
	d.ids = []string{"ses-run-1", "ses-run-2", "ses-run-3"}
	d.s.registered = len(d.ids)
	var marker int64
	d.marker = func() int64 { marker++; return marker }
	return mr, d
}

func (c targetCopy) document(t *testing.T, issue, name string) string {
	t.Helper()
	return c.value(t, `select id::text from artifacts where issue_key = $1 and name = $2`, issue, name)
}

const (
	dayRemark = "## Why the lane waits\n\nSee dispatch://ED-2 and [the runner](dispatch://agent/ses-outsider), then dispatch://role/outside-role."
	dayAnswer = "The drain ends before the deploy starts."
	dayAside  = "This sentence holds the limit."
)

func dayOfComments(t *testing.T) targetCopy {
	t.Helper()
	c := writeTargetCopy(t)
	writer := map[string]any{"kind": "session", "id": "ses-writer"}
	comment := func(body map[string]any) {
		t.Helper()
		body["actor"] = writer
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/issues/ED-1/comments", "", body)
	}
	root := c.value(t, `select id::text from comments where issue_key = 'ED-1' and author->>'id' = 'alice'`)
	ask := c.value(t, `select min(id::text) from asks where issue_key = 'ED-1'`)
	comment(map[string]any{"body": dayRemark, "reply_to": root, "mentions": []map[string]any{{"target": "session:ses-beside"}}, "delivery": "btw"})
	comment(map[string]any{"body": dayAnswer, "ask_id": ask})
	comment(map[string]any{"body": dayAside, "anchor": map[string]any{"artifact": c.document(t, "ED-1", "plan.md"), "quote": "One task."}})
	return c
}

// Each kind of the day's comments is sent and lands as that kind: a plain comment, a reply that
// names a thread of its issue, a reply to a question of its issue and a comment anchored to words of
// a document of its issue. Each holds the run's marker first and then a text of the day.
func TestTheReplaySendsEachKindOfTheDaysComments(t *testing.T) {
	t.Parallel()
	c := dayOfComments(t)
	mr, d := c.weighed(t, accesslog.KindSharedToken, mixCommentRoute)
	texts := map[string][]string{mixKindComment: {"A person's comment.", "A session's comment."}, mixKindReply: {"## Why the lane waits"},
		mixKindAskReply: {dayAnswer}, mixKindAnchored: {dayAside}}
	r := rand.New(rand.NewPCG(5, 8))
	seen := map[string]int{}
	for i := 0; i < 200 && len(seen) < len(texts); i++ {
		req, ok := d.draw(r)
		if !ok {
			t.Fatalf("draw %d of %s named no target", i+1, mixCommentRoute)
		}
		tag := markerTag(d.nonce, req.marker)
		if status := c.send(t, mr, req); status != http.StatusCreated {
			t.Fatalf("the comment %#v on %s was answered %d, want 201", req.body, req.path, status)
		}
		kind := c.value(t, `select case when c.ask_id is not null and k.issue_key = c.issue_key then '`+mixKindAskReply+`'
				when c.reply_to is not null and root.issue_key = c.issue_key then '`+mixKindReply+`'
				when c.anchor->>'quote' <> '' and a.issue_key = c.issue_key then '`+mixKindAnchored+`' else '`+mixKindComment+`' end
			from comments c left join asks k on k.id = c.ask_id left join comments root on root.id = c.reply_to
			left join artifacts a on a.id = (c.anchor->>'artifact_id')::uuid where c.body like $1 || '%'`, tag)
		body := c.value(t, `select body from comments where body like $1 || '%'`, tag)
		if !slices.ContainsFunc(texts[kind], func(text string) bool { return strings.HasPrefix(body, tag+"\n\n"+text) }) {
			t.Fatalf("the %s of the replay holds %q, want the marker and then one of the day's texts %q", kind, body, texts[kind])
		}
		seen[kind]++
	}
	if len(seen) != len(texts) {
		t.Fatalf("200 draws sent the kinds %v, want each of %v", seen, sortedKeys(texts))
	}
	for _, kind := range d.s.pools.weights.of(mixCommentRoute).record() {
		if want := map[string]int64{mixKindComment: 2, mixKindReply: 1, mixKindAskReply: 1, mixKindAnchored: 1}[kind.Kind]; kind.Day != want || kind.Drawn != int64(seen[kind.Kind]) {
			t.Errorf("the record counts %+v, want %d of the day and %d drawn", kind, want, seen[kind.Kind])
		}
	}
	if got := d.s.differences(); got == nil || got.CommentTexts != 5 {
		t.Errorf("the record's differences are %+v, want the 5 texts of the day that the comments carry", got)
	}
}

// A comment of the day that is delivered to a session, a role or a person is delivered by the
// replay to sessions of the run alone, as many of them and in the same way, and never to its writer.
func TestTheReplayDeliversACommentToTheRunsOwnSessions(t *testing.T) {
	t.Parallel()
	c := dayOfComments(t)
	mr, d := c.weighed(t, accesslog.KindSharedToken, mixCommentRoute)
	r := rand.New(rand.NewPCG(5, 8))
	for range 200 {
		req, ok := d.draw(r)
		body, plain := req.body.(map[string]any)
		if !ok || !plain || body["reply_to"] == nil {
			continue
		}
		if status := c.send(t, mr, req); status != http.StatusCreated {
			t.Fatalf("the delivered comment %v was answered %d, want 201", body, status)
		}
		tag := markerTag(d.nonce, req.marker)
		reached := strings.Split(c.value(t, `select string_agg(m.target || ' ' || m.delivery, ',' order by m.target) from comment_mentions m
			join comments c on c.id = m.comment_id where c.body like $1 || '%'`, tag), ",")
		writer := body["actor"].(map[string]any)["id"].(string)
		for _, to := range reached {
			session, _ := strings.CutPrefix(strings.TrimSuffix(to, " btw"), "session:")
			if !slices.Contains(d.ids, session) || session == writer {
				t.Errorf("the replay's comment by %s reaches %q, want a session of the run %v other than its writer, by btw", writer, to, d.ids)
			}
		}
		if text := body["body"].(string); strings.Contains(text, "outside") || !strings.Contains(text, "dispatch://ED-2") {
			t.Errorf("the replay's comment holds %q, want the day's issue link and no party of the day", text)
		}
		return
	}
	t.Fatal("200 draws made no reply")
}

func TestTheReplayEditsACommentToAnEditedTextOfTheDay(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	comment := c.value(t, `select id::text from comments where issue_key = 'ED-1' and author->>'id' = 'alice'`)
	const edited = "The pool holds **twelve** lanes; see dispatch://ED-3."
	editTestOK(t, c.handler, http.MethodPatch, "/api/v1/comments/"+comment, "alice", map[string]any{"body": edited})
	mr, d := c.weighed(t, accesslog.KindUser, mixCommentEditRoute)
	req, ok := d.draw(rand.New(rand.NewPCG(5, 8)))
	if !ok {
		t.Fatal("the edit of a comment drew no comment")
	}
	if status := c.send(t, mr, req); status != http.StatusOK {
		t.Fatalf("PATCH %s %v was answered %d, want 200", req.path, req.body, status)
	}
	want := markerTag(d.nonce, req.marker) + "\n\n" + edited
	if body := c.value(t, `select body from comments where id = $1::uuid`, pathID("/api/v1/comments/{id}", req.path)); body != want {
		t.Errorf("the edited comment holds %q, want %q", body, want)
	}
}

func TestStandInsReplaceEachPartyOfATextByOneOfTheRun(t *testing.T) {
	t.Parallel()
	stand := func() *mixStandIns {
		return &mixStandIns{sessions: []string{"ses-a", "ses-b"}, people: []string{"tester@example.org"}, given: map[string]string{}}
	}
	for text, want := range map[string]string{
		"Ask dispatch://agent/ses-x.":                                 "Ask dispatch://agent/ses-a.",
		"[x](dispatch://role/r-1) and dispatch://agent/ses-x":         "[x](dispatch://agent/ses-a) and dispatch://agent/ses-b",
		"dispatch://agent/ses-x, dispatch://agent/ses-x":              "dispatch://agent/ses-a, dispatch://agent/ses-a",
		"[@A](dispatch://person/a@example.com) reads dispatch://ED-1": "[@A](dispatch://person/tester@example.org) reads dispatch://ED-1",
		"dispatch://role/a dispatch://role/b dispatch://role/c":       "dispatch://agent/ses-a dispatch://agent/ses-b " + mixPlainLink,
	} {
		if got := stand().rewrite(text); got != want {
			t.Errorf("rewrite(%q) = %q, want %q", text, got, want)
		}
	}
	many := &mixStandIns{given: map[string]string{}}
	for i := range contracts.MaxCommentMentions + 5 {
		many.sessions = append(many.sessions, fmt.Sprintf("ses-%02d", i))
	}
	for range len(many.sessions) {
		many.session()
	}
	if len(many.named) != contracts.MaxCommentMentions {
		t.Errorf("one comment names %d sessions, want at most the server's %d", len(many.named), contracts.MaxCommentMentions)
	}
}

func TestAQuoteIsWordsThatTheDocumentHolds(t *testing.T) {
	t.Parallel()
	const text = "# Drain\n\nThe worker drains the queue before each deploy of the service starts.\n\n- One\n- Two\n"
	tree, err := pmdoc.ParseRendering(text)
	if err != nil {
		t.Fatal(err)
	}
	first := 0
	for at := range uint64(20) {
		quote, err := mixQuoteOf(text, at)
		if err != nil || quote == "" {
			t.Fatalf("quote %d of the document is %q (%v), want words of it", at, quote, err)
		}
		if _, err := pmdoc.FindQuote(tree, quote, &first, nil); err != nil {
			t.Errorf("the document holds no quote %q: %v", quote, err)
		}
	}
	if quote, err := mixQuoteOf("\n", 1); quote != "" || err != nil {
		t.Errorf("a document of no words gives the quote %q (%v), want none", quote, err)
	}
}

// A kind whose target the copy does not hold is not sent, and the run's record says so.
func TestAKindTheCopyHoldsNoTargetForIsNamed(t *testing.T) {
	t.Parallel()
	c := dayOfComments(t)
	if _, err := c.database.Pool.Exec(context.Background(), `insert into artifact_deletions (artifact_id, delete_count, deleted_at, deleted_by) values ($1::uuid, 1, now(), '{"kind":"user","id":"alice"}')
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`, c.document(t, "ED-1", "plan.md")); err != nil {
		t.Fatal(err)
	}
	_, d := c.weighed(t, accesslog.KindSharedToken, mixCommentRoute)
	kinds := d.s.pools.weights.record()[mixCommentRoute]
	i := slices.IndexFunc(kinds, func(kind mixWriteKind) bool { return kind.Kind == mixKindAnchored })
	if i < 0 || kinds[i].NotSentBecause != mixNoTargetHeld {
		t.Fatalf("the record holds the kinds %+v, want %s not sent because %s", kinds, mixKindAnchored, mixNoTargetHeld)
	}
	r := rand.New(rand.NewPCG(5, 8))
	for range 100 {
		if req, _ := d.draw(r); req.body != nil {
			if _, anchored := req.body.(*mixAnchoredComment); anchored {
				t.Fatal("the replay drew an anchored comment, which the copy holds no document for")
			}
		}
	}
	if line := mixKindsText(d.s.pools.weights.record()); !strings.Contains(line, mixKindAnchored+" 20.0% (not sent: "+mixNoTargetHeld+")") {
		t.Errorf("the report's words are %q, want them to name the kind that is not sent", line)
	}
}

type sentStatements struct{ sent []pgx.TraceQueryStartData }

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.sent = append(s.sent, data)
	return ctx
}

func (s *sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type planNode struct {
	Type          string     `json:"Node Type"`
	Relation      string     `json:"Relation Name"`
	CTE           string     `json:"CTE Name"`
	Rows          float64    `json:"Actual Rows"`
	Loops         float64    `json:"Actual Loops"`
	Filtered      float64    `json:"Rows Removed by Filter"`
	JoinFiltered  float64    `json:"Rows Removed by Join Filter"`
	IndexFiltered float64    `json:"Rows Removed by Index Recheck"`
	Plans         []planNode `json:"Plans"`
}

func (n planNode) handled() (total, most float64, widest string) {
	total = (n.Rows + n.Filtered + n.JoinFiltered + n.IndexFiltered) * n.Loops
	most, widest = total, strings.TrimSpace(n.Type+" "+n.Relation+n.CTE)
	for _, child := range n.Plans {
		below, one, name := child.handled()
		total += below
		if one > most {
			most, widest = one, name
		}
	}
	return total, most, widest
}

// readsAtMost holds each statement that read sends to a number of rows that all nodes of its plan
// handle together. Rows are counted because a time would judge the machine.
func (c targetCopy) readsAtMost(t *testing.T, name string, limit float64, read func(conn *pgx.Conn) error) {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(c.url)
	if err != nil {
		t.Fatal(err)
	}
	statements := &sentStatements{}
	cfg.Tracer = statements
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if err := read(conn); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(statements.sent) == 0 {
		t.Fatalf("%s sent no statement", name)
	}
	for i, statement := range slices.Clone(statements.sent) {
		var raw []byte
		if err := conn.QueryRow(ctx, "explain (analyze, timing off, format json) "+statement.SQL, statement.Args...).Scan(&raw); err != nil {
			t.Fatalf("the plan of statement %d of %s: %v", i+1, name, err)
		}
		var plans []struct{ Plan planNode }
		if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("the plan of statement %d of %s is not one plan: %v", i+1, name, err)
		}
		if total, most, widest := plans[0].Plan.handled(); total > limit {
			t.Errorf("statement %d of %s handles %.0f rows, %.0f of them in %s, want at most %.0f: %.300s", i+1, name, total, most, widest, limit, statement.SQL)
		}
	}
}

// Each read of the day's writes goes over the copy's rows a fixed number of times. A plan that goes
// over the day's events once for each comment ends no more on the copy of a real day.
func TestTheDaysWritesAreReadInAFixedNumberOfPasses(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	_, d := c.weighed(t, accesslog.KindSharedToken, mixCommentRoute)
	c.exec(t, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select case when n % 2 = 0 then 'ED-' || (1 + n / 2 % 3) end, 'ED', 'bulk-' || n, 'bulk-' || (n / 4) || '.md', 'doc', '{"kind":"user","id":"alice"}'
			from generate_series(1, 1600) n;
		insert into asks (issue_key, author, question, state, answer)
			select 'ED-' || (1 + n % 3), '{"kind":"session","id":"ses-writer"}', 'Bulk question ' || n, 'answered', '{"selected":[],"text":"Yes."}' from generate_series(1, 800) n;
		insert into comments (issue_key, author, body, anchor)
			select a.issue_key, '{"kind":"session","id":"ses-writer"}', 'Bulk anchored.', jsonb_build_object('artifact_id', a.id, 'quote', 'x') from artifacts a
			where a.slug like 'bulk-%' and a.issue_key is not null;
		insert into comments (issue_key, author, body, ask_id)
			select k.issue_key, k.author, 'Bulk answer.', k.id from asks k where k.question like 'Bulk question %';
		insert into comments (issue_key, author, body, reply_to)
			select c.issue_key, c.author, 'Bulk reply.', c.id from comments c where c.body = 'Bulk anchored.';
		insert into events (seq, type, actor, payload, notify)
			select row_number() over (), made.type, '{}', jsonb_build_object('id', c.id), false
			from comments c cross join (values ('comment.created'), ('comment.edited')) made(type) where c.body like 'Bulk %';
		insert into events (seq, type, actor, payload, notify)
			select row_number() over (), 'ask.answered', '{}', jsonb_build_object('id', k.id), false from asks k where k.question like 'Bulk question %';
		insert into events (seq, type, actor, payload, notify)
			select row_number() over (), 'artifact.version', '{}', jsonb_build_object('artifact_id', a.id, 'version', jsonb_build_object('number', 2)), false
			from artifacts a where a.slug like 'bulk-%';
		analyze artifacts; analyze asks; analyze comments; analyze events; analyze issues`)
	const written = 1600 + 800 + 3*800 + 2*3*800 + 800 + 1600
	pools := d.s.pools
	l := &mixWeighedLoad{pools: &pools, weights: &mixWriteWeights{}, setup: d.s, entry: d.s.entries[0], from: time.Now().Add(-time.Hour), to: time.Now().Add(time.Hour)}
	for _, read := range []struct {
		name  string
		kinds func(ctx context.Context) (mixKindDraw, error)
		day   map[string]int64
		named []string
	}{
		{"the day's comments", l.comments, map[string]int64{mixKindReply: 800, mixKindAskReply: 800, mixKindAnchored: 800}, []string{mixKindReply, mixKindAskReply, mixKindAnchored}},
		{"the day's edits of comments", l.commentEdits, map[string]int64{mixKindCommentEdit: 2400}, nil},
		{"the day's answers", l.answers, map[string]int64{mixKindText: 800}, nil},
		{"the day's uploads to issues", func(ctx context.Context) (mixKindDraw, error) { return l.uploads(ctx, false) }, nil, []string{mixKindNewVersion}},
		{"the day's uploads to projects", func(ctx context.Context) (mixKindDraw, error) { return l.uploads(ctx, true) }, nil, []string{mixKindNewVersion}},
	} {
		var kinds mixKindDraw
		c.readsAtMost(t, read.name, 20*written, func(conn *pgx.Conn) (err error) {
			l.conn = conn
			kinds, err = read.kinds(context.Background())
			return err
		})
		for _, kind := range kinds {
			if want, counted := read.day[kind.name]; counted && kind.day != want {
				t.Errorf("%s hold %d of the kind %q, want %d", read.name, kind.day, kind.name, want)
			}
			if !slices.Contains(read.named, kind.name) {
				continue
			}
			if kind.pool == nil {
				t.Errorf("%s name no target of the kind %q", read.name, kind.name)
				continue
			}
			for _, target := range kind.pool.held {
				if len(target.picks) != 16 {
					t.Errorf("%s name %d picks of %s of the kind %q, want 16", read.name, len(target.picks), target.id, kind.name)
				}
			}
		}
	}
}

func (l *mixWeighedLoad) commentsBefore(ctx context.Context) (mixKindDraw, error) {
	kinds, texts, err := l.dayCommentsBefore(ctx, evCommentCreated, `case when c.suggestion is not null then '`+mixKindSuggestion+`'
		when c.ask_id is not null then '`+mixKindAskReply+`' when c.reply_to is not null then '`+mixKindReply+`'
		when c.anchor is not null then '`+mixKindAnchored+`' else '`+mixKindComment+`' end`)
	if err != nil {
		return nil, err
	}
	l.weights.commentTexts = texts
	made := `public.events e join public.comments c on c.id = (e.payload->>'id')::uuid`
	when := `e.type = '` + evCommentCreated + `' and ` + l.day("e.created_at")
	for _, kind := range kinds {
		var named string
		switch kind.name {
		case mixKindReply:
			named = `select distinct c.issue_key as key, root.id::text as pick, root.created_at as at from ` + made + `
				join public.comments root on root.id = coalesce(c.reply_to, c.id) and root.issue_key = c.issue_key
				where ` + when + ` and c.ask_id is null and root.ask_id is null and root.deleted_at is null`
		case mixKindAskReply:
			named = `select distinct c.issue_key as key, k.id::text as pick, k.created_at as at from ` + made + `
				join public.asks k on k.id = c.ask_id and k.issue_key = c.issue_key where ` + when
		case mixKindAnchored:
			named = `select distinct a.issue_key as key, a.id::text as pick, a.created_at as at from ` + made + `
				join public.artifacts a on a.id = (c.anchor->>'artifact_id')::uuid and a.issue_key = c.issue_key
				where ` + when + ` and ` + mixLiveDocument
		case mixKindSuggestion:
			kind.notSent = mixNoSuggestion
			continue
		default:
			continue
		}
		if err := l.targets(ctx, kind, mixTargetSpec{hole: "key", decode: decodePicks, held: `select q.key, '', '', ` + mixPicksOf + ` from (` + named + `) q
			join public.issues i on i.key = q.key where ` + mixSharedTokenIssue + ` group by q.key`}); err != nil {
			return nil, err
		}
	}
	return kinds, nil
}

func (l *mixWeighedLoad) commentEditsBefore(ctx context.Context) (mixKindDraw, error) {
	kinds, _, err := l.dayCommentsBefore(ctx, evCommentEdited, `'`+mixKindCommentEdit+`'`)
	return kinds, err
}

func (l *mixWeighedLoad) dayCommentsBefore(ctx context.Context, event, kindOf string) (kinds mixKindDraw, held int, err error) {
	rows, err := l.conn.Query(ctx, `with day as materialized (
			select distinct c.id, `+kindOf+` as kind from public.events e join public.comments c on c.id = (e.payload->>'id')::uuid
			where e.type = '`+event+`' and `+l.day("e.created_at")+` and c.deleted_at is null and c.issue_key is not null),
		drawn as (select id, kind, count(*) over (partition by kind) as n, row_number() over (partition by kind order by md5(id::text)) as o from day)
		select d.kind, d.n, c.body, coalesce((select jsonb_agg(m.target order by m.target) from public.comment_mentions m where m.comment_id = c.id), '[]')::text,
			coalesce((select min(m.delivery) from public.comment_mentions m where m.comment_id = c.id), '')
		from drawn d join public.comments c on c.id = d.id where d.o <= $1 order by d.o, d.kind`, mixKindRowLimit)
	if err != nil {
		return nil, 0, fmt.Errorf("the day's comments: %w", err)
	}
	texts := map[string][]mixDayComment{}
	days := map[string]int64{}
	size := 0
	var kind, body, mentions, delivery string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&kind, &n, &body, &mentions, &delivery}, func() error {
		days[kind] = n
		if size+len(body) > mixKindTextBytes {
			return nil
		}
		size += len(body)
		held++
		var targets []string
		if err := json.Unmarshal([]byte(mentions), &targets); err != nil {
			return fmt.Errorf("the targets %.200q of a comment: %w", mentions, err)
		}
		texts[kind] = append(texts[kind], mixDayComment{body: body, targets: mixTargetsBesideLinks(body, targets), delivery: delivery})
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("the day's comments: %w", err)
	}
	for _, name := range sortedKeys(days) {
		drawn := texts[name]
		k := &mixWeighedKind{name: name, day: days[name], write: func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
			return d.commentOf(r, in, name, drawn[r.IntN(len(drawn))], t)
		}}
		if len(drawn) == 0 {
			k.notSent = mixNoDayText
		}
		kinds = append(kinds, k)
	}
	return kinds, held, nil
}

func (l *mixWeighedLoad) answersBefore(ctx context.Context) (mixKindDraw, error) {
	rows, err := l.conn.Query(ctx, `select case when k.kind = 'approval' then `+mixApprovalAnswer+`
			when jsonb_typeof(k.answer->'selected') = 'array' and k.answer->'selected' <> '[]' then '`+mixKindOption+`' else '`+mixKindText+`' end, count(*)
		from public.events e join public.asks k on k.id = (e.payload->>'id')::uuid
		where e.type = '`+evAskAnswered+`' and `+l.day("e.created_at")+` and k.answer is not null group by 1 order by 1`)
	if err != nil {
		return nil, fmt.Errorf("the day's answers: %w", err)
	}
	pool := l.pools.targets[mixAnswerRoute]
	var kinds mixKindDraw
	var name string
	var n int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &n}, func() error {
		kind := &mixWeighedKind{name: name, day: n, byPerson: name == mixKindApproval || name == mixKindChanges}
		kind.spec.fit = map[string]func(mixTarget) bool{mixKindOption: mixAsksOption, mixKindText: mixAsksQuestion,
			mixKindApproval: mixAsksApproval, mixKindChanges: mixAsksApproval}[name]
		if pool == nil || !slices.ContainsFunc(pool.held, kind.spec.fit) {
			kind.notSent = mixNoTargetHeld
		}
		answered := name
		kind.write = func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
			body := map[string]any{"expected_edited_at": nil, "text": in.marker}
			switch answered {
			case mixKindOption:
				labels := mixLabels(t)
				body["selected"] = []any{labels[r.IntN(len(labels))]}
			case mixKindApproval:
				body["selected"] = []any{docs.ApprovalOptionApprove}
			case mixKindChanges:
				body["selected"] = []any{docs.ApprovalOptionRequestChanges}
				body["text"] = d.s.text(r, in.marker, answerSize(l.entry, r))
			default:
				body["text"] = d.s.text(r, in.marker, answerSize(l.entry, r))
			}
			return mixActor(body, in.session)
		}
		kinds = append(kinds, kind)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("the day's answers: %w", err)
	}
	return kinds, nil
}

func (l *mixWeighedLoad) uploadsBefore(ctx context.Context, project bool) (mixKindDraw, error) {
	var newDocuments, newFiles, documentVersions, fileVersions int64
	if err := l.conn.QueryRow(ctx, `select count(*) filter (where a.kind = 'doc' and not a.is_primary), count(*) filter (where a.kind <> 'doc')
		from public.artifacts a where a.session_id is null and (a.issue_key is null) = $1 and `+l.day("a.created_at"), project).Scan(&newDocuments, &newFiles); err != nil {
		return nil, fmt.Errorf("the day's new documents and files: %w", err)
	}
	if err := l.conn.QueryRow(ctx, `select count(*) filter (where a.kind = 'doc'), count(*) filter (where a.kind <> 'doc')
		from public.events e join public.artifacts a on a.id = (e.payload->>'artifact_id')::uuid
		where e.type = '`+evArtifactVersion+`' and `+l.day("e.created_at")+` and (e.payload->'version'->>'number')::bigint > 1
			and a.session_id is null and (a.issue_key is null) = $1`, project).Scan(&documentVersions, &fileVersions); err != nil {
		return nil, fmt.Errorf("the day's new versions: %w", err)
	}
	files := newFiles + fileVersions
	kinds := mixKindDraw{
		{name: mixKindFile, day: files, write: func(d *mixDrawer, r *rand.Rand, in mixBodyIn, _ mixTarget) any { return d.s.fileUpload(r, in) }},
		{name: mixKindNewDocument, day: newDocuments},
		{name: mixKindNewVersion, day: mixUploadedVersions(documentVersions, files+newDocuments, l.setup.editsPerUpload())},
	}
	if len(l.pools.uploadSizes) == 0 {
		kinds[0].notSent = "the copy holds no file version of that day"
	}
	if err := l.newDocuments(ctx, kinds[1], project); err != nil {
		return nil, err
	}
	return kinds, l.newVersionsBefore(ctx, kinds[2], project)
}

func (l *mixWeighedLoad) newVersionsBefore(ctx context.Context, kind *mixWeighedKind, project bool) error {
	if kind.day == 0 {
		return nil
	}
	const pick = `a.id::text || ' ' || case when exists (select 1 from public.artifacts o where o.id <> a.id and o.name = a.name
			and o.issue_key is not distinct from a.issue_key and o.project_key is not distinct from a.project_key) then a.slug else a.name end`
	owner, owned := `a.issue_key`, mixOpenIssueDocument
	if project {
		owner, owned = `a.project_key`, `a.issue_key is null`
	}
	if err := l.targets(ctx, kind, mixTargetSpec{hole: "key", project: project, decode: decodePicks,
		held: `select q.key, '', '', ` + mixPicksOf + ` from (
			select distinct ` + owner + ` as key, ` + pick + ` as pick, a.created_at as at
			from public.events e join public.artifacts a on a.id = (e.payload->>'artifact_id')::uuid
			where e.type = '` + evArtifactVersion + `' and ` + l.day("e.created_at") + ` and (e.payload->'version'->>'number')::bigint > 1
				and not a.is_primary and ` + mixUnmarkedArtifactName + ` and ` + owned + ` and ` + mixLiveDocument + `) q group by q.key`}); err != nil {
		return err
	}
	kind.write = func(d *mixDrawer, r *rand.Rand, in mixBodyIn, t mixTarget) any {
		if d.s.edits == nil {
			return nil
		}
		id, name, _ := strings.Cut(t.picked(r), " ")
		v := &mixNewVersion{walks: d.s.edits, id: id, upload: mixUpload{Name: name, Type: mixMarkdownType, Summary: in.marker}, unsent: func() { kind.unsent.Add(1) }}
		if in.session != "" {
			v.upload.Actor = sessionActor(in.session)
		}
		return v
	}
	return nil
}

func readMixTargetsBefore(ctx context.Context, conn *pgx.Conn, held, needsProof string, decode func(t *mixTarget, extra string) error,
	top []string, sources int, f mixReplicaForm) ([]mixTarget, error) {
	args := []any{top, max(1, sources), f.multiple}
	families := `select h.*, h.id as source, r.k as replica from h cross join generate_series(0, $3::integer - 1) r(k)`
	switch {
	case f.key:
		families = `select h.*, split_part(h.id, '-', 1) || '-' || (1 + (split_part(h.id, '-', 2)::bigint - 1) % span.n) as source,
			(split_part(h.id, '-', 2)::bigint - 1) / span.n as replica
			from h cross join lateral (select ($4::jsonb ->> split_part(h.id, '-', 1))::bigint n) span
			where split_part(h.id, '-', 2) ~ '^[0-9]+$' and span.n > 0
				and split_part(h.id, '-', 2)::bigint between 1 and span.n * $3::integer`
		args = append(args, f.spans)
	case f.project:
		families += ` where ($4::jsonb ->> h.id)::bigint > 0`
		args = append(args, f.spans)
	case f.replicated && f.multiple > 1:
		ids := `select distinct ` + quoteIdent(f.table.Column) + `::text as id from public.` + quoteIdent(f.table.Table)
		families = `with ids as materialized (` + ids + `),
			originals as (select source.id from ids source join ids twin on twin.id = md5(source.id || ':1')::uuid::text)
			select h.*, source.id as source, r.k as replica from originals source cross join generate_series(0, $3::integer - 1) r(k)
			join h on h.id = case when r.k = 0 then source.id else md5(source.id || ':' || r.k)::uuid::text end`
	}
	args = append(args, f.closes.ids(), f.owner)
	rows, err := conn.Query(ctx, `with h as materialized (select t.id, t.person, t.session, t.extra, `+cmp.Or(needsProof, "false")+` proven
			from (`+held+`) t(id, person, session, extra)
			where not exists (select 1 from unnest($`+strconv.Itoa(len(args)-1)+`::text[]) closing(id) where closing.id = t.id)),
		f as materialized (`+families+`),
		s as (select source, row_number() over (order by (source = any($1)) desc, md5(source)) o
			from (select distinct source from f) sources order by o limit $2)
		select f.id, f.person, f.session, f.extra, f.proven, exists (select 1 from (select login from public.session_owners
			where session_id = f.session order by first_at desc fetch first row with ties) newest where newest.login <> $`+strconv.Itoa(len(args))+`), s.source, f.replica from s
		join f on f.source = s.source order by s.o, f.replica, f.person`, args...)
	if err != nil {
		return nil, err
	}
	var out []mixTarget
	var row mixTarget
	var extra string
	_, err = pgx.ForEachRow(rows, []any{&row.id, &row.person, &row.session, &extra, &row.proven, &row.others, &row.source, &row.replica}, func() error {
		t := row
		if decode != nil {
			if err := decode(&t, extra); err != nil {
				return fmt.Errorf("%s holds %.200q: %w", t.id, extra, err)
			}
		}
		line := f.closes.without(t.line)
		if f.closes.holds(t) || len(line) == 0 && len(t.line) > 0 {
			return nil
		}
		t.line = line
		out = append(out, t)
		return nil
	})
	return out, err
}

const openApprovalAskBefore = `exists (select 1 from (select a.id::text as artifact) document, public.asks a
		where a.kind = 'approval' and a.state = 'open' and jsonb_path_query_array(a.approval, '$.documents[*].artifact_id') ? document.artifact)`

func shownKinds(kinds mixKindDraw) []string {
	var out []string
	for _, kind := range kinds {
		line := fmt.Sprintf("%s day %d not sent %q by person %t", kind.name, kind.day, kind.notSent, kind.byPerson)
		if kind.pool != nil {
			for _, target := range kind.pool.held {
				line += fmt.Sprintf("; %s %s %s %s %d %t %t %v", target.id, target.key, target.person, target.source, target.replica, target.proven, target.others, target.picks)
			}
		}
		out = append(out, line)
	}
	return out
}

func TestTheReadsHoldWhatTheyHeldBefore(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	writeWorkflowCopy(t, c)
	for _, key := range []string{"ED-1", "ED-2"} {
		editTestOK(t, c.handler, http.MethodPost, "/api/v1/artifacts/"+c.specOf(t, key)+"/approval-requests", "", map[string]any{
			"summary": "Approve the spec.", "actor": map[string]any{"kind": "session", "id": "ses-writer"}})
	}
	_, d := c.weighed(t, accesslog.KindSharedToken, mixCommentRoute)
	c.exec(t, `
		insert into issues (key, project_key, number, title, status, created_by, rank, closed_at)
			select 'ED-' || (1000 + n), 'ED', 1000 + n, 'Bulk issue ' || n, case when n % 5 = 0 then 'done' else 'triage' end, '{"kind":"user","id":"alice"}', 'm' || (1000 + n),
				case when n % 5 = 0 then now() end from generate_series(1, 40) n;
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select made.kind, md5(made.kind || n)::uuid::text, replace(w.supertag, w.kind, made.kind), w.visibility, w.state,
				w.attributes || jsonb_build_object('issue', 'ED-' || (1000 + n % 50), 'task', 'bulk', 'generation', n), w.made_at, w.made_by, w.source_event
			from (values ('plan', '`+workflowDefaultPlan+`'), ('step', '`+workflowEndedStep+`'), ('step', '`+workflowRetro+`'), ('attestation', '`+workflowDefaultPlan+`')) made(kind, like_id)
			join workflow_nodes w on w.id = made.like_id cross join generate_series(1, 120) n where made.like_id <> '`+workflowRetro+`' or n > 120;
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select case when n % 3 > 0 then 'ED-' || (1001 + n % 40) end, 'ED', 'bulk-' || n, 'bulk-' || (n % 70) || case when n % 4 = 0 then '.bin' else '.md' end, case when n % 4 = 0 then 'file' else 'doc' end, '{"kind":"user","id":"alice"}'
			from generate_series(1, 400) n;
		insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, 'Bulk text.', '[]' from artifacts a where a.slug like 'bulk-%' and a.kind = 'doc';
		insert into asks (issue_key, author, question, options, kind, approval)
			select a.issue_key, k.author, 'Bulk request.', k.options, k.kind, k.approval || jsonb_build_object('artifact_id', a.id,
				'documents', jsonb_build_array(k.approval->'documents'->0 || jsonb_build_object('artifact_id', a.id)))
			from (select * from asks where kind = 'approval' limit 1) k join artifacts a on a.slug like 'bulk-%' and a.kind = 'doc' and a.issue_key is not null and split_part(a.slug, '-', 2)::integer > 200;
		insert into asks (issue_key, author, question, state, answer)
			select 'ED-' || (1001 + n % 40), '{"kind":"session","id":"ses-writer"}', 'Bulk question ' || n, 'answered',
				case when n % 3 = 0 then '{"selected":["a"],"text":""}' else '{"selected":[],"text":"Yes."}' end::jsonb from generate_series(1, 200) n;
		insert into comments (issue_key, author, body, anchor, deleted_at)
			select a.issue_key, '{"kind":"session","id":"ses-writer"}', 'Bulk anchored ' || a.slug, jsonb_build_object('artifact_id', a.id, 'quote', 'x'), case when split_part(a.slug, '-', 2)::integer % 7 = 0 then now() end
			from artifacts a where a.slug like 'bulk-%' and a.kind = 'doc' and a.issue_key is not null;
		insert into comments (issue_key, author, body, ask_id)
			select k.issue_key, k.author, 'Bulk answer.', k.id from asks k where k.question like 'Bulk question %';
		insert into comments (issue_key, author, body, reply_to)
			select c.issue_key, c.author, 'Bulk reply.', c.id from comments c where c.body like 'Bulk a%';
		insert into events (seq, type, actor, payload, notify, created_at)
			select row_number() over (), made.type, '{}', jsonb_build_object('id', c.id), false, now() - case when again = 3 then interval '3 hours' else interval '0' end
			from comments c cross join (values ('comment.created'), ('comment.edited')) made(type) cross join generate_series(1, 3) again
			where c.body like 'Bulk %' and hashtext(c.id::text || again) % 2 = 0;
		insert into events (seq, type, actor, payload, notify)
			select row_number() over (), 'ask.answered', '{}', jsonb_build_object('id', k.id), false from asks k cross join generate_series(1, 2) again
			where k.question like 'Bulk question %' and hashtext(k.id::text || again) % 2 = 0;
		insert into events (seq, type, actor, payload, notify)
			select row_number() over (), 'artifact.version', '{}', jsonb_build_object('artifact_id', a.id, 'version', jsonb_build_object('number', again)), false
			from artifacts a cross join generate_series(1, 3) again where a.slug like 'bulk-%' and hashtext(a.id::text || again) % 2 = 0;
		insert into comments (id, issue_key, author, body)
			select md5(c.id::text || ':' || k)::uuid, c.issue_key, c.author, 'Replica.' from comments c cross join generate_series(1, 2) k where c.body like 'Bulk anchored %';
		insert into asks (id, issue_key, author, question)
			select md5(a.id::text || ':' || k)::uuid, a.issue_key, a.author, 'Replica.' from asks a cross join generate_series(1, 2) k where a.question like 'Bulk question %';
		insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select md5(a.id::text || ':' || k)::uuid, a.issue_key, a.project_key, a.slug || '-r' || k, a.name, a.kind, a.created_by from artifacts a cross join generate_series(1, 2) k where a.slug like 'bulk-%';
		insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, 'Bulk text.', '[]' from artifacts a where a.slug like 'bulk-%-r%' and a.kind = 'doc';
		analyze`)
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, c.url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var seen []string
	defer func() {
		slices.Sort(seen)
		for _, line := range seen {
			t.Logf("EQUAL %s", line)
		}
		t.Errorf("%d reads that hold rows are equal; this failure only prints them", len(seen))
	}()
	pools := d.s.pools
	l := &mixWeighedLoad{conn: conn, pools: &pools, weights: &mixWriteWeights{}, setup: d.s, entry: d.s.entries[0], from: time.Now().Add(-time.Hour), to: time.Now().Add(time.Hour)}
	for name, reads := range map[string][2]func(ctx context.Context) (mixKindDraw, error){
		"comments":           {l.commentsBefore, l.comments},
		"edits":              {l.commentEditsBefore, l.commentEdits},
		"answers":            {l.answersBefore, l.answers},
		"uploads to issues":  {func(ctx context.Context) (mixKindDraw, error) { return l.uploadsBefore(ctx, false) }, func(ctx context.Context) (mixKindDraw, error) { return l.uploads(ctx, false) }},
		"uploads to project": {func(ctx context.Context) (mixKindDraw, error) { return l.uploadsBefore(ctx, true) }, func(ctx context.Context) (mixKindDraw, error) { return l.uploads(ctx, true) }},
	} {
		before, err := reads[0](ctx)
		if err != nil {
			t.Fatalf("%s before: %v", name, err)
		}
		after, err := reads[1](ctx)
		if err != nil {
			t.Fatalf("%s after: %v", name, err)
		}
		if was, is := shownKinds(before), shownKinds(after); !slices.Equal(was, is) {
			t.Errorf("%s: before %.3000q, after %.3000q", name, was, is)
		} else {
			for _, line := range is {
				seen = append(seen, fmt.Sprintf("%s: %d bytes: %.90s", name, len(line), line))
			}
		}
	}
	joined := "join public.issues i on i.key = n.attributes->>'issue' and i.closed_at is null and " + mixSharedTokenIssue
	for mount, spec := range mixTargetSpecs {
		if spec.held == "" {
			continue
		}
		heldBefore := strings.ReplaceAll(strings.ReplaceAll(spec.held, mixNodesOpenIssue, " "+joined), mixOpenApprovalAsk, openApprovalAskBefore)
		forms := map[string]mixReplicaForm{"one": {multiple: 1, replicated: true}, "keys": {multiple: 3, key: true, spans: map[string]int{"ED": 400}}}
		for _, table := range []string{"comments", "asks", "artifacts"} {
			forms["three of "+table] = mixReplicaForm{multiple: 3, replicated: true, table: mixIDTable{Table: table, Column: "id"}}
		}
		for form, f := range forms {
			for _, sources := range []int{7, mixPoolLimit} {
				before, err := readMixTargetsBefore(ctx, conn, heldBefore, spec.needsProof, nil, []string{"ED-1", "ED-1004"}, sources, f)
				if err != nil {
					t.Fatalf("%s %s before: %v", mount, form, err)
				}
				after, err := readMixTargets(ctx, conn, spec.held, spec.needsProof, nil, []string{"ED-1", "ED-1004"}, sources, f)
				if err != nil {
					t.Fatalf("%s %s after: %v", mount, form, err)
				}
				if was, is := fmt.Sprintf("%+v", before), fmt.Sprintf("%+v", after); was != is {
					t.Errorf("%s %s of %d sources: before %d rows %.1500s, after %d rows %.1500s", mount, form, sources, len(before), was, len(after), is)
				} else if len(after) > 0 {
					seen = append(seen, fmt.Sprintf("%s, %s, %d sources: %d rows, text replaced %t", mount, form, sources, len(after), heldBefore != spec.held))
				}
			}
		}
	}
}

func TestRedTheReplicasOfATargetAreFoundInAFixedNumberOfPasses(t *testing.T) {
	t.Parallel()
	c := writeTargetCopy(t)
	c.exec(t, `
		insert into comments (issue_key, author, body) select 'ED-1', '{"kind":"session","id":"ses-writer"}', 'Bulk source.' from generate_series(1, 700);
		insert into comments (id, issue_key, author, body)
			select md5(c.id::text || ':' || k)::uuid, c.issue_key, c.author, 'Bulk replica.' from comments c cross join generate_series(1, 2) k where c.body = 'Bulk source.';
		analyze comments`)
	const (
		written = 3 * 700
		held    = `select c.id::text, '', '', '' from public.comments c where left(c.body, 4) = 'Bulk' and left(c.body, 5) = 'Bulk '`
	)
	for name, form := range map[string]mixReplicaForm{
		"a copy at one times":   {multiple: 1, replicated: true, table: mixIDTable{Table: "comments", Column: "id"}},
		"a copy at three times": {multiple: 3, replicated: true, table: mixIDTable{Table: "comments", Column: "id"}, closes: &mixCloseHold{}},
	} {
		var rows []mixTarget
		c.readsAtMost(t, name, 60*written, func(conn *pgx.Conn) (err error) {
			rows, err = readMixTargetsBefore(context.Background(), conn, held, "", nil, nil, mixPoolLimit, form)
			return err
		})
		families := map[string][]int{}
		for _, row := range rows {
			families[row.source] = append(families[row.source], row.replica)
		}
		sources := c.value(t, `select count(*)::text from comments where body like 'Bulk %'`)
		if form.multiple > 1 {
			sources = c.value(t, `select count(*)::text from comments where body = 'Bulk source.'`)
		}
		if got := strconv.Itoa(len(families)); got != sources {
			t.Errorf("%s holds comments of %s sources, want %s", name, got, sources)
		}
		for source, replicas := range families {
			if want := []int{0, 1, 2}[:form.multiple]; !slices.Equal(replicas, want) {
				t.Errorf("%s holds the replicas %v of %s, want %v", name, replicas, source, want)
			}
		}
	}
}
