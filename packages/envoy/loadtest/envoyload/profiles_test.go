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
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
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

func profileConstructionBlock() string {
	_, block, _ := strings.Cut(string(committedProfilesYAML), "    construction:\n")
	block, _, _ = strings.Cut(block, "    axes:\n")
	return "    construction:\n" + block
}

func TestEveryCommittedProfileVersionHoldsEveryAxis(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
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
		{"no mark and no 7-day reading", "provisional: true", "provisional: false", "seven_day_reading"},
		{"a mark left out and no 7-day reading", "    provisional: true\n", "", "seven_day_reading"},
		{"a reading under 7 days", "provisional: true", "provisional: false\n    seven_day_reading: {from: 2026-12-14T00:00:00Z, to: 2026-12-20T23:59:59Z, source: measure}", "seven_day_reading"},
		{"a reading with no source", "provisional: true", "provisional: false\n    seven_day_reading: {from: 2026-12-14T00:00:00Z, to: 2026-12-21T00:00:00Z}", "seven_day_reading"},
		{"no construction", profileConstructionBlock(), "", "construction"},
		{"a ten-times rule that keeps a growing axis", "keep: [recipients_per_message_by_kind, topics_per_session]", "keep: [recipients_per_message_by_kind, topics_per_session, live_sessions]", "ten_times keeps"},
		{"a ten-times rule that scales a distribution", "keep: [recipients_per_message_by_kind, topics_per_session]", "keep: [topics_per_session]", "ten_times keeps"},
		{"a stress factor of 1", "axis: topics_per_session\n      multiplier: 5", "axis: topics_per_session\n      multiplier: 1", "stress topics"},
		{"a stress factor under 1", "axis: recipients_per_message_by_kind\n      multiplier: 5", "axis: recipients_per_message_by_kind\n      multiplier: 0.5", "stress fanout"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			data := strings.Replace(string(committedProfilesYAML), test.old, test.replacement, 1)
			if _, err := LoadProfiles([]byte(data)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("LoadProfiles error = %v, want %s", err, test.want)
			}
		})
	}
	read := strings.Replace(string(committedProfilesYAML), "provisional: true", "provisional: false\n    seven_day_reading: {from: 2026-12-14T00:00:00Z, to: 2026-12-21T00:00:00Z, source: measure}", 1)
	if loaded, err := LoadProfiles([]byte(read)); err != nil || loaded.Versions[0].Provisional {
		t.Errorf("a version built from a 7-day reading: %v, want it loaded without the mark", err)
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
		{profileTestVersion, "1", map[string]float64{"stored_per_s_by_family": 2, "recipients_per_message_by_kind": 2}, "overwrites"},
		{profileTestVersion, "1", map[string]float64{"stored_per_s_by_family": 2, "webhook_deliveries_per_s": 2}, "overwrites"},
		{profileTestVersion, "1", map[string]float64{"stored_per_s_by_family": 2, "session_starts_and_ends_per_min": 2}, "overwrites"},
		{profileTestVersion, "1", map[string]float64{"recipients_per_message_by_kind": 2, "webhook_deliveries_per_s": 2}, "overwrites"},
		{profileTestVersion, "1", map[string]float64{"recipients_per_message_by_kind": 2, "session_starts_and_ends_per_min": 2}, "overwrites"},
		{profileTestVersion, "1", map[string]float64{"stored_per_s_by_family": 2, "role_sends_per_s": 0.5}, "overwrites"},
	} {
		if _, err := ResolveProfile(pf, test.version, test.scale, test.multipliers); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("ResolveProfile(%s, %s, %v) = %v, want %s", test.version, test.scale, test.multipliers, err, test.want)
		}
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
	const file, axesRunTolerance = "runs/h-v-profiles-axes.yaml", 0.2
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	run, err := planCommittedRun(data)
	if err != nil {
		t.Fatal(err)
	}
	committed := map[string]map[string]map[string]float64{}
	for _, version := range committedTestProfiles(t).Versions {
		committed[version.Name] = profileComponents(version.Axes)
	}
	doubled := map[string]bool{}
	for i, phase := range run.Phases {
		axes := slices.Collect(maps.Keys(run.Run.Phases[i].Axes))
		if len(axes) != 1 {
			t.Fatalf("%s: phase %s multiplies %v, want one axis", file, phase.Name, axes)
		}
		changed := axes[0]
		doubled[changed] = true
		t.Run(changed, func(t *testing.T) {
			schedule, err := buildRampedSchedule(phase.Profiles[0], run.Run.Seed, phase.Ramp, phase.Duration)
			if err != nil {
				t.Fatal(err)
			}
			offered := offeredComponents(steadyWindow(schedule, phase.Ramp).MeasureOffered())
			for axis, components := range committed[phase.Profiles[0].Version] {
				for component, want := range components {
					if axis == changed {
						want *= 2
					}
					requireProfileRatio(t, axis+"/"+component, offered[axis][component], want, axesRunTolerance)
				}
				if len(offered[axis]) != len(components) {
					t.Errorf("%s offers %d components, want the %d the version holds", axis, len(offered[axis]), len(components))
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
	for _, axis := range profileAxisNames {
		if !doubled[axis] {
			t.Errorf("%s has no phase that doubles %s", file, axis)
		}
	}
}

func TestTheFirstVersionIsProvisional(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	first := pf.Versions[0]
	if first.Name != profileTestVersion || !first.Provisional {
		t.Fatalf("first version = %s (provisional=%v)", first.Name, first.Provisional)
	}
	for _, axis := range first.Axes.fields() {
		if (strings.TrimSpace(axis.source) == "") == (strings.TrimSpace(axis.assumed) == "") {
			t.Errorf("%s needs exactly one source or assumed basis", axis.name)
		}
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
				schedule, err := buildRampedSchedule(resolved, 731, 0, 5*time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				offered := schedule.MeasureOffered()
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
	slack := traffic
	slack.Quantities = slices.Clone(traffic.Quantities)
	for _, q := range traffic.Quantities {
		if q.ID == "T14" && q.Window == "busiest_minute" {
			q.Route, q.Value = "slack", 1000
			slack.Quantities = append(slack.Quantities, q)
		}
	}
	if len(slack.Quantities) != len(traffic.Quantities)+1 {
		t.Fatalf("the traffic form holds %d busiest-minute arrival counts, want GitHub's alone", len(slack.Quantities)-len(traffic.Quantities))
	}
	comparisons, err = CompareProfileWithTraffic(pf, profileTestVersion, slack)
	if err != nil {
		t.Fatal(err)
	}
	for _, comparison := range comparisons {
		if minute, ok := comparison.Traffic[githubBusiestMinuteComponent]; ok && minute != 3461 {
			t.Errorf("a Slack busiest minute of 1000 makes GitHub's %g, want 3461", minute)
		}
		if comparison.ExceedsTwentyPercent {
			t.Errorf("a Slack busiest minute flagged %s", comparison.Axis)
		}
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
	first, err := buildRampedSchedule(resolved, 841, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildRampedSchedule(resolved, 841, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("the same seed changed the schedule")
	}
	other, err := buildRampedSchedule(resolved, 842, 0, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(withoutSeed(first), withoutSeed(other)) {
		t.Fatal("another seed changed the load of a causal construction")
	}
	for i, publication := range first.resolved.messages {
		if publication.identity == "" || publication.identity == other.resolved.messages[i].identity {
			t.Fatalf("publication %d is %q at both seeds, want each seed to name its own", i, publication.identity)
		}
	}
	if _, err := buildRampedSchedule(resolved, 0, 0, 5*time.Minute); err == nil || !strings.Contains(err.Error(), "seed") {
		t.Fatalf("zero seed error = %v", err)
	}
}

func withoutSeed(schedule Schedule) Schedule {
	schedule.Seed = 0
	resolved := *schedule.resolved
	resolved.messages = slices.Clone(resolved.messages)
	for i := range resolved.messages {
		resolved.messages[i].identity = ""
	}
	schedule.resolved = &resolved
	return schedule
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

func steadyWindow(schedule Schedule, ramp time.Duration) Schedule {
	window := profileTestWindow(schedule, ramp, schedule.Duration-ramp)
	resolved, profile := *schedule.resolved, *schedule.resolved.profile
	resolved.messages, resolved.registrationTopics = nil, nil
	for i, message := range schedule.Messages {
		if message.At >= ramp {
			resolved.messages = append(resolved.messages, schedule.resolved.messages[i])
		}
	}
	resolved.sessionTopics = maps.Clone(resolved.sessionTopics)
	for i, registration := range schedule.Registrations {
		topics := schedule.resolved.registrationTopics[i]
		if registration.At >= ramp {
			resolved.registrationTopics = append(resolved.registrationTopics, topics)
		} else {
			resolved.sessionTopics[registration.Session] = topics
		}
	}
	profile.connected = slices.DeleteFunc(slices.Clone(profile.connected), func(r peakRoleRequest) bool { return r.at < ramp })
	profile.keeps = slices.Clone(profile.keeps)
	for i := range profile.keeps {
		profile.keeps[i].claimAt -= ramp
	}
	resolved.profile, window.resolved = &profile, &resolved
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
		schedule, err := buildRampedSchedule(resolved, seed, 0, steady)
		if err != nil {
			t.Fatal(err)
		}
		raw := profileTestWindow(schedule, 0, steady)
		for _, ramp := range []time.Duration{0, time.Nanosecond, 23 * time.Second, 97 * time.Second, 20 * time.Minute} {
			t.Run(fmt.Sprintf("burst-%g/ramp-%s", burstMultiplier, ramp), func(t *testing.T) {
				schedule, err := buildRampedSchedule(resolved, seed, ramp, steady)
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
				if count := len(profileTestActionTimes(window)["webhook/slack/event_callback"]); count != 7 {
					t.Errorf("steady rare Slack events = %d, want 7 over twenty minutes", count)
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
			old, err := buildRampedSchedule(resolved, seed, 0, 2*steady)
			if err != nil {
				t.Fatal(err)
			}
			if len(profileTestWindow(old, steady, steady).Messages) == len(raw.Messages) {
				t.Fatal("regression input no longer distinguishes total-duration generation from the steady budget")
			}
		}
	}
}

func rampTestTimes(schedule Schedule, ramp time.Duration) (rising map[string][]time.Duration, steady map[string]int) {
	rising, steady = map[string][]time.Duration{}, map[string]int{}
	add := func(kind string, at time.Duration) {
		if at < ramp {
			rising[kind] = append(rising[kind], at)
		} else {
			steady[kind]++
		}
	}
	for _, at := range schedule.QuestionMaps {
		add("question-map", at)
	}
	for _, churn := range schedule.Churn {
		add("churn", churn.At)
	}
	for _, registration := range schedule.Registrations {
		add("registration", registration.At)
		add(fmt.Sprintf("registration/%d topics", registration.Topics), registration.At)
	}
	for _, webhook := range schedule.Webhooks {
		kind := "webhook/" + webhook.Route + "/" + webhook.Event
		add(kind, webhook.At)
		add(kind+"/"+webhook.recipe.action, webhook.At)
	}
	startsWithTheWindow := []causeKind{causeMessage, causeKeepClaim, causePeriodic}
	for i, message := range schedule.Messages {
		publication := schedule.resolved.messages[i]
		if message.At >= ramp && (publication.path == publicationKeep || slices.Contains(startsWithTheWindow, publication.cause.kind)) {
			continue
		}
		add("stored/"+message.Family, message.At)
		add(fmt.Sprintf("stored/%s/path %d", message.Family, publication.path), message.At)
	}
	return rising, steady
}

func TestRampedScheduleRaisesEveryActionRateLinearly(t *testing.T) {
	profiles := committedTestProfiles(t)
	const ramp, steady = 4 * time.Minute, 20 * time.Minute
	for _, scale := range []string{"1", "10"} {
		t.Run("scale_"+scale, func(t *testing.T) {
			schedule, err := buildRampedSchedule(resolveTestProfile(t, profiles, scale, nil), 917, ramp, steady)
			if err != nil {
				t.Fatal(err)
			}
			rising, full := rampTestTimes(schedule, ramp)
			for kind, times := range rising {
				if full[kind] == 0 {
					t.Errorf("the ramp holds %d %s actions, which the steady window has none of", len(times), kind)
				}
			}
			for kind, count := range full {
				times := rising[kind]
				want := float64(count) * float64(ramp) / float64(2*steady)
				paths := 0
				for other := range full {
					if strings.HasPrefix(other, kind+"/path ") {
						paths++
					}
				}
				if within := max(1, paths); math.Abs(float64(len(times))-want) > float64(within) {
					t.Errorf("%s ramp actions = %d, want half-rate integral %g within one action for each of its %d paths", kind, len(times), want, within)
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
		})
	}
}

func TestRampedScheduleIsDeterministicAndRejectsInvalidWindows(t *testing.T) {
	resolved := resolveTestProfile(t, committedTestProfiles(t), "1", nil)
	first, err := buildRampedSchedule(resolved, 841, 73*time.Second, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	second, err := buildRampedSchedule(resolved, 841, 73*time.Second, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("the same seed changed the ramped schedule")
	}
	other, err := buildRampedSchedule(resolved, 842, 73*time.Second, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(withoutSeed(first), withoutSeed(other)) {
		t.Fatal("another seed changed the ramped load of a causal construction")
	}
	raw, err := buildRampedSchedule(resolved, 841, 0, 20*time.Minute+11*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(profileTestWindow(first, 73*time.Second, raw.Duration), profileTestWindow(raw, 0, raw.Duration)) {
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
		_, rawErr := buildRampedSchedule(resolved, 841, 0, 20*time.Minute)
		_, rampedErr := buildRampedSchedule(resolved, 841, 20*time.Minute, 20*time.Minute)
		if rawErr == nil || rampedErr == nil || rawErr.Error() != rampedErr.Error() {
			t.Errorf("burst %g: raw error %v, ramped error %v", burst, rawErr, rampedErr)
		}
	}
}

func compiledRegistrationInterval(t *testing.T, environment []string, source string, liveSessions, registrationsPerS float64) time.Duration {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, source, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(file.Decls, func(declaration ast.Decl) bool {
		function, ok := declaration.(*ast.FuncDecl)
		return ok && function.Name.Name == "registrationInterval"
	})
	if index < 0 {
		t.Fatalf("%s declares no registrationInterval", source)
	}
	var program bytes.Buffer
	program.WriteString("package main\n\nimport (\n\t\"fmt\"\n\t\"time\"\n)\n\n")
	if err := format.Node(&program, fset, file.Decls[index]); err != nil {
		t.Fatal(err)
	}
	fmt.Fprintf(&program, "\n\nfunc main() { fmt.Print(int64(registrationInterval(%v, %v))) }\n", liveSessions, registrationsPerS)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.go"), program.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	output := profileControlCommand(t, dir, environment, "go", "run", "main.go")
	interval, err := strconv.ParseInt(string(output), 10, 64)
	if err != nil {
		t.Fatalf("the compiled registrationInterval printed %q: %v", output, err)
	}
	return time.Duration(interval)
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
	data, err := os.ReadFile("runs/controls/h-v-profiles-coupled.yaml")
	if err != nil {
		t.Fatal(err)
	}
	run, err := planCommittedRun(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Phases) != 1 || len(run.Run.Harness.Controls) != 1 {
		t.Fatalf("the coupled control has %d phases and the patches %v, want one of each", len(run.Phases), run.Run.Harness.Controls)
	}
	patch, err := filepath.Abs(run.Run.Harness.Controls[0])
	if err != nil {
		t.Fatal(err)
	}
	committed, err := os.ReadFile("profiles.go")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source := filepath.Join(root, filepath.FromSlash("packages/envoy/loadtest/envoyload/profiles.go"))
	if err := os.MkdirAll(filepath.Dir(source), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source, committed, 0o600); err != nil {
		t.Fatal(err)
	}
	environment := make([]string, 0, len(os.Environ())+10)
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if !slices.Contains([]string{"GOPROXY", "GOSUMDB", "GOTOOLCHAIN", "GOWORK", "GOENV", "GOFLAGS", "GOOS", "GOARCH", "CGO_ENABLED", "GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"}, key) {
			environment = append(environment, entry)
		}
	}
	environment = append(environment, "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOENV=off", "GOFLAGS=", "GOOS="+runtime.GOOS, "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")

	phase := run.Phases[0]
	profile := phase.Profiles[0]
	want := profileComponents(profile.Axes)
	plan := func(profile ResolvedProfile) (time.Duration, []string) {
		t.Helper()
		schedule, err := buildRampedSchedule(profile, run.Run.Seed, phase.Ramp, phase.Duration)
		if err != nil {
			t.Fatal(err)
		}
		offered := offeredComponents(steadyWindow(schedule, phase.Ramp).MeasureOffered())
		var apart []string
		for _, axis := range profileAxisNames {
			if len(axisDiffers(offered, want, axis, 1, 0.2)) > 0 {
				apart = append(apart, axis)
			}
		}
		return schedule.Sessions[0].RegistrationInterval, apart
	}
	unpatched := compiledRegistrationInterval(t, environment, source, profile.Axes.LiveSessions.Value, profile.Axes.RegistrationsPerS.Value)
	if planned, apart := plan(profile); planned != unpatched || len(apart) != 0 {
		t.Fatalf("the planner registers each session every %s and offers %v apart from the profile; want registrationInterval's %s and no axis apart", planned, apart, unpatched)
	}
	profileControlCommand(t, root, environment, "git", "init", "--quiet")
	profileControlCommand(t, root, environment, "git", "apply", patch)
	patched := compiledRegistrationInterval(t, environment, source, profile.Axes.LiveSessions.Value, profile.Axes.RegistrationsPerS.Value)
	coupled := profile
	coupled.Axes.RegistrationsPerS.Value = profile.Axes.LiveSessions.Value / patched.Seconds()
	if _, apart := plan(coupled); !slices.Equal(apart, []string{"registrations_per_s"}) {
		t.Fatalf("a planner that registers each session every %s, as the patched harness does, offers %v apart from the profile, want registrations_per_s alone", patched, apart)
	}
}

func TestBuildScheduleResolvesFeasibleProfilesAndRefusesInfeasibleOnes(t *testing.T) {
	t.Parallel()
	profiles := committedTestProfiles(t)
	checkBuildScheduleProfile(t, profiles, "1")
	for axis, want := range map[string]string{
		"session_starts_and_ends_per_min": "session ends exceed the resume-family store budget",
		"roles_held":                      "exceed actual topic capacity",
	} {
		if _, err := buildRampedSchedule(resolveTestProfile(t, profiles, "1", map[string]float64{axis: 3}), 731, 0, 20*time.Minute); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s at three times: %v, want %s", axis, err, want)
		}
	}
}

func checkBuildScheduleProfile(t *testing.T, profiles *ProfilesFile, scale string) {
	t.Helper()
	profile := resolveTestProfile(t, profiles, scale, nil)
	schedule, err := buildRampedSchedule(profile, 731, 0, 20*time.Minute)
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

func TestTheShortestAcceptedWindowStoresItsWholeBurst(t *testing.T) {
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
			}{{4 * time.Minute, false}, {5 * time.Minute, true}} {
				built, err := buildRampedSchedule(profile, seed, ramp, window.steady)
				if (err == nil) != window.accepted {
					t.Fatalf("a %s window: the planner returned %v, want accepted %t", window.steady, err, window.accepted)
				}
				if !window.accepted {
					if want := fmt.Sprintf("fewer than the %d of its two-minute burst", test.burst); !strings.Contains(err.Error(), want) {
						t.Errorf("a %s window is refused with %q, want %q", window.steady, err, want)
					}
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
