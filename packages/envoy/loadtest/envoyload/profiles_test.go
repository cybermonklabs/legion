package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const profileTestVersion = "provisional-measure-2026-12-01"

func committedTestProfiles(t *testing.T) *ProfilesFile {
	t.Helper()
	pf, err := CommittedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

func resolveTestProfile(t *testing.T, pf *ProfilesFile, scale string, axes map[string]float64) ResolvedProfile {
	t.Helper()
	resolved, err := ResolveProfile(pf, profileTestVersion, scale, axes)
	if err != nil {
		t.Fatal(err)
	}
	return resolved
}

func buildTestProfileSchedule(t *testing.T, resolved ResolvedProfile, seed int64) Schedule {
	t.Helper()
	resolved.construction = nil
	schedule, err := planRampedSchedule(resolved, seed, 97*time.Second, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return profileTestWindow(schedule, 97*time.Second, 20*time.Minute)
}

func TestEveryCommittedProfileVersionHoldsEveryAxis(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	for _, version := range pf.Versions {
		if len(version.Axes.fields()) != len(profileAxisNames) {
			t.Fatalf("version %s does not hold all 11 axes", version.Name)
		}
		if err := version.Axes.validate(); err != nil {
			t.Errorf("version %s: %v", version.Name, err)
		}
	}
	missing, err := os.ReadFile("testdata/profiles-missing-axis.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LoadProfiles(missing); err == nil || !strings.Contains(err.Error(), "question_map_per_s") {
		t.Fatalf("missing-axis error = %v, want question_map_per_s", err)
	}
	for _, test := range []struct{ name, old, replacement, want string }{
		{"schema", "schema: 1", "schema: 2", "schema"},
		{"empty version", "name: provisional-measure-2026-12-01", "name: ''", "version name"},
		{"empty scalar", "value: 2169", "value: 0", "live_sessions"},
		{"empty second basis", "source: \"measure-md 3.1; session census 2026-12-01 about 03:59Z\"", "source: source\n        assumed: ''", "live_sessions"},
		{"missing recipient value", "recipients: 0, share: 0.9253006604101495", "share: 0.9253006604101495", "recipients_per_message_by_kind"},
		{"unknown bucket field", "topics: 1, share: 0.07422775472568004", "topics: 1, share: 0.07422775472568004, extra: 1", "topics_per_session"},
		{"negative rate", "value: 21.25", "value: -1", "registrations_per_s"},
		{"missing value", "value: 85", "value: null", "question_map_per_s"},
		{"missing basis", "source: \"measure-md 3.1; session census 2026-12-01 about 03:59Z\"", "source: ''", "live_sessions"},
		{"two bases", "source: \"measure-md 3.1; session census 2026-12-01 about 03:59Z\"", "source: source\n        assumed: assumption", "live_sessions"},
		{"recipient shares", "recipients: 0, share: 0.9253006604101495", "recipients: 0, share: 0.80", "recipients_per_message_by_kind"},
		{"topic shares", "topics: 1, share: 0.07422775472568004", "topics: 1, share: 0.10", "topics_per_session"},
		{"empty families", "{github: 3.238029197080292, legion: 3.1932638164754956, dispatch: 1.47, agent: 1.7705603336809175, envoy_kept: 0.21970848800834206, envoy_resume: 0.49739311783107404, envoy_github_rate: 0.0248696558915537, slack: 0.006267153284671533, other: 3.8899082377476537}", "{}", "stored_per_s_by_family"},
		{"empty webhooks", "slack: {event_callback: 0.006267153284671533}", "slack: {}", "webhook_deliveries_per_s"},
		{"unknown YAML field", "schema: 1", "schema: 1\nunknown: true", "unknown"},
		{"missing role outcome", "delivered: 0.7712075471698113, ", "", "missing delivered"},
		{"foreign project count", "projects: 4", "projects: 5", "four projects"},
		{"missing turnover factor", "turnover_resume_factor: {value: 1.1,", "turnover_resume_factor: {value: 0,", "turnover_resume_factor"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data := strings.Replace(string(committedProfilesYAML), test.old, test.replacement, 1)
			if _, err := LoadProfiles([]byte(data)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadProfiles error = %v, want %s", err, test.want)
			}
		})
	}
	for _, test := range []struct {
		version, scale string
		multipliers    map[string]float64
		want           string
	}{
		{"missing", "1", nil, "version"},
		{profileTestVersion, "unknown", nil, "scale"},
		{profileTestVersion, "0", nil, "scale"},
		{profileTestVersion, "-2", nil, "scale"},
		{profileTestVersion, "NaN", nil, "scale"},
		{profileTestVersion, "1", map[string]float64{"unknown": 2}, "axis"},
		{profileTestVersion, "1", map[string]float64{"live_sessions": 0}, "multiplier"},
		{profileTestVersion, "1", map[string]float64{"live_sessions": -1}, "multiplier"},
		{profileTestVersion, "1", map[string]float64{"live_sessions": math.Inf(1)}, "multiplier"},
	} {
		if _, err := ResolveProfile(pf, test.version, test.scale, test.multipliers); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("ResolveProfile(%s, %s, %v) = %v, want %s", test.version, test.scale, test.multipliers, err, test.want)
		}
	}
}

