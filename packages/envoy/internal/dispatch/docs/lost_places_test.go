package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const lostPlacesText = `The first region opens on Monday morning at nine.

The second region opens after the first week.

Every team writes down what it has seen so far.

A short day is a short day.
`

var lostPlacesKinds = []string{"comment", "suggestion", "ask", "moved", "cut", "elsewhere"}

type lostPlacesRig struct {
	*testing.T
	service  *Service
	document string
}

func lostPlaceID(name string) string {
	names := append(slices.Clone(lostPlacesKinds), "resolved", "deleted", "answered", "doubled")
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", slices.Index(names, name)+1)
}

func newLostPlacesRig(t *testing.T) lostPlacesRig {
	t.Helper()
	service, document := newTestService(t)
	seedServiceText(t, service, document, lostPlacesText)
	rig := lostPlacesRig{T: t, service: service, document: document}
	rig.losePlaces(document)
	return rig
}

func (r lostPlacesRig) losePlaces(document string) {
	r.Helper()
	for _, place := range []struct {
		name, quote, now string
		kind             MarkKind
	}{
		{name: "comment", quote: "opens on Monday", kind: MarkComment},
		{name: "suggestion", quote: "after the first week", kind: MarkSuggestion},
		{name: "ask", quote: "morning at nine", kind: MarkAsk},
		{name: "moved", quote: "Every team writes down what it has seen", kind: MarkComment},
		{name: "cut", quote: "second region opens", now: "second", kind: MarkComment},
		{name: "elsewhere", quote: "The first region opens on Monday morning at nine.", now: "seen so far", kind: MarkComment},
	} {
		r.anchor(document, place.name, place.kind, place.quote)
		r.remark(document, place.name, place.kind, place.now)
	}
	r.exec(`update comments set anchor = anchor || '{"block_id": null, "cleared_block_id": "no-block-has-this-id"}' where id = $1`, lostPlaceID("moved"))
	r.rest(document)
}

func (r lostPlacesRig) anchor(document, name string, kind MarkKind, quote string) {
	r.Helper()
	anchorWithID(r.T, r.service, document, lostPlaceID(name), kind, quote, 0)
	r.exec(`update `+anchorTable(string(kind))+` set (issue_key, artifact_id) = (
		select issue_key, case when issue_key is null then id end from artifacts where id = $2) where id = $1`, lostPlaceID(name), document)
}

func (r lostPlacesRig) remark(document, name string, kind MarkKind, quote string) {
	r.Helper()
	var block string
	err := joinedWrite(r.service, func(ctx context.Context) error {
		return r.service.applyLive(ctx, document, model.Actor{Kind: "user", ID: "alice"}, func(doc *crdt.Doc, current pmdoc.ValidDocument, transact func(func(*crdt.Transaction))) (err error) {
			fragment := doc.GetXmlFragment(fragmentName)
			var at pmdoc.Range
			if quote != "" {
				if at, err = pmdoc.NewQuoteFinder(current.Node()).FindPlain(quote, nil); err != nil {
					return err
				}
				if block, err = blockNamedFor(current.Node(), at); err != nil {
					return err
				}
			}
			transact(func(txn *crdt.Transaction) {
				if err = pmdoc.Unmark(txn, fragment, string(kind), lostPlaceID(name)); err == nil && quote != "" {
					err = pmdoc.NewMarkWriter(fragment).Mark(txn, at, MarkSpec{Kind: kind, ID: lostPlaceID(name), By: model.Actor{Kind: "user", ID: "alice"}}.pmMark())
				}
			})
			return err
		})
	})
	if err != nil {
		r.Fatalf("move the mark of %q to %q: %v", name, quote, err)
	}
	if quote != "" {
		r.exec(`update comments set anchor = anchor || jsonb_build_object('quote', $2::text, 'block_id', $3::text, 'orphaned', false) where id = $1`, lostPlaceID(name), quote, block)
	}
}

func (r lostPlacesRig) exec(sql string, args ...any) {
	r.Helper()
	if _, err := r.service.store.Pool.Exec(context.Background(), sql, args...); err != nil {
		r.Fatalf("%s: %v", sql, err)
	}
}

