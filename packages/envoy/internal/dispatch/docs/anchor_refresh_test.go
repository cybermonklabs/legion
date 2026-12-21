package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// ownerLockedTrips is how many round trips the first connection to take an event owner's row lock
// since mark (a `for no key update` read of the issue, artifact or project row, which an event
// append's write phase takes (events.lockEventOwner), or the document's owner row a version
// write locks first) made from that lock statement to its transaction's commit, both included,
// and whether it was seen to commit. Every writer of an event of that owner waits for that row
// lock until the transaction ends.
func (t *statementTracer) ownerLockedTrips(since int) (int, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var holder *pgx.Conn
	trips := 0
	for _, trip := range t.trips[since:] {
		if holder == nil {
			for _, statement := range trip.statements {
				if strings.Contains(strings.ToLower(statement.sql), "for no key update") {
					holder = trip.conn
					break
				}
			}
			if holder == nil {
				continue
			}
		}
		if trip.conn != holder {
			continue
		}
		trips++
		for _, statement := range trip.statements {
			if strings.EqualFold(strings.TrimSpace(statement.sql), "commit") {
				return trips, true
			}
		}
	}
	return trips, false
}

// anchorRefreshMarks is how many open anchors each document of the test carries: one ask and the
// rest comments.
const anchorRefreshMarks = 20

// anchoredRow is one open ask or comment anchored on a mark of the test's document.
type anchoredRow struct {
	id, quote string
	ask       bool
}

func (row anchoredRow) table() string {
	if row.ask {
		return "asks"
	}
	return "comments"
}

func (row anchoredRow) eventType() string {
	if row.ask {
		return "ask.anchor_refreshed"
	}
	return "comment.anchor_refreshed"
}