func offeredTestStatistics(m OfferedMeasures) map[string]map[string]float64 {
	webhooks := make(map[string]float64)
	for route, events := range m.WebhookDeliveriesPerS {
		for event, value := range events {
			webhooks[route+"/"+event] = value
		}
	}
	return map[string]map[string]float64{
		"live_sessions":                   {"value": m.LiveSessions},
		"session_starts_and_ends_per_min": {"starts": m.SessionStartsAndEndsPerMin.Starts, "ends": m.SessionStartsAndEndsPerMin.Ends},
		"stored_per_s_by_family":          m.StoredPerSByFamily,
		"recipients_per_message_by_kind":  m.RecipientsPerMessageByKind,
		"registrations_per_s":             {"value": m.RegistrationsPerS},
		"topics_per_session":              {"mean": m.TopicsPerSession},
		"roles_held":                      {"value": m.RolesHeld},
		"role_sends_per_s":                {"value": m.RoleSendsPerS},
		"webhook_deliveries_per_s":        webhooks,
		"burst":                           {"value": m.Burst},
		"question_map_per_s":              {"value": m.QuestionMapPerS},
	}
}

func requireProfileRatio(t *testing.T, name string, got, want, tolerance float64) {
	t.Helper()
	if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-want) > math.Abs(want)*tolerance+1e-12 {
		t.Errorf("%s = %.12g, want %.12g within %.2f%%", name, got, want, tolerance*100)
	}
}

func TestEachAxisScalesAloneAndLeavesTheOthers(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	resolved := resolveTestProfile(t, pf, "1", nil)
	base := offeredTestStatistics(buildTestProfileSchedule(t, resolved, 731).measurePlanned())
	planned := func(axis string, rate float64) float64 {
		if axis == "webhook_deliveries_per_s" || axis == "stored_per_s_by_family" {
			return math.Round(rate*1200) / 1200
		}
		return rate
	}
	check := func(t *testing.T, resolved ResolvedProfile, actual map[string]map[string]float64) {
		t.Helper()
		target := profileStatistics(&resolved.Axes)
		values, shares := recipientShares(resolved.Axes.RecipientsPerMessageByKind.Value[RecipientServiceDurable])
		target["recipients_per_message_by_kind"][RecipientServiceDurable+"/mean"] = profileDistributionStatistics(values, shares)["mean"]
		for _, axis := range profileAxisNames {
			for statistic, got := range actual[axis] {
				key := statistic
				switch axis {
				case "session_starts_and_ends_per_min":
					key = "value"
				case "recipients_per_message_by_kind":
					key += "/mean"
				}
				requireProfileRatio(t, axis+"/"+statistic, got, planned(axis, target[axis][key]), 0.01)
			}
		}
	}
	check(t, resolved, base)
	for _, changed := range profileAxisNames {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			resolved := resolveTestProfile(t, pf, "1", map[string]float64{changed: 2})
			schedule := buildTestProfileSchedule(t, resolved, 731)
			actual := offeredTestStatistics(schedule.measurePlanned())
			check(t, resolved, actual)
			for _, axis := range profileAxisNames {
				if len(actual[axis]) != len(base[axis]) {
					t.Errorf("%s has %d statistics, want %d", axis, len(actual[axis]), len(base[axis]))
				}
			}
			if changed == "roles_held" && len(schedule.Roles) <= len(schedule.Sessions) {
				t.Fatal("doubled roles must exercise multiple roles per live session")
			}
			for _, role := range schedule.Roles {
				if role.Session < 0 || role.Session >= len(schedule.Sessions) {
					t.Fatalf("role %d has no live holder: %d", role.ID, role.Session)
				}
			}
		})
	}
}

func TestTheFirstVersionIsProvisional(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	first := pf.Versions[0]
	if first.Name != profileTestVersion || !first.Provisional {
		t.Fatalf("first version = %s (provisional=%v)", first.Name, first.Provisional)
	}
	if first.BuiltFrom != "2026-12-01 production measurement (measure-md)" {
		t.Errorf("built_from = %q", first.BuiltFrom)
	}
	for _, axis := range first.Axes.fields() {
		if (strings.TrimSpace(axis.source) == "") == (strings.TrimSpace(axis.assumed) == "") {
			t.Errorf("%s needs exactly one source or assumed basis", axis.name)
		}
	}
	if !strings.Contains(first.Axes.SessionStartsAndEndsPerMin.Assumed, "no direct start/end counter") {
		t.Fatal("turnover must state the limitation behind its assumption")
	}
	if !strings.Contains(first.Axes.QuestionMapPerS.Source, "register-md F-envoy-132") {
		t.Fatal("question-map source must identify its measured basis")
	}
}

func TestTheTenTimesProfileScalesEachGrowingAxisAndKeepsTheDistributions(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	original, err := json.Marshal(pf)
	if err != nil {
		t.Fatal(err)
	}
	base := resolveTestProfile(t, pf, "1", nil)
	for _, scale := range []string{"2", "4", "6", "8", "10"} {
		resolved := resolveTestProfile(t, pf, scale, nil)
		factor := float64(scale[0] - '0')
		if scale == "10" {
			factor = pf.Rules.TenTimes.Multiplier
		}
		before, after := profileStatistics(&base.Axes), profileStatistics(&resolved.Axes)
		for _, axis := range profileAxisNames {
			axisFactor := factor
			if slices.Contains(pf.Rules.TenTimes.Keep, axis) {
				axisFactor = 1
			}
			for statistic, value := range before[axis] {
				requireProfileRatio(t, scale+"/"+axis+"/"+statistic, after[axis][statistic], value*axisFactor, 1e-12)
			}
		}
		if !reflect.DeepEqual(base.Axes.RecipientsPerMessageByKind, resolved.Axes.RecipientsPerMessageByKind) || !reflect.DeepEqual(base.Axes.TopicsPerSession, resolved.Axes.TopicsPerSession) {
			t.Fatalf("scale %s changed a kept distribution", scale)
		}
	}
	isolated := resolveTestProfile(t, pf, "10", nil)
	isolated.Axes.StoredPerSByFamily.Value["github"] = 1
	isolated.Axes.RecipientsPerMessageByKind.Value["session"][0].Share = 1
	isolated.Axes.TopicsPerSession.Value[0].Topics = 99
	isolated.Axes.WebhookDeliveriesPerS.Value["github"]["push"] = 99
	after, err := json.Marshal(pf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, after) {
		t.Fatal("resolving or mutating a resolved profile changed committed values")
	}
}

