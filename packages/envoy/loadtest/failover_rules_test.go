package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const failoverTestRounds = 3

func TestEachWriteTheMixCanSendHasAFailoverRule(t *testing.T) {
	t.Parallel()
	for name := range mixBodyGens {
		rule := failoverRules[name]
		if rule == nil {
			t.Errorf("the mix sends %s and the failover match has no rule for it", name)
			continue
		}
		if (rule.Nothing == "") != (rule.Table != "" && rule.Key != "" && (name == failoverGatesRoute || (rule.From != "" && rule.Named != ""))) {
			t.Errorf("the rule of %s must either say why the route stores nothing or name its table, key and row: %+v", name, rule)
		}
		if rule.Nothing == "" && name != failoverGatesRoute && rule.Event == "" && rule.Mark == "" && rule.Trace == "" {
			t.Errorf("the rule of %s tells one write from another by nothing", name)
		}
		method, pattern, _ := strings.Cut(name, " ")
		path := strings.NewReplacer("{", "", "}", "").Replace(pattern)
		if route, _, found := failoverRuleOf(method, path); route != pattern || found != rule {
			t.Errorf("%s %s takes the rule of %q, want %q", method, path, route, pattern)
		}
	}
}

func failoverPhase(t *testing.T) func(string) {
	t.Helper()
	began, previous := time.Now(), time.Now()
	t.Cleanup(func() { t.Logf("phase cleanup finished; total %s", time.Since(began)) })
	return func(name string) {
		t.Helper()
		now := time.Now()
		t.Logf("phase %s: %s; total %s", name, now.Sub(previous), now.Sub(began))
		previous = now
	}
}

type failoverMatched struct {
	database *store.Store
	cfg      *pgx.ConnConfig
	writes   []journalWrite
	base     failoverBase
	proof    *failoverLog
	whole    *matchResult
	forms    map[string]map[string]journalWrite
	pair     journalWrite
	phase    func(string)

	matches  int
	matching time.Duration
}

const (
	failoverFormDraws   = 20000
	failoverDayDocument = "notes.md"
	failoverDayPair     = "pair.md"
	failoverDayPairText = "# Pair\n\nThe service reads the queue.\n"

	// The replay counts as uploads only the day's later versions beyond those that the kept mix's edits make of its uploads.
	failoverDayIssueVersions   = 60
	failoverDayProjectVersions = 30
	// Enough that the changes, the answers and the resolutions each find open questions of their own.
	failoverDayAsks = 9
)

type failoverDay struct {
	issue                   string
	walked, rewritten, pair string
	edited                  map[string]bool
}