func (r lostPlacesRig) rest(document string) {
	r.Helper()
	settleNow(r.service, document)
	r.exec(`update artifact_versions set created_at = now() - interval '1 hour' where artifact_id = $1`, document)
}

func (r lostPlacesRig) ask(step string, kinds ...int16) {
	r.Helper()
	if len(kinds) == 0 {
		kinds = []int16{1, 2, 3, 4}
	}
	r.exec(`update lost_places_control set step = $1, kinds = $2`, step, kinds)
}

func (r lostPlacesRig) run(step string, kinds ...int16) map[string]int {
	r.Helper()
	r.ask(step, kinds...)
	if _, err := r.service.SettleLostPlaces(r.Context()); err != nil {
		r.Fatalf("%s: %v", step, err)
	}
	now, result := r.control()
	if now != lostPlacesSteps[step].ended {
		r.Fatalf("the step %q ended as %q", step, now)
	}
	return result
}

func (r lostPlacesRig) control() (step string, result map[string]int) {
	r.Helper()
	if err := r.service.store.Pool.QueryRow(context.Background(), `select step, coalesce(result, '{}') from lost_places_control`).Scan(&step, &result); err != nil {
		r.Fatal(err)
	}
	return step, result
}

func (r lostPlacesRig) anchors() map[string]string {
	r.Helper()
	rows, err := r.service.store.Pool.Query(context.Background(), `
		select id::text, (anchor - 'cleared_block_id')::text from (select id, anchor from comments union all select id, anchor from asks) held`)
	if err != nil {
		r.Fatal(err)
	}
	anchors := map[string]string{}
	var id, anchor string
	if _, err := pgx.ForEachRow(rows, []any{&id, &anchor}, func() error { anchors[id] = anchor; return nil }); err != nil {
		r.Fatal(err)
	}
	return anchors
}

func wordsByMark(tree *pmdoc.Node) map[string]string {
	marked := map[string]string{}
	var walk func(*pmdoc.Node)
	walk = func(node *pmdoc.Node) {
		for _, mark := range node.Marks {
			if id := mark.Attrs.ID().Value(); id != "" {
				marked[id] += node.Text
			}
		}
		for _, child := range node.Children {
			walk(child)
		}
	}
	walk(tree)
	return marked
}

func (r lostPlacesRig) tables() map[string]int {
	r.Helper()
	rows, err := r.service.store.Pool.Query(context.Background(), `
		select tablename::text, (xpath('/row/n/text()', query_to_xml(format('select count(*) as n from public.%I', tablename), false, true, '')))[1]::text::int
		from pg_tables where schemaname = 'public'`)
	if err != nil {
		r.Fatal(err)
	}
	counts := map[string]int{}
	var table string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&table, &count}, func() error { counts[table] = count; return nil }); err != nil {
		r.Fatal(err)
	}
	return counts
}

func grown(before, after map[string]int) map[string]int {
	changed := map[string]int{}
	for table, count := range after {
		if count != before[table] {
			changed[table] = count - before[table]
		}
	}
	return changed
}

func (r lostPlacesRig) requireMarked(document string, want map[string]string) {
	r.Helper()
	byID := map[string]string{}
	for name, quote := range want {
		if quote != "" {
			byID[lostPlaceID(name)] = quote
		}
	}
	if marked := wordsByMark(liveTree(r.T, r.service, document)); !maps.Equal(marked, byID) {
		r.Fatalf("the document marks %q, want %q", marked, byID)
	}
}

var (
	lostPlacesBefore = map[string]string{"cut": "second", "elsewhere": "seen so far"}
	lostPlacesAfter  = map[string]string{
		"comment": "opens on Monday", "ask": "morning at nine",
		"moved": "Every team writes down what it has seen", "cut": "second region opens",
		"elsewhere": "The first region opens on Monday morning at nine.",
	}
	lostPlacesCounts = map[string]int{
		"in_their_block": 2, "in_the_document": 1, "whole_again": 1, "on_their_first_words": 1, "asks": 1, "documents": 1, "left": 0, "suggestions_that_stay": 1,
	}
)

