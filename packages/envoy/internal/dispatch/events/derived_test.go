package events

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDerivedEventSequencesAndOwnerRowsMatchTheRowsAppended(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, last_seq, default_assignee) values ('DV', 'Derived', 4, 'alice');
		insert into issues (key, project_key, number, title, created_by, rank, last_seq, updated_at)
		values ('DV-1', 'DV', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U', 7, now() - interval '1 day');
		insert into issues (key, project_key, number, title, created_by, rank, last_seq, updated_at)
		values ('DV-2', 'DV', 2, 'Future', '{"kind":"user","id":"alice"}', 'V', 0, now() + interval '1 day');
	`); err != nil {
		t.Fatalf("seed owners: %v", err)
	}
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by, last_seq)
		values ('DV', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}', 2)
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create unlinked artifact: %v", err)
	}
	var futureUpdatedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select updated_at from issues where key = 'DV-2'`).Scan(&futureUpdatedAt); err != nil {
		t.Fatalf("read the future issue: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	planned := []model.Event{
		model.PlanRecorded.New(model.Event{IssueKey: new("DV-1")}, alice, model.PlanRecordedEventPayload{}),
		model.ArtifactRenamed.New(model.Event{ArtifactID: new(artifactID)}, alice, model.ArtifactRenamedEventPayload{}),
		model.StepRecorded.New(model.Event{IssueKey: new("DV-1")}, alice, model.StepRecordedEventPayload{}),
		model.ProjectUpdated.New(model.Event{ProjectKey: new("DV")}, alice, model.ProjectUpdatedEventPayload{}),
		model.IssueDeployed.New(model.Event{IssueKey: new("DV-2")}, alice, model.IssueDeployedEventPayload{}),
		model.ArtifactRemoved.New(model.Event{ArtifactID: new(artifactID)}, alice, model.ArtifactRemovalEventPayload{}),
		model.HandoffRecorded.New(model.Event{IssueKey: new("DV-1")}, alice, model.HandoffRecordedEventPayload{}),
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	broker := NewBroker()
	appended := make([]model.Event, len(planned))
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for index, event := range planned {
			if err := broker.QueueAppend(b, event, func(written model.Event) { appended[index] = written }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append the batch: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	wantSeq := []int{8, 3, 9, 5, 1, 4, 10}
	for index, event := range appended {
		if event.Seq != wantSeq[index] {
			t.Errorf("event %d (%s) has seq %d, want %d: one past the owner's last_seq as the batch left it", index, event.Type, event.Seq, wantSeq[index])
		}
		if event.Project != "DV" {
			t.Errorf("event %d (%s) names project %q, want DV", index, event.Type, event.Project)
		}
		var id int64
		var seq int
		var createdAt time.Time
		if err := database.Pool.QueryRow(ctx, `select id, seq, created_at from events where type = $1`, event.Type).Scan(&id, &seq, &createdAt); err != nil {
			t.Fatalf("read event %s: %v", event.Type, err)
		}
		if id != event.ID || seq != event.Seq || !createdAt.Equal(event.CreatedAt) {
			t.Errorf("event %s appended as id %d seq %d at %s, stored as id %d seq %d at %s", event.Type, event.ID, event.Seq, event.CreatedAt, id, seq, createdAt)
		}
		if index > 0 && event.ID <= appended[index-1].ID {
			t.Errorf("event %d has id %d, not after the one queued before it (%d)", index, event.ID, appended[index-1].ID)
		}
	}
	var issueUpdatedAt time.Time
	if err := database.Pool.QueryRow(ctx, `select updated_at from issues where key = 'DV-1'`).Scan(&issueUpdatedAt); err != nil {
		t.Fatalf("read DV-1: %v", err)
	}
	lastSeqs := map[string]int{}
	for _, owner := range []struct{ name, query string }{
		{"DV-1", `select last_seq from issues where key = 'DV-1'`},
		{"DV-2", `select last_seq from issues where key = 'DV-2'`},
		{"artifact", `select last_seq from artifacts where id = '` + artifactID + `'`},
		{"project", `select last_seq from projects where key = 'DV'`},
	} {
		var lastSeq int
		if err := database.Pool.QueryRow(ctx, owner.query).Scan(&lastSeq); err != nil {
			t.Fatalf("read %s's last_seq: %v", owner.name, err)
		}
		lastSeqs[owner.name] = lastSeq
	}
	if lastSeqs["DV-1"] != 10 || lastSeqs["DV-2"] != 1 || lastSeqs["artifact"] != 4 || lastSeqs["project"] != 5 {
		t.Errorf("owners' last_seq = %v, want each at its last event's sequence (DV-1 10, DV-2 1, artifact 4, project 5)", lastSeqs)
	}
	if !issueUpdatedAt.Equal(appended[6].CreatedAt) {
		t.Errorf("DV-1 updated_at = %s, want its events' created_at %s, which is later than what it held", issueUpdatedAt, appended[6].CreatedAt)
	}
	var futureAfter time.Time
	if err := database.Pool.QueryRow(ctx, `select updated_at from issues where key = 'DV-2'`).Scan(&futureAfter); err != nil {
		t.Fatalf("read the future issue: %v", err)
	}
	if !futureAfter.Equal(futureUpdatedAt) {
		t.Errorf("DV-2 updated_at = %s, want the later %s it held, kept by greatest()", futureAfter, futureUpdatedAt)
	}
}

func TestDerivedAskOpenedPayloadEqualsTheEncodedPayloadWithItsEventID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('DA', 'Derived asks', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DA-1', 'DA', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed owners: %v", err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := model.Ask{
		ID: "6f9619ff-8b86-4d11-b42d-00c04fc964ff", IssueKey: new("DA-1"), Author: alice, Question: "Ship it?",
		Options: []model.AskOption{{Label: "Yes"}, {Label: "No"}}, Urgency: "med", State: "open", Kind: "question",
		CreatedAt: time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC),
	}
	opened := model.NewAskOpenedEventPayload(ask, model.ReferenceChanges{}, "")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	broker := NewBroker()
	unopened := opened.AskEventPayload
	unopened.ID = "6f9619ff-8b86-4d11-b42d-00c04fc964fe"
	var event, after, refreshed, refreshedUnopened model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := broker.QueueAppend(b, model.Event{IssueKey: new("DA-1"), Type: "ask.opened", Actor: alice, Payload: opened}, func(written model.Event) { event = written }); err != nil {
			return err
		}
		if err := broker.QueueAppend(b, model.PlanRecorded.New(model.Event{IssueKey: new("DA-1")}, alice, model.PlanRecordedEventPayload{}), func(written model.Event) { after = written }); err != nil {
			return err
		}
		if err := broker.QueueAppend(b, model.AskAnchorRefreshed.New(model.Event{IssueKey: new("DA-1")}, alice, opened.AskEventPayload), func(written model.Event) { refreshed = written }); err != nil {
			return err
		}
		return broker.QueueAppend(b, model.AskAnchorRefreshed.New(model.Event{IssueKey: new("DA-1")}, alice, unopened), func(written model.Event) { refreshedUnopened = written })
	}); err != nil {
		t.Fatalf("append the ask's event: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if after.ID <= event.ID {
		t.Fatalf("the event after has id %d, not after the ask's %d", after.ID, event.ID)
	}
	want := opened.AskEventPayload
	want.OpenedEventID = &event.ID
	encoded, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("encode the payload the old append stored: %v", err)
	}
	var equal bool
	var storedID int64
	if err := database.Pool.QueryRow(ctx, `
		select payload = $2::jsonb, (payload->>'opened_event_id')::bigint from events where id = $1
	`, event.ID, string(encoded)).Scan(&equal, &storedID); err != nil {
		t.Fatalf("read the stored payload: %v", err)
	}
	if storedID != event.ID {
		t.Errorf("stored opened_event_id = %d, want the event's id %d", storedID, event.ID)
	}
	if !equal {
		var stored string
		_ = database.Pool.QueryRow(ctx, `select payload::text from events where id = $1`, event.ID).Scan(&stored)
		t.Errorf("stored payload differs from the old encoding:\n stored %s\n want   %s", stored, encoded)
	}
	carried, ok := event.Payload.(model.AskOpenedEventPayload)
	if !ok || carried.OpenedEventID == nil || *carried.OpenedEventID != event.ID {
		t.Fatalf("the appended event carries payload %#v, want the ask's payload naming its own id %d", event.Payload, event.ID)
	}
	carriedJSON, err := json.Marshal(carried)
	if err != nil {
		t.Fatalf("encode the carried payload: %v", err)
	}
	if string(carriedJSON) != string(encoded) {
		t.Errorf("the appended event's payload encodes as\n %s\nwant\n %s", carriedJSON, encoded)
	}
	var refreshedStoredID string
	if err := database.Pool.QueryRow(ctx, `
		select coalesce(payload->'opened_event_id', 'null')::text from events where id = $1
	`, refreshed.ID).Scan(&refreshedStoredID); err != nil {
		t.Fatalf("read the stored ask.anchor_refreshed payload: %v", err)
	}
	if refreshedStoredID != fmt.Sprint(event.ID) {
		t.Errorf("stored ask.anchor_refreshed opened_event_id = %s, want the ask.opened event's id %d, not the id %d of the event appended between them",
			refreshedStoredID, event.ID, after.ID)
	}
	refreshedPayload, ok := refreshed.Payload.(model.AskEventPayload)
	if !ok || refreshedPayload.OpenedEventID == nil || *refreshedPayload.OpenedEventID != event.ID {
		t.Errorf("the appended ask.anchor_refreshed carries payload %#v, want the ask's payload naming its ask.opened event's id %d", refreshed.Payload, event.ID)
	}
	encodedUnopened, err := json.Marshal(unopened)
	if err != nil {
		t.Fatalf("encode the payload of the ask with no ask.opened event: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select payload = $2::jsonb from events where id = $1`, refreshedUnopened.ID, string(encodedUnopened)).Scan(&equal); err != nil {
		t.Fatalf("read the stored ask.anchor_refreshed payload of the ask with no ask.opened event: %v", err)
	}
	if carried, ok := refreshedUnopened.Payload.(model.AskEventPayload); !equal || !ok || carried.OpenedEventID != nil {
		t.Errorf("the ask.anchor_refreshed of an ask with no ask.opened event: stored as given %t, carries %#v; want its payload with no opened_event_id", equal, refreshedUnopened.Payload)
	}
}

