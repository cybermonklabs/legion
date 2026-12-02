package docs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestARestoredOpenBlockAskOpensWithNoForced: when a settlement retracts an open block ask whose
// block left its document and later restores it when the block returns, the restored ask.opened
// event carries restored: true and no forced field (and the initial ask.opened carries no forced
// either).
func TestARestoredOpenBlockAskOpensWithNoForced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour

	const block = ":::ask{#returning-open urgency=\"med\" multiple=\"false\"}\nWill the restored open ask carry forced?\n:::\n"
	seedServiceText(t, service, artifactID, "Context.\n\n"+block)
	settleCurrentGeneration(t, service, artifactID)
	ask := blockAskOn(t, service, artifactID, "returning-open")
	if ask.State != "open" {
		t.Fatalf("seeded block ask state = %q, want open", ask.State)
	}

	alice := model.Actor{Kind: "user", ID: "alice@example.com"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, WithoutAskBlocks)
	settleCurrentGeneration(t, service, artifactID)
	if retracted := blockAskOn(t, service, artifactID, "returning-open"); !settlementRetracted(retracted) {
		t.Fatalf("ask after block deletion = %q %+v, want settlement retraction", retracted.State, retracted.Resolution)
	}

	editAsConnectedPeer(t, service, artifactID, 2, alice, appendBlocks(t, block))
	settleCurrentGeneration(t, service, artifactID)
	if restored := blockAskOn(t, service, artifactID, "returning-open"); restored.State != "open" {
		t.Fatalf("ask after block return = %q, want open", restored.State)
	}

	rows, err := service.store.Pool.Query(ctx, `
		select id, payload
		  from events
		 where type = 'ask.opened' and payload->>'id' = $1
		 order by id
	`, ask.ID)
	if err != nil {
		t.Fatalf("read ask.opened events: %v", err)
	}
	defer rows.Close()
	type opening struct {
		id       int64
		restored bool
		forced   bool
	}
	var openings []opening
	for rows.Next() {
		var id int64
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatalf("scan ask.opened: %v", err)
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			t.Fatalf("decode ask.opened %d keys: %v", id, err)
		}
		var parsed model.AskEventPayload
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatalf("decode ask.opened %d: %v", id, err)
		}
		_, hasForced := fields["forced"]
		openings = append(openings, opening{id: id, restored: parsed.Restored, forced: hasForced})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate ask.opened events: %v", err)
	}
	if len(openings) != 2 {
		t.Fatalf("ask.opened count = %d (%+v), want 2 (initial and restored)", len(openings), openings)
	}
	if openings[0].restored || openings[0].forced {
		t.Fatalf("initial ask.opened = %+v, want restored=false forced=false", openings[0])
	}
	if !openings[1].restored || openings[1].forced {
		t.Fatalf("restored ask.opened = %+v, want restored=true forced=false", openings[1])
	}
}

