package routing

import (
	"context"
	"errors"
	"testing"
)

type keptPoint struct {
	Made string `json:"made"`
}

func TestARecoveryAnswersFromThePointThatTheWriteKept(t *testing.T) {
	refused := errors.New("the caller reads it no more")
	runs := 0
	recovery := Recover(func(_ context.Context, request *Request, point keptPoint) (any, error) {
		runs++
		if point.Made == "gone" {
			return nil, refused
		}
		return point.Made + " at version " + []string{"", "1", "2"}[request.Version], nil
	}, ReplaysMerged)
	if recovery.Replays != ReplaysMerged {
		t.Errorf("the recovery says %d of a kept answer, want %d, as its binding gave it", recovery.Replays, ReplaysMerged)
	}
	ctx, request := t.Context(), &Request{Version: 2}
	if answer, err := recovery.Answer(ctx, request, []byte(`{"made":"a paint"}`)); err != nil || answer != "a paint at version 2" {
		t.Errorf("the recovery answered %v, %v, want what the replay made of the point and the request", answer, err)
	}
	if _, err := recovery.Answer(ctx, request, []byte(`{"made":"gone"}`)); !errors.Is(err, refused) {
		t.Errorf("the recovery answered the error %v, want the replay's own", err)
	}
	before := runs
	if _, err := recovery.Answer(ctx, request, []byte(`{"made":1}`)); err == nil || runs != before {
		t.Errorf("a point that cannot be read answered the error %v after %d replays, want an error and no replay", err, runs-before)
	}
}