func TestTheCountOfTheLostPlacesWritesItsListAlone(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	anchors, tables := r.anchors(), r.tables()

	if result := r.run("count"); !maps.Equal(result, lostPlacesCounts) {
		t.Fatalf("the count found %v, want %v", result, lostPlacesCounts)
	}
	if now := r.anchors(); !maps.Equal(now, anchors) {
		t.Errorf("the count changed the anchors\n%v\nto\n%v", anchors, now)
	}
	if changed := grown(tables, r.tables()); !maps.Equal(changed, map[string]int{"lost_places": 5}) {
		t.Errorf("the count changed the rows of %v, want its list alone", changed)
	}
	r.requireMarked(r.document, lostPlacesBefore)
	if settled, err := r.service.LostPlacesSettled(t.Context()); err != nil || !settled {
		t.Errorf("after the count the job is settled = %v, %v, want true: the return waits for its order", settled, err)
	}
}

func TestLostPlacesComeBackOnceAndCanBeTakenBack(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	before := r.anchors()
	r.run("count")

	if result := r.run("return"); !maps.Equal(result, lostPlacesCounts) {
		t.Fatalf("the return gave back %v, want %v", result, lostPlacesCounts)
	}
	r.requireMarked(r.document, lostPlacesAfter)
	returned := r.anchors()
	for name, quote := range lostPlacesAfter {
		table := "comments"
		if name == "ask" {
			table = "asks"
		}
		anchor := loadAnchor(t, r.service, table, lostPlaceID(name))
		if anchor.Orphaned || anchor.Quote != quote {
			t.Errorf("the %s stands on %+v, want %q", name, anchor, quote)
		}
		if block, _ := anchorBlockAndClear(t, r.service, table, lostPlaceID(name)); block == "" {
			t.Errorf("the %s names no block", name)
		}
	}

	r.rest(r.document)
	tables := r.tables()
	r.run("count")
	if again := r.run("return"); again["documents"] != 0 || again["left"] != 0 {
		t.Errorf("a second count and return changed %v", again)
	}
	if now := r.anchors(); !maps.Equal(now, returned) {
		t.Errorf("a second count and return changed the anchors\n%v\nto\n%v", returned, now)
	}
	if changed := grown(tables, r.tables()); len(changed) > 0 {
		t.Errorf("a second count and return changed the rows of %v", changed)
	}

	if result := r.run("take back", 2, 3); result["in_the_document"] != 1 || result["whole_again"] != 1 || result["in_their_block"] != 0 || result["left"] != 0 {
		t.Errorf("taking back two kinds took back %v", result)
	}
	r.requireMarked(r.document, map[string]string{
		"comment": lostPlacesAfter["comment"], "ask": lostPlacesAfter["ask"],
		"cut": "second", "elsewhere": lostPlacesAfter["elsewhere"],
	})
	r.rest(r.document)
	r.run("take back")
	r.requireMarked(r.document, lostPlacesBefore)
	if now := r.anchors(); !maps.Equal(now, before) {
		t.Errorf("taken back, the anchors are\n%v\nwant\n%v", now, before)
	}
}

