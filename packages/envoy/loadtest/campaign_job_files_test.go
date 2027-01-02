package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"maps"
	"math/rand/v2"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func testMixItems(t *testing.T, hour time.Time, incompressible int) string {
	t.Helper()
	noise := make([]byte, incompressible)
	_, _ = rand.NewChaCha8([32]byte{}).Read(noise)
	b, err := json.Marshal(mixItemsDocument{Schema: mixItemsSchema, Hour: hour, View: base64.StdEncoding.EncodeToString(noise), Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "items.json")
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCampaignRefusesARunWhoseFilesOneSecretCannotHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		mix     int
		items   int
		refused string
	}{
		{name: "files that fit, and items in a Secret of their own", mix: 700 << 10, items: 600 << 10},
		{name: "files that do not fit", mix: 1000 << 10, items: 1 << 10, refused: "mix.json 1024000 bytes"},
		{name: "items that do not fit", mix: 1 << 10, items: 1100 << 10, refused: "items.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			mix := filepath.Join(t.TempDir(), "mix.json")
			head := `{"schema":1}`
			if err := os.WriteFile(mix, []byte(head+strings.Repeat(" ", tc.mix-len(head))), 0o600); err != nil {
				t.Fatal(err)
			}
			args, err := json.Marshal([]string{"--mix", mix, "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak",
				"--mix-items", testMixItems(t, testAgentsLoad(10).Agents.Hour, tc.items)})
			if err != nil {
				t.Fatal(err)
			}
			replay := filepath.Join(t.TempDir(), "replay-args.json")
			if err := os.WriteFile(replay, args, 0o600); err != nil {
				t.Fatal(err)
			}
			err = c.run(append(dropFlags(c.start, "-replay-args"), "-replay-args", replay, "-floors", "none")...)
			if tc.refused == "" {
				if err != nil || len(c.cluster.creates) == 0 {
					t.Fatalf("a campaign whose runs' files fit ended with %v and made %v", err, c.cluster.creates)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refused) || !strings.Contains(err.Error(), "Secret") || len(c.cluster.creates) != 0 {
				t.Errorf("a campaign whose run's files do not fit ended with %v and made %v, want it refused naming %q before any create", err, c.cluster.creates, tc.refused)
			}
		})
	}
}