// TestTheDocumentReadersOfAnAskOpeningIgnoreForced: the three document readers of ask.opened —
// copied_asks.go (copiedAskHistoryQuery / askHistories), decided_wording.go (RestoreDecidedWordings),
// and service.go (referenceSource) — give identical results for an ask.opened carrying forced and
// the same opening without forced.
func TestTheDocumentReadersOfAnAskOpeningIgnoreForced(t *testing.T) {
	t.Parallel()
	forcedPayload := &model.ForcedAsk{Past: []model.ForcedMatch{
		{Kind: "ask", Ref: "dispatch://DOC-1/ask/11111111-1111-1111-1111-111111111111"},
		{Kind: "decision", Ref: "dispatch://DOC-1/artifact/decisions-md@v1", Heading: "Ship day", Occurrence: 0},
	}}
	encodedForced, err := json.Marshal(forcedPayload)
	if err != nil {
		t.Fatalf("encode forced: %v", err)
	}

	t.Run("copiedAskHistoryQuery", func(t *testing.T) {
		ctx := context.Background()
		service, original := newTestService(t)
		service.settle = time.Hour
		const twoBlocks = "Context\n\n" +
			":::ask{#plain urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n\n" +
			":::ask{#forced urgency=\"med\" multiple=\"false\"}\nShip on Monday?\n\n- Yes: Monday.\n- No: Later.\n:::\n"
		seedServiceText(t, service, original, twoBlocks)
		settleCurrentGeneration(t, service, original)
		plainAsk := blockAskOn(t, service, original, "plain")
		forcedAsk := blockAskOn(t, service, original, "forced")

		if _, err := service.store.Pool.Exec(ctx, `
			update events
			   set payload = jsonb_set(payload, '{forced}', $2::jsonb)
			 where type = 'ask.opened' and payload->>'id' = $1
		`, forcedAsk.ID, encodedForced); err != nil {
			t.Fatalf("stamp forced onto ask.opened: %v", err)
		}

		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin read: %v", err)
		}
		defer tx.Rollback(ctx)
		histories, err := askHistories(ctx, tx, []string{plainAsk.ID, forcedAsk.ID})
		if err != nil {
			t.Fatalf("askHistories: %v", err)
		}
		plainH, forcedH := histories[plainAsk.ID], histories[forcedAsk.ID]
		if len(plainH.wordings) == 0 || len(forcedH.wordings) != len(plainH.wordings) {
			t.Fatalf("wordings count plain=%d forced=%d, want equal and non-zero", len(plainH.wordings), len(forcedH.wordings))
		}
		for i := range plainH.wordings {
			if !reflect.DeepEqual(forcedH.wordings[i].content, plainH.wordings[i].content) {
				t.Fatalf("wording[%d] forced=%+v, want plain=%+v", i, forcedH.wordings[i].content, plainH.wordings[i].content)
			}
		}
	})

	t.Run("decided_wording", func(t *testing.T) {
		ctx := context.Background()
		runCase := func(withForced bool) model.Ask {
			service, original := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, original, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, original)
			source := blockAskOn(t, service, original, "ship")
			if withForced {
				if _, err := service.store.Pool.Exec(ctx, `
					update events
					   set payload = jsonb_set(payload, '{forced}', $2::jsonb)
					 where type = 'ask.opened' and payload->>'id' = $1
				`, source.ID, encodedForced); err != nil {
					t.Fatalf("stamp forced onto ask.opened: %v", err)
				}
			}
			answer, _ := decidedShip("answered")
			if err := closeSource(ctx, service, original, "ship", source, answer, nil); err != nil {
				t.Fatal(err)
			}
			rewordAsAnEarlierRelease(t, service, original, blockAskOn(t, service, original, "ship"))
			restored, _, err := service.RestoreDecidedWordings(ctx)
			if err != nil {
				t.Fatalf("RestoreDecidedWordings(forced=%v): %v", withForced, err)
			}
			if restored != 1 {
				t.Fatalf("RestoreDecidedWordings(forced=%v) restored %d asks, want 1", withForced, restored)
			}
			return blockAskOn(t, service, original, "ship")
		}
		plain := runCase(false)
		forced := runCase(true)
		if forced.Question != plain.Question || forced.Multiple != plain.Multiple ||
			forced.Urgency != plain.Urgency || !reflect.DeepEqual(forced.Options, plain.Options) {
			t.Fatalf("restored decided wording forced=(%q %+v %v %q), want plain=(%q %+v %v %q)",
				forced.Question, forced.Options, forced.Multiple, forced.Urgency,
				plain.Question, plain.Options, plain.Multiple, plain.Urgency)
		}
	})

	t.Run("referenceSource", func(t *testing.T) {
		askID := uuid.NewString()
		artifactID := uuid.NewString()
		plainPayload := model.NewAskEventPayload(model.Ask{ID: askID, Question: "Ship?"}, model.ReferenceChanges{})
		forcedEventPayload := plainPayload
		forcedEventPayload.Forced = forcedPayload
		notMadePayload := plainPayload
		notMadePayload.Forced = &model.ForcedAsk{Past: []model.ForcedMatch{}, NotMade: true}

		pKind, pID, pOK := referenceSource(model.Event{Type: "ask.opened", Payload: plainPayload}, artifactID)
		if !pOK || pKind != "ask" || pID != askID {
			t.Fatalf("ordinary referenceSource = (%q, %q, %v), want (ask, %q, true)", pKind, pID, pOK, askID)
		}
		for name, payload := range map[string]model.AskEventPayload{
			"forced past":     forcedEventPayload,
			"forced not made": notMadePayload,
		} {
			kind, id, ok := referenceSource(model.Event{Type: "ask.opened", Payload: payload}, artifactID)
			if kind != pKind || id != pID || ok != pOK {
				t.Fatalf("%s referenceSource = (%q, %q, %v), want (%q, %q, %v)", name, kind, id, ok, pKind, pID, pOK)
			}
		}
	})
}