func TestTheReturnOfTheLostPlacesTellsNobody(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	approveStoredVersion(t, r.service.store, r.document, 1, "bob")
	r.run("count")
	heard, stop := r.service.events.Subscribe()
	defer stop()
	token, versions, tables, texts := liveDocumentToken(t, r.service, r.document), r.versions(), r.tables(), r.textUpdates()
	var last int64
	if err := r.service.store.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&last); err != nil {
		t.Fatal(err)
	}

	r.run("return")
	if now := r.textUpdates(); now != texts {
		t.Errorf("the return stored %d updates that say that they change text", now-texts)
	}
	settleNow(r.service, r.document)

	changed := grown(tables, r.tables())
	t.Logf("the tables with other row counts: %v", changed)
	for table := range changed {
		if !slices.Contains([]string{"events", "event_delivery_state", "event_delivery_queue", "event_recipients_written", "doc_updates", "doc_settlements_pending", "doc_pending_authors"}, table) {
			t.Errorf("the return changed the row count of %s by %d", table, changed[table])
		}
	}
	rows, err := r.service.store.Pool.Query(t.Context(), `select id, type, actor, payload from events where id > $1 order by id`, last)
	if err != nil {
		t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event model.Event, err error) {
		var actor, payload []byte
		if err := row.Scan(&event.ID, &event.Type, &actor, &payload); err != nil {
			return event, err
		}
		event.Payload = json.RawMessage(payload)
		return event, json.Unmarshal(actor, &event.Actor)
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(written) != 5 {
		t.Errorf("the return wrote %d events, want one for each place", len(written))
	}
	for _, event := range written {
		if event.Type != "comment.anchor_refreshed" && event.Type != "ask.anchor_refreshed" {
			t.Errorf("the return wrote a %s event", event.Type)
		}
		if !events.Quiet(event) || r.service.events.Notify(event) {
			t.Errorf("the %s event is quiet = %v and notifies = %v", event.Type, events.Quiet(event), r.service.events.Notify(event))
		}
	}
	for len(heard) > 0 {
		if event := <-heard; r.service.events.Notify(event) {
			t.Errorf("a subscriber is notified of %s", event.Type)
		}
	}

	if now := r.versions(); now != versions {
		t.Errorf("the versions and approvals are\n%s\nwant\n%s", now, versions)
	}
	if now := liveDocumentToken(t, r.service, r.document); now.Document == token.Document {
		t.Error("the document has the token from before the return, and the guide says that an edit must read it again")
	}
}