// TestCampaignGivesEachRunTheLoadsOfItsSteps: the headroom steps' loads go to the runs that have those
// steps alone, the share to each run, and the campaign keeps each file and names it by its SHA-256.
func TestCampaignGivesEachRunTheLoadsOfItsSteps(t *testing.T) {
	t.Parallel()
	c := newTestCampaign(t, nil)
	given := map[string]string{}
	var replay []string
	if b, err := os.ReadFile(argAfter(c.start, "-replay-args")); err != nil {
		t.Fatal(err)
	} else if err := json.Unmarshal(b, &replay); err != nil {
		t.Fatal(err)
	}
	phase := filepath.Join(t.TempDir(), "phase.json")
	if err := os.WriteFile(phase, []byte(`{"schema":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	items := testMixItems(t, testAgentsLoad(10).Agents.Hour, 0)
	for _, path := range []string{argAfter(replay, "--mix"), phase, items, strings.TrimPrefix(argAfter(replay, headroomMixFlag), "1.2="), strings.TrimPrefix(replay[len(replay)-1], "1.5=")} {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		given[filepath.Base(path)] = sha256Hex(b)
	}
	if err := c.run(append(withCampaignArgs(t, c.start, "-replay-args", "--phase-mix", phase, "--mix-items", items, "--share", "0.1"), "-floors", "none")...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &c.out)
	}
	kept := func(name, path string) {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil || sha256Hex(b) != given[name] || !strings.HasPrefix(path, filepath.Join(c.state, "inputs")+string(filepath.Separator)) {
			t.Errorf("a run takes %s for %s (%v), want the campaign's own copy of it", path, name, err)
		}
	}
	runs, headroom := 0, 0
	for _, name := range c.cluster.creates {
		j := c.cluster.jobs[name]
		if j.role != campaignRoleShape {
			if slices.Contains(j.args, headroomMixFlag) {
				t.Errorf("the %s Job %s takes a headroom step's load", j.role, name)
			}
			continue
		}
		runs++
		kept("mix.json", argAfter(j.args, "--mix"))
		kept("phase.json", argAfter(j.args, "--phase-mix"))
		kept("items.json", argAfter(j.args, "--mix-items"))
		if got := argAfter(j.args, "--share"); got != "0.1" {
			t.Errorf("the run %s takes the share %q, want 0.1", name, got)
		}
		var loads []string
		for i, arg := range j.args {
			if arg == headroomMixFlag {
				loads = append(loads, j.args[i+1])
			}
		}
		if !slices.Contains(j.args, "--headroom") {
			if len(loads) != 0 {
				t.Errorf("the run %s has no headroom steps and takes the loads %v", name, loads)
			}
			continue
		}
		headroom++
		if len(loads) != 2 {
			t.Fatalf("the run %s has the headroom steps %s and takes the loads %v", name, argAfter(j.args, "--headroom"), loads)
		}
		for i, factor := range []string{"1.2", "1.5"} {
			path, ok := strings.CutPrefix(loads[i], factor+"=")
			if !ok {
				t.Errorf("the run %s takes %s for the factor %s", name, loads[i], factor)
			}
			kept("mix-"+factor+".json", path)
		}
	}
	if headroom == 0 || headroom == runs {
		t.Errorf("%d of the %d runs have headroom steps, want some and not all", headroom, runs)
	}
	want := campaignLoads{MixSHA256: given["mix.json"], PhaseMixSHA256: given["phase.json"], MixItemsSHA256: given["items.json"], Agents: tenfoldLiveSessions, Share: 0.1,
		HeadroomMixSHA256: map[string]string{"1.2": given["mix-1.2.json"], "1.5": given["mix-1.5.json"]}}
	if st := c.stateNow(); st.Config.Loads == nil || !reflect.DeepEqual(*st.Config.Loads, want) {
		t.Errorf("the campaign's record names the loads %+v, want %+v", st.Config.Loads, want)
	}
}

func TestCampaignRefusesALoadItsRunsWouldRefuse(t *testing.T) {
	t.Parallel()
	write := func(t *testing.T, name string, v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	otherHour, otherTarget := testAgentsLoad(12), testAgentsLoad(13)
	otherHour.Agents.Hour = otherHour.Agents.Hour.Add(-time.Hour)
	perHour := &otherHour.Routes[0].RequestsPerHour
	perHour[21], perHour[22] = perHour[22], 0
	otherSchedule := testAgentsLoad(10)
	otherSchedule.Agents.ScheduleSHA256 = sha256Hex(nil)
	capture := map[string]any{"schema": 1}
	for _, tc := range []struct {
		name  string
		mix   any
		steps []any
		more  []string
		flags []string
		names []string
	}{
		{name: "a day's capture under the tenfold floors", mix: capture, flags: []string{"-headroom", ""}, names: []string{"--mix", "loadgen mix-agents -target 22890"}},
		{name: "a dry run on a day's capture under the tenfold floors", mix: capture, flags: []string{"-headroom", "", "-dry-run"}, names: []string{"--mix", "loadgen mix-agents -target 22890"}},
		{name: "a headroom step with no load", mix: testAgentsLoad(10), names: []string{"--headroom-mix 1.2=FILE", "-target 27468"}},
		{name: "a headroom step's load of another hour", mix: testAgentsLoad(10), steps: []any{"1.2", otherHour}, names: []string{"--headroom-mix 1.2=", "agents.hour"}},
		{name: "a headroom step's load of other agents", mix: testAgentsLoad(10), steps: []any{"1.2", otherTarget}, names: []string{"29757 agents", "27468"}},
		{name: "a headroom step's load that is a capture", mix: testAgentsLoad(10), steps: []any{"1.2", capture}, names: []string{"--headroom-mix 1.2"}},
		{name: "a load for a step that no factor names", mix: testAgentsLoad(10), steps: []any{"1.3", testAgentsLoad(13)}, names: []string{"--headroom-mix 1.3=", "-headroom \"1.2\""}},
		{name: "two loads for one step", mix: testAgentsLoad(10), steps: []any{"1.2", testAgentsLoad(12), "1.2", testAgentsLoad(12)}, names: []string{"factor 1.2 twice"}},
		{name: "a headroom step's load beside a capture", mix: capture, steps: []any{"1.2", testAgentsLoad(12)}, flags: []string{"-headroom", "1.2", "-floors", "none"}, names: []string{"--headroom-mix", "schema 1"}},
		{name: "a rate multiple that is not the load's", mix: testAgentsLoad(11), flags: []string{"-headroom", ""}, names: []string{"--rate-multiple 10", "11"}},
		{name: "a load that another schedule shapes", mix: otherSchedule, flags: []string{"-headroom", ""}, names: []string{"--mix", "-schedule"}},
		{name: "a part of the load under the tenfold floors", mix: testAgentsLoad(10), more: []string{"--share", "0.5"}, flags: []string{"-headroom", ""}, names: []string{"--share 0.5", "-floors tenfold"}},
		{name: "items of another hour", mix: testAgentsLoad(10), more: []string{"--mix-items", testMixItems(t, otherHour.Agents.Hour, 0)}, flags: []string{"-headroom", ""}, names: []string{"-mix-items", otherHour.Agents.Hour.UTC().Format(time.RFC3339)}},
		{name: "an hour's sessions that name no session", mix: testAgentsLoad(10), more: []string{"--agent-sessions", write(t, "sessions.json", map[string]any{"requests_by_session": []int{}})}, flags: []string{"-headroom", ""}, names: []string{"--agent-sessions", "sessions.json", "no session's requests"}},
		{name: "a share above the whole load", mix: testAgentsLoad(10), more: []string{"--share", "1.2"}, flags: []string{"-headroom", ""}, names: []string{"-share", "1.2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			replay := append([]string{"--mix", write(t, "mix.json", tc.mix), "--rate-multiple", "10", "--session-multiple", "10", "--mix-hour", "peak"}, tc.more...)
			for i := 0; i+1 < len(tc.steps); i += 2 {
				replay = append(replay, headroomMixFlag, tc.steps[i].(string)+"="+write(t, "step.json", tc.steps[i+1]))
			}
			start := c.start
			if slices.Contains(tc.flags, "-dry-run") {
				start = dropFlags(testDryRunStart(start), "-dry-run")
			}
			if !slices.Contains(tc.flags, "-headroom") {
				start = append(start, "-headroom", "1.2")
			}
			err := c.run(slices.Concat(dropFlags(start, "-replay-args"), []string{"-replay-args", write(t, "replay-args.json", replay)}, tc.flags)...)
			for _, name := range tc.names {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Errorf("the campaign ended with %v, want a refusal that names %q", err, name)
				}
			}
			if len(c.cluster.creates) != 0 {
				t.Errorf("the campaign made %v before its refusal", c.cluster.creates)
			}
		})
	}
}

func TestStepAfterTheHourTakesTheLoadOfAnotherHourOfTheDay(t *testing.T) {
	t.Parallel()
	load := func(multiple int, before time.Duration) mixDocument {
		l := testAgentsLoad(multiple)
		l.Agents.Hour = l.Agents.Hour.Add(-before)
		if before != 0 {
			l.Agents.HourSHA256, l.Agents.ScheduleSHA256 = "another hour", "another schedule"
			perHour := &l.Routes[0].RequestsPerHour
			perHour[21], perHour[22] = perHour[22], 0
		}
		return l
	}
	otherWeek := load(10, time.Hour)
	otherWeek.Agents.WeekSHA256 = "another week"
	for name, tc := range map[string]struct {
		load    mixDocument
		factor  string
		refused string
	}{
		"the named hour":              {load: load(10, time.Hour), factor: "1-21"},
		"the measured hour":           {load: load(10, 0), factor: "1-21", refused: "agents.hour"},
		"the named hour of a week":    {load: otherWeek, factor: "1-21", refused: "agents.week_sha256"},
		"more agents than the factor": {load: load(12, time.Hour), factor: "1-21", refused: "the factor times"},
		"no hour named":               {load: load(12, time.Hour), factor: "1.2", refused: "agents.hour"},
		"no hour of a day":            {load: load(10, time.Hour), factor: "1-24", refused: "neither F nor F-HH"},
	} {
		b, err := json.Marshal(tc.load)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "step.json")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		sums, err := readHeadroomMixes("mix.json", load(10, 0).Agents, []string{tc.factor}, []string{headroomMixFlag, tc.factor + "=" + path})
		if tc.refused == "" && (err != nil || sums[tc.factor] != sha256Hex(b)) {
			t.Errorf("%s: the step's load gave %v and %v, want its SHA-256", name, sums, err)
		}
		if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
			t.Errorf("%s: the step's load gave %v, want a refusal that names %q", name, err, tc.refused)
		}
	}
}

func TestStepOfAnotherHourTakesEditedDocumentsOfItsOwn(t *testing.T) {
	t.Parallel()
	a := testAgentsLoad(10).Agents
	write := func(hour time.Time) string {
		file := editDocumentsFile{Schema: editDocumentsSchema, Hour: hour, Documents: slices.Repeat([]editedDocument{{Kind: "file", Open: true, Hour: 20, HourFirst: 5, Day: 20, DayFirst: 5}}, 50)}
		b, err := json.Marshal(file)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "edits.json")
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	own, factors := write(a.Hour.Add(-time.Hour)), []string{"1.2", "1-21"}
	for name, tc := range map[string]struct {
		given   string
		refused string
	}{
		"no file of its own":              {},
		"its hour's file":                 {given: "1-21=" + own},
		"the measured hour's file":        {given: "1-21=" + write(a.Hour), refused: "and its step of"},
		"a file for the measured hour":    {given: "1.2=" + own, refused: "is for a step of another hour"},
		"a file for a step not asked for": {given: "1-07=" + own, refused: "names no factor of -headroom"},
	} {
		var args []string
		if tc.given != "" {
			args = []string{headroomMixFlag, "1-21=mix.json", headroomEditsFlag, tc.given}
		}
		sums, err := readHeadroomEdits(a, factors, args)
		if tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
			t.Errorf("%s gave %v, want a refusal that names %q", name, err, tc.refused)
		}
		if tc.refused == "" && (err != nil || (sums["1-21"] != "") != (tc.given != "")) {
			t.Errorf("%s gave %v and %v, want it taken and its sum recorded", name, sums, err)
		}
	}
	rest, step := splitHeadroomMixes([]string{"--mix", "mix.json", headroomEditsFlag, "1-21=" + own})
	if !slices.Equal(rest, []string{"--mix", "mix.json"}) {
		t.Errorf("a run without headroom steps takes %v", rest)
	}
	dir := t.TempDir()
	if err := keepArgFiles(dir, step); err != nil || !strings.HasPrefix(step[1], "1-21="+dir) {
		t.Errorf("the campaign gives its runs %v (%v), want its own copy of the step's file", step, err)
	}
	info, err := os.Stat(own)
	if err != nil {
		t.Fatal(err)
	}
	cfg := campaignConfig{Loads: &campaignLoads{Agents: 1}}
	for _, flag := range []string{"--" + editDocumentsFlag, headroomEditsFlag} {
		if size, err := cfg.carriedSize(flag, own); err != nil || size >= info.Size() {
			t.Errorf("%s counts %d bytes of a Job's Secret (%v), want its %d bytes compressed", flag, size, err, info.Size())
		}
	}
}

// TestCampaignGivesAStepOfAnotherHourTheItemsOfItsOwn: the file goes to the runs with that step, as the campaign's own
// copy beside the measured hour's list, each in a Secret that no other file fills, and the record names it by its SHA-256.
func TestCampaignGivesAStepOfAnotherHourTheItemsOfItsOwn(t *testing.T) {
	t.Parallel()
	measured := testAgentsLoad(10).Agents.Hour
	earlier := testAgentsLoad(10)
	earlier.Agents.Hour = measured.Add(-time.Hour)
	earlier.Agents.HourSHA256, earlier.Agents.ScheduleSHA256 = "another hour", "another schedule"
	perHour := &earlier.Routes[0].RequestsPerHour
	perHour[21], perHour[22] = perHour[22], 0
	b, err := json.Marshal(earlier)
	if err != nil {
		t.Fatal(err)
	}
	load := filepath.Join(t.TempDir(), "mix-21.json")
	if err := os.WriteFile(load, b, 0o600); err != nil {
		t.Fatal(err)
	}
	const large = 600 << 10
	own := testMixItems(t, earlier.Agents.Hour, large)
	unfinished := filepath.Join(t.TempDir(), "items.json")
	if err := os.WriteFile(unfinished, []byte(`{"schema": 1, "hour": "`+stampUTC(earlier.Agents.Hour)+`", "complete": false}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ given, refused string }{
		"its hour's items":               {given: "1-21=" + own},
		"the measured hour's items":      {given: "1-21=" + testMixItems(t, measured, 0), refused: "is of the hour " + stampUTC(measured)},
		"items of a part of its hour":    {given: "1-21=" + unfinished, refused: "it is not complete"},
		"items for the measured hour":    {given: "1.2=" + own, refused: "is for a step of another hour"},
		"items for a step not asked":     {given: "1-07=" + own, refused: "names no factor of -headroom"},
		"items larger than one Secret's": {given: "1-21=" + testMixItems(t, earlier.Agents.Hour, 1100<<10), refused: "the Secret of its own holds"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, nil)
			start := withCampaignArgsOf(t, c.start, "-replay-args", func(args []string) []string {
				kept, mixes := splitHeadroomMixes(args)
				if i := slices.IndexFunc(mixes, func(arg string) bool { return strings.HasPrefix(arg, "1.2=") }); i > 0 {
					kept = append(kept, headroomMixFlag, mixes[i])
				}
				return append(kept, headroomMixFlag, "1-21="+load, "--"+mixItemsFlag, testMixItems(t, measured, large), "--headroom-mix-items", tc.given)
			})
			err := c.run(append(start, "-headroom", "1.2,1-21")...)
			if tc.refused != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refused) || len(c.cluster.creates) != 0 {
					t.Errorf("the campaign ended with %v and made %v, want a refusal that names %q before any create", err, c.cluster.creates, tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &c.out)
			}
			given, err := os.ReadFile(own)
			if err != nil {
				t.Fatal(err)
			}
			with := 0
			for _, name := range c.cluster.creates {
				j := c.cluster.jobs[name]
				taken := argAfter(j.args, "--headroom-mix-items")
				if slices.Contains(j.args, "--headroom") != (taken != "") {
					t.Errorf("the %s Job %s has the headroom steps %q and takes the step's items %q", j.role, name, argAfter(j.args, "--headroom"), taken)
				}
				if taken == "" {
					continue
				}
				with++
				path, ok := strings.CutPrefix(taken, "1-21=")
				if b, err := os.ReadFile(path); !ok || err != nil || !bytes.Equal(b, given) || !strings.HasPrefix(path, filepath.Join(c.state, "inputs")+string(filepath.Separator)) {
					t.Errorf("the run %s takes %s (%v), want the campaign's own copy of %s for the step of 21:00Z", name, taken, err, own)
				}
			}
			if with == 0 {
				t.Error("no run takes the step's items")
			}
			if st := c.stateNow(); st.Config.Loads == nil || !maps.Equal(st.Config.Loads.HeadroomItemsSHA256, map[string]string{"1-21": sha256Hex(given)}) {
				t.Errorf("the campaign's record names the loads %+v, want the SHA-256 of the step's items", st.Config.Loads)
			}
		})
	}
}

