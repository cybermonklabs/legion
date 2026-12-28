package envoyload

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPeakProfileKeepsSourcedMeansApartFromPhysicalHistograms(t *testing.T) {
	t.Parallel()
	profile := resolveTestProfile(t, committedTestProfiles(t), "1", nil)
	components := profileComponents(profile.Axes)
	requireProfileRatio(t, "independent service mean", components["recipients_per_message_by_kind"][RecipientServiceDurable], 1525.0/338, 1e-12)
	requireProfileRatio(t, "all-store session aggregate", components["recipients_per_message_by_kind"][RecipientSession]+components["recipients_per_message_by_kind"][RecipientRole], 0.18, 1e-12)
	var stores float64
	for _, rate := range profile.Axes.StoredPerSByFamily.Value {
		stores += rate
	}
	requireProfileRatio(t, "all families", stores, 14.31, 1e-12)
	requireProfileRatio(t, "transported role input", profile.Axes.RoleSendsPerS.Value, 1.06*14.31/9.59, 1e-12)
	requireProfileRatio(t, "peak registrations", profile.Axes.RegistrationsPerS.Value, 21.25, 1e-12)
	for _, bucket := range profile.Axes.RecipientsPerMessageByKind.Value[RecipientRole] {
		if bucket.Recipients != 0 && bucket.Recipients != 1 {
			t.Fatalf("one role copy has %g holders", bucket.Recipients)
		}
	}
	var physical float64
	for _, bucket := range profile.Axes.RecipientsPerMessageByKind.Value[RecipientServiceDurable] {
		physical += bucket.Share * bucket.Recipients
	}
	if math.Abs(physical-1525.0/338) < 0.1 {
		t.Fatal("physical histogram replaced the independent service comparison target")
	}
}

func TestGitHubArrivalMinuteScalesAndIsObservedIndependently(t *testing.T) {
	t.Parallel()
	profiles := committedTestProfiles(t)
	for _, scale := range []string{"1", "10", "fanout", "topics"} {
		profile := resolveTestProfile(t, profiles, scale, nil)
		want := 3461.0
		if scale != "1" {
			want = 34610
		}
		requireProfileRatio(t, scale, profile.Axes.WebhookDeliveriesPerS.GitHubBusiestMinute.Value, want, 0)
	}
	for _, axis := range profileAxisNames {
		profile := resolveTestProfile(t, profiles, "1", map[string]float64{axis: 2})
		want := 3461.0
		if axis == "webhook_deliveries_per_s" {
			want = 6922
		}
		requireProfileRatio(t, axis, profile.Axes.WebhookDeliveriesPerS.GitHubBusiestMinute.Value, want, 0)
	}
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	tracker := NewOfferedTracker()
	for i := range 3461 {
		tracker.RecordWebhookDelivery(start.Add(time.Duration(i)*time.Millisecond), "github", "check_run")
	}
	tracker.RecordWebhookDelivery(start.Add(time.Minute), "slack", "event_callback")
	tracker.recordStored(StoredMessage{StreamSeq: 1, Subject: "notifications.load.other.zero", StoredAt: start}, nil, "")
	got := tracker.MeasureSteadyWindow(start, start.Add(20*time.Minute))
	if got.GitHubBusiestMinute != 3461 || got.Burst != 1 {
		t.Fatalf("observed independent peaks = %+v", got)
	}
	tracker.RecordWebhookDelivery(start.Add(4*time.Second), "github", "push")
	if got := tracker.MeasureSteadyWindow(start, start.Add(20*time.Minute)).GitHubBusiestMinute; got != 3462 {
		t.Fatalf("extra actual arrival was hidden: %g", got)
	}
}