// TestCatchUpBuildsTheSameNodeFromAForcedOpening: DecisionStep's catch-up decodes an unstated
// ask.opened carrying forced into the same node answer state as the same opening without forced.
func TestCatchUpBuildsTheSameNodeFromAForcedOpening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)

	ordinaryAsk, ordinaryIssue := seedCatchUpAsk(t, database, "CUP")
	forcedAsk, forcedIssue := seedCatchUpAsk(t, database, "CUF")

	retractAsThisBuild(t, database, ordinaryIssue, ordinaryAsk)
	retractAsThisBuild(t, database, forcedIssue, forcedAsk)

	reopen := func(issue, askID string, forced *model.ForcedAsk) int64 {
		return asThePreviousBuild(t, database, issue, func(ctx context.Context, tx pgx.Tx) (model.Event, error) {
			if _, err := tx.Exec(ctx, `update asks set state = 'open', answer = null, resolution = null where id = $1::uuid`, askID); err != nil {
				return model.Event{}, err
			}
			row, err := ScanAsk(tx.QueryRow(ctx, `select `+AskColumns+` from asks a where a.id = $1::uuid`, askID))
			if err != nil {
				return model.Event{}, err
			}
			payload := model.NewAskEventPayload(row, model.ReferenceChanges{})
			payload.Forced = forced
			return model.Event{Type: "ask.opened", Actor: catchUpAlice, Payload: payload}, nil
		})
	}

	ordinaryEvent := reopen(ordinaryIssue, ordinaryAsk, nil)
	forcedEvent := reopen(forcedIssue, forcedAsk, &model.ForcedAsk{Past: []model.ForcedMatch{
		{Kind: "ask", Ref: "dispatch://" + ordinaryIssue + "/ask/" + ordinaryAsk},
		{Kind: "decision", Ref: "dispatch://" + forcedIssue + "/artifact/decisions-md@v1", Heading: "Ship", Occurrence: 0},
	}})

	step := NewDecisionStep(database, catchUpCommit, nil)
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("DecisionStep.Tick: %v", err)
	}

	ordinaryState, ordinarySource := newestAnswerState(t, database, ordinaryAsk)
	forcedState, forcedSource := newestAnswerState(t, database, forcedAsk)
	if ordinaryState != asks.StateOpen || ordinarySource != ordinaryEvent {
		t.Fatalf("ordinary ask node answer_state = (%q, event %d), want (%q, event %d)", ordinaryState, ordinarySource, asks.StateOpen, ordinaryEvent)
	}
	if forcedState != ordinaryState || forcedSource != forcedEvent {
		t.Fatalf("forced ask node answer_state = (%q, event %d), want (%q, event %d)", forcedState, forcedSource, ordinaryState, forcedEvent)
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin node answer read: %v", err)
	}
	defer tx.Rollback(ctx)
	answers, err := askNodeAnswers(ctx, tx, []string{ordinaryAsk, forcedAsk})
	if err != nil {
		t.Fatalf("read node answers: %v", err)
	}
	if !reflect.DeepEqual(answers[forcedAsk], answers[ordinaryAsk]) {
		t.Fatalf("forced node answer = %+v, want ordinary %+v", answers[forcedAsk], answers[ordinaryAsk])
	}
}