const (
	testHandedOver = "steps/prewarm-stop/prewarm-rate-stop.json"
	testOwnFile    = "search-records.csv"
)

// handedOverCluster gives the log of prod-32's first run once it ended as Cloud Logging does: a file of
// its steps' own and the files that it handed over beside them, framed under its Job's name, of which the
// file lacks misses a chunk at the first short reads.
type handedOverCluster struct {
	*fakeCampaignCluster
	run    string
	record []byte
	lacks  string
	short  int
	reads  int
}

func (h *handedOverCluster) Fetch(ctx context.Context, name string, from, to time.Time, dir string) error {
	if err := h.fakeCampaignCluster.Fetch(ctx, name, from, to, dir); err != nil {
		return err
	}
	j := h.jobs[name]
	if j.role != campaignRoleShape || j.shape != "prod-32" || j.kind != shapeKindFirst || !j.ended {
		return nil
	}
	if h.run = cmp.Or(h.run, name); h.run != name {
		return nil
	}
	h.reads++
	tree := h.t.TempDir()
	var framed bytes.Buffer
	for file, b := range map[string][]byte{testHandedOver: h.record, testOwnFile: h.record, "steps/files.json": []byte("{}\n")} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(tree, file)), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(tree, file), b, 0o600); err != nil {
			return err
		}
		if err := frameStepFile(&framed, tree, name, file); err != nil {
			return err
		}
	}
	lines := strings.Split(strings.TrimRight(framed.String(), "\n"), "\n")
	if h.reads <= h.short {
		lines = slices.DeleteFunc(lines, func(line string) bool { return strings.Contains(line, " "+h.lacks+" 2/") })
	}
	srv := httptest.NewServer(&fakeJobLogging{lines: lines, at: from})
	defer srv.Close()
	return jobFilesFetchCommand(ctx, []string{"-project", cloudsqlTestProject, "-view", testLogView, "-namespace", "example-namespace", "-job", name, "-run", name,
		"-from", stampUTC(from), "-to", stampUTC(to), "-out", dir, "-logging-api", srv.URL}, cloudsqlTestTokens, loggingPacing{})
}

