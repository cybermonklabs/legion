package textversions

// ask_scope_payload_test.go verifies the search history's reader and fill against scoped ask
// payloads: an ask.opened, ask.edited or ask.answered payload carrying scope_artifact_id decodes
// to the same version as the same payload without it (askVersion), and a fill over those events under
// a byte budget that splits the scoped payloads onto more batches than the unscoped ones writes the
// same rows to search_text_versions.

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestAnAskPayloadWithItsScopeGivesTheSameVersion(t *testing.T) {
	t.Parallel()
	const (
		askID   = "00000000-0000-4000-8000-0000000000a1"
		scopeID = "00000000-0000-4000-8000-0000000000d1"
	)
	issue := textversionstest.Issue
	alice := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	note := "Rotate before the freeze."
	openedAsk := model.Ask{
		ID: askID, IssueKey: &issue, Author: alice, Kind: "question", Question: "Rotate the keys now?",
		Options: []model.AskOption{{Label: "Now"}, {Label: "Later"}}, Urgency: "med", State: "open", CreatedAt: at,
	}
	editedAsk := openedAsk
	editedAsk.Question = "Rotate the signing keys now?"
	answeredAsk := editedAsk
	answeredAsk.State = "answered"
	answeredAsk.Answer = &model.AskAnswer{User: "alice", Selected: []string{"Now"}, Text: &note, At: at.Add(time.Minute)}

	buildEvents := func(scope string) []model.Event {
		return []model.Event{
			{IssueKey: &issue, Type: "ask.opened", Actor: alice, Payload: model.NewAskEventPayload(openedAsk, model.ReferenceChanges{}, scope)},
			{IssueKey: &issue, Type: "ask.edited", Actor: alice, Payload: model.NewAskEditEventPayload(
				editedAsk, model.NewAskEditPrevious(openedAsk), alice, model.ReferenceChanges{}, scope)},
			{IssueKey: &issue, Type: "ask.answered", Actor: alice, Payload: model.AskAnsweredEventPayload{
				AskEventPayload: model.NewAskEventPayload(answeredAsk, model.ReferenceChanges{}, scope),
			}},
		}
	}

	t.Run("each ask rule decodes a scoped and an unscoped payload to one version", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		scoped, unscoped := buildEvents(scopeID), buildEvents("")
		for index := range scoped {
			eventType := scoped[index].Type
			withRaw, err := json.Marshal(scoped[index].Payload)
			if err != nil {
				t.Fatalf("encode scoped %s: %v", eventType, err)
			}
			withoutRaw, err := json.Marshal(unscoped[index].Payload)
			if err != nil {
				t.Fatalf("encode unscoped %s: %v", eventType, err)
			}
			makeEvent := func(payload json.RawMessage) event {
				return event{
					ID: int64(index + 1), Type: eventType, IssueKey: &issue, Project: textversionstest.Project,
					Seq: int32(index + 1), CreatedAt: at, Payload: payload,
					AskBody: askBodyOfPayload(t, database, eventType, payload),
				}
			}
			withVersion, withStarted, err := versionOf(makeEvent(withRaw))
			if err != nil || !withStarted {
				t.Fatalf("versionOf scoped %s = started %v, err %v; want a version", eventType, withStarted, err)
			}
			withoutVersion, withoutStarted, err := versionOf(makeEvent(withoutRaw))
			if err != nil || !withoutStarted {
				t.Fatalf("versionOf unscoped %s = started %v, err %v; want a version", eventType, withoutStarted, err)
			}
			if !reflect.DeepEqual(withVersion, withoutVersion) {
				t.Errorf("%s versions differ:\nwith scope:    %+v\nwithout scope: %+v", eventType, withVersion, withoutVersion)
			}
		}
	})

	t.Run("a fill whose byte budget splits scoped payloads writes the same versions", func(t *testing.T) {
		t.Parallel()
		unscopedDB, scopedDB := storetest.Open(t), storetest.Open(t)
		textversionstest.SeedIssue(t, unscopedDB)
		textversionstest.SeedIssue(t, scopedDB)
		unscopedIDs := textversionstest.CommitEvents(t, unscopedDB, events.NewBroker(), buildEvents("")...)
		scopedIDs := textversionstest.CommitEvents(t, scopedDB, events.NewBroker(), buildEvents(scopeID)...)
		if !slices.Equal(unscopedIDs, scopedIDs) {
			t.Fatalf("event ids differ between the two fresh databases: unscoped %v, scoped %v", unscopedIDs, scopedIDs)
		}
		// Pick the byte budget from what Postgres actually measures (octet_length(e.payload::text),
		// fill.go): the exact sum of the first two unscoped payloads, so the unscoped fill batches
		// events 1 and 2 together (two batches) while the scoped payloads, each ~60 bytes longer,
		// exceed the budget on event 2 and split into three batches.
		var budget int64
		if err := unscopedDB.Pool.QueryRow(t.Context(), `
			select sum(octet_length(payload::text)) from events where id = any($1)
		`, unscopedIDs[:2]).Scan(&budget); err != nil {
			t.Fatalf("measure the first two unscoped payloads: %v", err)
		}
		runFill := func(database *store.Store) ([]logLine, []storedVersionRow) {
			var logs logtest.Buffer
			fill := testFiller(database, events.NewHorizon(database.Pool), &logs)
			fill.maxBytes = budget
			if err := fill.toHorizon(t.Context()); err != nil {
				t.Fatalf("fill under byte budget %d: %v", budget, err)
			}
			return batchLines(t, &logs), readStoredVersionRows(t, database)
		}
		unscopedBatches, unscopedRows := runFill(unscopedDB)
		scopedBatches, scopedRows := runFill(scopedDB)
		if len(scopedBatches) <= len(unscopedBatches) {
			t.Fatalf("the byte budget %d did not split the scoped payloads onto more batches: unscoped %d (%+v), scoped %d (%+v)",
				budget, len(unscopedBatches), unscopedBatches, len(scopedBatches), scopedBatches)
		}
		if len(scopedRows) != 3 {
			t.Fatalf("scoped fill wrote %d versions, want 3 (opened, edited, answered)", len(scopedRows))
		}
		if !reflect.DeepEqual(scopedRows, unscopedRows) {
			t.Fatalf("versions written differ:\nscoped:   %+v\nunscoped: %+v", scopedRows, unscopedRows)
		}
	})
}

// storedVersionRow is one row of search_text_versions without started_at, which is each database's
// own commit clock.
type storedVersionRow struct {
	Kind, ID, ProjectKey, Body, BodyFrom, Search string
	IssueKey, SpecArtifactID                     *string
	SpecVersion                                  *int32
	EventID                                      int64
	EventSeq                                     int32
}

func readStoredVersionRows(t *testing.T, database *store.Store) []storedVersionRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind, id, issue_key, project_key, event_id, event_seq, body, body_from,
		       spec_artifact_id::text, spec_version, search::text
		from search_text_versions
		order by event_id, kind, id
	`)
	if err != nil {
		t.Fatalf("read search_text_versions: %v", err)
	}
	defer rows.Close()
	var out []storedVersionRow
	for rows.Next() {
		var row storedVersionRow
		if err := rows.Scan(&row.Kind, &row.ID, &row.IssueKey, &row.ProjectKey, &row.EventID, &row.EventSeq,
			&row.Body, &row.BodyFrom, &row.SpecArtifactID, &row.SpecVersion, &row.Search); err != nil {
			t.Fatalf("scan search_text_versions: %v", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read search_text_versions: %v", err)
	}
	return out
}