// versionAnchorRefreshTrips writes a named version of a fresh document carrying anchorRefreshMarks
// open anchors, the first changed of which have stored quotes that no longer match their marks, and
// returns how many round trips the version's transaction made holding its owner's row lock.
// It requires what the version leaves to be what it is today: every anchor's row carries its mark's
// quote, and each changed anchor, and no other, has one refresh event of its kind, whose payload
// names that quote, at the next sequences of the issue's events.
func versionAnchorRefreshTrips(t *testing.T, changed int) int {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	tracer := &statementTracer{}
	traced := storetest.TracedStore(t, database, tracer)
	artifactID := createDocument(t, traced, "# First")
	service, _ := newTestServiceInstance(t, traced)
	alice := model.Actor{Kind: "user", ID: "alice"}

	rows := make([]anchoredRow, anchorRefreshMarks)
	var text strings.Builder
	for index := range rows {
		rows[index] = anchoredRow{
			id:    fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1),
			quote: fmt.Sprintf("quote%02d", index),
			ask:   index == 0,
		}
		fmt.Fprintf(&text, "Paragraph %s here.\n\n", rows[index].quote)
	}
	seedServiceText(t, service, artifactID, text.String())
	for _, row := range rows {
		kind := MarkComment
		if row.ask {
			kind = MarkAsk
		}
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: kind, ID: row.id, By: alice}, row.quote, nil); err != nil {
			t.Fatalf("mark %q: %v", row.quote, err)
		}
	}

	tx, err := traced.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the anchored rows: %v", err)
	}
	defer tx.Rollback(ctx)
	for index, row := range rows {
		stored := model.Anchor{ArtifactID: artifactID, MarkID: row.id, Version: 1, Quote: row.quote}
		if index < changed {
			stored.Quote = "stale " + row.quote
		}
		anchor, err := json.Marshal(stored)
		if err != nil {
			t.Fatalf("encode the anchor of %q: %v", row.quote, err)
		}
		if row.ask {
			if _, err := tx.Exec(ctx, `
				insert into asks (id, issue_key, author, question, anchor)
				values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored ask', $2)
			`, row.id, anchor); err != nil {
				t.Fatalf("create the anchored ask: %v", err)
			}
			if _, err := service.events.Append(ctx, tx, model.Event{
				IssueKey: new("DOC-1"),
				Type:     "ask.opened",
				Actor:    alice,
				Payload:  model.NewAskEventPayload(model.Ask{ID: row.id}, model.ReferenceChanges{}, ""),
			}); err != nil {
				t.Fatalf("record the anchored ask's opened event: %v", err)
			}
			continue
		}
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, anchor)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
		`, row.id, anchor); err != nil {
			t.Fatalf("create the anchored comment on %q: %v", row.quote, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the anchored rows: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	var lastEvent, lastSeq int64
	if err := traced.Pool.QueryRow(ctx, `
		select coalesce(max(id), 0), coalesce(max(seq), 0) from events where issue_key = 'DOC-1'
	`).Scan(&lastEvent, &lastSeq); err != nil {
		t.Fatalf("read the issue's last event: %v", err)
	}

	since := tracer.mark()
	if _, err := namedVersion(t, service, artifactID, "Anchors", alice); err != nil {
		t.Fatalf("write the named version: %v", err)
	}
	trips, committed := tracer.ownerLockedTrips(since)
	if !committed {
		t.Fatalf("the version's transaction was not seen taking its owner's row lock and committing (%d round trips seen), so nothing here counts what it says", trips)
	}

	for _, row := range rows {
		var encoded []byte
		if err := traced.Pool.QueryRow(ctx, fmt.Sprintf(`select anchor from %s where id = $1`, row.table()), row.id).Scan(&encoded); err != nil {
			t.Fatalf("read the anchor of %q: %v", row.quote, err)
		}
		var anchor model.Anchor
		if err := json.Unmarshal(encoded, &anchor); err != nil {
			t.Fatalf("decode the anchor of %q: %v", row.quote, err)
		}
		if anchor.Quote != row.quote || anchor.Orphaned {
			t.Errorf("the anchor of %s %s after the version quotes %q (orphaned %t), want its mark's %q", row.table(), row.id, anchor.Quote, anchor.Orphaned, row.quote)
		}
	}

	events, err := traced.Pool.Query(ctx, `
		select seq, type, payload from events where issue_key = 'DOC-1' and id > $1 order by seq
	`, lastEvent)
	if err != nil {
		t.Fatalf("read the version's events: %v", err)
	}
	defer events.Close()
	byID := make(map[string]anchoredRow, len(rows))
	for _, row := range rows {
		byID[row.id] = row
	}
	refreshed := make(map[string]int)
	wantSeq := lastSeq
	for events.Next() {
		var seq int64
		var eventType string
		var payload []byte
		if err := events.Scan(&seq, &eventType, &payload); err != nil {
			t.Fatalf("scan the version's events: %v", err)
		}
		wantSeq++
		if seq != wantSeq {
			t.Errorf("the issue's event %q has sequence %d, want %d: the version's events are not contiguous", eventType, seq, wantSeq)
			wantSeq = seq
		}
		if !strings.HasSuffix(eventType, ".anchor_refreshed") {
			continue
		}
		var body struct {
			ID     string        `json:"id"`
			Anchor *model.Anchor `json:"anchor"`
		}
		if err := json.Unmarshal(payload, &body); err != nil {
			t.Fatalf("decode the %s event's payload: %v", eventType, err)
		}
		row, known := byID[body.ID]
		switch {
		case !known:
			t.Errorf("a %s event names %q, none of the document's anchored rows", eventType, body.ID)
			continue
		case eventType != row.eventType():
			t.Errorf("the refresh of %s %s is a %s event, want %s", row.table(), row.id, eventType, row.eventType())
		case body.Anchor == nil || body.Anchor.Quote != row.quote || body.Anchor.Orphaned:
			t.Errorf("the %s event of %s carries anchor %+v, want its mark's quote %q", eventType, row.id, body.Anchor, row.quote)
		}
		refreshed[body.ID]++
	}
	if err := events.Err(); err != nil {
		t.Fatalf("read the version's events: %v", err)
	}
	for index, row := range rows {
		want := 0
		if index < changed {
			want = 1
		}
		if refreshed[row.id] != want {
			t.Errorf("the version appended %d refresh events for %s %s (quote %q), want %d", refreshed[row.id], row.table(), row.id, row.quote, want)
		}
	}
	return trips
}

// A version write refreshes every open anchor of its document against the version's tree, and
// each anchor whose quote changed is written back with an event of its own, all while the
// transaction holds its owner's row lock, which every event writer of that issue waits for
// (events/broker.go). One after another, each changed anchor costs an update, a reload of its row
// and an event append: about seven round trips under that lock for each. Written together, one
// update per table and one batch of events, the round trips the lock is held for do not grow with
// the number of anchors that changed: two changed anchors, the ask and a comment, so both tables
// are written, cost what twenty do. And what the version leaves - the rows, the events, their
// order among the issue's events - is what it was.
func TestAVersionWritesChangedAnchorsInRoundTripsThatDoNotGrowWithTheirCount(t *testing.T) {
	t.Parallel()
	two := versionAnchorRefreshTrips(t, 2)
	all := versionAnchorRefreshTrips(t, anchorRefreshMarks)
	t.Logf("a version holding its owner's row lock: %d round trips with 2 changed anchors, %d with %d", two, all, anchorRefreshMarks)
	if all > two {
		t.Errorf("a version with %d changed anchors made %d round trips holding its owner's row lock, against %d with two changed anchors: want no more",
			anchorRefreshMarks, all, two)
	}
}

// A refresh hands a moved anchor back only for a row its caller registered to give the event of
// (PendingAnchor.OwnEvent), and its step appends the event that caller gives in that row's place
// among its events. A stored row's event the refresh builds itself, from the row it reads by id,
// and hands nothing back; the registered row is handed back once, and once its event is given
// nothing more is owed. A commit whose refresh no caller gave its event fails, and leaves the
// rows and the events as they were.
func TestARefreshHandsBackOnlyARowWhoseCallerGivesItsEvent(t *testing.T) {
	t.Parallel()
	const storedID, registeredID = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"
	quotes := map[string]string{storedID: "storedq", registeredID: "registeredq"}
	for _, given := range []bool{true, false} {
		t.Run(fmt.Sprintf("given %t", given), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			service, _ := newTestServiceInstance(t, database)
			alice := model.Actor{Kind: "user", ID: "alice"}
			seedServiceText(t, service, artifactID, "Paragraph storedq here.\n\nParagraph registeredq here.\n")
			// Both marks go in before either row: a mark's own refresh would otherwise set the
			// stored row's quote right before the version is written.
			for _, id := range []string{storedID, registeredID} {
				if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: id, By: alice}, quotes[id], nil); err != nil {
					t.Fatalf("mark %q: %v", quotes[id], err)
				}
			}
			stale := map[string]model.Anchor{}
			for _, id := range []string{storedID, registeredID} {
				stale[id] = model.Anchor{ArtifactID: artifactID, MarkID: id, Version: 1, Quote: "stale " + quotes[id]}
				anchor, err := json.Marshal(stale[id])
				if err != nil {
					t.Fatalf("encode the anchor of %s: %v", id, err)
				}
				// One statement each, so the stored row is the older and the refresh meets it first.
				if _, err := database.Pool.Exec(ctx, `
					insert into comments (id, issue_key, author, body, anchor)
					values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
				`, id, anchor); err != nil {
					t.Fatalf("create the anchored comment %s: %v", id, err)
				}
			}
			waitForLandedAppends(t, service, artifactID)
			var lastEvent int64
			if err := database.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events where issue_key = 'DOC-1'`).Scan(&lastEvent); err != nil {
				t.Fatalf("read the issue's last event: %v", err)
			}

			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the version: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			ledger.RegisterPendingAnchor(PendingAnchor{ID: registeredID, Kind: MarkComment, Anchor: stale[registeredID], Open: true, OwnEvent: true})
			if _, err := service.NamedVersion(joined, artifactID, "Anchors", alice); err != nil {
				t.Fatalf("write the named version: %v", err)
			}
			if owed := ledger.AnchorRefreshes(storedID); len(owed) != 0 {
				t.Fatalf("the refresh handed the stored row back %d times, want none: the refresh builds its event itself", len(owed))
			}
			owed := ledger.AnchorRefreshes(registeredID)
			if len(owed) != 1 || owed[0].Anchor.Quote != quotes[registeredID] || owed[0].Anchor.Orphaned {
				t.Fatalf("the refresh handed the registered row back as %+v, want once, at its mark's quote %q", owed, quotes[registeredID])
			}

			if !given {
				if err := ledger.Commit(ctx); err == nil || !strings.Contains(err.Error(), "given no event") {
					t.Fatalf("the commit of a refresh no caller gave its event answered %v, want its fault", err)
				}
				var refreshes int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from events where issue_key = 'DOC-1' and id > $1 and type like '%.anchor_refreshed'
				`, lastEvent).Scan(&refreshes); err != nil {
					t.Fatalf("count the refresh events: %v", err)
				}
				var quote string
				if err := database.Pool.QueryRow(ctx, `select anchor->>'quote' from comments where id = $1`, registeredID).Scan(&quote); err != nil {
					t.Fatalf("read the registered row's anchor: %v", err)
				}
				if refreshes != 0 || quote != stale[registeredID].Quote {
					t.Fatalf("the failed commit left %d refresh events and the registered row quoting %q, want none and %q", refreshes, quote, stale[registeredID].Quote)
				}
				return
			}

			const callers = "the caller's own"
			owed[0].Give(model.Event{
				IssueKey: new("DOC-1"), Type: "comment.anchor_refreshed", Actor: alice,
				Payload: model.CommentEventPayload{
					Comment:      model.Comment{ID: registeredID, IssueKey: new("DOC-1"), Author: alice, Body: "Anchored comment", Anchor: &owed[0].Anchor},
					ArtifactName: callers,
				},
			})
			if again := ledger.AnchorRefreshes(registeredID); len(again) != 0 {
				t.Fatalf("the registered row's refresh is still owed %d times once its event was given, want none", len(again))
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit the version: %v", err)
			}
			rows, err := database.Pool.Query(ctx, `
				select payload->>'id', payload->>'artifact_name', payload->'anchor'->>'quote'
				from events where issue_key = 'DOC-1' and id > $1 and type = 'comment.anchor_refreshed' order by seq
			`, lastEvent)
			if err != nil {
				t.Fatalf("read the refresh events: %v", err)
			}
			defer rows.Close()
			type refresh struct{ id, artifactName, quote string }
			var appended []refresh
			for rows.Next() {
				var each refresh
				if err := rows.Scan(&each.id, &each.artifactName, &each.quote); err != nil {
					t.Fatalf("scan a refresh event: %v", err)
				}
				appended = append(appended, each)
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read the refresh events: %v", err)
			}
			if len(appended) != 2 ||
				appended[0].id != storedID || appended[0].quote != quotes[storedID] || appended[0].artifactName == callers ||
				appended[1].id != registeredID || appended[1].quote != quotes[registeredID] || appended[1].artifactName != callers {
				t.Fatalf("the version appended the refresh events %+v, want the stored row's own, then the registered row's as its caller gave it", appended)
			}
		})
	}
}
