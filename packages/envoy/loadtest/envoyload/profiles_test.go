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
	// Twenty minutes represent even the 0.0042/s Slack rate with five events;
	// its doubled rate has ten, avoiding a one-event quantization error when an axis is doubled.
	schedule, err := BuildSchedule(resolved, seed, 20*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	return schedule
}

func TestEveryCommittedProfileVersionHoldsEveryAxis(t *testing.T) {
	t.Parallel()
	pf := committedTestProfiles(t)
	for _, version := range pf.Versions {
		var held []string
		for _, field := range version.Axes.fields() {
			held = append(held, field.name)
		}
		for _, axis := range listenerProfileAxisNames {
			if !slices.Contains(held, axis) {
				t.Errorf("version %s lacks axis %s", version.Name, axis)
			}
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
		{"empty second basis", "source: \"measure-md 3.1 (now)\"", "source: source\n        assumed: ''", "live_sessions"},
		{"missing recipient value", "recipients: 0, share: 0.85", "share: 0.85", "recipients_per_message_by_kind"},
		{"unknown bucket field", "topics: 1, share: 0.20", "topics: 1, share: 0.20, extra: 1", "topics_per_session"},
		{"negative rate", "value: 21.9", "value: -1", "registrations_per_s"},
		{"missing value", "value: 85", "value: null", "question_map_per_s"},
		{"missing basis", "source: \"measure-md 3.1 (now)\"", "source: ''", "live_sessions"},
		{"two bases", "source: \"measure-md 3.1 (now)\"", "source: source\n        assumed: assumption", "live_sessions"},
		{"recipient shares", "recipients: 0, share: 0.85", "recipients: 0, share: 0.80", "recipients_per_message_by_kind"},
		{"topic shares", "topics: 1, share: 0.20", "topics: 1, share: 0.10", "topics_per_session"},
		{"empty families", "{github: 3.24, legion: 2.81, dispatch: 2.08, envoy_kept: 1.58, agent: 0.48, other: 4.12}", "{}", "stored_per_s_by_family"},
		{"empty webhooks", "slack: {event_callback: 0.0042}", "slack: {}", "webhook_deliveries_per_s"},
		{"unknown YAML field", "schema: 1", "schema: 1\nunknown: true", "unknown"},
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

// offeredTestStatistics retains every family, recipient kind, route/event and
// both turnover counts: comparing only totals would hide coupled dimensions.
// The native path's axes appear where the schedule offered them.
func offeredTestStatistics(m OfferedMeasures) map[string]map[string]float64 {
	webhooks := make(map[string]float64)
	for route, events := range m.WebhookDeliveriesPerS {
		for event, value := range events {
			webhooks[route+"/"+event] = value
		}
	}
	stats := map[string]map[string]float64{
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
	if m.RecipientsPerMessageByFamily != nil {
		families := make(map[string]float64)
		for family, histogram := range m.RecipientsPerMessageByFamily {
			families[family] = histogram.Mean
		}
		stats[axisRecipientsByFamily] = families
	}
	if m.AbsentSessions != nil {
		stats[axisAbsentSessions] = map[string]float64{"value": *m.AbsentSessions}
	}
	if m.ContextsPerSession != nil {
		stats[axisContextsPerSession] = map[string]float64{"mean": *m.ContextsPerSession}
	}
	if m.CopiedBodyBytesPerSByFamily != nil {
		stats[axisCopiedBodyBytes] = m.CopiedBodyBytesPerSByFamily
	}
	return stats
}

func requireProfileRatio(t *testing.T, name string, got, want, tolerance float64) {
	t.Helper()
	if math.IsNaN(got) || math.IsInf(got, 0) || math.Abs(got-want) > math.Abs(want)*tolerance+1e-12 {
		t.Errorf("%s = %.12g, want %.12g within %.2f%%", name, got, want, tolerance*100)
	}
}

// nativeTestVersion is the one version of testdata/profiles-native-synthetic.yaml, which holds
// the native path's axes and inputs with synthetic values.
const nativeTestVersion = "synthetic-native"

func nativeTestProfiles(t *testing.T) *ProfilesFile {
	t.Helper()
	data, err := os.ReadFile("testdata/profiles-native-synthetic.yaml")
	if err != nil {
		t.Fatal(err)
	}
	pf, err := LoadProfiles(data)
	if err != nil {
		t.Fatal(err)
	}
	return pf
}

// Each axis of a version, the native path's four among them where the version holds them, has a
// row: doubling it alone doubles its own measure and leaves every other axis's as it was.
func TestEachAxisScalesAloneAndLeavesTheOthers(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, version string
		pf            *ProfilesFile
	}{
		{"committed", profileTestVersion, committedTestProfiles(t)},
		{"native", nativeTestVersion, nativeTestProfiles(t)},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			requireEachAxisScalesAlone(t, c.pf, c.version, c.name == "committed")
		})
	}
}

func requireEachAxisScalesAlone(t *testing.T, pf *ProfilesFile, version string, rolesOutnumberSessions bool) {
	t.Helper()
	resolve := func(t *testing.T, axes map[string]float64) ResolvedProfile {
		t.Helper()
		resolved, err := ResolveProfile(pf, version, "1", axes)
		if err != nil {
			t.Fatal(err)
		}
		return resolved
	}
	resolved := resolve(t, nil)
	base := offeredTestStatistics(buildTestProfileSchedule(t, resolved, 731).MeasureOffered())
	// First hold the unscaled record to the actual committed quantities. This
	// makes a zero-valued or target-echoing independence test insufficient.
	target := profileStatistics(&resolved.Axes)
	if len(base) != len(target) {
		t.Fatalf("the schedule offers %d axes, and the version holds %d", len(base), len(target))
	}
	for axis, statistics := range base {
		for statistic, got := range statistics {
			key := statistic
			switch axis {
			case "session_starts_and_ends_per_min":
				key = "value"
			case "recipients_per_message_by_kind", axisRecipientsByFamily:
				key += "/mean"
			}
			requireProfileRatio(t, axis+"/"+statistic, got, target[axis][key], 0.01)
		}
	}
	for changed := range target {
		t.Run(changed, func(t *testing.T) {
			t.Parallel()
			resolved := resolve(t, map[string]float64{changed: 2})
			schedule := buildTestProfileSchedule(t, resolved, 731)
			actual := offeredTestStatistics(schedule.MeasureOffered())
			for axis := range target {
				factor := 1.0
				if axis == changed {
					factor = 2
				}
				if len(actual[axis]) != len(base[axis]) {
					t.Errorf("%s has %d statistics, want %d", axis, len(actual[axis]), len(base[axis]))
				}
				for statistic, value := range base[axis] {
					requireProfileRatio(t, axis+"/"+statistic, actual[axis][statistic], value*factor, 0.01)
				}
			}
			if rolesOutnumberSessions && changed == "roles_held" && len(schedule.Roles) <= len(schedule.Sessions) {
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
	// Mutating one resolved profile must not mutate the version or another resolve.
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
				factor := 1.0
				if axis == rule.Axis {
					factor = rule.Multiplier
				}
				for statistic, value := range base[axis] {
					requireProfileRatio(t, axis+"/"+statistic, actual[axis][statistic], value*factor, 1e-12)
				}
			}
			if stress == "fanout" {
				for kind, buckets := range ten.Axes.RecipientsPerMessageByKind.Value {
					for i, bucket := range buckets {
						got := resolved.Axes.RecipientsPerMessageByKind.Value[kind][i]
						if got.Share != bucket.Share || got.Recipients != bucket.Recipients*rule.Multiplier {
							t.Errorf("%s bucket %d changed shape: %+v -> %+v", kind, i, bucket, got)
						}
					}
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
	for _, axis := range listenerProfileAxisNames {
		if !strings.Contains(output.String(), axis+": ") {
			t.Errorf("report omitted %s", axis)
		}
	}
	for i := range traffic.Quantities {
		if traffic.Quantities[i].ID == "T10" {
			traffic.Quantities[i].Value = 21.9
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
	// The threshold is strict, and a missing family must not disappear in totals.
	for i := range traffic.Quantities {
		if traffic.Quantities[i].ID == "T10" {
			traffic.Quantities[i].Value = 21.9 * 1.2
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
	first, err := BuildSchedule(resolved, 841, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := BuildSchedule(resolved, 841, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatal("the same seed changed the schedule, including session answer draws")
	}
	other, err := BuildSchedule(resolved, 842, 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if reflect.DeepEqual(first, other) {
		t.Fatal("a different seed did not change the schedule")
	}
	policies, changedAnswers := make(map[string]bool), false
	for i, session := range first.Sessions {
		policies[session.AnswerPolicy] = true
		changedAnswers = changedAnswers || session.AnswerPolicy != other.Sessions[i].AnswerPolicy
	}
	for _, policy := range []string{"received", "progress", "done", "nak"} {
		if !policies[policy] {
			t.Errorf("seeded answer draws did not include %s", policy)
		}
	}
	if !changedAnswers {
		t.Fatal("changing seed did not change session answer draws")
	}
	if _, err := BuildSchedule(resolved, 0, 5*time.Minute); err == nil || !strings.Contains(err.Error(), "seed") {
		t.Fatalf("zero seed error = %v", err)
	}
	// Measures must respond to the record, rather than echoing the target.
	before := first.MeasureOffered()
	first.Registrations = nil
	first.QuestionMaps = nil
	after := first.MeasureOffered()
	if before.RegistrationsPerS == 0 || before.QuestionMapPerS == 0 || after.RegistrationsPerS != 0 || after.QuestionMapPerS != 0 {
		t.Fatal("MeasureOffered did not measure generated registration and question-map events")
	}
}

// profileControlSource leaves all schedule/resolver/measurement declarations
// intact but excludes the YAML loader and CLI. The control compiles those exact
// declarations using only the standard library, even in an offline sandbox
// where the Go module cache and the YAML dependency's source are not mounted.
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
			case "LoadProfiles", "CommittedProfiles", "UnmarshalYAML", "checkProfileBucketYAML", "RunProfilesCommand", "runProfilesCommand":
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
	return []byte(strings.Replace(output.String(), "package envoyload", imports, 1))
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
	patchPath := filepath.Join(root, "control.patch")
	write(patchPath, patch)
	module, err := os.ReadFile(filepath.Join("..", "..", "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	goLine := ""
	for line := range strings.Lines(string(module)) {
		if fields := strings.Fields(line); len(fields) == 2 && fields[0] == "go" {
			goLine = line
			break
		}
	}
	if goLine == "" {
		t.Fatalf("the module's go.mod names no go version:\n%s", module)
	}
	write(filepath.Join(root, "go.mod"), []byte("module example.test/profilescontrol\n\n"+goLine))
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
    before, err := p.BuildSchedule(profile, 917, 5*time.Minute)
    if err != nil { panic(err) }
    profile.Axes.LiveSessions.Value *= 2
    after, err := p.BuildSchedule(profile, 917, 5*time.Minute)
    if err != nil { panic(err) }
    if err := json.NewEncoder(os.Stdout).Encode([]float64{before.MeasureOffered().RegistrationsPerS, after.MeasureOffered().RegistrationsPerS}); err != nil { panic(fmt.Sprint(err)) }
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
	// Check and apply the committed patch to the full source, before extracting
	// its dependency-free executable declarations and before building the copy.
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
	// Restore the full source: git must patch the committed file, not the
	// dependency-free AST rendering built above.
	write(filepath.Join(dir, "profiles.go"), source)
	profileControlCommand(t, root, environment, "git", "apply", patchPath)
	patched := buildAndMeasure()
	requireProfileRatio(t, "patched baseline", patched[0], unpatched[0], 0.01)
	requireProfileRatio(t, "patched registrations after doubling live_sessions", patched[1], patched[0]*2, 0.01)
	if patched[1] <= unpatched[1]*1.5 {
		t.Fatal("the coupled-axes control was not detected by the compiled schedule")
	}
}

// The fanout stress doubles the draws of each family whose subject reaches several sessions, the
// topic families and GitHub, and leaves each session family's as it is, since a direct subject names
// one session: on the synthetic version, whose ten-times rule keeps the family histograms and whose
// fanout stress multiplies them by 2, github's 1 and 4 become 2 and 8, team's 2 and 10 become 4 and
// 20, dispatch's 0 and 3 become 0 and 6, and agent's 0 and 1 and envoy_kept's 1 stay.
func TestTheFanoutStressDoublesOnlyTheFamiliesThatReachSeveralSessions(t *testing.T) {
	t.Parallel()
	resolved, err := ResolveProfile(nativeTestProfiles(t), nativeTestVersion, "fanout", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]float64{"github": {2, 8}, "team": {4, 20}, "dispatch": {0, 6}, "agent": {0, 1}, "envoy_kept": {1}, "other": {0}}
	for family, counts := range want {
		var got []float64
		for _, bucket := range resolved.Axes.RecipientsPerMessageByFamily.Value[family] {
			got = append(got, bucket.Recipients)
		}
		if !slices.Equal(got, counts) {
			t.Errorf("the fanout stress draws %s to %v recipient sessions, want %v", family, got, counts)
		}
	}
}
