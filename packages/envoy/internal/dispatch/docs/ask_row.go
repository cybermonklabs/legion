package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const AskColumns = `a.id::text, a.issue_key, a.artifact_id::text, a.block_id, a.block_artifact_id::text, a.author, a.question, a.options, a.multiple, a.urgency,
		a.anchor, a.state, a.answer, a.resolution, a.created_at, a.edited_at, a.kind, a.approval, a.asked_of, a.asked_of_by, a.asked_of_at`

type UndecodableAskError struct {
	AskID, Value string
	Err          error
}

func (e *UndecodableAskError) Error() string {
	return fmt.Sprintf("ask %s: decode its %s: %v", e.AskID, e.Value, e.Err)
}

func (e *UndecodableAskError) Unwrap() error { return e.Err }

func ScanAsk(row pgx.Row, extra ...any) (model.Ask, error) {
	var ask model.Ask
	var author, options, anchor, answer, resolution, approval []byte
	var editedAt *time.Time
	targets := append([]any{
		&ask.ID, &ask.IssueKey, &ask.ArtifactID, &ask.BlockID, &ask.BlockArtifactID, &author, &ask.Question, &options, &ask.Multiple, &ask.Urgency,
		&anchor, &ask.State, &answer, &resolution, &ask.CreatedAt, &editedAt, &ask.Kind, &approval, &ask.AskedOf, &ask.AskedOfBy, &ask.AskedOfAt,
	}, extra...)
	if err := row.Scan(targets...); err != nil {
		return model.Ask{}, err
	}
	if err := json.Unmarshal(author, &ask.Author); err != nil {
		return model.Ask{}, &UndecodableAskError{AskID: ask.ID, Value: "author", Err: err}
	}
	if err := json.Unmarshal(options, &ask.Options); err != nil {
		return model.Ask{}, &UndecodableAskError{AskID: ask.ID, Value: "options", Err: err}
	}
	if len(anchor) > 0 {
		var value model.Anchor
		if err := model.DecodeAnchor(anchor, &value); err != nil {
			return model.Ask{}, &UndecodableAskError{AskID: ask.ID, Value: "anchor", Err: err}
		}
		ask.Anchor = &value
	}
	if len(answer) > 0 {
		var value model.AskAnswer
		if err := json.Unmarshal(answer, &value); err != nil {
			return model.Ask{}, &UndecodableAskError{AskID: ask.ID, Value: "answer", Err: err}
		}
		ask.Answer = &value
	}
	if len(resolution) > 0 {
		var value model.AskResolution
		if err := json.Unmarshal(resolution, &value); err != nil {
			return model.Ask{}, &UndecodableAskError{AskID: ask.ID, Value: "resolution", Err: err}
		}
		ask.Resolution = &value
	}
	if len(approval) > 0 {
		var value model.AskApproval
		if err := json.Unmarshal(approval, &value); err != nil {
			return model.Ask{}, &UndecodableAskError{AskID: ask.ID, Value: "approval", Err: err}
		}
		ask.Approval = &value
	}
	ask.EditedAt = askTimestamp(editedAt)
	return ask, nil
}

func WriteAskResolution(ctx context.Context, tx pgx.Tx, ask model.Ask, kind, reason string, actor model.Actor, held *graphstore.Uncaused) (model.Ask, error) {
	return WriteAskResolutionAt(ctx, tx, ask, kind, reason, actor, time.Now(), held)
}

func WriteAskResolutionAt(ctx context.Context, tx pgx.Tx, ask model.Ask, kind, reason string, actor model.Actor, at time.Time, held *graphstore.Uncaused) (model.Ask, error) {
	settled, ask, err := PlanAskResolution(ctx, tx, ask, kind, reason, actor, at, held)
	if err != nil {
		return model.Ask{}, err
	}
	if err := write(ctx, tx, settled.Queue); err != nil {
		return model.Ask{}, fmt.Errorf("write ask resolution: %w", err)
	}
	return ask, nil
}

func PlanAskResolution(ctx context.Context, tx pgx.Tx, ask model.Ask, kind, reason string, actor model.Actor, at time.Time, held *graphstore.Uncaused) (asks.Settled, model.Ask, error) {
	resolution := AskResolution(kind, reason, actor, at)
	change := asks.Resolved(resolution)
	change.Who, change.At, change.Held = actor, resolution.At, held
	settled, err := planSettle(ctx, tx, ask.ID, change)
	if err != nil {
		return asks.Settled{}, model.Ask{}, fmt.Errorf("write ask resolution: %w", err)
	}
	ask.State, ask.Answer, ask.Resolution = settled.Ask.State, settled.Ask.Answer, settled.Ask.Resolution
	return settled, ask, nil
}

func AskResolution(kind, reason string, actor model.Actor, at time.Time) model.AskResolution {
	resolution := model.AskResolution{Kind: kind, Reason: reason, Actor: actor, At: at.UTC()}
	if kind == model.AskResolutionDeclined {
		resolution.DispatchWords = model.DeclineDispatchWords
	}
	return resolution
}

func WriteRestoredAsks(ctx context.Context, tx pgx.Tx, restored []model.Ask, actor model.Actor, at time.Time, held []graphstore.Uncaused) error {
	if len(restored) == 0 {
		return nil
	}
	if len(held) != len(restored) {
		return fmt.Errorf("restore %d withdrawn asks with %d held writes: one is held for each", len(restored), len(held))
	}
	ids := make([]string, len(restored))
	for index, ask := range restored {
		ids[index] = ask.ID
		change := asks.Reopened()
		change.Who, change.At, change.Held = actor, at, &held[index]
		settled, err := planSettle(ctx, tx, ask.ID, change)
		if err != nil {
			return fmt.Errorf("restore withdrawn ask: %w", err)
		}
		if err := write(ctx, tx, settled.Queue); err != nil {
			return fmt.Errorf("restore withdrawn ask: %w", err)
		}
	}
	for _, ask := range restored {
		if ask.BlockArtifactID != nil {
			recordAskBlock(ctx, tx, *ask.BlockArtifactID, ask)
		}
	}
	if ledger := queueFor(ctx, tx); ledger != nil {
		ledger.restored = append(ledger.restored, ids...)
	}
	return nil
}

func restoredAsksOf(ctx context.Context, tx pgx.Tx) []string {
	if ledger := queueFor(ctx, tx); ledger != nil {
		return ledger.restored
	}
	return nil
}

func askTimestamp(value *time.Time) *string {
	if value == nil {
		return nil
	}
	return new(value.UTC().Format(time.RFC3339Nano))
}
