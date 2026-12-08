package cijobs

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecoveryWaitsForAnUnambiguousNewRateWindow(t *testing.T) {
	t.Parallel()
	r := newEngineRig(t)
	r.options.MaxCalls = 2500
	r.options.PartBytes = 0
	environments := make([]any, 100)
	for i := range environments {
		environments[i] = map[string]string{"name": fmt.Sprint("environment-", i)}
	}
	reply := func(string) Answer { return answerJSON(map[string]any{"environments": environments}) }
	r.reply = reply
	first := r.batch()
	if first.Calls != 2500 {
		t.Fatalf("first batch %+v", first)
	}
	if err := uploadBatch(t, r, false); err != nil {
		t.Fatal(err)
	}
	base := r.engine.Transport
	lost := 0
	r.engine.Transport = transportFunc(func(ctx context.Context, call string) (Answer, error) {
		a, err := base.Get(ctx, call)
		lost++
		if lost == 500 {
			panic("lost process after GitHub charged its last admitted call")
		}
		return a, err
	})
	func() {
		defer func() {
			if recover() == nil {
				t.Error("crash was not reached")
			}
		}()
		_, _ = r.engine.Collect(t.Context(), r.options)
	}()
	var charges requestCharges
	raw, err := os.ReadFile(filepath.Join(r.dir, "ci-request-charges-"+r.options.Installation+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &charges); err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 3000 || charges.Pace.OwnCalls != 3000 || !charges.Unclean {
		t.Errorf("actual calls=%d saved admissions=%d unclean=%t; want 3000 charged calls", len(r.calls), charges.Pace.OwnCalls, charges.Unclean)
	}
	recovered := newEngineRig(t)
	recovered.now = r.now.Add(20 * time.Minute)
	recovered.engine.PodID = "pod-placeholder-new"
	recovered.uploads = r.uploads
	recovered.engine.Uploader = r.uploads
	recovered.reply = reply
	recovered.options.MaxCalls = 500
	if err := uploadBatch(t, recovered, false); err != nil {
		t.Fatal(err)
	}
	b := recovered.batch()
	if b.Calls != 0 || len(recovered.calls) != 0 || b.NextAt.Before(recovered.now.Add(time.Hour)) {
		t.Fatalf("recovery admitted old-window calls %+v", b)
	}
	until := b.NextAt
	recovered.now = recovered.now.Add(time.Minute)
	b = recovered.batch()
	if !b.NextAt.Equal(until) || b.Calls != 0 {
		t.Fatalf("restarting recovery shortened the guard %+v", b)
	}
	recovered.now = until
	b = recovered.batch()
	if b.Calls != 500 || recovered.state().Pace.OwnCalls != 500 || len(r.calls)+len(recovered.calls) != 3500 {
		t.Fatalf("replays not charged in the new window %+v", b)
	}
}
