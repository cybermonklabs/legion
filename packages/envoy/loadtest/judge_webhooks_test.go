package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func sentWindow(change func(*webhooksSummary)) judgeInput {
	in := tenfoldLoad()
	in.Measured = reportWindow{From: winStart, To: winStart.Add(10 * time.Minute)}
	until := in.Measured.To
	sender := &webhooksSummary{Started: winStart, PlannedUntil: &until}
	for i := range 10 {
		sender.Minutes = append(sender.Minutes, webhooksMinute{Minute: winStart.Add(time.Duration(i) * time.Minute), Planned: 100, Sent: 95, Dropped: 5})
	}
	change(sender)
	in.Background.Webhooks = sender
	return in
}

func TestTheJudgeHoldsTheSenderToTheWindowAndToItsPlan(t *testing.T) {
	t.Parallel()
	type line struct {
		state measureState
		value float64
	}
	held, sent := line{measurePass, 0}, line{measurePass, 0.95}
	for name, c := range map[string]struct {
		change       func(*webhooksSummary)
		missed, sent line
	}{
		"the window's own edges and 95%": {func(*webhooksSummary) {}, held, sent},
		"a sender longer than the window": {func(w *webhooksSummary) {
			later := w.PlannedUntil.Add(time.Minute)
			w.Started, w.PlannedUntil = w.Started.Add(-time.Minute), &later
		}, held, sent},
		"a start one second late": {func(w *webhooksSummary) { w.Started = w.Started.Add(time.Second) }, line{measureFail, 1}, sent},
		"an end one second early": {func(w *webhooksSummary) {
			early := w.PlannedUntil.Add(-time.Second)
			w.PlannedUntil = &early
		}, line{measureFail, 1}, sent},
		"a sender that ended before the window": {func(w *webhooksSummary) {
			before := winStart.Add(-time.Minute)
			w.Started, w.PlannedUntil = winStart.Add(-time.Hour), &before
		}, line{measureFail, 600}, sent},
		"94%": {func(w *webhooksSummary) {
			for i := range w.Minutes {
				w.Minutes[i].Sent = 94
			}
		}, held, line{measureFail, 0.94}},
		"minutes not wholly in the window": {func(w *webhooksSummary) {
			for _, at := range []time.Duration{-time.Minute, -time.Second, 9*time.Minute + time.Second, 10 * time.Minute} {
				w.Minutes = append(w.Minutes, webhooksMinute{Minute: winStart.Add(at), Planned: 1000, Dropped: 1000})
			}
		}, held, sent},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ms := runJudgeMeasures(sentWindow(c.change))
			for id, want := range map[string]line{measureLoadWebhooksMissed: c.missed, measureLoadWebhooksSent: c.sent} {
				if m := measureByID(t, ms, id); !m.Gated || m.State != want.state || m.Value == nil || math.Abs(*m.Value-want.value) > 1e-9 {
					t.Errorf("%s is %+v, want a gated %s at %g", id, m, want.state, want.value)
				}
			}
		})
	}
}

func recordedWindow(t *testing.T, rec *webhooksRecord) judgeInput {
	t.Helper()
	return sentWindow(func(w *webhooksSummary) {
		rec.Started, rec.PlannedUntil, rec.Minutes, rec.Copies = w.Started, *w.PlannedUntil, w.Minutes, 1
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, w); err != nil {
			t.Fatal(err)
		}
	})
}