func writeFailoverDay(t *testing.T, database *store.Store, handler http.Handler) failoverDay {
	t.Helper()
	ctx := t.Context()
	rows, err := database.Pool.Query(ctx, `select key from issues where closed_at is null order by key`)
	if err != nil {
		t.Fatal(err)
	}
	open, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(open) < 12 {
		t.Fatalf("the seed holds the open issues %v (%v), want 12 or more", open, err)
	}
	const writer = "ses-seed-0"
	write := func(method, path string, body map[string]any) string {
		t.Helper()
		var made struct {
			ID string `json:"id"`
		}
		if answer := editTestOK(t, handler, method, path, "", mixActor(body, writer)); json.Unmarshal(answer, &made) != nil {
			t.Fatalf("read the answer of %s %s: %s", method, path, answer)
		}
		return made.ID
	}
	day := failoverDay{issue: open[0], edited: map[string]bool{}}
	document := func(name string, texts ...string) string {
		t.Helper()
		return uploadTexts(t, handler, "/api/v1/issues/"+day.issue+"/artifacts", "", name, writer, texts...)
	}
	const drained = "# Design\n\nThe service drains the queue.\n"
	day.walked = document("design.md", "# Design\n\nThe service reads the queue.\n", drained)
	rewrite := func(paragraphs []string) string {
		return strings.ReplaceAll(strings.Join(paragraphs, "\n\n"), "ED-1", day.issue) + "\n"
	}
	day.rewritten = document("rewritten.md", rewrite(editRewrittenFrom), rewrite(editRewrittenTo))
	versions := func(of, end string, count int) (texts []string) {
		for i := range count {
			texts = append(texts, fmt.Sprintf("# Notes\n\n%s holds %d workers.\n", of, i+10))
		}
		return append(texts, end)
	}
	notes := document(failoverDayDocument, versions("The pool", "# Notes\n\nThe pool holds eight workers.\n", failoverDayIssueVersions)...)
	day.pair = document(failoverDayPair, failoverDayPairText)
	editTestOK(t, handler, http.MethodPost, "/api/v1/artifacts/"+day.pair+"/reviews", "alice", map[string]any{"state": "approved"})
	for _, size := range []int{321, 654} {
		answer := sendAsTheReplay(t, ctx, handler, mixRequest{method: http.MethodPost, path: "/api/v1/issues/" + day.issue + "/artifacts",
			body: mixUpload{Name: "trace.bin", Actor: sessionActor(writer), Size: size}})
		if answer.Code != http.StatusCreated {
			t.Fatalf("the day's file was answered %d: %s", answer.Code, answer.Body)
		}
	}
	comment := func(body map[string]any) string {
		t.Helper()
		return write(http.MethodPost, "/api/v1/issues/"+day.issue+"/comments", body)
	}
	told := []map[string]string{{"target": "session:ses-reader"}}
	root := comment(map[string]any{"body": "See dispatch://" + open[1] + "."})
	comment(map[string]any{"body": "It waits on the queue.", "reply_to": root})
	comment(map[string]any{"body": "Take the queue next.", "mentions": told, "delivery": "btw"})
	comment(map[string]any{"body": "Take the pool after it.", "reply_to": root, "mentions": told, "delivery": "btw"})
	comment(map[string]any{"body": "Eight is enough.", "anchor": map[string]any{"artifact": notes, "quote": "The pool holds eight workers."}})
	for i, change := range []map[string]any{
		{"status": "in_progress"}, {"external_links": []map[string]any{{"url": "https://example.com/one"}, {"url": "https://example.com/two"}}},
		{"parent": day.issue}, {"priority": 3}, {"rank": map[string]any{"before": day.issue}}, {"title": "Size the pool again"}, {"labels_add": []string{}},
	} {
		write(http.MethodPatch, "/api/v1/issues/"+open[i+1], change)
	}
	project, _, _ := strings.Cut(day.issue, "-")
	for i := range failoverDayAsks {
		write(http.MethodPost, "/api/v1/issues/"+day.issue+"/asks", map[string]any{"question": fmt.Sprintf("Does lane %d drain first?", i), "urgency": "low",
			"options": []map[string]any{{"label": "Yes", "description": "It drains first."}}})
	}
	for _, key := range open[8:11] {
		editTestOK(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", "", mixActor(map[string]any{}, "ses-holder"))
	}
	uploadTexts(t, handler, "/api/v1/projects/"+project+"/artifacts", "", "lanes.md", writer,
		versions("The slow lane", "# Lanes\n\nThe slow lane holds four.\n", failoverDayProjectVersions)...)
	if answer := sendAsTheReplay(t, ctx, handler, mixRequest{method: http.MethodPost, path: "/api/v1/projects/" + project + "/artifacts",
		body: mixUpload{Name: "lanes.bin", Actor: sessionActor(writer), Size: 987}}); answer.Code != http.StatusCreated {
		t.Fatalf("the project's file was answered %d: %s", answer.Code, answer.Body)
	}
	return day
}

// failoverKinds are the kinds of the fixture's day, each of which the replay must send.
var failoverKinds = map[string][]string{
	mixIssueUploadRoute:   {mixKindFile, mixKindNewDocument, mixKindNewVersion},
	mixProjectUploadRoute: {mixKindFile, mixKindNewDocument, mixKindNewVersion},
	mixCommentRoute:       {mixKindComment, mixKindReply, mixKindAnchored},
	mixIssueChangeRoute:   {mixKindStatus, mixKindLinks, mixKindTitle, mixKindRank, mixKindParent, mixKindPriority, mixKindNoChange},
}

const failoverNoDay = "none of the day"

// failoverDaemonWrites are the writes that the kept mix has no request of. TestTheFailoverMatchFindsEachWriteOfTheDaemon sends them.
var failoverDaemonWrites = map[string]bool{roleSessionsMount: true, attestationMount: true, stepCommitsMount: true, rankMount: true, rumMount: true}

func (day failoverDay) editForms() []string {
	return []string{"text", "text under a token", "blocks", "blocks under a token"}
}

func (day failoverDay) formOf(edit *mixEdit) string {
	form := map[string]string{day.walked: "text", day.rewritten: "blocks"}[edit.id]
	switch {
	case form == "" || edit.refused || (edit.guarded && !day.edited[edit.id]):
		return ""
	case edit.guarded:
		return form + " under a token"
	}
	return form
}

func matchEachWriteOfTheMix(t *testing.T, served routeSet) *failoverMatched {
	t.Helper()
	if alarm, bounded := t.Deadline(); bounded {
		end, _ := testwait.GiveUpAt(t)
		t.Logf("the case began at %s; its helpers give up at %s, and the binary's alarm is at %s", time.Now().UTC(), end.UTC(), alarm.UTC())
	}
	phase := failoverPhase(t)
	database, handler, rec := seedAsTheFlowDoes(t)
	phase("database clone and seed")
	day := writeFailoverDay(t, database, handler)
	rec.WriteTargets.To = time.Now().UTC().Add(time.Hour)
	phase("a day of each form")
	setup, err := prepareKeptDay(t, database, rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(setup.edits.close)
	setup.moveAddresses(served)
	phase("kept day")
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(isolatedTestDatabaseURL(t, ctx, database))
	if err != nil {
		t.Fatal(err)
	}
	var writes []journalWrite
	var forms map[string]map[string]int64
	var pair int64
	var base failoverBase
	var found *matchResult
	proof := &failoverLog{}
	if err := inDiscardedTx(ctx, cfg, func(earlier pgx.Tx) error {
		if _, err := earlier.Exec(ctx, `select count(*) from public.issues`); err != nil {
			return err
		}
		writes, forms, pair = sendEachWriteOfTheMix(t, handler, setup, day)
		phase("writes")
		if base, err = readFailoverBase(ctx, earlier, writes); err != nil {
			return err
		}
		if found, err = matchDatabase(ctx, cfg, writes, base, proof); err != nil {
			return err
		}
		phase("match")
		before, err := matchJournal(ctx, earlier, writes, base, proof)
		if err != nil {
			return err
		}
		if blind := blindRoutes(found, before); len(blind) > 0 || before.Total.Missing == 0 {
			t.Errorf("in a copy made before the writes the match counts %+v and is blind for %v", before.Total, blind)
			for _, route := range before.Routes {
				t.Logf("in the earlier copy %s: %+v %v", route.Name, route.matchCount, route.Why)
			}
			for _, w := range writes {
				if slices.Contains(blind, w.name()) {
					t.Logf("%s sent %s as %+v, and the earlier copy's mark is %s", w.name(), w.Sent, w.Named, base.marks[w.Seq])
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	phase("match of the earlier copy")
	for _, route := range found.Routes {
		t.Logf("%s: %+v %v", route.Name, route.matchCount, route.Why)
		if route.Acknowledged == 0 {
			t.Errorf("no write of %s was acknowledged, so its rule judged none", route.Name)
		}
	}
	if want := len(mixBodyGens) - len(failoverDaemonWrites) + 1; len(found.Routes) != want {
		t.Errorf("the run sent %d write routes, want the %d that the kept mix sends, its untitled changes apart", len(found.Routes), want)
	}
	if c := found.Total; c.Missing+c.Doubled+c.NotJudged+c.Unexplained != 0 {
		t.Errorf("a match of writes that all landed counts %+v: missing %+v, doubled %+v", c, found.Missing, found.Doubled)
	}
	m := &failoverMatched{database: database, cfg: cfg, writes: writes, base: base, proof: proof, whole: found, forms: map[string]map[string]journalWrite{}, phase: phase}
	for _, w := range writes {
		if w.Seq == pair {
			m.pair = w
		}
	}
	for route, sent := range forms {
		for form, seq := range sent {
			at := slices.IndexFunc(found.matched, func(w journalWrite) bool { return w.Seq == seq })
			if at < 0 {
				t.Errorf("the match does not find the write of %s that is %q", route, form)
				continue
			}
			w := found.matched[at]
			if m.forms[w.name()] == nil {
				m.forms[w.name()] = map[string]journalWrite{}
			}
			m.forms[w.name()][form] = w
		}
	}
	return m
}

func TestTheFailoverMatchFindsEachWriteOfTheMixAndMissesItInAnEarlierCopy(t *testing.T) {
	t.Parallel()
	m := matchEachWriteOfTheMix(t, routesOfTheServer())
	ctx := t.Context()
	control, err := matchWithDouble(ctx, m.cfg, m.writes, m.base, m.proof, m.whole, failoverDoubleWait)
	if err != nil {
		t.Fatal(err)
	}
	if !control.shown() || control.Constraint != "comments_pkey" {
		t.Errorf("one comment added a second time counts %+v, want one doubled more than %+v and a refusal of its own id by comments_pkey", control.After, control.Before)
	}
	again, err := matchDatabase(ctx, m.cfg, m.writes, m.base, m.proof)
	if err != nil {
		t.Fatal(err)
	}
	if again.Total != m.whole.Total {
		t.Errorf("the control left the database counting %+v, want %+v as before it", again.Total, m.whole.Total)
	}
	m.phase("control: a comment twice")
	checkDoubleEndsUnderAHeldOwner(t, m.database, control.Write.Named["id"], func(ctx context.Context) error {
		_, err := matchWithDouble(ctx, m.cfg, m.writes, m.base, m.proof, m.whole, 200*time.Millisecond)
		return err
	})
	m.phase("control: a held owner")
	checkFailoverMatchOfOtherDamage(t, m)
	checkCommentToAddTwice(t, m.cfg, control.Write.Named["id"])
	m.phase("control: a comment to add twice")
}

func TestTheFailoverMatchFindsEachWriteOfTheMixAtItsNewAddress(t *testing.T) {
	t.Parallel()
	m := matchEachWriteOfTheMix(t, serverWithoutTheOldAddresses())
	for _, w := range m.writes {
		if moved := len(mixAddresses[w.Method+" "+w.Route]) > 0; moved && !strings.Contains(w.SentAs, " /api/v2/") {
			t.Errorf("the journal says that %s %s was sent as %q, want its new address", w.Method, w.Path, w.SentAs)
		}
	}
}

// The writes with no answer are checked here because this half of the damage takes the fewest matches.
func TestTheFailoverMatchFindsDamageToEachEvenRoute(t *testing.T) {
	t.Parallel()
	m := matchEachWriteOfTheMix(t, routesOfTheServer())
	checkFailoverMatchOfRouteDamage(t, m, 0)
	checkFailoverMatchOfWritesWithNoAnswer(t, m)
}

func TestTheFailoverMatchFindsDamageToEachOddRoute(t *testing.T) {
	t.Parallel()
	m := matchEachWriteOfTheMix(t, routesOfTheServer())
	checkFailoverMatchOfRouteDamage(t, m, 1)
	checkFailoverMatchOfUploadAnswers(t, m)
}

// The kept mix has no request of these writes, so they are sent here, each checked as the mix's own are.
func TestTheFailoverMatchFindsEachWriteOfTheDaemon(t *testing.T) {
	t.Parallel()
	for name, served := range map[string]routeSet{"old addresses": routesOfTheServer(), "new addresses": serverWithoutTheOldAddresses()} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			matchEachWriteOfTheDaemon(t, served)
		})
	}
}

func matchEachWriteOfTheDaemon(t *testing.T, served routeSet) {
	t.Helper()
	c := writeDaemonCopy(t)
	ctx := t.Context()
	cfg, err := pgx.ParseConfig(c.url)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	journal, err := openWriteJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(c.server.URL, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	a.journal = journal
	m := &failoverMatched{database: c.database, cfg: cfg, proof: &failoverLog{}, phase: func(string) {}}
	if err := inDiscardedTx(ctx, cfg, func(earlier pgx.Tx) error {
		if _, err := earlier.Exec(ctx, `select count(*) from public.issues`); err != nil {
			return err
		}
		for _, mount := range []string{roleSessionsMount, attestationMount, stepCommitsMount, rankMount} {
			method, route, _ := strings.Cut(mount, " ")
			mr, drawer := c.drawer(t, method, route, accesslog.KindSession, landing)
			mr.setup.moveAddresses(served)
			r := rand.New(rand.NewPCG(7170, 1))
			for range failoverTestRounds {
				req, drawn := drawer.draw(r)
				if !drawn {
					t.Fatalf("%s drew no target", mount)
				}
				recs := newCollector[reqRec](1)
				if mr.send(ctx, a, req, true, &requestLoad{recs: recs}); len(recs.snapshot()) != 1 || recs.snapshot()[0].status/100 != 2 {
					t.Fatalf("%s %s %v was answered %+v, want 2xx", req.method, req.path, req.body, recs.snapshot())
				}
			}
		}
		if err := journal.finish(); err != nil {
			return err
		}
		if m.writes, _, err = readWriteJournal(dir); err != nil {
			return err
		}
		if m.base, err = readFailoverBase(ctx, earlier, m.writes); err != nil {
			return err
		}
		if m.whole, err = matchDatabase(ctx, cfg, m.writes, m.base, m.proof); err != nil {
			return err
		}
		before, err := matchJournal(ctx, earlier, m.writes, m.base, m.proof)
		if err == nil && before.Total.Missing != 3*failoverTestRounds {
			t.Errorf("in a copy made before the writes the match counts %+v, want each write but the ranks missing", before.Total)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := (matchCount{Acknowledged: 4 * failoverTestRounds, StoredNothing: failoverTestRounds}); m.whole.Total.Matched+m.whole.Total.Replaced != 3*failoverTestRounds ||
		m.whole.Total.Acknowledged != want.Acknowledged || m.whole.Total.StoredNothing != want.StoredNothing || m.whole.Total.Unexplained+m.whole.Total.Doubled != 0 {
		for _, route := range m.whole.Routes {
			t.Logf("%s: %+v %v", route.Name, route.matchCount, route.Why)
		}
		t.Fatalf("a match of the daemon's writes that all landed counts %+v, want each found", m.whole.Total)
	}
	checkFailoverMatchOfRouteDamage(t, m, 0)
	checkFailoverMatchOfRouteDamage(t, m, 1)
}

func checkDoubleEndsUnderAHeldOwner(t *testing.T, database *store.Store, id string, double func(context.Context) error) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	var issue string
	if err := holder.QueryRow(ctx, `select issue_key from comments where id = $1`, id).Scan(&issue); err != nil {
		t.Fatal(err)
	}
	if err := store.LockOwners(ctx, holder, store.IssueOwner(issue)); err != nil {
		t.Fatal(err)
	}
	outer, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := double(outer); !errors.Is(err, context.DeadlineExceeded) || outer.Err() != nil {
		t.Errorf("with the owner of the comment locked elsewhere the control ended with %v (its caller's time: %v), want its own time over", err, outer.Err())
	}
}

func checkCommentToAddTwice(t *testing.T, cfg *pgx.ConnConfig, id string) {
	t.Helper()
	ctx := context.Background()
	if err := inDiscardedTx(ctx, cfg, func(tx pgx.Tx) error {
		_, comment, err := plainComment(ctx, tx, []string{id})
		if err != nil {
			return err
		}
		comment.ID = uuid.NewString()
		if err := refs.InsertComment(ctx, tx, comment); err != nil {
			return err
		}
		var routes, added string
		if err := tx.QueryRow(ctx, `with written as (
				select c.id::text as id, jsonb_build_object(
					'row', to_jsonb(c) - '{id,node_address}'::text[],
					'node', (select to_jsonb(n) - '{id,source_event}'::text[] from public.graph_nodes n where n.kind = c.node_kind and n.id = c.node_address),
					'tuples', (select jsonb_agg(jsonb_build_array(f.kind, f.to_kind, f.to_id, f.asserted) order by f.kind, f.to_kind, f.to_id)
						from public.graph_tuples f where f.from_kind = c.node_kind and f.from_id = c.node_address))::text as facts
				from public.comments c where c.id = any($1::uuid[]))
			select (select facts from written where id = $2), (select facts from written where id = $3)`,
			[]string{id, comment.ID}, id, comment.ID).Scan(&routes, &added); err != nil {
			return err
		}
		if routes != added {
			t.Errorf("the comment that the route wrote and the one added beside it differ in more than their ids and events:\n%s\n%s", routes, added)
		}
		return nil
	}); err != nil {
		t.Errorf("add a comment twice: %v", err)
	}
	for name, change := range map[string]string{
		"a comment for its author alone": `update public.graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`,
		"an anchored comment":            `update public.comments set anchor = jsonb_build_object('artifact_id', (select id from public.artifacts limit 1)) where id = $1::uuid`,
		"an edited comment":              `update public.comments set edited_at = created_at where id = $1::uuid`,
	} {
		if err := inDiscardedTx(ctx, cfg, func(tx pgx.Tx) error {
			if changed, err := tx.Exec(ctx, change, id); err != nil || changed.RowsAffected() != 1 {
				t.Errorf("make %s: %d rows, %v", name, changed.RowsAffected(), err)
				return nil
			}
			if _, _, err := plainComment(ctx, tx, []string{id}); err == nil {
				t.Errorf("%s is chosen to be added twice", name)
			}
			return nil
		}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func sendEachWriteOfTheMix(t *testing.T, handler http.Handler, setup *mixSetup, day failoverDay) (writes []journalWrite, forms map[string]map[string]int64, pair int64) {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()
	dir := t.TempDir()
	journal, err := openWriteJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(server.URL, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	a.journal = journal
	ctx := t.Context()
	delete(setup.credentials, accesslog.KindBrokerToken)
	run := newMixRun(setup, log.New(io.Discard, "", 0))
	var marker int64
	forms = map[string]map[string]int64{}
	for i, name := range slices.Sorted(maps.Keys(mixBodyGens)) {
		entry := setup.entry(name)
		if entry == nil {
			if !failoverDaemonWrites[name] {
				t.Errorf("the plan of the kept day sends no %s: %s", name, leftOutWhy(setup, name))
			}
			continue
		}
		one := *setup
		one.entries = []*mixEntry{entry}
		drawer := newMixDrawer(&one, one.sessionIDs(), 7170, func() int64 { marker++; return marker })
		r := rand.New(rand.NewPCG(7170, uint64(i)))
		send := func(req mixRequest) (int64, int) {
			recs := newCollector[reqRec](1)
			run.send(ctx, a, req, true, &requestLoad{recs: recs})
			answers := recs.snapshot()
			if len(answers) == 0 {
				return 0, 0
			}
			return journal.seq.Load(), answers[0].status
		}
		// land sends the first request drawn that is wanted and gives its place in the journal.
		land := func(form string, wanted func(mixRequest) bool) {
			t.Helper()
			for range failoverFormDraws {
				req, drawn := drawer.draw(r)
				if !drawn || !wanted(req) {
					continue
				}
				seq, status := send(req)
				if status == 0 {
					continue
				}
				if status/100 != 2 {
					t.Fatalf("%s %s, which is %q, was answered %d, want 2xx", req.method, req.path, form, status)
				}
				forms[name][form] = seq
				return
			}
			t.Errorf("in %d draws the replay sent no %s that is %q", failoverFormDraws, name, form)
		}
		if name == mixDocumentEditRoute {
			forms[name] = map[string]int64{}
			for _, form := range day.editForms() {
				land(form, func(req mixRequest) bool { edit, ok := req.body.(*mixEdit); return ok && day.formOf(edit) == form })
				day.edited[map[bool]string{true: day.walked, false: day.rewritten}[strings.HasPrefix(form, "text")]] = true
			}
			continue
		}
		if kinds := setup.pools.weights.of(name); failoverKinds[name] != nil {
			forms[name] = map[string]int64{}
			for _, form := range failoverKinds[name] {
				at := slices.IndexFunc(kinds, func(kind *mixWeighedKind) bool { return kind.name == form && kind.notSent == "" && kind.day > 0 })
				if at < 0 {
					t.Errorf("the replay sends no %s that is %q: %+v", name, form, kinds.record())
					continue
				}
				weights := *setup.pools.weights
				weights.kinds = map[string]mixKindDraw{name: {kinds[at]}}
				one.pools.weights = &weights
				before := kinds[at].drawn.Load()
				land(form, func(mixRequest) bool { return kinds[at].drawn.Load() > before })
			}
			one.pools.weights = &mixWriteWeights{}
			land(failoverNoDay, func(mixRequest) bool { return true })
			continue
		}
		for round := range failoverTestRounds {
			req, drawn := drawer.draw(r)
			if !drawn {
				continue
			}
			send(req)
			if name == failoverGatesRoute && round == 0 {
				again := maps.Clone(req.body.(map[string]any))
				gate := maps.Clone(again["gates"].([]any)[0].(map[string]any))
				gate["holds"] = gate["holds"] != true
				again["gates"] = []any{gate}
				req.body = again
				send(req)
			}
		}
	}
	guarded := int64(2)
	if edits := setup.entry(mixDocumentEditRoute); edits != nil && edits.served != nil {
		guarded = 3
	}
	if made := setup.edits.counts(); made.Walked != 2 || made.Fallback != 2 || made.Guarded != guarded {
		t.Errorf("the edits of the fixture count %+v, want two of its text and two of its blocks, %d of them under a token", made, guarded)
	}
	own := func() string { marker++; return markerTag(7170, marker) }
	for _, w := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v1/artifacts/" + day.pair + "/edits", map[string]any{"ops": []map[string]any{{"op": "replace", "find": "reads", "with": "drains"}}}},
		{"/api/v1/artifacts/" + day.pair + "/approval-requests", map[string]any{"summary": own()}},
		{"/api/v1/issues/" + day.issue + "/artifacts", map[string]any{"name": failoverDayPair, "content": failoverDayPairText, "summary": own()}},
	} {
		if w.body["content"] != nil {
			w.body["precondition"] = model.EditPrecondition{Document: documentTokenOf(t, handler, day.pair)}
		}
		if res := a.call(ctx, http.MethodPost, w.path, who{}, mixActor(w.body, setup.sessionIDs()[1])); !res.ok() {
			t.Fatalf("%s was answered %d %s (%v)", w.path, res.status, res.body, res.err)
		}
	}
	pair = journal.seq.Load()
	for range 2 {
		a.callMix(ctx, http.MethodPut, "/api/v1/me/issues/LGA-1/state", who{person: "person-0"}, map[string]any{"last_read_seq": 1}, sendOptions{})
	}
	marker++
	a.callMix(ctx, http.MethodPost, "/api/v1/agents/"+setup.sessionIDs()[0]+"/messages", who{person: "person-0"},
		map[string]any{"body": markerTag(7170, marker) + " a message to the session", "delivery": "btw"}, sendOptions{})
	marker++
	create := mixActor(map[string]any{"project": "LGA", "title": markerTag(7170, marker) + " a create sent twice", "spec": "Sent twice", "force": true}, setup.sessionIDs()[0])
	for _, replayed := range []bool{false, true} {
		if res := a.callKeyed(ctx, http.MethodPost, "/api/v1/issues", who{}, create, "create-1"); !res.ok() || res.replayed != replayed {
			t.Fatalf("the create under a request key answers %d %s %v, replayed %t, want replayed %t", res.status, res.body, res.err, res.replayed, replayed)
		}
	}
	if err := journal.finish(); err != nil {
		t.Fatal(err)
	}
	writes, cut, err := readWriteJournal(dir)
	if err != nil || cut != 0 {
		t.Fatalf("read the journal: %d cut lines, %v", cut, err)
	}
	if want := journal.acknowledged.Load() + journal.unacknowledged.Load(); int64(len(writes)) != want {
		t.Fatalf("the journal holds %d writes and counted %d", len(writes), want)
	}
	return writes, forms, pair
}

// Two events of one issue are copied in any order, so each copy moves seq by more than the two can differ.
const failoverAddEvent = `insert into public.events (id, issue_key, seq, type, actor, payload, notify, created_at, artifact_id, project_key)
		select (select max(id) from public.events) + row_number() over (), issue_key, seq + 1000 * (select max(id) from public.events)::int, type, actor, payload || $2::jsonb, notify, created_at, artifact_id, project_key from public.events where id = any($1)`

func (m *failoverMatched) damaged(t *testing.T, name string, writes []journalWrite, damage func(pgx.Tx) error, check func(*matchResult)) {
	t.Helper()
	ctx := context.Background()
	if err := inDiscardedTx(ctx, m.cfg, func(tx pgx.Tx) error {
		if damage != nil {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			if err := damage(tx); err != nil {
				return err
			}
		}
		began := time.Now()
		got, err := matchJournal(ctx, tx, writes, m.base, &failoverLog{})
		m.matches, m.matching = m.matches+1, m.matching+time.Since(began)
		if err == nil {
			check(got)
		}
		return err
	}); err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

func loseEvent(tx pgx.Tx, w journalWrite) error {
	_, err := tx.Exec(context.Background(), `delete from public.events where id = any($1)`, w.Events)
	return err
}

func (m *failoverMatched) loseRow(tx pgx.Tx, w journalWrite) error {
	ctx := context.Background()
	switch w.name() {
	case mixIssueChangeRoute:
		_, err := tx.Exec(ctx, `update public.issues set title = 'before' where key = $1`, w.Named["key"])
		return err
	case http.MethodPatch + " " + failoverUntitledChangeRoute:
		_, err := tx.Exec(ctx, `with unlinked as (delete from public.issue_external_links where issue_key = $1 and $2::jsonb ? 'external_links')
			update public.issues i set status = case when not $2::jsonb ? 'status' then i.status when i.status = 'todo' then 'in_progress' else 'todo' end,
				priority = case when not $2::jsonb ? 'priority' then i.priority when i.priority = 1 then 2 else 1 end, rank = case when $2::jsonb ? 'rank' then i.rank || 'z' else i.rank end,
				parent_key = case when not $2::jsonb ? 'parent' then i.parent_key else (select min(o.key) from public.issues o where o.key <> i.key and o.key is distinct from i.parent_key) end
			where i.key = $1`, w.Named["key"], w.Named["asked"])
		return err
	}
	if err := stageJournal(ctx, tx, m.writes); err != nil {
		return err
	}
	rule := failoverRules[w.name()]
	table, _, _ := strings.Cut(rule.From, " ")
	_, err := tx.Exec(ctx, `delete from `+table+` where ctid in (select t.ctid from pg_temp.failover_writes w, `+rule.From+` where w.seq = $1 and `+rule.Named+`)`, w.Seq)
	return err
}

func holdsWrites(found, of []journalWrite) bool {
	return !slices.ContainsFunc(of, func(w journalWrite) bool {
		return !slices.ContainsFunc(found, func(o journalWrite) bool { return o.Seq == w.Seq })
	})
}

func (m *failoverMatched) changed(of []journalWrite, change func(journalWrite) journalWrite) []journalWrite {
	writes := slices.Clone(m.writes)
	for i, w := range writes {
		if holdsWrites(of, []journalWrite{w}) {
			writes[i] = change(w)
		}
	}
	return writes
}

func silence(w journalWrite) journalWrite {
	w.Status, w.Events, w.Named = 0, nil, maps.Clone(w.Named)
	maps.DeleteFunc(w.Named, func(name, _ string) bool { return name != "actor" && !strings.HasPrefix(name, "path.") })
	return w
}

func copyVersion(document, number, change string) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		_, err := tx.Exec(context.Background(), `insert into public.artifact_versions select (jsonb_populate_record(v, jsonb_build_object('id', gen_random_uuid(), 'markdown', `+versions.TextOf("v")+`, 'created_at', v.created_at + interval '1 ms',
			'number', (select max(number) + 1 from public.artifact_versions where artifact_id = v.artifact_id)) || $3::jsonb)).*
			from public.artifact_versions v where v.artifact_id = $1::uuid and v.number = $2::text::int`, document, number, change)
		return err
	}
}

func (m *failoverMatched) first(t *testing.T, name string) journalWrite {
	t.Helper()
	at := slices.IndexFunc(m.whole.matched, func(w journalWrite) bool { return w.name() == name })
	if at < 0 {
		t.Fatalf("no write of %s matched", name)
	}
	return m.whole.matched[at]
}

// replacedOnlyBy counts the changes whose value a later one of these writes replaced and no other: with that write's
// event gone, nothing tells what became of them, so the match must miss each of them too.
func (m *failoverMatched) replacedOnlyBy(of []journalWrite) (count int) {
	among := func(writes []journalWrite, seq int64) bool {
		return slices.ContainsFunc(writes, func(w journalWrite) bool { return w.Seq == seq })
	}
	for _, w := range m.writes {
		later := slices.DeleteFunc(slices.Clone(m.writes), func(o journalWrite) bool { return o.Seq <= w.Seq || o.name() != w.name() || o.Path != w.Path })
		if w.Status/100 == 2 && !among(m.whole.matched, w.Seq) && len(later) > 0 && !slices.ContainsFunc(later, func(o journalWrite) bool { return !among(of, o.Seq) }) {
			count++
		}
	}
	return count
}

// checkFailoverMatchOfRouteDamage damages the routes at the even or the odd places of the sorted list: both halves in
// one test, after the whole mix that each match needs, do not fit the minute of a small target.
func checkFailoverMatchOfRouteDamage(t *testing.T, m *failoverMatched, parity int) {
	t.Helper()
	ctx := context.Background()
	for i, route := range m.whole.Routes {
		if i%2 != parity {
			continue
		}
		rule, before := failoverRules[route.Name], m.matches
		damage := func(name string, exact bool, of ...journalWrite) {
			t.Helper()
			each := func(do func(pgx.Tx, journalWrite) error) func(pgx.Tx) error {
				return func(tx pgx.Tx) error {
					for _, w := range of {
						if err := do(tx, w); err != nil {
							return err
						}
					}
					return nil
				}
			}
			lost := func(got *matchResult) bool {
				return holdsWrites(got.Missing, of) && got.Total.Missing == len(of) && got.Total.Matched == m.whole.Total.Matched-len(of) && got.Total.Doubled == 0
			}
			if rule.Event != "" {
				m.damaged(t, name, m.writes, each(loseEvent), func(got *matchResult) {
					bared := m.replacedOnlyBy(of)
					got.Total.Missing, got.Total.Replaced = got.Total.Missing-bared, got.Total.Replaced+bared
					if !lost(got) || got.Total.Replaced != m.whole.Total.Replaced {
						t.Errorf("%s, with its event gone counts %+v and misses %+v, want %+v alone missing", name, got.Total, got.Missing, of)
					}
				})
				m.damaged(t, name, m.writes, each(func(tx pgx.Tx, w journalWrite) error {
					_, err := tx.Exec(ctx, failoverAddEvent, w.Events, `{}`)
					return err
				}), func(got *matchResult) {
					if got.Total.Doubled != len(of) || got.Total.Matched != m.whole.Total.Matched-len(of) || (exact && !holdsWrites(got.Doubled, of)) {
						t.Errorf("%s, with its event there twice counts %+v and doubles %+v, want %+v doubled", name, got.Total, got.Doubled, of)
					}
				})
			}
			// The row of a change of no field tells nothing of it, so its event alone does.
			if rule.From != "" && route.stored() > 0 && !strings.HasSuffix(name, ", "+mixKindNoChange) {
				m.damaged(t, name, m.writes, each(m.loseRow), func(got *matchResult) {
					if !holdsWrites(got.Missing, of) || (exact && !lost(got)) {
						t.Errorf("%s, with its row gone counts %+v and misses %+v, want %+v missing", name, got.Total, got.Missing, of)
					}
				})
			}
		}
		forms, replayed := m.forms[route.Name]
		switch {
		case mixUploads[route.Name] || route.Name == http.MethodPatch+" "+failoverUntitledChangeRoute:
			// One write at a time: with two of them gone at once, a rule that finds one by the row of the other would pass.
			for form, w := range forms {
				damage(route.Name+", "+form, true, w)
			}
		case replayed:
			damage(route.Name, true, slices.Collect(maps.Values(forms))...)
		case rule.Event != "" || (rule.From != "" && route.stored() > 0):
			damage(route.Name, false, m.first(t, route.Name))
		}
		t.Logf("%s: route %d of %d, %d forms, %d kinds of damage", route.Name, i, len(m.whole.Routes), len(forms), m.matches-before)
	}
	m.phase(fmt.Sprintf("damage to the event and row of each route, %d matches of %s", m.matches, m.matching))
}

func checkFailoverMatchOfUploadAnswers(t *testing.T, m *failoverMatched) {
	t.Helper()
	ctx := context.Background()
	routes := []string{mixIssueUploadRoute, mixProjectUploadRoute}
	uploads := map[string]journalWrite{}
	for _, route := range routes {
		for form, w := range m.forms[route] {
			uploads[route+", "+form] = w
		}
	}
	all := slices.Collect(maps.Values(uploads))

	missing := m.whole.Total
	missing.Matched, missing.Missing = missing.Matched-len(all), missing.Missing+len(all)
	otherVersion := func(tx pgx.Tx, w journalWrite) error {
		return copyVersion(w.Named["artifact_id"], w.Named["number"], `{"named": true, "summary": "lgm3x"}`)(tx)
	}
	for _, c := range []struct {
		name         string
		damage       func(pgx.Tx, journalWrite) error
		field, query string
		rows, own    int
	}{
		{"whose answer names another artifact with a version of that number", otherVersion, "artifact_id",
			`select artifact_id::text from public.artifact_versions where artifact_id <> $1::uuid and number = $2::text::int order by artifact_id limit 1`, 0, 0},
		{"whose answer names another version of its artifact", otherVersion, "number",
			`select number::text from public.artifact_versions where artifact_id = $1::uuid and number <> $2::text::int order by number limit 1`, 0, 1},
		{"whose row has another marker", func(tx pgx.Tx, w journalWrite) error {
			_, err := tx.Exec(ctx, `with renamed as (update public.artifacts set name = replace(name, $3::text, 'other-' || $3::text) where id = $1::uuid)
				update public.artifact_versions set summary = replace(summary, $3::text, 'other-' || $3::text) where artifact_id = $1::uuid and number = $2::text::int`, w.Named["artifact_id"], w.Named["number"], w.Marker)
			return err
		}, "", "", 0, 1},
		{"whose event has another marker", func(tx pgx.Tx, w journalWrite) error {
			_, err := tx.Exec(ctx, `update public.events set payload = replace(payload::text, $2::text, 'other-' || $2::text)::jsonb where id = any($1)`, w.Events, w.Marker)
			return err
		}, "", "", 1, 0},
	} {
		if err := inDiscardedTx(ctx, m.cfg, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			others := map[int64]string{}
			for _, w := range all {
				if err := c.damage(tx, w); err != nil {
					return err
				}
				if c.field == "" {
					continue
				}
				var other string
				if err := tx.QueryRow(ctx, c.query, w.Named["artifact_id"], w.Named["number"]).Scan(&other); err != nil {
					return err
				}
				others[w.Seq] = other
			}
			got, err := matchJournal(ctx, tx, m.changed(all, func(w journalWrite) journalWrite {
				if other, named := others[w.Seq]; named {
					w.Named = maps.Clone(w.Named)
					w.Named[c.field] = other
				}
				return w
			}), m.base, &failoverLog{})
			if err != nil {
				return err
			}
			if got.Total != missing || !holdsWrites(got.Missing, all) {
				t.Errorf("uploads %s: the match counts %+v and misses %+v, want %+v", c.name, got.Total, got.Missing, missing)
			}
			for _, route := range routes {
				facts, err := findFacts(ctx, tx, route, failoverRules[route])
				if err != nil {
					return err
				}
				for form, w := range uploads {
					if f, judged := facts[w.Seq]; judged && (f.rows != c.rows || f.events != len(w.Events) || f.own != c.own) {
						t.Errorf("%s, %s, has %d rows, %d of the events %v and %d of its own among them; want %d, each event and %d", form, c.name, f.rows, f.events, w.Events, f.own, c.rows, c.own)
					}
				}
			}
			return nil
		}); err != nil {
			t.Errorf("uploads %s: %v", c.name, err)
		}
	}

	keyed := func(w journalWrite) journalWrite {
		w.Key = fmt.Sprintf("upload-%d", w.Seq)
		return w
	}
	var unanswered []journalWrite
	for _, w := range all {
		again, another := silence(keyed(w)), silence(w)
		again.Seq, another.Seq = 1<<40+w.Seq, 1<<41+w.Seq
		another.Marker, another.Key = markerTag(7171, w.Seq), fmt.Sprintf("another-%d", w.Seq)
		unanswered = append(unanswered, again, another)
	}
	for part, add := range map[string]func(pgx.Tx, journalWrite) error{
		"row": func(tx pgx.Tx, w journalWrite) error {
			return copyVersion(w.Named["artifact_id"], w.Named["number"], `{}`)(tx)
		},
		"event": func(tx pgx.Tx, w journalWrite) error {
			_, err := tx.Exec(ctx, failoverAddEvent, w.Events, `{}`)
			return err
		},
	} {
		for beside, more := range map[string][]journalWrite{"alone": nil, "beside its first send and another upload, both with no answer": unanswered} {
			want := m.whole.Total
			want.Matched, want.Doubled = want.Matched-len(all), want.Doubled+len(all)
			want.Unacknowledged, want.NoAnswer = want.Unacknowledged+len(more), want.NoAnswer+len(more)
			want.WithRow, want.WithoutRow = want.WithRow+len(more)/2, want.WithoutRow+len(more)/2
			name := fmt.Sprintf("each upload whose %s is there twice, %s", part, beside)
			m.damaged(t, name, slices.Concat(m.changed(all, keyed), more), func(tx pgx.Tx) error {
				for _, w := range all {
					if err := add(tx, w); err != nil {
						return err
					}
				}
				return nil
			}, func(got *matchResult) {
				if got.Total != want || !holdsWrites(got.Doubled, all) {
					t.Errorf("%s: the match counts %+v and doubles %+v, want %+v", name, got.Total, got.Doubled, want)
				}
			})
		}
	}
	m.phase(fmt.Sprintf("the answers and copies of %d uploads", len(all)))
}

func checkFailoverMatchOfWritesWithNoAnswer(t *testing.T, m *failoverMatched) {
	t.Helper()
	check := func(name string, there bool, of ...journalWrite) {
		t.Helper()
		want := m.whole.Total
		for _, w := range of {
			want.Acknowledged--
			want.Matched--
			want.Unacknowledged++
			want.NoAnswer++
			switch {
			case failoverRules[w.name()].Group != "":
				want.RowUnknown++
			case there:
				want.WithRow++
			default:
				want.WithoutRow++
			}
		}
		lose := func(tx pgx.Tx) error {
			for _, w := range of {
				if err := errors.Join(loseEvent(tx, w), m.loseRow(tx, w)); err != nil {
					return err
				}
			}
			return nil
		}
		if there {
			lose = nil
		}
		m.damaged(t, name, m.changed(of, silence), lose, func(got *matchResult) {
			if got.Total != want {
				t.Errorf("%s: the match counts %+v, want %+v (missing %+v, doubled %+v)", name, got.Total, want, got.Missing, got.Doubled)
			}
		})
	}
	var others []journalWrite
	for route, forms := range m.forms {
		for form, w := range forms {
			if !mixUploads[route] {
				others = append(others, w)
				continue
			}
			check("an upload with no answer that is "+form, true, w)
			check("an upload with no answer that is "+form+", lost", false, w)
		}
	}
	check("every other form with no answer", true, others...)
	check("every other form with no answer, lost", false, others...)
	check("an upload with no answer beside an edit of its document by its session", true, m.pair)
	m.phase(fmt.Sprintf("writes with no answer, %d matches of %s", m.matches, m.matching))
}

func checkFailoverMatchOfOtherDamage(t *testing.T, m *failoverMatched) {
	t.Helper()
	ctx := context.Background()
	first := func(name string) journalWrite {
		t.Helper()
		return m.first(t, name)
	}
	comment, title, created, read := first(failoverDoubledRoute), first("PATCH /api/v1/issues/{key}"), first("POST /api/v1/issues"), first(failoverDocumentReadRoute)
	edit, deploy, dismissal, state := first("POST /api/v1/artifacts/{id}/edits"), first("POST /api/v1/deploys"), first("POST /api/v1/me/inbox/dismiss"), first("PUT /api/v1/me/issues/{key}/state")
	nameless, unruled, unanswered, landed, sharing, reused, opened, otherEdit := comment, comment, comment, comment, created, state, read, edit
	keyed := slices.DeleteFunc(slices.Clone(m.whole.matched), func(w journalWrite) bool { return w.Key == "" || w.name() != created.name() })
	if len(keyed) != 2 || !slices.Equal(keyed[0].Events, keyed[1].Events) {
		t.Fatalf("of the create sent twice under one request key %+v matched, want both sends with one event", keyed)
	}
	another, review := keyed[0], first("POST /api/v1/artifacts/{id}/plan-reviews")
	otherReview := review
	otherReview.Seq, otherReview.Status, otherReview.Key = 1<<48, 0, "key-6"
	another.Seq, another.Body = 1<<49, "another"
	nameless.Seq, nameless.Named = 1<<40, map[string]string{"path.key": comment.Named["path.key"]}
	unruled.Seq, unruled.Method, unruled.Route = 1<<41, http.MethodDelete, "/api/v1/issues/LGA-1/claim"
	unanswered.Seq, unanswered.Status, unanswered.Marker, unanswered.Key = 1<<42, 0, "lgm1x", "key-1"
	landed.Seq, landed.Status, landed.Key = 1<<43, 0, "key-2"
	sharing.Seq, sharing.Marker, sharing.Key = 1<<44, "lgm2x", "key-3"
	reused.Seq, reused.Key = 1<<45, "key-4"
	opened.Seq, opened.Status, opened.Named = 1<<46, 0, map[string]string{"path.id": read.Named["path.id"]}
	otherEdit.Seq, otherEdit.Status, otherEdit.Key = 1<<47, 0, "key-5"
	gates := first(failoverGatesRoute)
	run := func(sql string, args ...any) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}
	}
	both := func(damages ...func(pgx.Tx) error) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			for _, damage := range damages {
				if err := damage(tx); err != nil {
					return err
				}
			}
			return nil
		}
	}
	retitled := run(`update public.issues set title = 'after' where key = $1`, title.Named["key"])
	approval, secondAsk := first("POST /api/v1/artifacts/{id}/approval-requests"), "7a1c0000-0000-4000-8000-000000007170"
	editedAgain := func(change string) func(pgx.Tx) error {
		return copyVersion(edit.Named["path.id"], edit.Named["number"], change)
	}
	uploads := m.forms[mixIssueUploadRoute]
	document, file, further := uploads[mixKindNewDocument], uploads[mixKindFile], uploads[mixKindNewVersion]
	uploadedAgain := func(w journalWrite, change string) func(pgx.Tx) error {
		return copyVersion(w.Named["artifact_id"], w.Named["number"], change)
	}
	versionEvent := run(`insert into public.events (id, issue_key, seq, type, actor, payload, notify, created_at, artifact_id, project_key)
		select (select max(id) + 1 from public.events), e.issue_key, e.seq + 1000 + (select max(id) from public.events)::int, e.type, v.authors->0,
			e.payload || jsonb_build_object('version', e.payload->'version' || jsonb_build_object('number', v.number, 'created_at', v.created_at, 'authors', v.authors)), e.notify, v.created_at, e.artifact_id, e.project_key
		from public.events e, (select * from public.artifact_versions where artifact_id = $2::uuid order by number desc limit 1) v
		where e.id = any($1) and e.type = 'artifact.version' and e.payload->'version'->>'number' = $3`, edit.Events, edit.Named["path.id"], edit.Named["number"])
	copiedReview := func(change string) func(pgx.Tx) error {
		return run(`insert into public.artifact_reviews select (jsonb_populate_record(v, jsonb_build_object('id', gen_random_uuid(), 'created_at', v.created_at + interval '1 ms') || $2::jsonb)).*
			from public.artifact_reviews v where v.id = $1::uuid`, review.Named["id"], change)
	}
	reviewEvent := run(`insert into public.events (id, issue_key, seq, type, actor, payload, notify, created_at, artifact_id, project_key)
		select (select max(id) + 1 from public.events), e.issue_key, e.seq + 1000 + (select max(id) from public.events)::int, e.type, v.actor,
			e.payload || jsonb_build_object('version', v.version, 'carries_version', v.carries_version), e.notify, v.created_at, e.artifact_id, e.project_key
		from public.events e, (select * from public.artifact_reviews where artifact_id = $2::uuid and version = 1000) v
		where e.id = any($1) and e.type = 'artifact.approved'`, review.Events, review.Named["path.id"])
	copiedAsk := run(`insert into public.asks select (jsonb_populate_record(a, jsonb_build_object('id', $2::text, 'created_at', a.created_at + interval '1 ms'))).* from public.asks a where a.id = $1::uuid`, approval.Named["id"], secondAsk)
	var spec string
	if err := inDiscardedTx(ctx, m.cfg, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select id::text from public.artifacts where issue_key = $1 and is_primary`, keyed[0].Named["key"]).Scan(&spec)
	}); err != nil {
		t.Fatal(err)
	}
	madeEdit := func(document string) journalWrite {
		w := otherEdit
		w.Named = map[string]string{"path.id": document}
		return w
	}
	const anotherAuthor = `{"authors": [{"kind": "user", "id": "another@example.com"}]}`
	same := func(c matchCount) matchCount { return c }
	doubled := func(c matchCount) matchCount { c.Matched--; c.Doubled++; return c }
	unexplained := func(c matchCount) matchCount { c.Unexplained++; return c }
	missing := func(c matchCount) matchCount { c.Matched--; c.Missing++; return c }
	addedUnanswered := func(c matchCount) matchCount { c.Unacknowledged++; c.NoAnswer++; c.RowUnknown++; return c }
	ambiguous := func(c matchCount) matchCount { c = addedUnanswered(c); c.Matched--; c.NotJudged++; return c }
	for _, row := range []struct {
		name   string
		damage func(pgx.Tx) error
		more   []journalWrite
		want   func(matchCount) matchCount
	}{
		{name: "a title that no event replaced", damage: retitled, want: missing},
		{name: "a title that a later event replaced", damage: both(retitled, run(failoverAddEvent, title.Events, `{"title":"after"}`)),
			want: func(c matchCount) matchCount { c.Matched--; c.Replaced++; return c }},
		{name: "a rank that changed under the title", damage: run(failoverAddEvent, title.Events, `{"changed":["rank"]}`), want: func(c matchCount) matchCount { return c }},
		{name: "two creates that name one key", more: []journalWrite{sharing}, want: func(c matchCount) matchCount { c.Acknowledged++; c.Missing++; return c }},
		{name: "another create under the same request key", more: []journalWrite{another}, want: func(c matchCount) matchCount { c.Acknowledged++; c.Missing++; return c }},
		{name: "an edit whose text is there as two versions", damage: run(`insert into public.artifact_versions select (jsonb_populate_record(v, jsonb_build_object('id', gen_random_uuid(), 'number', v.number + 1000))).*
			from public.artifact_versions v where v.artifact_id = $1::uuid and v.number = $2::text::int`, edit.Named["path.id"], edit.Named["number"]),
			want: func(c matchCount) matchCount { c.Matched--; c.Doubled++; return c }},
		{name: "a plan review that is there twice", damage: run(`insert into public.artifact_reviews select (jsonb_populate_record(v, jsonb_build_object('id', gen_random_uuid()))).*
			from public.artifact_reviews v where v.id = $1::uuid`, review.Named["id"]), want: func(c matchCount) matchCount { c.Matched--; c.Doubled++; return c }},
		{name: "an edit whose version is there again with no event", damage: editedAgain(`{}`), want: doubled},
		{name: "an edit whose version is there twice again with no event", damage: both(editedAgain(`{}`), editedAgain(`{}`)), want: doubled},
		{name: "an edit whose version is there again with no event, beside one like it with no answer", more: []journalWrite{otherEdit}, damage: editedAgain(`{}`),
			want: func(c matchCount) matchCount { return doubled(addedUnanswered(c)) }},
		{name: "a version of another author with no event", damage: editedAgain(anotherAuthor), want: unexplained},
		{name: "a version of another text with no event", damage: editedAgain(`{"markdown": "another text"}`), want: unexplained},
		{name: "a version of another author with its event", damage: both(editedAgain(anotherAuthor), versionEvent), want: same},
		{name: "a version of another author in the edit's own transaction", damage: both(editedAgain(anotherAuthor),
			run(`update public.artifact_versions set created_at = created_at - interval '1 ms' where artifact_id = $1::uuid and number = (select max(number) from public.artifact_versions where artifact_id = $1::uuid)`, edit.Named["path.id"]),
			versionEvent), want: same},
		{name: "a spec made since the earlier copy, under an edit with no answer", more: []journalWrite{madeEdit(spec)}, want: addedUnanswered},
		{name: "a file made since the earlier copy, under an edit with no answer", more: []journalWrite{madeEdit(file.Named["artifact_id"])}, want: addedUnanswered},
		{name: "a document made since the earlier copy, under an edit with no answer", more: []journalWrite{madeEdit(document.Named["artifact_id"])}, want: addedUnanswered},
		{name: "a document with a further version since the earlier copy, under an edit with no answer", more: []journalWrite{madeEdit(m.pair.Named["artifact_id"])}, want: addedUnanswered},
		{name: "a new document that is there again as its second version", damage: uploadedAgain(document, `{}`), want: doubled},
		{name: "a new file that is there again as its second version", damage: uploadedAgain(file, `{}`), want: doubled},
		{name: "a further version of a document that is there again", damage: uploadedAgain(further, `{}`), want: doubled},
		{name: "a new document that the server settled", damage: uploadedAgain(document, `{"authors": [], "markdown": "settled"}`), want: same},
		{name: "a new document that its author's approval request settled", damage: uploadedAgain(document, `{"markdown": "settled"}`), want: same},
		{name: "a new document that its author edited", damage: uploadedAgain(document, `{"named": true, "summary": "lgm3x", "markdown": "edited"}`), want: same},
		{name: "a further version whose number another upload has", damage: run(`update public.artifact_versions set summary = 'lgm3x' where artifact_id = $1::uuid and number = $2::text::int`,
			further.Named["artifact_id"], further.Named["number"]), want: missing},
		{name: "a new document whose number another upload has", damage: run(`update public.artifacts set name = 'lgm3x.md' where id = $1::uuid`, document.Named["artifact_id"]), want: missing},
		{name: "a plan review that is there again with no event", damage: copiedReview(`{}`), want: doubled},
		{name: "a plan review of another version with no event", damage: copiedReview(`{"version": 1000}`), want: unexplained},
		{name: "a plan review carried to a later version with no event", damage: copiedReview(`{"version": 1000, "carries_version": 1}`), want: unexplained},
		{name: "a plan review carried to a later version", damage: both(copiedReview(`{"version": 1000, "carries_version": 1}`), reviewEvent), want: same},
		{name: "an approval ask that is there twice, with one event", damage: copiedAsk, want: doubled},
		{name: "an approval ask that is there twice, each with its event", damage: both(copiedAsk, run(failoverAddEvent, approval.Events, `{"id": "`+secondAsk+`"}`)), want: doubled},
		{name: "two marks that name one event", more: []journalWrite{reused}, want: func(c matchCount) matchCount { c.Acknowledged++; c.Missing++; return c }},
		{name: "an edit and one like it with no answer, there once", more: []journalWrite{otherEdit}, want: addedUnanswered},
		{name: "an edit and one like it with no answer, there twice", more: []journalWrite{otherEdit}, damage: run(failoverAddEvent, edit.Events, `{}`), want: ambiguous},
		{name: "an edit and one like it with no answer, there three times", more: []journalWrite{otherEdit}, damage: both(run(failoverAddEvent, edit.Events, `{}`), run(failoverAddEvent, edit.Events, `{}`)),
			want: func(c matchCount) matchCount { c = ambiguous(c); c.Unexplained++; return c }},
		{name: "a plan review and one like it with no answer, there twice", more: []journalWrite{otherReview}, damage: run(failoverAddEvent, review.Events, `{}`), want: ambiguous},
		{name: "an edit whose version is another's", damage: run(`update public.artifact_versions set created_at = created_at + interval '1 ms' where artifact_id = $1::uuid and number = $2::text::int`,
			edit.Named["path.id"], edit.Named["number"]), want: func(c matchCount) matchCount { return unexplained(missing(c)) }},
		{name: "a deploy that is there twice", damage: run(`insert into public.deploys (id, repo, program, commit_sha, deployed_at, source, recorded_by)
			select (select max(id) + 1 from public.deploys), repo, program, commit_sha, deployed_at, source, recorded_by from public.deploys where id = $1::text::bigint`, deploy.Named["id"]),
			want: func(c matchCount) matchCount { c.Matched--; c.Doubled++; return c }},
		{name: "a dismissal undone with no reply after it", damage: run(`update public.user_threads set dismissed_at = null where 'reply:' || thread_id = $1`, dismissal.Named["row"]), want: missing},
		{name: "a dismissal that a reply undid", damage: run(`update public.user_threads set dismissed_at = null, version = version + 1 where 'reply:' || thread_id = $1`, dismissal.Named["row"]),
			want: func(c matchCount) matchCount { return c }},
		{name: "a gate change that is gone", damage: run(`delete from public.design_gate_changes where id = (select max(id) from public.design_gate_changes where issue = $1)`, gates.Named["path.key"]),
			want: func(c matchCount) matchCount { c.Matched -= 2; c.Missing++; c.NotJudged++; return c }},
		{name: "a document read that nobody made", damage: run(`update public.user_document_reads set read_at = read_at + interval '1 hour' where artifact_id = $1::uuid`, read.Named["path.id"]), want: missing},
		{name: "a document read again by a write with no answer", more: []journalWrite{opened},
			damage: run(`update public.user_document_reads set read_at = read_at + interval '1 hour' where artifact_id = $1::uuid`, read.Named["path.id"]),
			want: func(c matchCount) matchCount {
				c.Matched--
				c.Replaced++
				c.Unacknowledged++
				c.NoAnswer++
				c.RowUnknown++
				return c
			}},
		{name: "an answer that names no id", more: []journalWrite{nameless}, want: func(c matchCount) matchCount { c.Acknowledged++; c.NotJudged++; return c }},
		{name: "a route with no rule", more: []journalWrite{unruled}, want: func(c matchCount) matchCount { c.Acknowledged++; c.NotJudged++; return c }},
		{name: "a write with no answer that left no row", more: []journalWrite{unanswered}, want: func(c matchCount) matchCount { c.Unacknowledged++; c.NoAnswer++; c.WithoutRow++; return c }},
		{name: "a write with no answer that left a row", more: []journalWrite{landed}, want: func(c matchCount) matchCount { c.Unacknowledged++; c.NoAnswer++; c.WithRow++; return c }},
	} {
		m.damaged(t, row.name, slices.Concat(m.writes, row.more), row.damage, func(got *matchResult) {
			if want := row.want(m.whole.Total); got.Total != want {
				t.Errorf("%s: the match counts %+v, want %+v (missing %+v, doubled %+v)", row.name, got.Total, want, got.Missing, got.Doubled)
			}
		})
	}
	m.phase(fmt.Sprintf("damage of each other kind, %d matches of %s", m.matches, m.matching))
}

func TestTheMatchTellsTheServersOwnVersionFromASecondEdit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const session, wording, reworded = "ses-editor", "How many retries does the worker take?", "How many retries does the worker make?"
	database := storetest.Open(t)
	var documents *docs.Service
	handler := newAgentTestServerWith(t, database, func(input *dispatchapi.DepsInput) { documents = input.Docs.(*docs.Service) })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg, err := pgx.ParseConfig(isolatedTestDatabaseURL(t, ctx, database))
	if err != nil {
		t.Fatal(err)
	}
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "Drain the queue", "spec": "# Spec\n\n" + editAskBlock + "\n"})
	var document string
	if err := database.Pool.QueryRow(ctx, `select id::text from artifacts where issue_key = 'ED-1' and is_primary`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	documents.SettleNow(document)
	ask := testwait.Until(t, "the spec's ask block to be indexed", func() (id string, ok bool) {
		err := database.Pool.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1::uuid and block_id = 'retry-limit'`, document).Scan(&id)
		return id, err == nil
	})
	editTestOK(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/reviews", "alice", map[string]any{"state": "approved"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", "alice", map[string]any{"selected": []string{"Three"}, "expected_edited_at": nil})

	dir := t.TempDir()
	journal, err := openWriteJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(server.URL, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	a.journal = journal
	var writes []journalWrite
	var base failoverBase
	var repair int64
	if err := inDiscardedTx(ctx, cfg, func(earlier pgx.Tx) error {
		if _, err := earlier.Exec(ctx, `select count(*) from public.issues`); err != nil {
			return err
		}
		if res := a.call(ctx, http.MethodPost, "/api/v1/artifacts/"+document+"/edits", who{}, mixActor(map[string]any{"ops": []map[string]any{{"op": "replace", "find": wording, "with": reworded}}}, session)); !res.ok() {
			t.Fatalf("the edit was answered %d %s (%v)", res.status, res.body, res.err)
		}
		if res := a.call(ctx, http.MethodPost, "/api/v1/issues/ED-1/comments", who{}, mixActor(map[string]any{"body": markerTag(7170, 1) + " a comment"}, session)); !res.ok() {
			t.Fatalf("the comment was answered %d %s (%v)", res.status, res.body, res.err)
		}
		if err := journal.finish(); err != nil {
			return err
		}
		if writes, _, err = readWriteJournal(dir); err != nil {
			return err
		}
		documents.SettleNow(document)
		type version struct {
			actor, authors, named, text string
			carried                     int
		}
		settled := testwait.Until(t, "the server to write the answered question's wording back", func() (v version, ok bool) {
			err := database.Pool.QueryRow(ctx, `select e.id, e.actor->>'id', e.payload->'version'->>'authors', e.payload->'version'->>'named', `+versions.TextOf("v")+`,
					(select count(*) from artifact_reviews r where r.artifact_id = v.artifact_id and r.version = v.number and r.carries_version is not null)
				from events e join artifact_versions v on v.artifact_id = $1::text::uuid and v.number = (e.payload->'version'->>'number')::int
				where e.type = 'artifact.version' and e.payload->>'artifact_id' = $1::text and v.number = $2::text::int + 1`, document, writes[0].Named["number"]).Scan(&repair, &v.actor, &v.authors, &v.named, &v.text, &v.carried)
			return v, err == nil
		})
		if settled.actor != session || settled.authors != "[]" || settled.named != "false" || !strings.Contains(settled.text, wording) || settled.carried != 1 {
			t.Fatalf("the server's own version is %+v, want one of the actor %s with no author, the wording %q and the approval carried to it", settled, session, wording)
		}
		base, err = readFailoverBase(ctx, earlier, writes)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	edit, comment := writes[0], writes[1]
	if len(writes) != 2 || len(edit.Events) != 1 || edit.Named["actor"] != session {
		t.Fatalf("the journal holds %+v, want an edit of %s that names one event, and a comment", writes, session)
	}

	const extra, editor = int64(1) << 40, `{"kind": "session", "id": "` + session + `"}`
	run := func(sql string, args ...any) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}
	}
	event := func(id, from int64, authors string) func(pgx.Tx) error {
		return run(`insert into public.events (id, issue_key, seq, type, actor, payload, notify, created_at, artifact_id, project_key)
			select $1::bigint, issue_key, seq + 1000 + ($1::bigint - $4::bigint)::int, type, actor, jsonb_set(payload, '{version,authors}', $3::jsonb), notify, created_at, artifact_id, project_key from public.events where id = $2`, id, from, authors, extra)
	}
	payload := func(id int64, path, value string) func(pgx.Tx) error {
		return run(`update public.events set payload = jsonb_set(payload, $2::text[], $3::jsonb) where id = $1`, id, "{version,"+path+"}", value)
	}
	const repaired = ` where artifact_id = $1::uuid and number = $2::text::int + 1`
	silent, unversioned := edit, edit
	silent.Seq, silent.Status, silent.Events, silent.Named = 1<<41, 0, nil, map[string]string{"path.id": document, "actor": session}
	unversioned.Seq, unversioned.Events, unversioned.Named = 1<<42, nil, map[string]string{"path.id": document, "actor": session, "changed": "true"}
	reviewing := silent
	reviewing.Seq, reviewing.Route = 1<<45, "/api/v1/artifacts/{id}/plan-reviews"
	naming := func(w journalWrite, id int64) journalWrite {
		w.Events = append(slices.Clone(w.Events), id)
		return w
	}
	keyed, again := edit, edit
	keyed.Key, again.Key, again.Seq = "one-request", "one-request", 1<<43
	stored := edit
	stored.Seq, stored.Events, stored.Named = 1<<44, nil, map[string]string{"path.id": document, "actor": session, "changed": "false"}
	whole := matchCount{Acknowledged: 2, Matched: 2}
	beside := func(c matchCount) matchCount { c.Unacknowledged, c.NoAnswer, c.RowUnknown = 1, 1, 1; return c }
	doubled, unjudged := matchCount{Acknowledged: 2, Matched: 1, Doubled: 1}, matchCount{Acknowledged: 2, Matched: 1, NotJudged: 1}
	unexplained := matchCount{Acknowledged: 2, Matched: 2, Unexplained: 1}
	for _, c := range []struct {
		name   string
		writes []journalWrite
		damage []func(pgx.Tx) error
		want   matchCount
	}{
		{"an edit and the server's own version", writes, nil, whole},
		{"the same beside an edit with no answer", []journalWrite{edit, comment, silent}, nil, beside(whole)},
		{"the approval that the server carried, beside a plan review with no answer", []journalWrite{edit, comment, reviewing}, nil, beside(whole)},
		{"the approval that the server carried, with no event", []journalWrite{edit, comment, reviewing}, []func(pgx.Tx) error{
			run(`delete from public.events where type = 'artifact.approved' and payload->>'artifact_id' = $1 and id > $2`, document, base.event)}, beside(unexplained)},
		{"an edit that is there twice", writes, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")}, doubled},
		{"an edit that is there twice, the second with a person beside its session", writes, []func(pgx.Tx) error{event(extra, edit.Events[0], `[{"kind": "user", "id": "alice"}, `+editor+`]`)}, doubled},
		{"an edit that is there twice, the second with its session proven", writes, []func(pgx.Tx) error{event(extra, edit.Events[0], `[{"kind": "session", "id": "`+session+`", "proven": true}]`)}, doubled},
		{"an edit that is there twice, beside one with no answer", []journalWrite{edit, comment, silent}, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")}, beside(unjudged)},
		{"an edit whose answer names two versions", []journalWrite{naming(edit, extra), comment}, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")}, doubled},
		{"an edit whose answer names two versions, each with its row", []journalWrite{naming(edit, repair), comment}, []func(pgx.Tx) error{payload(repair, "authors", "["+editor+"]"),
			run(`update public.artifact_versions set authors = '[`+editor+`]'`+repaired, document, edit.Named["number"])}, doubled},
		{"an edit whose answer names two versions, beside one with no answer", []journalWrite{naming(edit, extra), comment, silent}, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")}, beside(doubled)},
		{"one edit sent twice with its key, answered twice with one version", []journalWrite{keyed, comment, again}, nil, matchCount{Acknowledged: 3, Matched: 3}},
		{"an edit and its copy, beside an answer that names neither and says that nothing changed", []journalWrite{stored, comment}, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")},
			matchCount{Acknowledged: 2, Matched: 1, StoredNothing: 1, Unexplained: 2}},
		{"a second version that a comment's answer names", []journalWrite{edit, naming(comment, extra)}, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")}, whole},
		{"an edit beside one that names no version", []journalWrite{edit, comment, unversioned}, nil, matchCount{Acknowledged: 3, Matched: 2, NotJudged: 1}},
		{"an edit that is there twice, beside one that names no version", []journalWrite{edit, comment, unversioned}, []func(pgx.Tx) error{event(extra, edit.Events[0], "["+editor+"]")},
			matchCount{Acknowledged: 3, Matched: 1, NotJudged: 2}},
		{"an edit whose own event has no author", writes, []func(pgx.Tx) error{payload(edit.Events[0], "authors", `[]`)}, whole},
		{"an edit whose own event has no author, there twice", writes, []func(pgx.Tx) error{payload(edit.Events[0], "authors", `[]`), event(extra, edit.Events[0], "["+editor+"]")}, doubled},
		{"a version with null for its authors", writes, []func(pgx.Tx) error{payload(repair, "authors", `null`)}, unexplained},
		{"a version with no word of its authors", writes, []func(pgx.Tx) error{run(`update public.events set payload = payload #- '{version,authors}' where id = $1`, repair)}, unexplained},
		{"a version of another author alone", writes, []func(pgx.Tx) error{payload(repair, "authors", `[{"kind": "session", "id": "ses-other"}]`)}, unexplained},
		{"a version of its session's id as a person", writes, []func(pgx.Tx) error{payload(repair, "authors", `[{"kind": "user", "id": "`+session+`"}]`)}, unexplained},
		{"a named version with no author", writes, []func(pgx.Tx) error{payload(repair, "named", `true`)}, unexplained},
		{"a version with no author whose row has one", writes, []func(pgx.Tx) error{run(`update public.artifact_versions set authors = '[`+editor+`]'`+repaired, document, edit.Named["number"])}, unexplained},
		{"a version with no author whose row is a named one", writes, []func(pgx.Tx) error{run(`update public.artifact_versions set named = true`+repaired, document, edit.Named["number"])}, unexplained},
		{"a version with no author and no row", writes, []func(pgx.Tx) error{run(`delete from public.artifact_versions`+repaired, document, edit.Named["number"])}, unexplained},
		{"two versions that nothing explains", writes, []func(pgx.Tx) error{payload(repair, "authors", `null`), event(extra, edit.Events[0], `null`)}, unexplained},
		{"the server's own version with no event", writes, []func(pgx.Tx) error{run(`delete from public.events where id = $1`, repair)}, unexplained},
	} {
		if err := inDiscardedTx(ctx, cfg, func(tx pgx.Tx) error {
			for _, damage := range slices.Concat([]func(pgx.Tx) error{run(`set local session_replication_role = replica`)}, c.damage) {
				if err := damage(tx); err != nil {
					return err
				}
			}
			got, err := matchJournal(ctx, tx, c.writes, base, &failoverLog{})
			if err == nil && got.Total != c.want {
				t.Errorf("%s: the match counts %+v, want %+v", c.name, got.Total, c.want)
			}
			return err
		}); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}

	var started time.Time
	if err := database.Pool.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&started); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		seen      time.Time
		restarted bool
	}{"the start that the probes saw": {started, false}, "a start after the probes": {started.Add(-time.Hour), true}} {
		seen := &databaseWatch{}
		seen.add(*failoverSecond(20), *failoverSecond(20.1), databaseServer{Started: started.Add(-24 * time.Hour)}, databaseServer{Started: c.seen}, nil)
		record := &failoverRecord{Times: failoverTimes{Started: failoverTestStart, Direct: seen.times(), Proxied: seen.times()}}
		if err := matchFailover(ctx, log.New(io.Discard, "", 0), dir, record, cfg, cfg, failoverMatchFlags{}); err != nil {
			t.Fatal(err)
		}
		record.judge()
		if said := slices.ContainsFunc(record.Unjudged, func(why string) bool { return strings.Contains(why, "started 2 times") }); said != c.restarted || (record.proof().acceptedFrom == nil) != c.restarted {
			t.Errorf("a match on %s says that the database started twice: %t (%v), want %t", name, said, record.Unjudged, c.restarted)
		}
	}
}

func TestTheFailoverMatchFindsAnUploadThatTheServerStoredTwice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const issue, project, uploader, editor = "/api/v1/issues/ED-1/artifacts", "/api/v1/projects/ED/artifacts", "ses-uploader", "ses-editor"
	const text, wording, reworded = "# Plan\n\nThe worker reads the queue.\n", "How many retries does the worker take?", "How many retries does the worker make?"
	asking := text + "\n" + strings.Replace(editAskBlock, "#retry-limit ", "", 1) + "\n"
	database := storetest.Open(t)
	var documents *docs.Service
	handler := newAgentTestServerWith(t, database, func(input *dispatchapi.DepsInput) { documents = input.Docs.(*docs.Service) })
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	cfg, err := pgx.ParseConfig(isolatedTestDatabaseURL(t, ctx, database))
	if err != nil {
		t.Fatal(err)
	}
	file := func(name, summary string) any {
		return mixUpload{Name: name, Summary: summary, Actor: sessionActor(uploader), Size: 321}
	}
	document := func(name, summary, content string) any {
		body := map[string]any{"name": name, "content": content}
		if summary != "" {
			body["summary"] = summary
		}
		return mixActor(body, uploader)
	}
	replacing := func(artifact string, body any) any {
		upload, ok := body.(map[string]any)
		if !ok {
			return body
		}
		upload = maps.Clone(upload)
		upload["precondition"] = model.EditPrecondition{Document: documentTokenOf(t, handler, artifact)}
		return upload
	}
	unjournaled := func(name, path string, body any) {
		t.Helper()
		if answer := sendAsTheReplay(t, ctx, handler, mixRequest{method: http.MethodPost, path: path, body: body}); answer.Code/100 != 2 {
			t.Errorf("%s was answered %d: %s", name, answer.Code, answer.Body)
		}
	}
	editTestOK(t, handler, http.MethodPost, "/api/v1/projects", "alice", map[string]any{"key": "ED", "name": "Edits"})
	editTestOK(t, handler, http.MethodPost, "/api/v1/issues", "alice", map[string]any{"project": "ED", "title": "Drain the queue", "spec": "# Spec\n"})
	unjournaled("the day's file", issue, file("trace.bin", ""))
	unjournaled("the day's document", issue, document("notes.md", "", text))
	notes := copyValue(t, database, `select id::text from artifacts where name = 'notes.md'`)
	base, err := readEarlierCopy(ctx, cfg, nil)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	journal, err := openWriteJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := newAPI(server.URL, mixAgentToken, 1)
	defer a.client.CloseIdleConnections()
	a.journal = journal
	send := func(path string, body any) (artifact string) {
		t.Helper()
		contentType, payload, err := requestPayload(body)
		if err != nil {
			t.Fatal(err)
		}
		res := a.send(ctx, http.MethodPost, path, who{}, contentType, payload, "", sendOptions{})
		var made struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if !res.ok() || json.Unmarshal(res.body, &made) != nil {
			t.Fatalf("POST %s was answered %d %s (%v)", path, res.status, res.body, res.err)
		}
		return made.Artifact.ID
	}
	var marker int64
	own := func() string { marker++; return markerTag(7170, marker) }
	settled := func(artifact string) {
		documents.SettleNow(artifact)
		testwait.Until(t, "the server to settle the document's ask", func() (id string, ok bool) {
			err := database.Pool.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1::uuid`, artifact).Scan(&id)
			return id, err == nil
		})
	}
	edited := func(session, find, with, summary string) func(string) {
		return func(artifact string) {
			body := map[string]any{"ops": []map[string]any{{"op": "replace", "find": find, "with": with}}}
			if summary != "" {
				body["summary"] = summary
			}
			send("/api/v1/artifacts/"+artifact+"/edits", mixActor(body, session))
		}
	}
	writtenOver := func(artifact string) {
		var name string
		if err := database.Pool.QueryRow(ctx, `select name from artifacts where id = $1::uuid`, artifact).Scan(&name); err != nil {
			t.Fatal(err)
		}
		send(issue, replacing(artifact, document(name, own(), text)))
	}
	newFile := func(marker string) any { return file(marker+".bin", "") }
	newDocument := func(content string) func(string) any {
		return func(marker string) any { return document(marker+".md", "", content) }
	}
	cases := []struct {
		name, path string
		body       func(marker string) any
		then       []func(artifact string)
		again      bool
		want       string
	}{
		{"a new file, sent again", issue, newFile, nil, true, outcomeDoubled},
		{"a new file of a project, sent again", project, newFile, nil, true, outcomeDoubled},
		{"a further version of a file, sent again", issue, func(marker string) any { return file("trace.bin", marker) }, nil, true, outcomeDoubled},
		{"a further version of a document, sent again", issue, func(marker string) any { return replacing(notes, document("notes.md", marker, text)) }, nil, true, outcomeDoubled},
		{"a new document, sent again", issue, newDocument(text), nil, true, outcomeDoubled},
		{"a new document, edited and sent again", issue, newDocument(text), []func(string){edited(editor, "reads", "drains", "Drain it")}, true, outcomeDoubled},
		{"a new document with an ask, settled and sent again", issue, newDocument(asking), []func(string){settled}, true, outcomeDoubled},
		{"a new document with an ask, settled, edited and sent again", issue, newDocument(asking), []func(string){settled, edited(editor, wording, reworded, "Reword it")}, true, outcomeNotJudged},
		{"a new document that another upload of its session wrote over", issue, newDocument(text), []func(string){writtenOver}, false, outcomeMatched},
		{"a new document with an ask, settled", issue, newDocument(asking), []func(string){settled}, false, outcomeMatched},
		{"a new document that its session edits with no summary", issue, newDocument(text), []func(string){edited(uploader, "reads", "drains", "")}, false, outcomeMatched},
		{"a new document that its session asks approval for", issue, newDocument(asking), []func(string){settled, func(artifact string) {
			send("/api/v1/artifacts/"+artifact+"/approval-requests", mixActor(map[string]any{"summary": own()}, uploader))
		}}, false, outcomeMatched},
	}
	artifacts, sent := make([]string, len(cases)), make([]int64, len(cases))
	repeated := 0
	for i, c := range cases {
		body := c.body(own())
		artifacts[i] = send(c.path, body)
		sent[i] = journal.seq.Load()
		for _, then := range c.then {
			then(artifacts[i])
		}
		if c.again {
			repeated++
			unjournaled(c.name, c.path, replacing(artifacts[i], body))
		}
	}
	if err := journal.finish(); err != nil {
		t.Fatal(err)
	}
	writes, _, err := readWriteJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	got, err := matchDatabase(ctx, cfg, writes, base, &failoverLog{})
	if err != nil {
		t.Fatal(err)
	}
	for i, c := range cases {
		found := outcomeNotJudged
		for kind, of := range map[string][]journalWrite{outcomeMatched: got.matched, outcomeDoubled: got.Doubled, outcomeMissing: got.Missing} {
			if holdsWrites(of, []journalWrite{{Seq: sent[i]}}) {
				found = kind
			}
		}
		if found != c.want {
			var stored string
			if err := database.Pool.QueryRow(ctx, `select string_agg(format('%s of %s, named %s: %s', v.number, v.authors, v.named, `+versions.TextOf("v")+`), E'\n' order by v.number) from artifact_versions v where v.artifact_id = $1::uuid`, artifacts[i]).Scan(&stored); err != nil {
				t.Error(err)
			}
			t.Errorf("%s is %s, want %s; its versions:\n%s", c.name, found, c.want, stored)
		}
	}
	for i, w := range writes {
		if slices.Contains(sent, w.Seq) {
			writes[i] = silence(w)
		}
	}
	if got, err = matchDatabase(ctx, cfg, writes, base, &failoverLog{}); err != nil {
		t.Fatal(err)
	}
	if c := got.Total; c.WithRow != len(cases) || c.WithoutRow != 0 || c.Unexplained != repeated || c.Missing+c.Doubled+c.NotJudged != 0 {
		t.Errorf("with no answer to its %d uploads, %d of them stored twice, the match counts %+v", len(cases), repeated, c)
	}
}

func TestTheMatchKeepsARepeatedRequestApartFromADoubledWrite(t *testing.T) {
	t.Parallel()
	const edits = "POST /api/v1/artifacts/{id}/edits"
	group, actor := "d-1", "a-1"
	edit := func(seq, event int64, key string, status int) journalWrite {
		w := journalWrite{Seq: seq, Sent: *failoverSecond(float64(seq)), Answered: *failoverSecond(float64(seq) + 0.5), Method: http.MethodPost, Route: "/api/v1/artifacts/{id}/edits",
			Path: "/api/v1/artifacts/d-1/edits", Body: "text", Key: key, Status: status,
			Named: map[string]string{"path.id": group, "changed": "true", "number": "2", "created_at": failoverSecond(1).Format(time.RFC3339Nano)}}
		if status != 0 {
			w.Events = []int64{event}
		}
		return w
	}
	for name, c := range map[string]struct {
		writes []journalWrite
		alike  int
		want   []string
	}{
		"sent twice under one key, there once":               {[]journalWrite{edit(1, 7, "k", 200), edit(2, 7, "k", 200)}, 0, []string{outcomeMatched, outcomeMatched}},
		"sent twice under one key, there twice":              {[]journalWrite{edit(1, 7, "k", 200), edit(2, 7, "k", 200)}, 1, []string{outcomeDoubled, outcomeMatched}},
		"sent again under its key with no answer, and twice": {[]journalWrite{edit(1, 7, "k", 200), edit(2, 0, "k", 0)}, 1, []string{outcomeDoubled}},
		"beside another with no answer, there once":          {[]journalWrite{edit(1, 7, "", 200), edit(2, 0, "", 0)}, 0, []string{outcomeMatched}},
		"beside another with no answer, there twice":         {[]journalWrite{edit(1, 7, "", 200), edit(2, 0, "", 0)}, 1, []string{outcomeNotJudged}},
		"two that name one event, beside one with no answer": {[]journalWrite{edit(1, 7, "", 200), edit(2, 7, "", 200), edit(3, 0, "", 0)}, 1, []string{outcomeNotJudged, outcomeMissing}},
	} {
		j := &journalJudge{log: &failoverLog{}, writes: map[string][]journalWrite{edits: c.writes}, facts: map[int64]writeFacts{}, outcomes: map[int64]writeOutcome{}}
		for _, w := range c.writes {
			f := writeFacts{alike: c.alike, group: &group}
			if w.acknowledged() {
				f.rows, f.held, f.events, f.own, f.actor = 1, 1, 1, 1, &actor
			}
			j.facts[w.Seq] = f
		}
		j.judge()
		for i, want := range c.want {
			if got := j.outcomes[int64(i+1)]; got.kind != want {
				t.Errorf("an edit %s: write %d is %+v, want %s", name, i+1, got, want)
			}
		}
	}
}

func TestAWriteNearTheFailoverIsJudgedByWhatOutlivedTheOldServer(t *testing.T) {
	t.Parallel()
	const claims, states = "POST /api/v1/issues/{key}/claim", "PUT /api/v1/me/issues/{key}/state"
	clock := func(seconds float64) string { return failoverSecond(seconds).Format(time.RFC3339Nano) }
	write := func(seq int64, name string, sent, answered float64, status int, named map[string]string) journalWrite {
		method, route, _ := strings.Cut(name, " ")
		return journalWrite{Seq: seq, Sent: *failoverSecond(sent), Answered: *failoverSecond(answered), Method: method, Route: route, Person: "person-1", Status: status, Named: named}
	}
	documentRead := func(seq int64, sent, answered, read float64) journalWrite {
		return write(seq, failoverDocumentReadRoute, sent, answered, http.StatusOK, map[string]string{"path.id": "d-1", "artifact_id": "d-1", "read_at": clock(read)})
	}
	threadRead := func(sent, answered, through float64) journalWrite {
		return write(1, failoverThreadReadRoute, sent, answered, http.StatusNoContent, map[string]string{"path.id": "t-1", "read_through": clock(through)})
	}
	state := func(seq int64, sent, answered float64, status int, person string) journalWrite {
		w := write(seq, states, sent, answered, status, map[string]string{"path.key": "LGA-1", "last_read_seq": "1"})
		w.Person, w.Events = person, []int64{7}
		return w
	}
	claim := write(1, claims, 16, 17, http.StatusOK, map[string]string{"path.key": "LGA-1", "key": "LGA-1", "holder": "s-1", "at": clock(9)})
	claimNow := claim
	claimNow.Named = map[string]string{"path.key": "LGA-1", "key": "LGA-1", "holder": "s-1", "at": clock(16.5)}
	noAnswer := func(w journalWrite) journalWrite { w.Seq, w.Status = 2, 0; return w }
	marked := func(at *time.Time) writeFacts { return writeFacts{mark: at} }
	one := writeFacts{rows: 1, held: 1, events: 1, own: 1}
	for name, c := range map[string]struct {
		writes []journalWrite
		facts  writeFacts
		before *time.Time
		want   string
	}{
		"a document read that is there":                             {[]journalWrite{documentRead(1, 18, 19, 18.5)}, marked(failoverSecond(18.5)), nil, outcomeMatched},
		"a document read that is not there":                         {[]journalWrite{documentRead(1, 16, 17, 16.5)}, marked(failoverSecond(3)), nil, outcomeMissing},
		"a document with no read":                                   {[]journalWrite{documentRead(1, 16, 17, 16.5)}, marked(nil), nil, outcomeMissing},
		"a read under one with no answer, before the log's end":     {[]journalWrite{documentRead(1, 16, 17, 16.5), noAnswer(documentRead(2, 16, 17, 0))}, marked(failoverSecond(16.8)), nil, outcomeReplaced},
		"a read under one with no answer, after the log's end":      {[]journalWrite{documentRead(1, 18, 19, 18.5), noAnswer(documentRead(2, 18, 19, 0))}, marked(failoverSecond(18.8)), nil, outcomeNotJudged},
		"a read under one with no answer, on the new server":        {[]journalWrite{documentRead(1, 40, 41, 40.5), noAnswer(documentRead(2, 40, 41, 0))}, marked(failoverSecond(40.8)), nil, outcomeReplaced},
		"a read under a later one":                                  {[]journalWrite{documentRead(1, 16, 17, 16.5), documentRead(2, 50, 51, 50.5)}, marked(failoverSecond(50.5)), nil, outcomeReplaced},
		"a read under one that overlapped it and began first":       {[]journalWrite{documentRead(1, 16, 17, 16.5), documentRead(2, 15.8, 17.2, 16.2)}, marked(failoverSecond(16.2)), nil, outcomeReplaced},
		"a read beside one with no answer, and the earlier mark":    {[]journalWrite{documentRead(1, 16, 17, 16.5), noAnswer(documentRead(2, 16, 17, 0))}, marked(failoverSecond(-9)), failoverSecond(-9), outcomeMissing},
		"a read under one that failed before it began":              {[]journalWrite{documentRead(1, 16, 17, 16.5), write(2, failoverDocumentReadRoute, 14, 15, http.StatusBadGateway, map[string]string{"path.id": "d-1"})}, marked(failoverSecond(16.8)), nil, outcomeMissing},
		"a read under one that ended before it began":               {[]journalWrite{documentRead(1, 16, 17, 16.5), documentRead(2, 14, 15, 17)}, marked(failoverSecond(17)), nil, outcomeMissing},
		"a thread's mark that is there":                             {[]journalWrite{threadRead(18, 19, 18)}, marked(failoverSecond(18)), failoverSecond(-9), outcomeMatched},
		"a thread's mark that is gone":                              {[]journalWrite{threadRead(16, 17, 16)}, marked(nil), failoverSecond(-9), outcomeMissing},
		"a thread that never had a mark":                            {[]journalWrite{threadRead(16, 17, 16)}, marked(nil), nil, outcomeStoredNothing},
		"a thread with no mark, after the log's end":                {[]journalWrite{threadRead(18, 19, 18)}, marked(nil), nil, outcomeNotJudged},
		"a thread's mark as the earlier copy has it":                {[]journalWrite{threadRead(6, 7, 6)}, marked(failoverSecond(-9)), failoverSecond(-9), outcomeMissing},
		"a thread's mark from before a write that ended before it":  {[]journalWrite{threadRead(16, 17, 16)}, marked(failoverSecond(10)), failoverSecond(-9), outcomeMissing},
		"a thread's mark that the server's clock lowered":           {[]journalWrite{threadRead(16, 17, 16)}, marked(failoverSecond(15.9)), failoverSecond(-9), outcomeMatched},
		"a thread's mark that is lower, after the log's end":        {[]journalWrite{threadRead(18, 19, 18)}, marked(failoverSecond(17.9)), failoverSecond(-9), outcomeNotJudged},
		"a thread's later mark":                                     {[]journalWrite{threadRead(16, 17, 16)}, marked(failoverSecond(50)), failoverSecond(-9), outcomeReplaced},
		"a thread's mark that was later before the run":             {[]journalWrite{threadRead(16, 17, 16)}, marked(failoverSecond(16.5)), failoverSecond(16.5), outcomeStoredNothing},
		"a thread's mark that was later before the run and is gone": {[]journalWrite{threadRead(16, 17, 16)}, marked(failoverSecond(12)), failoverSecond(16.5), outcomeMissing},
		"a thread's later mark, after the log's end":                {[]journalWrite{threadRead(18, 19, 18)}, marked(failoverSecond(50)), failoverSecond(-9), outcomeNotJudged},
		"an issue's state beside one with no answer":                {[]journalWrite{state(1, 18, 19, http.StatusOK, "person-1"), state(2, 18, 28, 0, "person-1")}, one, nil, outcomeNotJudged},
		"an issue's state beside another person's with no answer":   {[]journalWrite{state(1, 18, 19, http.StatusOK, "person-1"), state(2, 18, 28, 0, "person-2")}, one, nil, outcomeMatched},
		"an issue's state beside one with no answer, but before it": {[]journalWrite{state(1, 16, 17, http.StatusOK, "person-1"), state(2, 16, 28, 0, "person-1")}, one, nil, outcomeMatched},
		"a claim that its session already held":                     {[]journalWrite{claim}, writeFacts{rows: 1, held: 1}, nil, outcomeStoredNothing},
		"a claim that names no event and is new":                    {[]journalWrite{claimNow}, writeFacts{rows: 1, held: 1}, nil, outcomeNotJudged},
	} {
		log := &failoverLog{serverAfter: failoverSecond(30), acceptedFrom: failoverSecond(31)}
		log.prove(journalWrite{Sent: *failoverSecond(14), Answered: *failoverSecond(15)}, *failoverSecond(14.5))
		log.prove(journalWrite{Sent: *failoverSecond(17.5), Answered: *failoverSecond(18.5)}, *failoverSecond(18))
		log.prove(journalWrite{Sent: *failoverSecond(29), Answered: *failoverSecond(33)}, *failoverSecond(32))
		j := &journalJudge{base: failoverBase{marks: map[int64]time.Time{}}, log: log, writes: map[string][]journalWrite{c.writes[0].name(): c.writes},
			facts: map[int64]writeFacts{1: c.facts}, outcomes: map[int64]writeOutcome{}}
		if c.before != nil {
			j.base.marks[1] = *c.before
		}
		j.judge()
		if got := j.outcomes[1]; got.kind != c.want {
			t.Errorf("%s: %+v, want %s", name, got, c.want)
		}
	}
}