func (r lostPlacesRig) textUpdates() (updates int) {
	r.Helper()
	if err := r.service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where content_changed`).Scan(&updates); err != nil {
		r.Fatal(err)
	}
	return updates
}

func (r lostPlacesRig) versions() string {
	r.Helper()
	var versions string
	if err := r.service.store.Pool.QueryRow(context.Background(), `
		select string_agg(v.artifact_id || ' ' || v.number || ' ' || md5(v.markdown) || coalesce(' ' || a.state || ' ' || a.actor::text, ''), E'\n' order by v.artifact_id, v.number)
		from artifact_versions v left join artifact_reviews a on a.artifact_id = v.artifact_id and a.version = v.number`).Scan(&versions); err != nil {
		r.Fatal(err)
	}
	return versions
}

func TestThreadsThatAreOverByTheReturnStayAsTheyAre(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	r.exec(`update comments set resolved = true where id = $1`, lostPlaceID("comment"))
	r.exec(`update comments set deleted_at = now() where id = $1`, lostPlaceID("moved"))
	r.exec(`update comments set suggestion = suggestion || '{"accepted": "2027-01-01T00:00:00Z"}' where id = $1`, lostPlaceID("suggestion"))
	r.exec(`update asks set state = 'answered', answer = '{"selected":[],"text":"Yes.","user":"alice","at":"2026-01-01T00:00:00Z"}' where id = $1`, lostPlaceID("ask"))
	before := r.anchors()

	if result := r.run("return"); result["whole_again"] != 1 || result["on_their_first_words"] != 1 || result["in_their_block"] != 0 || result["in_the_document"] != 0 || result["left"] != 0 || result["suggestions_that_stay"] != 0 {
		t.Errorf("the return gave back %v, want the two places of the open threads", result)
	}
	after := r.anchors()
	for _, name := range []string{"comment", "moved", "suggestion", "ask"} {
		if id := lostPlaceID(name); after[id] != before[id] {
			t.Errorf("the %s whose thread is over went from\n%s\nto\n%s", name, before[id], after[id])
		}
	}
	r.requireMarked(r.document, map[string]string{"cut": lostPlacesAfter["cut"], "elsewhere": lostPlacesAfter["elsewhere"]})
}

func TestAThreadOverAfterTheReturnIsNotTakenBack(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	r.run("return")
	r.rest(r.document)
	r.exec(`update comments set resolved = true where id = $1`, lostPlaceID("cut"))
	if result := r.run("take back"); result["left"] != 1 || result["whole_again"] != 0 || result["in_their_block"] != 2 {
		t.Errorf("taking back gave %v, want the resolved comment left", result)
	}
	if anchor := loadCommentAnchor(t, r.service, lostPlaceID("cut")); anchor.Quote != "second region opens" {
		t.Errorf("the resolved comment stands on %+v", anchor)
	}
}

func TestADocumentUnderEditGetsItsPlacesLater(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	before := r.anchors()
	r.exec(`update artifact_versions set created_at = now() where artifact_id = $1`, r.document)

	r.ask("return")
	if changed, err := r.service.SettleLostPlaces(t.Context()); changed != 0 || !errors.Is(err, ErrLostPlacesLater) {
		t.Fatalf("the return in a document edited now changed %d places and answered %v", changed, err)
	}
	if now := r.anchors(); !maps.Equal(now, before) {
		t.Error("the return changed a document that somebody edits")
	}
	r.rest(r.document)
	if changed, err := r.service.SettleLostPlaces(t.Context()); changed != 5 || err != nil {
		t.Fatalf("the return after the edit changed %d places and answered %v", changed, err)
	}
	r.requireMarked(r.document, lostPlacesAfter)
}

func TestADocumentWithUnsavedTextGetsItsPlacesLater(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	if _, err := joinedApplyOps(r.service, r.document, []model.EditOp{{Op: "insert", After: "A short day is a short day.", Markdown: "One more."}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatal(err)
	}
	r.exec(`delete from artifact_versions where artifact_id = $1 and number > 1`, r.document)
	r.ask("return")
	if changed, err := r.service.SettleLostPlaces(t.Context()); changed != 0 || !errors.Is(err, ErrLostPlacesLater) {
		t.Fatalf("the return in a document with unsaved text changed %d places and answered %v", changed, err)
	}
}

func TestTheReturnOfTheLostPlacesWaitsUntilOneBuildServes(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.exec(`insert into server_processes (instance, commit, signing_keys, schema_version, schema_creatable, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'the build before', $1, $2, $3, $4, now() + interval '1 hour')`,
		signingKeyFingerprints(t), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol)
	before := r.anchors()
	r.run("count")
	r.ask("return")
	if changed, err := r.service.SettleLostPlaces(t.Context()); changed != 0 || !errors.Is(err, ErrLostPlacesLater) {
		t.Fatalf("beside another build the return changed %d places and answered %v", changed, err)
	}
	if now := r.anchors(); !maps.Equal(now, before) {
		t.Error("beside another build the return changed anchors")
	}
	r.exec(`delete from server_processes`)
	r.run("return")
	r.requireMarked(r.document, lostPlacesAfter)
}

func TestAStoppedReturnGoesOnWhereItStopped(t *testing.T) {
	t.Parallel()
	service, first := newTestService(t)
	second := createIssueDocument(t, service.store, 2, "# Second")
	r := lostPlacesRig{T: t, service: service, document: first}
	seedServiceText(t, service, first, lostPlacesText)
	seedServiceText(t, service, second, strings.ReplaceAll(lostPlacesText, "region", "office"))
	r.losePlaces(first)
	r.anchor(second, "resolved", MarkComment, "second office opens")
	r.remark(second, "resolved", MarkComment, "")
	r.rest(second)
	if result := r.run("count"); result["documents"] != 2 || result["in_their_block"] != 3 {
		t.Fatalf("the count found %v, want two documents", result)
	}

	before := r.anchors()[lostPlaceID("resolved")]
	r.exec(`create function stop_return() returns trigger language plpgsql as $$ begin raise exception 'stopped'; end $$`)
	r.exec(`create trigger stop_return after update on lost_places for each row when (new.after is not null and new.id = '` + lostPlaceID("resolved") + `') execute function stop_return()`)
	r.ask("return")
	if _, err := service.SettleLostPlaces(t.Context()); !errors.Is(err, ErrLostPlacesLater) {
		t.Fatalf("the stopped return answered %v, want that it goes on later", err)
	}
	if step, _ := r.control(); step != "return" {
		t.Fatalf("the stopped return left the step %q", step)
	}
	r.requireMarked(first, lostPlacesAfter)
	r.requireMarked(second, map[string]string{})
	if now := r.anchors()[lostPlaceID("resolved")]; now != before {
		t.Errorf("the stopped return left the anchor %s, want %s", now, before)
	}

	r.exec(`drop trigger stop_return on lost_places`)
	if _, err := service.SettleLostPlaces(t.Context()); err != nil {
		t.Fatalf("the next start answered %v", err)
	}
	if step, result := r.control(); step != "returned" || result["in_their_block"] != 3 || result["documents"] != 2 || result["left"] != 0 {
		t.Errorf("after the stop and the next start: %s %v, want all places of both documents", step, result)
	}
	r.requireMarked(first, lostPlacesAfter)
	r.requireMarked(second, map[string]string{"resolved": "second office opens"})
}

func TestTheReturnStopsWhereItsStepIsSetBack(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	control := lostPlacesRow{step: "return", kinds: []int16{1, 2, 3, 4}, started: new(time.Now())}
	changed, err := r.service.moveLostPlaces(t.Context(), control, r.service.returnPlacesIn)
	if err != nil || changed != 0 {
		t.Errorf("with the step set back the return changed %d places and answered %v", changed, err)
	}
	if err := r.service.endLostPlaces(t.Context(), control); err != nil {
		t.Fatal(err)
	}
	if step, _ := r.control(); step != "counted" {
		t.Errorf("the stopped return recorded its end over the step: %q", step)
	}
}

func TestTheReturnWritesToADocumentOfAClosedIssue(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	closeTestIssue(t, r.service)
	if result := r.run("return"); !maps.Equal(result, lostPlacesCounts) {
		t.Errorf("the return in a closed issue's document gave back %v, want %v", result, lostPlacesCounts)
	}
}

func TestTheReturnWritesToADocumentOfAProject(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	r := lostPlacesRig{T: t, service: service, document: createProjectDocument(t, service.store, "# Project")}
	seedServiceText(t, service, r.document, lostPlacesText)
	r.losePlaces(r.document)
	r.run("count")
	if result := r.run("return"); !maps.Equal(result, lostPlacesCounts) {
		t.Errorf("the return in a project's document gave back %v, want %v", result, lostPlacesCounts)
	}
	r.requireMarked(r.document, lostPlacesAfter)
}

func TestARetiredDocumentLeavesTheList(t *testing.T) {
	t.Parallel()
	r := newLostPlacesRig(t)
	r.run("count")
	before := r.anchors()
	r.exec(`insert into artifact_retirements (artifact_id) values ($1)`, r.document)
	if result := r.run("return"); result["documents"] != 0 || result["left"] != 0 {
		t.Errorf("the return in a retired document gave back %v, want nothing, and nothing left", result)
	}
	if now := r.anchors(); !maps.Equal(now, before) {
		t.Error("the return changed anchors of a retired document")
	}
}

func TestAnOpenPageGetsTheReturnedMarksLive(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, lostPlacesText)
	r := lostPlacesRig{T: t, service: pair.taskA, document: pair.artifactID}
	r.losePlaces(pair.artifactID)
	r.run("count")
	pair.runRoomSync(t)
	page := connectBrowser(t, pair.serverB.URL, pair.artifactID, "carol")
	marked := func() (string, bool) {
		tree, err := treeOf(page.Doc)
		if err != nil {
			t.Fatal(err)
		}
		words := wordsByMark(tree)[lostPlaceID("comment")]
		return words, words == lostPlacesAfter["comment"]
	}
	if words, _ := marked(); words != "" {
		t.Fatalf("the page marks %q before the return", words)
	}
	r.run("return")
	testwait.Until(t, "the page on the other process to show the returned mark", marked)
}