func TestEachStressProfileChangesItsOwnAxisAlone(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	ten := resolveTestProfile(t, pf, "10", nil)
	base := profileStatistics(&ten.Axes)
	for _, stress := range []string{"fanout", "topics"} {
		t.Run(stress, func(t *testing.T) {
			t.Parallel()
			resolved := resolveTestProfile(t, pf, stress, nil)
			actual := profileStatistics(&resolved.Axes)
			rule := pf.Rules.Stress[stress]
			for _, axis := range profileAxisNames {
				for statistic, value := range base[axis] {
					factor := 1.0
					if axis == rule.Axis && !(stress == "fanout" && strings.HasPrefix(statistic, "role/")) {
						factor = rule.Multiplier
					}
					requireProfileRatio(t, axis+"/"+statistic, actual[axis][statistic], value*factor, 1e-12)
				}
			}
			if stress == "fanout" {
				for kind, buckets := range ten.Axes.RecipientsPerMessageByKind.Value {
					factor := rule.Multiplier
					if kind == "role" {
						factor = 1
					}
					for i, bucket := range buckets {
						got := resolved.Axes.RecipientsPerMessageByKind.Value[kind][i]
						if got.Share != bucket.Share || got.Recipients != bucket.Recipients*factor {
							t.Errorf("%s bucket %d changed shape: %+v -> %+v", kind, i, bucket, got)
						}
					}
				}
				resolved.construction = nil
				schedule, err := planRampedSchedule(resolved, 731, 0, 3*time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				offered := schedule.measurePlanned()
				for _, kind := range profileRecipientKinds {
					values, shares := recipientShares(resolved.Axes.RecipientsPerMessageByKind.Value[kind])
					requireProfileRatio(t, "offered/"+kind, offered.RecipientsPerMessageByKind[kind], profileDistributionStatistics(values, shares)["mean"], 0.01)
				}
			} else {
				for i, bucket := range ten.Axes.TopicsPerSession.Value {
					got := resolved.Axes.TopicsPerSession.Value[i]
					if got.Share != bucket.Share || got.Topics != bucket.Topics*rule.Multiplier {
						t.Errorf("topic bucket %d changed shape: %+v -> %+v", i, bucket, got)
					}
				}
			}
		})
	}
}

func TestTheCompareCommandNamesEachAxisPastTwentyPercent(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	data, err := os.ReadFile("testdata/traffic-one-axis-25.json")
	if err != nil {
		t.Fatal(err)
	}
	var traffic TrafficReading
	if err := json.Unmarshal(data, &traffic); err != nil {
		t.Fatal(err)
	}
	comparisons, err := CompareProfileWithTraffic(pf, profileTestVersion, traffic)
	if err != nil {
		t.Fatal(err)
	}
	if len(comparisons) != 11 {
		t.Fatalf("compared %d axes, want 11", len(comparisons))
	}
	var flagged []string
	for _, comparison := range comparisons {
		if comparison.ExceedsTwentyPercent {
			flagged = append(flagged, comparison.Axis)
		}
	}
	if !reflect.DeepEqual(flagged, []string{"registrations_per_s"}) {
		t.Fatalf("flagged axes = %v, want only registrations_per_s", flagged)
	}
	var output bytes.Buffer
	if err := runProfilesCommand([]string{"compare", "-version", profileTestVersion, "-traffic", "testdata/traffic-one-axis-25.json"}, &output); err == nil || !strings.Contains(err.Error(), "registrations_per_s") {
		t.Fatalf("compare command error = %v, want registrations_per_s", err)
	}
	if strings.Count(output.String(), "PAST 20%") != 1 || !strings.Contains(output.String(), "registrations_per_s: PAST 20%") {
		t.Fatalf("wrong compare report:\n%s", output.String())
	}
	for _, axis := range profileAxisNames {
		if !strings.Contains(output.String(), axis+": ") {
			t.Errorf("report omitted %s", axis)
		}
	}
	for i := range traffic.Quantities {
		if traffic.Quantities[i].ID == "T10" {
			traffic.Quantities[i].Value = 21.25
		}
	}
	comparisons, err = CompareProfileWithTraffic(pf, profileTestVersion, traffic)
	if err != nil {
		t.Fatal(err)
	}
	for _, comparison := range comparisons {
		if comparison.ExceedsTwentyPercent {
			t.Errorf("matching traffic flagged %s", comparison.Axis)
		}
	}
	matching, err := json.Marshal(traffic)
	if err != nil {
		t.Fatal(err)
	}
	matchingPath := filepath.Join(t.TempDir(), "matching.json")
	if err := os.WriteFile(matchingPath, matching, 0o600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := runProfilesCommand([]string{"compare", "-version", profileTestVersion, "-traffic", matchingPath}, &output); err != nil {
		t.Fatalf("matching command: %v", err)
	}
	if strings.Contains(output.String(), "PAST 20%") {
		t.Fatalf("matching traffic has a flagged axis:\n%s", output.String())
	}
	output.Reset()
	if err := runProfilesCommand([]string{"show", "-version", profileTestVersion, "-scale", "fanout", "-profiles", "profiles.yaml"}, &output); err != nil {
		t.Fatal(err)
	}
	var shown ResolvedProfile
	if err := json.Unmarshal(output.Bytes(), &shown); err != nil || shown.Scale != "fanout" || shown.Version != profileTestVersion {
		t.Fatalf("show result = %+v, error %v", shown, err)
	}
	for i := range traffic.Quantities {
		if traffic.Quantities[i].ID == "T10" {
			traffic.Quantities[i].Value = 21.25 * 1.2
		}
	}
	comparisons, err = CompareProfileWithTraffic(pf, profileTestVersion, traffic)
	if err != nil {
		t.Fatal(err)
	}
	for _, comparison := range comparisons {
		if comparison.ExceedsTwentyPercent {
			t.Errorf("exactly 20%% flagged %s", comparison.Axis)
		}
	}
	incomplete := traffic
	incomplete.Quantities = slices.DeleteFunc(slices.Clone(traffic.Quantities), func(q TrafficQuantity) bool { return q.ID == "T1" && q.Family == "github" })
	if _, err := CompareProfileWithTraffic(pf, profileTestVersion, incomplete); err == nil || !strings.Contains(err.Error(), "stored_per_s_by_family") {
		t.Fatalf("incomplete traffic error = %v", err)
	}
}

func TestTheSameSeedGivesTheSameSchedule(t *testing.T) {
	t.Parallel()
	resolved := resolveTestProfile(t, committedTestProfiles(t), "1", nil)
	first, err := planRampedSchedule(resolved, 841, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := planRampedSchedule(resolved, 841, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("the same seed changed the schedule")
	}
	other, err := planRampedSchedule(resolved, 842, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, other) {
		t.Fatal("a different seed did not change the schedule")
	}
	if _, err := BuildSchedule(resolved, 0, 5*time.Minute); err == nil || !strings.Contains(err.Error(), "seed") {
		t.Fatalf("zero seed error = %v", err)
	}
	before := first.measurePlanned()
	first.Registrations = nil
	first.QuestionMaps = nil
	after := first.measurePlanned()
	if before.RegistrationsPerS == 0 || before.QuestionMapPerS == 0 || after.RegistrationsPerS != 0 || after.QuestionMapPerS != 0 {
		t.Fatal("planning did not measure generated registration and question-map events")
	}
}

func profileTestWindow(schedule Schedule, start, duration time.Duration) Schedule {
	window := Schedule{
		Version: schedule.Version, Scale: schedule.Scale, Seed: schedule.Seed, Duration: duration,
		Sessions: schedule.Sessions, Roles: schedule.Roles,
	}
	end := start + duration
	for _, action := range schedule.Churn {
		if action.At >= start && action.At < end {
			action.At -= start
			window.Churn = append(window.Churn, action)
		}
	}
	for _, action := range schedule.Registrations {
		if action.At >= start && action.At < end {
			action.At -= start
			window.Registrations = append(window.Registrations, action)
		}
	}
	for _, action := range schedule.Messages {
		if action.At >= start && action.At < end {
			action.At -= start
			window.Messages = append(window.Messages, action)
		}
	}
	for _, action := range schedule.RoleSends {
		if action.At >= start && action.At < end {
			action.At -= start
			window.RoleSends = append(window.RoleSends, action)
		}
	}
	for _, action := range schedule.Webhooks {
		if action.At >= start && action.At < end {
			action.At -= start
			window.Webhooks = append(window.Webhooks, action)
		}
	}
	for _, at := range schedule.QuestionMaps {
		if at >= start && at < end {
			window.QuestionMaps = append(window.QuestionMaps, at-start)
		}
	}
	return window
}

func profileTestActionTimes(schedule Schedule) map[string][]time.Duration {
	times := map[string][]time.Duration{"question-map": schedule.QuestionMaps}
	for _, action := range schedule.Churn {
		times["churn"] = append(times["churn"], action.At)
	}
	for _, action := range schedule.Registrations {
		times["registration"] = append(times["registration"], action.At)
	}
	for _, action := range schedule.Messages {
		times["stored/"+action.Family] = append(times["stored/"+action.Family], action.At)
	}
	for _, action := range schedule.RoleSends {
		times["role-send"] = append(times["role-send"], action.At)
	}
	for _, action := range schedule.Webhooks {
		key := "webhook/" + action.Route + "/" + action.Event
		times[key] = append(times[key], action.At)
	}
	return times
}

func TestRampedSchedulePreservesTheSteadyWindow(t *testing.T) {
	pf := committedTestProfiles(t)
	const seed = 731
	const steady = 20 * time.Minute
	for _, burstMultiplier := range []float64{1, 2} {
		resolved := resolveTestProfile(t, pf, "1", map[string]float64{"burst": burstMultiplier})
		resolved.construction = nil
		raw, err := planRampedSchedule(resolved, seed, 0, steady)
		if err != nil {
			t.Fatal(err)
		}
		for _, ramp := range []time.Duration{0, time.Nanosecond, 23 * time.Second, 97 * time.Second, 20 * time.Minute} {
			t.Run(fmt.Sprintf("burst-%g/ramp-%s", burstMultiplier, ramp), func(t *testing.T) {
				schedule, err := planRampedSchedule(resolved, seed, ramp, steady)
				if err != nil {
					t.Fatal(err)
				}
				if schedule.Duration != ramp+steady {
					t.Fatalf("duration = %s, want %s", schedule.Duration, ramp+steady)
				}
				window := profileTestWindow(schedule, ramp, steady)
				if !reflect.DeepEqual(window, raw) {
					t.Fatal("ramp changed steady actions, offsets, populations or recipient/topic assignments")
				}
				got, want := window.measurePlanned(), raw.measurePlanned()
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("steady rates from action offsets = %+v, want %+v", got, want)
				}
				if count := len(profileTestActionTimes(window)["webhook/slack/event_callback"]); count != 8 {
					t.Errorf("steady rare Slack events = %d, want 8 over twenty minutes", count)
				}
				minutes := make(map[time.Duration]int)
				for _, action := range schedule.Messages {
					if action.At >= ramp {
						minutes[(action.At-ramp)/time.Minute]++
					}
				}
				busiest := 0
				for minute, count := range minutes {
					busiest = max(busiest, count)
					if count == int(resolved.Axes.Burst.Value) && ramp+(minute+1)*time.Minute > schedule.Duration {
						t.Fatal("burst is not contained in a full steady minute")
					}
				}
				if busiest != int(resolved.Axes.Burst.Value) {
					t.Errorf("steady burst = %d, want %g", busiest, resolved.Axes.Burst.Value)
				}
				for kind, times := range profileTestActionTimes(schedule) {
					if !slices.IsSorted(times) {
						t.Errorf("%s actions are not sorted", kind)
					}
					for _, at := range times {
						if at < 0 || at >= schedule.Duration {
							t.Fatalf("%s at %s is outside [0, %s)", kind, at, schedule.Duration)
						}
					}
				}
			})
		}
		if burstMultiplier == 1 {
			old, err := planRampedSchedule(resolved, seed, 0, 2*steady)
			if err != nil {
				t.Fatal(err)
			}
			if len(profileTestWindow(old, steady, steady).Messages) == len(raw.Messages) {
				t.Fatal("regression input no longer distinguishes total-duration generation from the steady budget")
			}
		}
	}
}

func TestRampedScheduleRaisesEveryActionRateLinearly(t *testing.T) {
	resolved := resolveTestProfile(t, committedTestProfiles(t), "1", nil)
	resolved.construction = nil
	const ramp = 4 * time.Minute
	schedule, err := planRampedSchedule(resolved, 917, ramp, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	rates := map[string]float64{
		"churn":        resolved.Axes.SessionStartsAndEndsPerMin.Value / 60,
		"registration": resolved.Axes.RegistrationsPerS.Value,
		"role-send":    resolved.Axes.RoleSendsPerS.Value,
		"question-map": resolved.Axes.QuestionMapPerS.Value,
	}
	for family, rate := range resolved.Axes.StoredPerSByFamily.Value {
		rates["stored/"+family] = rate
	}
	for route, events := range resolved.Axes.WebhookDeliveriesPerS.Value {
		for event, rate := range events {
			rates["webhook/"+route+"/"+event] = rate
		}
	}
	rampTimes := profileTestActionTimes(profileTestWindow(schedule, 0, ramp))
	for kind, rate := range rates {
		times := rampTimes[kind]
		want := rate * ramp.Seconds() / 2
		if math.Abs(float64(len(times))-want) > 1 {
			t.Errorf("%s ramp actions = %d, want half-rate integral %g within one action", kind, len(times), want)
		}
		first, last := 0, 0
		for _, at := range times {
			if at < ramp/4 {
				first++
			}
			if at >= ramp*3/4 {
				last++
			}
		}
		if len(times) >= 16 {
			if math.Abs(float64(first)-float64(len(times))/16) > 2 || math.Abs(float64(last)-float64(len(times))*7/16) > 2 {
				t.Errorf("%s quarter counts = %d then %d of %d, want linear ramp shares 1/16 then 7/16", kind, first, last, len(times))
			}
			if last <= first*3 {
				t.Errorf("%s jumps to a flat rate: first quarter %d, last quarter %d", kind, first, last)
			}
		}
	}
}

func TestRampedScheduleIsDeterministicAndRejectsInvalidWindows(t *testing.T) {
	resolved := resolveTestProfile(t, committedTestProfiles(t), "1", nil)
	abstract := resolved
	abstract.construction = nil
	first, err := planRampedSchedule(abstract, 841, 73*time.Second, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	second, err := planRampedSchedule(abstract, 841, 73*time.Second, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("the same seed changed the ramped schedule")
	}
	other, err := planRampedSchedule(abstract, 842, 73*time.Second, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, other) {
		t.Fatal("a different seed did not change the ramped schedule")
	}
	raw, err := planRampedSchedule(abstract, 841, 0, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(profileTestWindow(first, 73*time.Second, raw.Duration), raw) {
		t.Fatal("non-minute steady duration changed its raw schedule")
	}
	for _, test := range []struct {
		name         string
		seed         int64
		ramp, steady time.Duration
	}{
		{"zero seed", 0, time.Minute, 20 * time.Minute},
		{"negative ramp", 841, -time.Nanosecond, 20 * time.Minute},
		{"zero steady", 841, time.Minute, 0},
		{"negative steady", 841, time.Minute, -time.Minute},
		{"incomplete steady minute", 841, 20 * time.Minute, time.Minute - time.Nanosecond},
		{"duration overflow", 841, time.Duration(1<<63 - 1), time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := buildRampedSchedule(resolved, test.seed, test.ramp, test.steady); err == nil {
				t.Fatal("invalid window was accepted")
			}
		})
	}
	for _, burst := range []float64{1, 1e9} {
		resolved.Axes.Burst.Value = burst
		_, rawErr := BuildSchedule(resolved, 841, 20*time.Minute)
		_, rampedErr := buildRampedSchedule(resolved, 841, 20*time.Minute, 20*time.Minute)
		if rawErr == nil || rampedErr == nil || rawErr.Error() != rampedErr.Error() {
			t.Errorf("burst %g: raw error %v, ramped error %v", burst, rawErr, rampedErr)
		}
	}
}

func profileControlSource(t *testing.T, source []byte) []byte {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "profiles.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	var kept []ast.Decl
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok {
			switch function.Name.Name {
			case "LoadProfiles", "CommittedProfiles", "UnmarshalYAML", "checkProfileScalarYAML", "checkProfileBucketYAML", "RunProfilesCommand", "runProfilesCommand", "BuildSchedule", "buildRampedSchedule", "MeasureOffered":
				continue
			}
		}
		if general, ok := declaration.(*ast.GenDecl); ok {
			if general.Tok == token.IMPORT {
				continue
			}
			if general.Tok == token.VAR && len(general.Specs) == 1 {
				if value, ok := general.Specs[0].(*ast.ValueSpec); ok && len(value.Names) == 1 && value.Names[0].Name == "committedProfilesYAML" {
					continue
				}
			}
		}
		kept = append(kept, declaration)
	}
	file.Decls, file.Imports = kept, nil
	var output bytes.Buffer
	if err := format.Node(&output, fset, file); err != nil {
		t.Fatal(err)
	}
	imports := `package envoyload

import (
    "cmp"
    "encoding/json"
    "errors"
    "fmt"
    "hash/fnv"
    "maps"
    "math"
    "math/rand/v2"
    "slices"
    "strconv"
    "strings"
    "time"
)`
	return []byte(strings.Replace(output.String(), "package envoyload", imports, 1) +
		fmt.Sprintf("\nconst RecipientServiceDurable = %q\n", RecipientServiceDurable))
}

func profileControlCommand(t *testing.T, dir string, environment []string, name string, args ...string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, name, args...)
	command.Dir, command.Env = dir, environment
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, output)
	}
	return output
}

