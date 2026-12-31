package main

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"
)

func TestAnOutageCountsEachDeliveryThatNobodyTook(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		goneFrom, goneTo := start.Add(20*time.Second), start.Add(35*time.Second)
		listener := apiTestTransport(func(r *http.Request) (*http.Response, error) {
			if now := time.Now(); !now.Before(goneFrom) && now.Before(goneTo) {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			time.Sleep(20 * time.Millisecond)
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		run := webhookRun{plan: webhookPlan{sent: []webhookPlanned{{"check_run", "completed", 5}}, total: 5}, replicas: [][]prHead{{testHead("acme/widgets", 1)}},
			copies: 1, run: 1, seed: 7, inflight: 8, poster: webhookPoster{client: &http.Client{Transport: listener}, listener: "http://listener.example/webhook/github", secret: "s"},
			outage: newOutageRecord(start, start.Add(time.Minute)), sleep: sleepUntil}
		rec := &webhooksRecord{Answered: map[string]int{}, statuses: map[string]*webhooksSent{}}
		run.send(t.Context(), start, start.Add(time.Minute), rec)
		got := run.outage.report("listener", goneFrom)
		if rec.Dropped == 0 {
			t.Fatal("the sender left nothing out at its cap, so this test shows nothing")
		}
		if got.Due != rec.Deliveries+rec.Dropped || got.LeftOut != rec.Dropped {
			t.Errorf("the record holds %d due and %d left out, want %d and %d", got.Due, got.LeftOut, rec.Deliveries+rec.Dropped, rec.Dropped)
		}
		if want := rec.Deliveries + rec.Dropped - rec.Answered["200"]; got.Refused != want || got.RefusedBefore != 0 {
			t.Errorf("%d refused and %d before the deletion, want %d and none", got.Refused, got.RefusedBefore, want)
		}
		named := map[string]bool{}
		for _, refused := range run.outage.refused {
			named[refused.Delivery] = true
		}
		if len(run.outage.refused) != got.Refused || len(named) != got.Refused {
			t.Errorf("the record names %d refusals of %d deliveries, want %d of as many", len(run.outage.refused), len(named), got.Refused)
		}
		within := func(what string, v *float64, least, most float64) {
			t.Helper()
			if v == nil {
				t.Errorf("%s is missing, want %g to %g s", what, least, most)
			} else if *v < least || *v > most {
				t.Errorf("%s after %g s, want %g to %g", what, *v, least, most)
			}
		}
		within("the first 2xx", got.FirstAnswerS, 19, 22)
		within("the last refusal", got.LastRefusalS, 18, 22)
		if want := float64(got.Refused) / 150 / 60; got.HoursToReplay != want {
			t.Errorf("%g hours to make them good, want %g", got.HoursToReplay, want)
		}
	})
}

func TestAnAnswerAfterTenSecondsIsARefusal(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	r := newOutageRecord(start, start.Add(10*time.Second))
	due := func(second int64) webhookDraw {
		return webhookDraw{event: "check_run", action: "completed", at: start.Add(time.Duration(second) * time.Second), run: 1, seq: second}
	}
	r.answered(due(0), "200", outageAnswerWithin)
	r.answered(due(1), "200", outageAnswerWithin+time.Millisecond)
	r.answered(due(2), "503", time.Millisecond)
	r.answered(due(3), "error", time.Millisecond)
	if got := r.report("listener", start); got.Refused != 3 || got.Due != 4 {
		t.Errorf("%d of %d refused, want 3 of 4", got.Refused, got.Due)
	}
}