// TestCampaignStoresWhatARunHandedOver: the files that a run handed over reach the campaign's records
// volume byte for byte, below the run's directory. The campaign reads a failed run's log again while a file
// of it is not whole, and a good run's while a file of its steps' own is not; at the bound of its reads it
// goes on with what came of a failed run, whose failure names what did not. A good run waits for no file
// that it handed over beside its steps' own, and a judged run keeps its record through each read.
//
//nolint:paralleltest // it sends on http.DefaultTransport (fetchJobFiles in job_files.go), whose idle connections another test's httptest.Server.Close closes.
func TestCampaignStoresWhatARunHandedOver(t *testing.T) {
	for _, tc := range []struct {
		name, outcome, lacks string
		short, reads         int
		stored               bool
	}{
		{name: "a failed run's log that is whole late", outcome: "job-fails", lacks: testHandedOver, short: 2, reads: 3, stored: true},
		{name: "a failed run's log that is never whole", outcome: "job-fails", lacks: testHandedOver, short: campaignFetchReads, reads: campaignFetchReads},
		{name: "a good run's log that lacks a file handed over", lacks: testHandedOver, short: campaignFetchReads, reads: 1},
		{name: "a good run's log that is whole late", lacks: testOwnFile, short: 2, reads: 3, stored: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestCampaign(t, map[string][]string{"prod-32/first": {tc.outcome}})
			kube := &handedOverCluster{fakeCampaignCluster: c.cluster, record: bytes.Repeat([]byte("one session's reads\n"), 9000), lacks: tc.lacks, short: tc.short}
			err := c.runOn(kube, c.tools, c.start...)
			jobs := c.stateNow().Jobs
			run := jobs[slices.IndexFunc(jobs, func(j *campaignJob) bool { return j.Name == kube.run })]
			if kube.reads != tc.reads || !run.Fetched || tc.outcome == "" && err != nil {
				t.Fatalf("the run's log was read %d times and taken as read %v, want %d reads; the campaign ended with %v:\n%s", kube.reads, run.Fetched, tc.reads, err, &c.out)
			}
			rel, err := filepath.Rel(c.state, run.Dir)
			if err != nil {
				t.Fatal(err)
			}
			stored := c.records.files(t)
			if got, ok := stored[filepath.ToSlash(filepath.Join(rel, tc.lacks))]; ok != tc.stored || tc.stored && !bytes.Equal(got, kube.record) {
				t.Errorf("the records volume holds %d bytes of %s (%v), want the %d of the run's log: %v", len(got), tc.lacks, ok, len(kube.record), tc.stored)
			}
			if _, ok := stored[filepath.ToSlash(filepath.Join(rel, "steps/files.json"))]; !ok {
				t.Errorf("the records volume lacks the list of the files that the run handed over: its failure is %q", run.Failure)
			}
			said := map[string]string{"job-fails": run.Failure, "": c.out.String()}[tc.outcome]
			if named := strings.Contains(said, tc.lacks+": chunk 2"); named == tc.stored {
				t.Errorf("the campaign says %q of the run, want the file that is not whole named there: %v", said, !tc.stored)
			}
		})
	}
}