func TestHarnessControlsApplyBeforeTheHarnessBuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	relative := filepath.FromSlash("packages/envoy/loadtest/envoyload")
	dir := filepath.Join(root, relative)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	source, err := os.ReadFile("profiles.go")
	if err != nil {
		t.Fatal(err)
	}
	patch, err := os.ReadFile("controls/h-v-profiles-coupled-axes.patch")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "profiles.go"), source)
	write(filepath.Join(dir, "profiles.yaml"), committedProfilesYAML)
	write(filepath.Join(dir, "planning_control.go"), []byte(`package envoyload

import "time"

type resolvedSchedule struct{}

func buildPeakPhysicalSchedule(ResolvedProfile, int64, time.Duration, time.Duration) (Schedule, error) {
    panic("the abstract profile control must not construct a physical schedule")
}

func ControlPlannedRegistrations(profile ResolvedProfile, seed int64, duration time.Duration) (float64, error) {
    schedule, err := planRampedSchedule(profile, seed, 0, duration)
    if err != nil { return 0, err }
    return schedule.measurePlanned().RegistrationsPerS, nil
}
`))
	patchPath := filepath.Join(root, "control.patch")
	write(patchPath, patch)
	write(filepath.Join(root, "go.mod"), []byte("module example.test/profilescontrol\n\ngo 1.23.0\n"))
	if err := os.MkdirAll(filepath.Join(root, "driver"), 0o755); err != nil {
		t.Fatal(err)
	}
	resolved := resolveTestProfile(t, committedTestProfiles(t), "1", nil)
	data, err := json.Marshal(resolved)
	if err != nil {
		t.Fatal(err)
	}
	driver := fmt.Sprintf(`package main
import (
    "encoding/json"
    "fmt"
    "os"
    "time"
    p "example.test/profilescontrol/packages/envoy/loadtest/envoyload"
)
func main() {
    var profile p.ResolvedProfile
    if err := json.Unmarshal([]byte(%q), &profile); err != nil { panic(err) }
    before, err := p.ControlPlannedRegistrations(profile, 917, 5*time.Minute)
    if err != nil { panic(err) }
    profile.Axes.LiveSessions.Value *= 2
    after, err := p.ControlPlannedRegistrations(profile, 917, 5*time.Minute)
    if err != nil { panic(err) }
    if err := json.NewEncoder(os.Stdout).Encode([]float64{before, after}); err != nil { panic(fmt.Sprint(err)) }
}
`, string(data))
	write(filepath.Join(root, "driver", "main.go"), []byte(driver))
	environment := make([]string, 0, len(os.Environ())+10)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains([]string{"GOPROXY", "GOSUMDB", "GOTOOLCHAIN", "GOWORK", "GOENV", "GOFLAGS", "GOOS", "GOARCH", "CGO_ENABLED", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"}, key) {
			environment = append(environment, entry)
		}
	}
	environment = append(environment, "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOENV=off", "GOFLAGS=", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	profileControlCommand(t, root, environment, "git", "init", "--quiet")
	profileControlCommand(t, root, environment, "git", "apply", "--check", patchPath)
	buildAndMeasure := func() []float64 {
		t.Helper()
		full, err := os.ReadFile(filepath.Join(dir, "profiles.go"))
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(dir, "profiles.go"), profileControlSource(t, full))
		binary := filepath.Join(root, "profile-control")
		profileControlCommand(t, root, environment, "go", "build", "-o", binary, "./driver")
		output := profileControlCommand(t, root, environment, binary)
		var measures []float64
		if err := json.Unmarshal(output, &measures); err != nil || len(measures) != 2 {
			t.Fatalf("control measures %q: %v", output, err)
		}
		return measures
	}
	unpatched := buildAndMeasure()
	requireProfileRatio(t, "unpatched registrations after doubling live_sessions", unpatched[1], unpatched[0], 0.01)
	write(filepath.Join(dir, "profiles.go"), source)
	profileControlCommand(t, root, environment, "git", "apply", patchPath)
	patched := buildAndMeasure()
	requireProfileRatio(t, "patched baseline", patched[0], unpatched[0], 0.01)
	requireProfileRatio(t, "patched registrations after doubling live_sessions", patched[1], patched[0]*2, 0.01)
	if patched[1] <= unpatched[1]*1.5 {
		t.Fatal("the coupled-axes control was not detected by the compiled schedule")
	}
}