func TestOwnerAppendsPreservePayloadsSequencesAndMetadata(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := seedEventOwners(t, database)
	if _, err := database.Pool.Exec(ctx, `
		update issues set last_seq = 7, updated_at = now() - interval '1 day';
		update issues set updated_at = now() + interval '1 day' where key = 'PP-2';
		update artifacts set last_seq = 7;
		update projects set last_seq = 7;
	`); err != nil {
		t.Fatalf("seed owner metadata: %v", err)
	}
	broker := NewBroker()
	for _, owner := range []struct {
		name, metadata string
		event          model.Event
	}{
		{"issue", `select last_seq, last_event_at_seq, last_event_at, updated_at from issues where key = 'PP-1'`, model.Event{IssueKey: new("PP-1")}},
		{"future issue", `select last_seq, last_event_at_seq, last_event_at, updated_at from issues where key = 'PP-2'`, model.Event{IssueKey: new("PP-2")}},
		{"artifact", `select last_seq from artifacts where id = '` + artifactID + `'`, model.Event{ArtifactID: new(artifactID)}},
		{"project", `select last_seq from projects where key = 'PP'`, model.Event{ProjectKey: new("PP")}},
	} {
		t.Run(owner.name, func(t *testing.T) {
			planned := make([]model.Event, 8)
			for index := range planned {
				event := owner.event
				event.Actor = model.Actor{Kind: "user", ID: "alice"}
				event.Type = "comment.anchor_refreshed"
				event.Payload = model.CommentEventPayload{
					Comment: model.Comment{
						ID: "00000000-0000-4000-8000-000000000001", Body: fmt.Sprintf("quote %d", index),
						Anchor: &model.Anchor{ArtifactID: artifactID, MarkID: "mark", Quote: "quote", Orphaned: true},
					},
					ArtifactName: "notes.md", ThreadLogins: []string{"alice", "bob"},
					ClearedBlockID: "old-block", OrphanedBefore: new(false),
				}
				if index%2 != 0 {
					event.Type = "ask.anchor_refreshed"
					event.Payload = model.AskEventPayload{
						Ask:          model.Ask{ID: "00000000-0000-4000-8000-000000000002", Question: fmt.Sprintf("Ship item %d?", index), OpenedEventID: new(int64(23))},
						ThreadLogins: []string{"bob"}, ScopeArtifactID: artifactID,
						ClearedBlockID: "ask-block", OrphanedBefore: new(true),
					}
				}
				planned[index] = event
			}
			planned[0].Type = "comment.created"
			planned[len(planned)-1].Type = "ask.asked_of"
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var previousUpdatedAt time.Time
			if owner.event.IssueKey != nil {
				if err := tx.QueryRow(ctx, `select updated_at from issues where key = $1`, owner.event.IssueKey).Scan(&previousUpdatedAt); err != nil {
					t.Fatalf("read previous updated_at: %v", err)
				}
			}
			written := make([]model.Event, 0, len(planned))
			collect := func(event model.Event) { written = append(written, event) }
			checkMetadata := func(row pgx.Row, newest model.Event, wantSeq int) error {
				var lastSeq, pairSeq int
				var pairAt, updatedAt time.Time
				if owner.event.IssueKey == nil {
					if err := row.Scan(&lastSeq); err != nil {
						return fmt.Errorf("read last_seq: %w", err)
					}
				} else {
					if err := row.Scan(&lastSeq, &pairSeq, &pairAt, &updatedAt); err != nil {
						return fmt.Errorf("read issue metadata: %w", err)
					}
					wantUpdatedAt := newest.CreatedAt
					if previousUpdatedAt.After(wantUpdatedAt) {
						wantUpdatedAt = previousUpdatedAt
					}
					if pairSeq != newest.Seq || !pairAt.Equal(newest.CreatedAt) || !updatedAt.Equal(wantUpdatedAt) {
						return fmt.Errorf("issue metadata = (%d, %s, %s), want (%d, %s, %s)", pairSeq, pairAt, updatedAt, newest.Seq, newest.CreatedAt, wantUpdatedAt)
					}
				}
				if lastSeq != wantSeq || lastSeq != newest.Seq {
					return fmt.Errorf("owner last_seq = %d, want %d", lastSeq, wantSeq)
				}
				return nil
			}
			const checkedIndex = 3
			if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
				if err := broker.QueueAppend(batch, planned[0], collect); err != nil {
					return err
				}
				appends := broker.OwnerAppends(batch)
				for index := 1; index < len(planned)-1; index++ {
					if err := appends.Queue(planned[index], collect); err != nil {
						return err
					}
					if index == checkedIndex {
						batch.Queue("read owner metadata between appends", owner.metadata).QueryRow(func(row pgx.Row) error {
							if len(written) != checkedIndex+1 {
								return fmt.Errorf("%d events returned before the metadata read, want %d", len(written), checkedIndex+1)
							}
							return checkMetadata(row, written[checkedIndex], 11)
						})
					}
				}
				return broker.QueueAppend(batch, planned[len(planned)-1], collect)
			}); err != nil {
				t.Fatalf("append: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit: %v", err)
			}
			if len(written) != len(planned) {
				t.Fatalf("returned %d events, want %d", len(written), len(planned))
			}
			rows, err := database.Pool.Query(ctx, `
				select id, seq, type, actor, payload, notify, created_at
				from events where id >= $1 and id <= $2 order by id
			`, written[0].ID, written[len(written)-1].ID)
			if err != nil {
				t.Fatalf("read events: %v", err)
			}
			defer rows.Close()
			index := 0
			for rows.Next() {
				if index >= len(planned) {
					t.Fatal("stored more events than were appended")
				}
				var id int64
				var seq int
				var eventType string
				var actor, payload []byte
				var notify bool
				var createdAt time.Time
				if err := rows.Scan(&id, &seq, &eventType, &actor, &payload, &notify, &createdAt); err != nil {
					t.Fatalf("scan event: %v", err)
				}
				event := written[index]
				wantNotify := index == 0 || index == len(planned)-1
				if id != event.ID || seq != index+8 || event.Seq != seq || event.Type != planned[index].Type ||
					eventType != planned[index].Type || notify != wantNotify || event.Notify != wantNotify ||
					event.Project != "PP" || !createdAt.Equal(event.CreatedAt) {
					t.Fatalf("event %d: stored id=%d seq=%d type=%s notify=%t at=%s, returned %+v", index, id, seq, eventType, notify, createdAt, event)
				}
				if index > 0 && event.ID <= written[index-1].ID {
					t.Fatalf("event %d id %d did not follow %d", index, event.ID, written[index-1].ID)
				}
				for _, value := range []struct {
					name   string
					stored []byte
					want   any
				}{
					{"actor", actor, planned[index].Actor},
					{"payload", payload, planned[index].Payload},
				} {
					encoded, err := json.Marshal(value.want)
					if err != nil {
						t.Fatalf("encode expected %s: %v", value.name, err)
					}
					var got, want any
					if err := json.Unmarshal(value.stored, &got); err != nil {
						t.Fatalf("decode stored %s: %v", value.name, err)
					}
					if err := json.Unmarshal(encoded, &want); err != nil {
						t.Fatalf("decode expected %s: %v", value.name, err)
					}
					if !reflect.DeepEqual(got, want) {
						t.Fatalf("event %d %s = %s, want %s", index, value.name, value.stored, encoded)
					}
				}
				if !reflect.DeepEqual(event.Payload, planned[index].Payload) {
					t.Fatalf("event %d returned payload %#v, want %#v", index, event.Payload, planned[index].Payload)
				}
				index++
			}
			if err := rows.Err(); err != nil {
				t.Fatalf("read events: %v", err)
			}
			if index != len(planned) {
				t.Fatalf("stored %d events, want %d", index, len(planned))
			}
			if err := checkMetadata(database.Pool.QueryRow(ctx, owner.metadata), written[len(written)-1], 15); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestOwnerAppendsKeepSpecializedPayloadsAtTheirInputPositions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	closedAt := time.Date(2026, 12, 20, 9, 8, 7, 123456000, time.UTC)
	if _, err := database.Pool.Exec(ctx, `update issues set rank = 'A', closed_at = $1 where key = 'PP-1'`, closedAt); err != nil {
		t.Fatalf("set rank and close stamp: %v", err)
	}
	broker := NewBroker()
	alice := model.Actor{Kind: "user", ID: "alice"}
	ask := model.NewAskOpenedEventPayload(model.Ask{
		ID: "00000000-0000-4000-8000-000000000001", IssueKey: new("PP-1"), Question: "Ship it?", Author: alice,
	}, model.ReferenceChanges{}, "")
	planned := []model.Event{
		{IssueKey: new("PP-1"), Type: "comment.anchor_refreshed", Actor: alice, Payload: model.CommentEventPayload{}},
		{IssueKey: new("PP-1"), Type: "ask.opened", Actor: alice, Payload: ask},
		{IssueKey: new("PP-1"), Type: "comment.anchor_refreshed", Actor: alice, Payload: model.CommentEventPayload{}},
		{IssueKey: new("PP-1"), Type: "issue.closed", Actor: alice, Payload: model.IssueEventPayload{Issue: model.Issue{Key: "PP-1"}}},
		{IssueKey: new("PP-1"), Type: "comment.anchor_refreshed", Actor: alice, Payload: model.CommentEventPayload{}},
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var written []model.Event
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		appends := broker.OwnerAppends(batch)
		for _, event := range planned {
			if err := appends.Queue(event, func(event model.Event) { written = append(written, event) }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append specialized events: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if len(written) != 5 {
		t.Fatalf("returned %d events, want five", len(written))
	}
	for index, event := range written {
		if event.Type != planned[index].Type || event.Seq != index+1 || (index > 0 && event.ID <= written[index-1].ID) {
			t.Fatalf("event %d = id %d seq %d type %s, want seq %d type %s in increasing id order", index, event.ID, event.Seq, event.Type, index+1, planned[index].Type)
		}
	}
	opened := written[1].Payload.(model.AskOpenedEventPayload)
	if opened.OpenedEventID == nil || *opened.OpenedEventID != written[1].ID {
		t.Fatalf("opened payload identity = %v, want %d", opened.OpenedEventID, written[1].ID)
	}
	closed := written[3].Payload.(model.IssueEventPayload)
	if closed.LastSeq != 4 || closed.RankRevision == nil || *closed.RankRevision != 1 ||
		closed.ClosedAt == nil || !closed.ClosedAt.Equal(closedAt) {
		t.Fatalf("closed payload = %+v, want last_seq 4 rank_revision 1 closed_at %s", closed, closedAt)
	}
	for _, event := range []model.Event{written[1], written[3]} {
		encoded, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode specialized payload: %v", err)
		}
		var equal bool
		if err := database.Pool.QueryRow(ctx, `select payload = $2::jsonb from events where id = $1`, event.ID, string(encoded)).Scan(&equal); err != nil {
			t.Fatalf("read specialized payload: %v", err)
		}
		if !equal {
			t.Fatalf("stored %s payload differs from the returned payload", event.Type)
		}
	}
}