func TestCampaignNamesAStepThatItsRunWasToldToLeaveOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := writeIndentedJSON(filepath.Join(dir, shapeRecordFile), map[string]any{
		"left_out_steps": []any{map[string]any{"step": "headroom-1.2", "skip_reason": "the clone took 3 hours"}}}); err != nil {
		t.Fatal(err)
	}
	got := runFilesLackedText(runFilesLacked(&campaignJob{Dir: dir, Args: []string{"--headroom", "1.2,1-07"}}))
	if want := "not applicable " + shapeStepFile(summaryFileName, "headroom-1.2") + " (the clone took 3 hours)"; !strings.Contains(got, want) {
		t.Errorf("of the run the campaign says %q, want %q in it", got, want)
	}
}

// TestCampaignDryRunFailsWhereARunLacksARestartsEvidence: a dry run needs of each shape one run that
// holds the record of every restart step, whatever its measured hour's verdict; its result names each file
// that a run did not keep as missing, or as not applicable and why.
func TestCampaignDryRunFailsWhereARunLacksARestartsEvidence(t *testing.T) {
	t.Parallel()
	const skipped = "the hub's store left cannot hold the step prewarm-restart-2"
	for _, tc := range []struct {
		name, shape, outcome string
		fetched              func(t *testing.T, dir string)
		fails, posts, lacks  []string
	}{
		{name: "its Job ended after the measured step", shape: "alone-32", outcome: "ends-after-measured",
			fails: []string{"missing verbs.json, shape.json, related-checks.json,", "prewarm-restart.json", "BackoffLimitExceeded"},
			posts: []string{"missing verbs.json, shape.json, related-checks.json, round-trip-after.json, server-speed.json, network-limit.json, kept-lines.json, kept-lines.jsonl.gz, prewarm-restart.json"},
			lacks: []string{shapeRecordFile, afterHourFile, "prewarm-restart.json"}},
		{name: "a restart step was skipped", shape: "ep-32-cache", outcome: "swap-first",
			fetched: func(t *testing.T, dir string) {
				if err := os.Remove(filepath.Join(dir, "prewarm-restart-2.json")); err != nil {
					t.Error(err)
				}
				rec, _, err := readStepFile[map[string]any](filepath.Join(dir, shapeRecordFile), "record", "a record", false)
				if err != nil {
					t.Error(err)
					return
				}
				rec["prewarm_steps"] = []any{map[string]any{"step": "prewarm-stop"}, map[string]any{"step": "prewarm-restart"},
					map[string]any{"step": "prewarm-restart-2", "skipped": true, "skip_reason": skipped}}
				if err := writeIndentedJSON(filepath.Join(dir, shapeRecordFile), rec); err != nil {
					t.Error(err)
				}
			},
			fails: []string{"prewarm-restart-2.json (" + skipped + ")"},
			posts: []string{"missing round-trip-after.json, server-speed.json, network-limit.json, kept-lines.jsonl.gz; not applicable prewarm-restart-2.json (" + skipped + ")"},
			lacks: []string{"prewarm-restart-2.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, map[string][]string{"n4-48-inrow/first": {"swap-first"}, tc.shape + "/first": {tc.outcome}})
			kube := &hookedCampaignCluster{fakeCampaignCluster: c.cluster, fetched: func(name, dir string) {
				if j := c.cluster.jobs[name]; tc.fetched != nil && j.shape == tc.shape && j.role == campaignRoleShape && j.ended {
					tc.fetched(t, dir)
				}
			}}
			err := c.runOn(kube, c.tools, testDryRunStart(c.start)...)
			run := jobOfState(c.stateNow(), tc.shape, shapeKindFirst)
			for _, want := range append(tc.fails, "the dry run fails", run.Name) {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("the dry run ended with %v, want it to fail naming %q; it printed:\n%s", err, want, &c.out)
				}
			}
			reports := c.stateNow().Reports
			decision := reportDecision(t, reports[len(reports)-1])
			for _, want := range append(tc.lacks, "not complete", tc.shape) {
				if !strings.Contains(decision, want) {
					t.Errorf("the last report's decision is %q, want it to name %q", decision, want)
				}
			}
			if strings.Contains(decision, "not run yet") {
				t.Errorf("the last report's decision is %q, though every Job has ended", decision)
			}
			result, err := os.ReadFile(filepath.Join(c.state, campaignResultFile))
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.posts {
				if !strings.Contains(string(result), "- "+run.Name+" ("+run.what()+"): "+want) {
					t.Errorf("%s does not say of the run %s %q:\n%s", campaignResultFile, run.Name, want, result)
				}
			}
		})
	}
}