func TestTheTenfoldFloorsHoldTheSendersRateToTenTimesItsPeakHour(t *testing.T) {
	t.Parallel()
	rates := webhookRates{Deliveries: []webhookRate{
		{Event: "check_run", Action: "completed", Count: 250_000, Hours: mixHours{0: 110_000, 16: 140_000}},
		{Event: "workflow_job", Action: "queued", Count: 130_000, Hours: mixHours{0: 60_000, 16: 70_000}},
		{Event: "pull_request", Action: "opened", Count: 20_000, Hours: mixHours{0: 20_000}},
		{Event: "installation", Action: "deleted", Count: 10_000, Hours: mixHours{16: 10_000}},
	}}
	recordOf := func(hour string, multiple, share float64) *webhooksRecord {
		plan, err := planWebhooks(rates, hour, multiple*share)
		if err != nil {
			t.Fatal(err)
		}
		return &webhooksRecord{Hour: hour, RateMultiple: multiple, Share: share, Peak: plan.peak, PlannedRate: plan.total}
	}
	for name, c := range map[string]struct {
		rec      *webhooksRecord
		runShare float64
		want     measureState
		says     string
	}{
		"the peak hour once":                         {recordOf("peak", 1, 1), 1, measureFail, "hour 16 UTC holds 220000 deliveries"},
		"the peak hour ten times":                    {recordOf("peak", 10, 1), 1, measurePass, "hour 16 UTC holds 220000 deliveries"},
		"hour 00 at the requests' multiple":          {recordOf("00", 20.1752, 1), 1, measurePass, "hour 16 UTC holds 220000 deliveries"},
		"hour 00 ten times":                          {recordOf("00", 10, 1), 1, measureFail, "hour 16 UTC holds 220000 deliveries"},
		"the peak hour ten times at the run's share": {recordOf("peak", 10, 0.3), 0.3, measurePass, "at the run's share of 0.3"},
		"a share in a run of the whole load":         {recordOf("peak", 10, 0.3), 1, measureFail, "at the run's share of 1"},
		"an older program's record":                  {&webhooksRecord{Hour: "00", RateMultiple: 20.1752, Share: 1}, 1, measureUnmeasured, "the record of an older program"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			in := recordedWindow(t, c.rec)
			in.Load.Share = c.runShare
			m := measureByID(t, runJudgeMeasures(in), measureLoadWebhooksRate)
			if !m.Gated || m.State != c.want || (m.Value == nil) != (c.want == measureUnmeasured) || !strings.Contains(m.Reason, c.says) {
				t.Errorf("the line is %+v (value %v, limit %v), want a gated %s that says %q", m, shown(m.Value), shown(m.Limit), c.want, c.says)
			}
			in.Floors = ""
			if m := measureByID(t, runJudgeMeasures(in), measureLoadWebhooksRate); m.Gated || m.State != c.want || !strings.Contains(m.Reason, floorsReportedReason) {
				t.Errorf("without the floors the line is %+v, want %s reported and not gated", m, c.want)
			}
		})
	}
}

func TestTheJudgeHoldsTheSenderToItsOwnMultipleAndHour(t *testing.T) {
	t.Parallel()
	const requests = 20.1752
	loadOf := func(rec *webhooksRecord) []measure {
		in := recordedWindow(t, rec)
		in.Load.RateMultiple, in.Load.SessionMultiple, in.Load.MixHour, in.Load.BusiestHour = requests, requests, "00", 0
		in.Plan.Doc = agentsMix(requests)
		return slices.DeleteFunc(runJudgeMeasures(in), func(m measure) bool { return !strings.HasPrefix(m.ID, "load.") })
	}
	own := loadOf(&webhooksRecord{Hour: "peak", Peak: &webhooksPeak{Hour: "16", Deliveries: 226_619}, RateMultiple: 10, Share: 1})
	for _, id := range []string{measureLoadRateMultiple, measureLoadShare, measureLoadWebhooksMissed, measureLoadWebhooksSent} {
		if m := measureByID(t, own, id); !m.Gated || m.State != measurePass {
			t.Errorf("with deliveries at ten times their peak hour beside requests at %g times the hour 00, %s is %+v, want a gated pass", requests, id, m)
		}
	}
	const plan = "the sender planned them at 10 times the day's rate and a share of 1 of that, hour peak (16 UTC, 226619 deliveries"
	if m := measureByID(t, own, measureLoadWebhooksSent); !strings.Contains(m.Reason, plan) {
		t.Errorf("%s gives the reason %q, want the sender's own plan, %q", measureLoadWebhooksSent, m.Reason, plan)
	}
	same := loadOf(&webhooksRecord{Hour: "00", RateMultiple: requests, Share: 1})
	if len(own) != len(same) {
		t.Errorf("the judge gives %d load lines for a sender with its own multiple and hour and %d for one with the requests', want as many", len(own), len(same))
	}
	for _, m := range own {
		if s := measureByID(t, same, m.ID); s.State != m.State || shown(s.Value) != shown(m.Value) || shown(s.Limit) != shown(m.Limit) {
			t.Errorf("%s is %+v beside a sender with its own multiple and hour, and %+v beside one with the requests'", m.ID, m, s)
		}
	}
}