func TestPeakConstructionExecutesCausesInsteadOfPublishingTheirEffectsTwice(t *testing.T) {
	t.Parallel()
	schedule, err := buildRampedSchedule(resolveTestProfile(t, committedTestProfiles(t), "1", nil), 731, 0, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	families := map[string]int{}
	if err := schedule.walkPhysical(func(_ int, _ time.Duration, p resolvedPublication, _ EligibleResult) error {
		families[physicalSubjectFamily(p.subject)]++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for family, want := range map[string]int{"github": 3885, "legion": 3832, "dispatch": 1764, "agent": 2125, "envoy_kept": 264, "envoy_resume": 597, "envoy_github_rate": 30, "slack": 7, "other": 4668} {
		if got := families[family]; got != want {
			t.Errorf("%s physical stores=%d,want %d", family, got, want)
		}
	}
	if got := schedule.resolved.profile.projects; got != 4 {
		t.Fatalf("modeled project count=%d,want four", got)
	}
	if len(schedule.resolved.profile.keeps) != 88 {
		t.Fatalf("kept role lifecycles=%d,want88", len(schedule.resolved.profile.keeps))
	}
	for _, keep := range schedule.resolved.profile.keeps {
		if keep.claimAt <= keep.at || keep.completedBy <= keep.claimAt || keep.completedBy >= schedule.Duration {
			t.Fatalf("incomplete in-window keep=%+v", keep)
		}
	}
	changed := false
	for id, topics := range schedule.resolved.sessionTopics {
		if slices.ContainsFunc(topics, func(topic string) bool { return strings.HasPrefix(topic, "notifications.github.") }) {
			replacement := physicalTopics([]string{"notifications.agent." + scheduleSessionID(id)}, len(topics))
			schedule.resolved.sessionTopics[id] = replacement
			for i, registration := range schedule.Registrations {
				if registration.Session == id {
					schedule.resolved.registrationTopics[i] = replacement
				}
			}
			for i := range schedule.resolved.profile.keeps {
				keep := &schedule.resolved.profile.keeps[i]
				if keep.holder == id {
					keep.beforeTopics, keep.afterTopics = replacement, replacement
				}
			}
			changed = true
			break
		}
	}
	if !changed {
		t.Fatal("no actual GitHub follower was reserved")
	}
	if err := schedule.validatePhysical(); err == nil || !strings.Contains(err.Error(), "realizes session recipients") {
		t.Fatalf("altered follower identities against planned recipients: %v", err)
	}
}

func TestPeakKeepWindowKeepsHolderFreeThroughCompletionLimit(t *testing.T) {
	t.Parallel()
	profiles := committedTestProfiles(t)
	for _, scale := range []string{"1", "10"} {
		t.Run("scale_"+scale, func(t *testing.T) {
			t.Parallel()
			ramp, steady := time.Minute, 5*time.Minute
			profile := resolveTestProfile(t, profiles, scale, nil)
			schedule, err := buildRampedSchedule(profile, 20261201, ramp, steady)
			if err != nil {
				t.Fatal(err)
			}
			keeps := schedule.resolved.profile.keeps
			if len(keeps) == 0 {
				t.Fatal("expected at least one scheduled keep")
			}
			byHolder := map[int][]peakKeep{}
			for _, keep := range keeps {
				if got := keep.completedBy - keep.at; got != 3500*time.Millisecond {
					t.Fatalf("keep for role %d completedBy-at = %v, want 3.5s", keep.role, got)
				}
				if (keep.at-ramp)/time.Minute != (keep.completedBy-ramp)/time.Minute || keep.completedBy >= schedule.Duration {
					t.Fatalf("keep for role %d leaves its measured minute: at=%v completedBy=%v duration=%v", keep.role, keep.at, keep.completedBy, schedule.Duration)
				}
				for _, phase := range profile.construction.ListenerSweepSeconds {
					for sweep := ramp + time.Duration(phase*float64(time.Second)); sweep < schedule.Duration; sweep += 5 * time.Minute {
						if sweep >= keep.at-2*time.Second && sweep <= keep.completedBy {
							t.Fatalf("keep for role %d at %v meets the listener sweep at %v", keep.role, keep.at, sweep)
						}
					}
				}
				for _, prior := range byHolder[keep.holder] {
					if prior.exchangeAt <= keep.completedBy && keep.exchangeAt <= prior.completedBy {
						t.Fatalf("holder %d has overlapping keeps %+v and %+v", keep.holder, prior, keep)
					}
				}
				byHolder[keep.holder] = append(byHolder[keep.holder], keep)
			}
			for _, reg := range schedule.Registrations {
				for _, keep := range byHolder[reg.Session] {
					if reg.At >= keep.exchangeAt && reg.At <= keep.completedBy {
						t.Fatalf("holder %d has registration at %v inside keep window [%v, %v]", reg.Session, reg.At, keep.exchangeAt, keep.completedBy)
					}
				}
			}
			for _, churn := range schedule.Churn {
				for _, keep := range byHolder[churn.Session] {
					if churn.At >= keep.exchangeAt && churn.At <= keep.completedBy {
						t.Fatalf("holder %d has churn at %v inside keep window [%v, %v]", churn.Session, churn.At, keep.exchangeAt, keep.completedBy)
					}
				}
			}
		})
	}
}

func checkRampUnderItsWindow(schedule Schedule, ramp time.Duration) error {
	seconds := map[string]map[time.Duration]int{}
	add := func(kind string, at time.Duration) {
		for _, kind := range []string{kind, "actions of every kind"} {
			if seconds[kind] == nil {
				seconds[kind] = map[time.Duration]int{}
			}
			seconds[kind][at/time.Second]++
		}
	}
	for _, message := range schedule.Messages {
		add("stores", message.At)
	}
	for _, webhook := range schedule.Webhooks {
		add("webhooks", webhook.At)
	}
	for _, registration := range schedule.Registrations {
		add("registrations", registration.At)
	}
	for _, churn := range schedule.Churn {
		add("session ends", churn.At)
	}
	for _, at := range schedule.QuestionMaps {
		add("question-map requests", at)
	}
	for _, request := range schedule.resolved.profile.connected {
		add("connected role requests", request.at)
	}
	var problems []error
	for _, kind := range slices.Sorted(maps.Keys(seconds)) {
		rising, steady := 0, 0
		for second, count := range seconds[kind] {
			if second*time.Second < ramp {
				rising = max(rising, count)
			} else {
				steady = max(steady, count)
			}
		}
		if rising > steady {
			problems = append(problems, fmt.Errorf("a second of the ramp holds %d %s, more than the %d of the steady window's busiest second", rising, kind, steady))
		}
	}
	return errors.Join(problems...)
}

func checkOfferedAsJudged(profile ResolvedProfile, schedule Schedule, ramp, steady time.Duration, stored []StoredMessage) error {
	actions := loadActions(&EventContext{}, schedule, ScheduleRunOptions{profileReads: func(int) bool { return false }})
	planned := stepLoad(ScheduleKept{actions: actions, timings: make([]loadTiming, len(actions))}, ramp, schedule.Duration, nil, nil).Steady
	const recipients = "recipients_per_message_by_kind"
	for axis, want := range (owedStep{profile: profile, duration: steady}).plannedAxes(float64(len(stored))) {
		if strings.HasPrefix(axis, recipients) && !nearOwed(planned[axis].Planned, want) {
			return fmt.Errorf("the schedule plans %g of %s, and the judge asks for %g", planned[axis].Planned, axis, want)
		}
	}
	const families = "stored_per_s_by_family"
	rates := map[string]float64{}
	for _, message := range stored {
		rates[message.Family] += 1 / steady.Seconds()
	}
	if differs := axisDiffers(map[string]map[string]float64{families: rates}, profileComponents(profile.Axes), families, 1, offeredTolerance, offeredSlack(families, steady)); len(differs) > 0 {
		return fmt.Errorf("the schedule stores %s, beyond what the judge allows", strings.Join(differs, ", "))
	}
	return nil
}

func TestEveryCommittedRunHasAFeasibleSchedule(t *testing.T) {
	t.Parallel()
	type window struct {
		version, scale, axes string
		seed                 int64
		ramp, steady         time.Duration
	}
	built := map[window]error{}
	check := func(t *testing.T, phase string, profile ResolvedProfile, axes map[string]float64, seed int64, ramp, steady time.Duration) {
		t.Helper()
		key := window{profile.Version, profile.Scale, fmt.Sprint(axes), seed, ramp, steady}
		err, found := built[key]
		if !found {
			var schedule Schedule
			if schedule, err = buildRampedSchedule(profile, seed, ramp, steady); err == nil {
				var stored []StoredMessage
				for _, message := range schedule.Messages {
					if message.At >= ramp {
						stored = append(stored, StoredMessage{Family: message.Family})
					}
				}
				if load := stepLoad(ScheduleKept{}, ramp, schedule.Duration, nil, familyStores(profile.Axes, schedule, ramp, false, false, stored)); !load.LoadPoint {
					err = fmt.Errorf("a stream that stored all of it is short of the profile: %s", load.shortfall())
				}
				if err == nil {
					err = checkRampUnderItsWindow(schedule, ramp)
				}
				if err == nil {
					err = checkOfferedAsJudged(profile, schedule, ramp, steady, stored)
				}
				if questions := len(schedule.QuestionMaps); err == nil && (questions == 0) != (profile.Axes.QuestionMapPerS.Value == 0) {
					err = fmt.Errorf("%d question maps at a rate of %g/s", questions, profile.Axes.QuestionMapPerS.Value)
				}
			}
			built[key] = err
			runtime.GC()
		}
		if err != nil {
			t.Errorf("phase %s: %s at scale %s with axes %v, seed %d, ramp %s and steady window %s: %v", phase, profile.Version, profile.Scale, axes, seed, ramp, steady, err)
		}
	}
	runs, err := filepath.Glob("runs/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	controls, err := filepath.Glob("runs/controls/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) == 0 || len(controls) == 0 {
		t.Fatalf("found %d run files and %d control files", len(runs), len(controls))
	}
	files := slices.Concat(runs, controls)
	for _, short := range shortRunFiles(t, shortRunsDir, ".yaml") {
		files = append(files, filepath.Join(shortRunsDir, filepath.FromSlash(short)))
	}
	for _, file := range files {
		t.Run(file, func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			run, err := planCommittedRun(data)
			if file == unknownEventControl {
				if err == nil || !strings.Contains(err.Error(), "no_such_drive") {
					t.Fatalf("the unknown-event control planned a run: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for i, phase := range run.Phases {
				for _, profile := range phase.Profiles {
					check(t, phase.Name, profile, run.Run.Phases[i].Axes, run.Run.Seed, phase.Ramp, cmp.Or(phase.StepDuration, phase.Duration))
				}
			}
		})
	}
}

func TestTenTimesAndStressScalesHaveFeasibleSchedules(t *testing.T) {
	t.Parallel()
	profiles := committedTestProfiles(t)
	for _, scale := range []string{"10", "fanout", "topics"} {
		t.Run(scale, func(t *testing.T) {
			if _, err := buildRampedSchedule(resolveTestProfile(t, profiles, scale, nil), 20261201, time.Minute, 10*time.Minute); err != nil {
				t.Fatal(err)
			}
			runtime.GC()
		})
	}
}

func TestProfileStateAndQuietRateUseAdmissibleProductionRepresentations(t *testing.T) {
	t.Parallel()
	at := time.Date(2030, 1, 1, 0, 0, 1, 0, time.UTC)
	body := profileStateBody("state-id", "run-id", 2, at)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if _, present := decoded["more"]; present {
		t.Fatalf("complete state carries more: %s", raw)
	}
	if decoded["project"] != "PROFILE1" || decoded["firstSeq"] != float64(2) || decoded["seq"] != float64(2) {
		t.Fatalf("state identity/sequences=%s", raw)
	}
	change := decoded["events"].([]any)[0].(map[string]any)["changes"].([]any)[0].(map[string]any)
	if change["field"] != "slot" || change["old"] != float64(1) || change["new"] != float64(2) {
		t.Fatalf("state change=%s", raw)
	}
	envelope, header, err := profileQuietRateEnvelope("phase", at.Add(-time.Hour), at, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.Topic != "notifications.envoy.github_rate._none.dispatch" || envelope.Source != "dispatch" || header.Get("Nats-Msg-Id") != envelope.SourceEventID || envelope.DedupeKey != envelope.SourceEventID {
		t.Fatalf("rate identity/header mismatch: %+v %v", envelope, header)
	}
	if err := validateProfileQuietRate(envelope, header); err != nil {
		t.Fatal(err)
	}
	header.Set("Nats-Msg-Id", "wrong")
	if err := validateProfileQuietRate(envelope, header); err == nil {
		t.Fatal("rate identity mutation accepted")
	}
}