func TestBuildScheduleResolvesFeasibleProfilesAndRefusesInfeasibleOnes(t *testing.T) {
	t.Parallel()
	profiles := committedTestProfiles(t)
	abstract := resolveTestProfile(t, profiles, "1", nil)
	abstract.construction = nil
	checkBuildScheduleProfile(t, profiles, "1")
	for _, axis := range profileAxisNames {
		t.Run(axis, func(t *testing.T) {
			profile := resolveTestProfile(t, profiles, "1", map[string]float64{axis: 2})
			schedule, err := BuildSchedule(profile, 731, 20*time.Minute)
			if err != nil {
				t.Fatalf("accepted independently doubled profile cannot execute: %v", err)
			}
			want, got := profileComponents(profile.Axes), offeredComponents(schedule.MeasureOffered())
			for _, component := range profileAxisNames {
				if differences := axisDiffers(got, want, component, 1, 0.2); len(differences) > 0 {
					t.Errorf("%s", differences)
				}
			}
		})
	}
	planned, err := planRampedSchedule(abstract, 731, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if got := planned.MeasureOffered(); !reflect.DeepEqual(got, OfferedMeasures{}) {
		t.Fatalf("unresolved plan MeasureOffered = %+v, want empty OfferedMeasures", got)
	}
	feasible := ResolvedProfile{
		Version: "physical-feasible-fixture", Scale: "1",
		Axes: ProfileAxes{
			LiveSessions:               ScalarAxis{Value: 4, Assumed: "fixture"},
			SessionStartsAndEndsPerMin: ScalarAxis{Value: 1, Assumed: "fixture"},
			StoredPerSByFamily:         MapAxis{Value: map[string]float64{"agent": 0.2, "github": 0.8}, Assumed: "fixture"},
			RecipientsPerMessageByKind: RecipientsAxis{Value: map[string][]RecipientBucket{
				RecipientSession:        {{Recipients: 0, Share: 0.75}, {Recipients: 1, Share: 0.15}, {Recipients: 2, Share: 0.10}},
				RecipientRole:           {{Recipients: 0, Share: 0.90}, {Recipients: 1, Share: 0.10}},
				RecipientServiceDurable: {{Recipients: 1, Share: 0.50}, {Recipients: 2, Share: 0.50}},
			}, Assumed: "fixture"},
			RegistrationsPerS:     ScalarAxis{Value: 0.2, Assumed: "fixture"},
			TopicsPerSession:      TopicsAxis{Value: []TopicBucket{{Topics: 2, Share: 1}}, Assumed: "fixture"},
			RolesHeld:             ScalarAxis{Value: 1, Assumed: "fixture"},
			RoleSendsPerS:         ScalarAxis{Value: 0.1, Assumed: "fixture"},
			WebhookDeliveriesPerS: WebhooksAxis{Value: map[string]map[string]float64{"github": {"push": 0.1}}, Assumed: "fixture"},
			Burst:                 ScalarAxis{Value: 60, Assumed: "fixture"},
			QuestionMapPerS:       ScalarAxis{Value: 0.1, Assumed: "fixture"},
		},
	}
	first, err := BuildSchedule(feasible, 731, time.Minute)
	if err != nil {
		t.Fatalf("feasible BuildSchedule failed: %v", err)
	}
	second, err := BuildSchedule(feasible, 731, time.Minute)
	if err != nil {
		t.Fatalf("repeated feasible BuildSchedule failed: %v", err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("feasible BuildSchedule is not deterministic for one seed")
	}
	if len(first.RoleSends) != 0 {
		t.Errorf("feasible BuildSchedule kept %d separate RoleSends alongside role messages, want none", len(first.RoleSends))
	}
	got := first.MeasureOffered()
	requireProfileRatio(t, "github stores/s", got.StoredPerSByFamily["github"], 0.8, 1e-9)
	requireProfileRatio(t, "agent stores/s", got.StoredPerSByFamily["agent"], 0.2, 1e-9)
	requireProfileRatio(t, "role sends/s", got.RoleSendsPerS, 0.1, 1e-9)
	requireProfileRatio(t, "session recipients", got.RecipientsPerMessageByKind[RecipientSession], 0.35, 1e-9)
	requireProfileRatio(t, "role recipients", got.RecipientsPerMessageByKind[RecipientRole], 0.10, 1e-9)
	requireProfileRatio(t, "service recipients", got.RecipientsPerMessageByKind[RecipientServiceDurable], 1.5, 1e-9)
	changed := false
	for _, message := range first.Messages {
		if message.Family != "github" {
			continue
		}
		ids := physicalRecipientIDs(message, RecipientSession)
		if len(ids) == 0 {
			continue
		}
		first.resolved.sessionTopics[ids[0]] = physicalTopics(nil, 2)
		changed = true
		break
	}
	if !changed {
		t.Fatal("feasible fixture has no followed GitHub publication")
	}
	if err := first.validatePhysical(); err == nil || !strings.Contains(err.Error(), "realizes session recipients") {
		t.Fatalf("changed actual follows were accepted against planned recipients: %v", err)
	}
}

func checkBuildScheduleProfile(t *testing.T, profiles *ProfilesFile, scale string) {
	t.Helper()
	profile := resolveTestProfile(t, profiles, scale, nil)
	schedule, err := BuildSchedule(profile, 731, 20*time.Minute)
	if err != nil {
		t.Fatalf("accepted profile cannot execute: %v", err)
	}
	want, got := profileComponents(profile.Axes), offeredComponents(schedule.MeasureOffered())
	for _, axis := range profileAxisNames {
		if differences := axisDiffers(got, want, axis, 1, 0.2); len(differences) > 0 {
			t.Errorf("%s", differences)
		}
	}
}

func TestTenTimesBuildSchedulePreservesOfferedComponents(t *testing.T) {
	checkBuildScheduleProfile(t, committedTestProfiles(t), "10")
}

func TestFanoutBuildSchedulePreservesOfferedComponents(t *testing.T) {
	checkBuildScheduleProfile(t, committedTestProfiles(t), "fanout")
}

func TestTopicsBuildSchedulePreservesOfferedComponents(t *testing.T) {
	checkBuildScheduleProfile(t, committedTestProfiles(t), "topics")
}

func TestSchedulePlanAndRuntimeAgreeOnFeasibleWindows(t *testing.T) {
	profiles := committedTestProfiles(t)
	for _, test := range []struct {
		scale                 string
		stores, minute, burst int
	}{
		{"1", 4293, 1798, 3595},
		{"10", 42930, 17980, 35952},
	} {
		t.Run("window at scale "+test.scale, func(t *testing.T) {
			const seed, ramp = 20261201, time.Minute
			profile := resolveTestProfile(t, profiles, test.scale, nil)
			for _, window := range []struct {
				steady   time.Duration
				accepted bool
			}{{3 * time.Minute, false}, {5 * time.Minute, true}} {
				planned, planErr := planRampedSchedule(profile, seed, ramp, window.steady)
				built, buildErr := buildRampedSchedule(profile, seed, ramp, window.steady)
				if (planErr == nil) != window.accepted || (buildErr == nil) != window.accepted {
					t.Fatalf("a %s window: the plan returned %v and the runtime construction %v, want accepted %t from both", window.steady, planErr, buildErr, window.accepted)
				}
				if !reflect.DeepEqual(planned, built) {
					t.Fatalf("a %s window: the plan is not the schedule the runtime runs", window.steady)
				}
				if !window.accepted {
					continue
				}
				stores, minutes := 0, make([]int, 5)
				for _, message := range built.Messages {
					if message.At >= ramp {
						stores++
						minutes[(message.At-ramp)/time.Minute]++
					}
				}
				busiest := 0
				for i := range len(minutes) - 1 {
					busiest = max(busiest, minutes[i]+minutes[i+1])
				}
				if stores != test.stores || slices.Max(minutes) != test.minute || busiest != test.burst {
					t.Fatalf("steady minutes store %v, want %d stores, %d in the busiest minute and %d in the busiest two", minutes, test.stores, test.minute, test.burst)
				}
			}
		})
	}
}

func TestTrafficComparisonUsesDeclaredHistogramWhenOptionalTargetsAreAbsent(t *testing.T) {
	t.Parallel()
	profiles := committedTestProfiles(t)
	axes := &profiles.Versions[0].Axes
	axes.RecipientsPerMessageByKind.ServiceMean = ScalarAxis{}
	axes.WebhookDeliveriesPerS.GitHubBusiestMinute = ScalarAxis{}
	wantService := profileDistributionStatistics(recipientShares(axes.RecipientsPerMessageByKind.Value[RecipientServiceDurable]))["mean"]
	raw, err := os.ReadFile("testdata/traffic-one-axis-25.json")
	if err != nil {
		t.Fatal(err)
	}
	var traffic TrafficReading
	if err := json.Unmarshal(raw, &traffic); err != nil {
		t.Fatal(err)
	}
	traffic.Quantities = slices.DeleteFunc(traffic.Quantities, func(q TrafficQuantity) bool {
		return q.ID == "T14" && q.Window == "busiest_minute"
	})
	serviceIndex := -1
	for i := range traffic.Quantities {
		q := &traffic.Quantities[i]
		if q.ID == "T10" {
			q.Value = axes.RegistrationsPerS.Value
		}
		if q.ID == "T3" && q.Kind == RecipientServiceDurable {
			q.Value = wantService
			serviceIndex = i
		}
	}
	if serviceIndex < 0 {
		t.Fatal("traffic fixture has no service-recipient measurement")
	}
	check := func(want []string) {
		t.Helper()
		comparisons, err := CompareProfileWithTraffic(profiles, profiles.Versions[0].Name, traffic)
		if err != nil {
			t.Fatal(err)
		}
		var flagged []string
		for _, comparison := range comparisons {
			if comparison.ExceedsTwentyPercent {
				flagged = append(flagged, comparison.Axis)
			}
		}
		if !slices.Equal(flagged, want) {
			t.Fatalf("flagged axes = %v, want %v", flagged, want)
		}
	}
	check(nil)
	traffic.Quantities[serviceIndex].Value = wantService * 1.25
	check([]string{"recipients_per_message_by_kind"})
}

func TestPhysicalFollowsKeepPrivatePermissionsPerSession(t *testing.T) {
	t.Parallel()
	own := "notifications.agent." + scheduleSessionID(0)
	ordinary := "notifications.load.shared"
	schedule := Schedule{
		Seed: 731, Duration: time.Minute,
		Sessions: []ProfileSession{{ID: 0, Topics: 1}, {ID: 1, Topics: 1}},
		resolved: &resolvedSchedule{sessionTopics: map[int][]string{0: {own}, 1: {ordinary}}},
	}
	if err := schedule.validatePhysical(); err != nil {
		t.Fatal(err)
	}
	schedule.resolved.sessionTopics[1] = []string{own}
	if err := schedule.validatePhysical(); err == nil || !strings.Contains(err.Error(), "cannot follow private topic") {
		t.Fatalf("a previous owner's permission allowed another session to follow its subject: %v", err)
	}
	schedule.resolved.sessionTopics[1] = []string{ordinary}
	schedule.Registrations = []ProfileRegistration{{Session: 1, Topics: 1, At: time.Second}}
	schedule.resolved.registrationTopics = [][]string{{own}}
	if err := schedule.validatePhysical(); err == nil || !strings.Contains(err.Error(), "cannot follow private topic") {
		t.Fatalf("a replacement registration inherited another session's permission: %v", err)
	}
}