func TestTheJudgeLeavesASenderItCannotReadUnmeasured(t *testing.T) {
	t.Parallel()
	old := runJudgeMeasures(sentWindow(func(w *webhooksSummary) { w.PlannedUntil, w.Minutes = nil, nil }))
	for id, why := range map[string]string{measureLoadWebhooksMissed: "does not say from when until when", measureLoadWebhooksSent: "holds no minutes"} {
		if m := measureByID(t, old, id); !m.Gated || m.State != measureUnmeasured || m.Value != nil || !strings.Contains(m.Reason, why) {
			t.Errorf("of an old record %s is %+v, want it gated and unmeasured because the record %s", id, m, why)
		}
	}
	short := runJudgeMeasures(sentWindow(func(w *webhooksSummary) { w.Minutes = w.Minutes[:1]; w.Minutes[0].Minute = winStart.Add(-time.Second) }))
	if m := measureByID(t, short, measureLoadWebhooksSent); !m.Gated || m.State != measureUnmeasured || !strings.Contains(m.Reason, "wholly in the window") {
		t.Errorf("with no minute wholly in the window %s is %+v, want it gated and unmeasured", measureLoadWebhooksSent, m)
	}

	none := runJudgeMeasures(tenfoldLoad())
	for _, id := range []string{measureLoadWebhooksMissed, measureLoadWebhooksSent, measureLoadWebhooksRate} {
		if hasMeasure(none, id) {
			t.Errorf("a run without the webhook sender has the line %s", id)
		}
	}

	reported := sentWindow(func(w *webhooksSummary) { w.Started = w.Started.Add(time.Second) })
	reported.Floors = ""
	if m := measureByID(t, runJudgeMeasures(reported), measureLoadWebhooksMissed); m.Gated || m.State != measureFail || !strings.Contains(m.Reason, floorsReportedReason) {
		t.Errorf("without the floors %s is %+v, want the fail reported and not gated", measureLoadWebhooksMissed, m)
	}
}

func TestTheJudgeReadsTheSendersMinutesFromItsFile(t *testing.T) {
	t.Parallel()
	const head = `{"source":"relay","hour":"day","rate_multiple":10,"started":"2026-12-01T12:00:00Z","ended":"2026-12-01T12:30:05Z","attempts":96,"deliveries":96,"acked":96,"dropped":4`
	for name, c := range map[string]struct {
		record       string
		missed, sent measureState
	}{
		"a record with minutes": {head + `,"planned_until":"2026-12-01T12:30:00Z","max_in_flight":4096,"minutes":[{"minute":"2026-12-01T12:00:00Z","planned":100,"sent":96,"acked":96,"dropped":4}],"waiting":{"not_read":"the sender was given no -nats"}}`,
			measurePass, measurePass},
		"an old record": {head + `}`, measureUnmeasured, measureUnmeasured},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := judgeInputFixture(t)
			if err := os.WriteFile(filepath.Join(dir, webhooksFile), []byte(c.record), 0o600); err != nil {
				t.Fatal(err)
			}
			readAssembledInput(t, dir)
			in, _, err := readJudgeInput(dir)
			if err != nil {
				t.Fatal(err)
			}
			in.Floors = floorsTenfold
			ms := loadMeasures(in)
			for id, want := range map[string]measureState{measureLoadWebhooksMissed: c.missed, measureLoadWebhooksSent: c.sent} {
				if m := measureByID(t, ms, id); !m.Gated || m.State != want {
					t.Errorf("%s is %+v, want it gated and %s", id, m, want)
				}
			}
		})
	}
}
