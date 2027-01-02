package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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
		if _, err := pmdoc.FindQuote(tree, quote, &first); err != nil {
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
	// PostgreSQL makes no plan of a statement that controls the transaction.
	planned := slices.DeleteFunc(slices.Clone(statements.sent), func(statement pgx.TraceQueryStartData) bool {
		word, _, _ := strings.Cut(statement.SQL, " ")
		return slices.Contains([]string{"begin", "set", "commit", "rollback"}, word)
	})
	if len(planned) == 0 {
		t.Fatalf("%s sent no statement", name)
	}
	for i, statement := range planned {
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
