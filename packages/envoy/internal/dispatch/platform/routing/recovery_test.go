//go:build testhooks

package routing

import (
	"context"
	"errors"
	"testing"
)

type keptPoint struct {
	Made string `json:"made"`
}

type recoveredPaint struct{ Body string }

type recoveredPaintAtStatus struct {
	Status int
	Body   string
}

func recoverNothing[O any](context.Context, *Request, keptPoint) (*O, error) { return nil, nil }

func TestARecoveryAnswersFromThePointThatTheWriteKept(t *testing.T) {
	refused := errors.New("the caller reads it no more")
	runs := 0
	recovery := Recover(func(_ context.Context, request *Request, point keptPoint) (*recoveredPaint, error) {
		runs++
		switch point.Made {
		case "gone":
			return nil, refused
		case "forgotten":
			return nil, nil
		}
		return &recoveredPaint{point.Made + " at version " + []string{"", "1", "2"}[request.Version]}, nil
	}, ReplaysMerged)
	if recovery.Replays != ReplaysMerged {
		t.Errorf("the recovery says %d of a kept answer, want %d, as its binding gave it", recovery.Replays, ReplaysMerged)
	}
	ctx, request := t.Context(), &Request{Version: 2}
	if answer, err := recovery.Answer(ctx, request, []byte(`{"made":"a paint"}`)); err != nil || answer != (Recovered{Body: "a paint at version 2"}) {
		t.Errorf("the recovery answered %+v, %v, want the Body that the replay made of the point and the request", answer, err)
	}
	if _, err := recovery.Answer(ctx, request, []byte(`{"made":"gone"}`)); !errors.Is(err, refused) {
		t.Errorf("the recovery answered the error %v, want the replay's own", err)
	}
	if answer, err := recovery.Answer(ctx, request, []byte(`{"made":"forgotten"}`)); err == nil {
		t.Errorf("a replay with no output and no error answered %+v, want an error", answer)
	}
	before := runs
	if _, err := recovery.Answer(ctx, request, []byte(`{"made":1}`)); err == nil || runs != before {
		t.Errorf("a point that cannot be read answered the error %v after %d replays, want an error and no replay", err, runs-before)
	}
}

func TestARecoveryAnswersAtTheStatusOfItsOutput(t *testing.T) {
	recovery := Recover(func(context.Context, *Request, keptPoint) (*recoveredPaintAtStatus, error) {
		return &recoveredPaintAtStatus{Status: 200, Body: "a paint"}, nil
	}, ReplaysLost)
	if answer, err := recovery.Answer(t.Context(), &Request{}, []byte(`{}`)); err != nil || answer != (Recovered{Status: 200, Body: "a paint"}) {
		t.Errorf("the recovery answered %+v, %v, want the Status and the Body of the output", answer, err)
	}
}

func TestNotAsReplayKeepsTheErrorThatItHolds(t *testing.T) {
	refused := errors.New("the caller may not write as another")
	recovery := Recover(func(context.Context, *Request, keptPoint) (*recoveredPaint, error) {
		return nil, NotAsReplay{refused}
	}, ReplaysEach)
	_, err := recovery.Answer(t.Context(), &Request{}, []byte(`{}`))
	if _, first := errors.AsType[NotAsReplay](err); !first || !errors.Is(err, refused) || err.Error() != refused.Error() {
		t.Errorf("the recovery answered the error %v, want the replay's own, as no replay", err)
	}
}
