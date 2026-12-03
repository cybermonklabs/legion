package roleepoch_test

//ci:reads tests/models/manifest.json TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt reads the role-epoch entry's model file and planted faults from it
//ci:reads tests/models/role-epoch/** TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt passes the model to Quint and applies each fault patch to a copy of it

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

const (
	manifestPath = "tests/models/manifest.json"
	modelID      = "role-epoch"
	pinsPath     = ".github/ci-tools.yaml"
)

// modelSeeds are the fixed seeds of TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt; each
// fault's copy runs at the same seeds and bounds as the model.
var modelSeeds = []string{"0x7348", "0x6722", "0x7055"}

// modelBounds are the bounds of each seed's run. Every sample is written as a trace, so every
// sampled state is checked.
const modelTraces, modelSteps = 200, 30

// The properties of tests/models/role-epoch/role_epoch.qnt, each evaluated here from the ITF
// state, since modelreplay.RunOptions takes no invariant. Each returns what breaks it, or "".
var modelProperties = []struct {
	name  string
	check func(modelState) string
}{
	{"noFormerHolderAfterTheNewHoldersFirstCommit", formerHolderAfterTheNewHoldersFirstCommit},
	{"noFormerHolderAtAnEnvoyRouteAfterTheAnswer", formerHolderAtAnEnvoyRouteAfterTheAnswer},
	{"epochNeverRepeatsOrFalls", epochRepeatsOrFalls},
}

// The witnesses of the model, each an observation of one state.
var modelWitnesses = []struct {
	name    string
	reached func(modelState) bool
}{
	{"holderChanged", holderChanged},
	{"restoredAndRaised", restoredAndRaised},
	{"refusedByTheEpochItRead", refusedByTheEpochItRead},
	{"formerHolderCommitsInsideOneRead", formerHolderCommitsInsideOneRead},
}

// stepRuleActions are the actions that must leave each role's epoch as it was.
var stepRuleActions = []string{"writePresence", "renew", "readRole", "handBack"}

// The planted faults the manifest must list, each with the property it breaks.
var wantFaults = map[string]string{
	"destination-skips-check":       "noFormerHolderAfterTheNewHoldersFirstCommit",
	"destination-keeps-stale-epoch": "noFormerHolderAfterTheNewHoldersFirstCommit",
	"restore-without-raise":         "epochNeverRepeatsOrFalls",
}

// Not parallel: each fault's subtest moves the working directory into the fault's copy
// (t.Chdir), since modelreplay.Quint takes its repository root from the working directory, and
// a test that changes it cannot run beside another test.
func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksIt(t *testing.T) {
	root := repositoryRoot(t)
	entry := readModelEntry(t, root)
	t.Logf("Quint model %s: seeds=%v, traces=samples=%d, steps=%d", entry.Main, modelSeeds, modelTraces, modelSteps)

	if !t.Run("the model as it stands", func(t *testing.T) {
		checkTheModel(t, modelreplay.Quint(t), entry.Main)
	}) {
		return
	}

	for _, fault := range entry.Faults {
		t.Run(fault.Name, func(t *testing.T) {
			copied := copyModel(t, root, entry)
			apply := exec.CommandContext(t.Context(), "git", "apply", "-p1", filepath.FromSlash(fault.Patch))
			apply.Dir = copied
			if out, err := apply.CombinedOutput(); err != nil {
				t.Fatalf("git apply -p1 %s: %v\n%s", fault.Patch, err, out)
			}
			t.Chdir(copied)
			breaks(t, modelreplay.Quint(t), entry.Main, fault.Violates)
		})
	}
}

// checkTheModel runs the model at each seed and checks every property on every state, the step
// rule and the read rule on every step, and that the traces reach each witness and take each
// action of the step rule on a role that carries an epoch.
func checkTheModel(t *testing.T, quint modelreplay.QuintRunner, main string) {
	reached := map[string]int{}
	var traces, states int
	for _, seed := range modelSeeds {
		for _, trace := range quint.Run(t, runOptions(main, seed)) {
			traces++
			decoded := decodeTrace(t, trace)
			for i, state := range decoded {
				states++
				for _, property := range modelProperties {
					if broken := property.check(state.modelState); broken != "" {
						t.Errorf("seed %s, %s, state %d (%s): %s breaks: %s", seed, trace.Name, state.index, state.action, property.name, broken)
					}
				}
				for _, witness := range modelWitnesses {
					if witness.reached(state.modelState) {
						reached[witness.name]++
					}
				}
				if i > 0 {
					if err := checkStep(decoded[i-1], state, reached); err != nil {
						t.Errorf("seed %s, %s, state %d (%s): %v", seed, trace.Name, state.index, state.action, err)
					}
				}
			}
		}
	}
	if t.Failed() {
		return
	}
	names := make([]string, 0, len(modelProperties))
	for _, property := range modelProperties {
		names = append(names, property.name)
	}
	t.Logf("the model holds %s on every one of %d states of %d traces", strings.Join(names, ", "), states, traces)
	for _, witness := range modelWitnesses {
		if reached[witness.name] == 0 {
			t.Errorf("no state of the %d traces reaches the witness %s", traces, witness.name)
		}
	}
	for _, action := range stepRuleActions {
		if reached[stepRuleKey(action)] == 0 {
			t.Errorf("no trace takes %s on a role that carries an epoch, so the step rule never compared its epoch", action)
		}
	}
	if reached[readRuleKey] == 0 {
		t.Errorf("no trace tries to commit an effect older than the epoch its request read, so the read rule never applied")
	}
	t.Logf("states reaching each witness and steps under each rule: %v", reached)
}

// breaks requires a decoded trace of the fault's copy with a state that breaks property.
func breaks(t *testing.T, quint modelreplay.QuintRunner, main, property string) {
	var check func(modelState) string
	for _, p := range modelProperties {
		if p.name == property {
			check = p.check
		}
	}
	if check == nil {
		t.Fatalf("the fault names %s, which is not a property this test evaluates", property)
	}
	var traces int
	for _, seed := range modelSeeds {
		for _, trace := range quint.Run(t, runOptions(main, seed)) {
			traces++
			for _, state := range decodeTrace(t, trace) {
				if broken := check(state.modelState); broken != "" {
					t.Logf("seed %s, %s, state %d (%s) breaks %s: %s", seed, trace.Name, state.index, state.action, property, broken)
					return
				}
			}
		}
	}
	t.Fatalf("no state of the fault's %d traces breaks %s", traces, property)
}

func runOptions(main, seed string) modelreplay.RunOptions {
	return modelreplay.RunOptions{Main: main, Seed: seed, Traces: modelTraces, Samples: modelTraces, Steps: modelSteps}
}

// The state of tests/models/role-epoch/role_epoch.qnt, one field per variable.
type modelState struct {
	Store        map[string]roleRecord           `json:"store"`
	Backup       map[string]roleRecord           `json:"backup"`
	Clock        int64                           `json:"clock"`
	Phase        string                          `json:"phase"`
	Given        map[string][]int64              `json:"given"`
	Raises       map[string][]epochRaise         `json:"raises"`
	Answered     map[string][]holder             `json:"answered"`
	Stored       map[string]map[string]int64     `json:"stored"`
	Inflight     map[string]map[string][]request `json:"inflight"`
	Committed    map[string]map[string][]commit  `json:"committed"`
	RouteCommits map[string][]commit             `json:"routeCommits"`
	LastCommit   commitAttempt                   `json:"lastCommit"`
}

// roleRecord is what Envoy keeps for a role: nothing, a claim or a delete marker.
type roleRecord struct {
	Kind       string `json:"kind"`
	Session    string `json:"session"`
	Process    string `json:"process"`
	Epoch      int64  `json:"epoch"`
	HandedBack bool   `json:"handedBack"`
	Tenure     int64  `json:"tenure"`
}

// holder is a claim Envoy answered: its holder, its epoch and the place of that epoch among the
// role's epochs (tenure), which orders the holders by when Envoy gave each its epoch.
type holder struct {
	Session string `json:"session"`
	Process string `json:"process"`
	Epoch   int64  `json:"epoch"`
	Tenure  int64  `json:"tenure"`
}

type request struct {
	Holder holder `json:"holder"`
	Read   int64  `json:"read"`
}

// commit is an effect committed, with the highest tenure the place had seen before it.
type commit struct {
	Holder holder `json:"holder"`
	Prior  int64  `json:"prior"`
}

type commitAttempt struct {
	Dest    string  `json:"dest"`
	Role    string  `json:"role"`
	Request request `json:"request"`
	Result  string  `json:"result"`
	Prior   int64   `json:"prior"`
}

type epochRaise struct {
	From int64 `json:"from"`
	To   int64 `json:"to"`
}

var stateVariables = []string{
	"answered", "backup", "clock", "committed", "given", "inflight", "lastCommit", "phase",
	"raises", "routeCommits", "store", "stored",
}

func (r roleRecord) servedEpoch() int64 {
	if r.Kind == "claim" {
		return r.Epoch
	}
	return 0
}

type decodedState struct {
	modelState
	index  int
	action string
	picks  modelreplay.Record
}

func decodeTrace(t *testing.T, trace modelreplay.Trace) []decodedState {
	t.Helper()
	if vars := slices.Sorted(slices.Values(trace.Vars)); !slices.Equal(vars, stateVariables) {
		t.Fatalf("%s: variables %v, want %v", trace.Name, vars, stateVariables)
	}
	states := make([]decodedState, 0, len(trace.States))
	for _, state := range trace.States {
		vars := make(map[string]any, len(state.Vars))
		for name, value := range state.Vars {
			v, err := plain(value)
			if err != nil {
				t.Fatalf("%s state %d: variable %s: %v", trace.Name, state.Index, name, err)
			}
			vars[name] = v
		}
		data, err := json.Marshal(vars)
		if err != nil {
			t.Fatalf("%s state %d: %v", trace.Name, state.Index, err)
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.DisallowUnknownFields()
		decoded := decodedState{index: state.Index, action: state.Action, picks: state.NondetPicks}
		if err := decoder.Decode(&decoded.modelState); err != nil {
			t.Fatalf("%s state %d: decode the model state: %v", trace.Name, state.Index, err)
		}
		states = append(states, decoded)
	}
	return states
}

// plain turns a decoded ITF value into the JSON shape of the model's types: records and maps
// with string keys as objects, sets and lists as arrays, integers as numbers.
func plain(value modelreplay.Value) (any, error) {
	switch v := value.(type) {
	case bool, string:
		return v, nil
	case *big.Int:
		if !v.IsInt64() {
			return nil, fmt.Errorf("integer %s is out of range", v)
		}
		return v.Int64(), nil
	case modelreplay.List:
		return plainElements(v)
	case modelreplay.Set:
		return plainElements(v)
	case modelreplay.Record:
		out := make(map[string]any, len(v))
		for key, item := range v {
			p, err := plain(item)
			if err != nil {
				return nil, fmt.Errorf("field %s: %w", key, err)
			}
			out[key] = p
		}
		return out, nil
	case modelreplay.Map:
		out := make(map[string]any, len(v))
		for _, entry := range v {
			key, ok := entry.Key.(string)
			if !ok {
				return nil, fmt.Errorf("map key %v is not a string", entry.Key)
			}
			p, err := plain(entry.Value)
			if err != nil {
				return nil, fmt.Errorf("key %s: %w", key, err)
			}
			out[key] = p
		}
		return out, nil
	default:
		return nil, fmt.Errorf("unexpected ITF value %T", value)
	}
}

func plainElements(values []modelreplay.Value) ([]any, error) {
	out := make([]any, 0, len(values))
	for _, value := range values {
		p, err := plain(value)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// pickString is the string a step's nondeterministic pick name chose.
func pickString(state decodedState, name string) (string, error) {
	pick, ok := state.picks[name].(modelreplay.Variant)
	value, isString := pick.Value.(string)
	if !ok || pick.Tag != "Some" || !isString {
		return "", fmt.Errorf("expected a string in nondeterministic pick %s, got %v", name, state.picks[name])
	}
	return value, nil
}

func maxTenure[T any](items []T, tenure func(T) int64) int64 {
	var highest int64
	for _, item := range items {
		highest = max(highest, tenure(item))
	}
	return highest
}

func commitTenure(c commit) int64 { return c.Holder.Tenure }
func holderTenure(h holder) int64 { return h.Tenure }

// formerHolderAfterTheNewHoldersFirstCommit: for each role and destination, no effect of a former
// holder commits after the new holder's first effect committed there.
func formerHolderAfterTheNewHoldersFirstCommit(s modelState) string {
	for _, dest := range slices.Sorted(maps.Keys(s.Committed)) {
		for _, role := range slices.Sorted(maps.Keys(s.Committed[dest])) {
			for _, c := range s.Committed[dest][role] {
				if c.Holder.Tenure < c.Prior {
					return fmt.Sprintf("at %s, %s's effect of epoch %d (tenure %d) committed after an effect of tenure %d had",
						dest, role, c.Holder.Epoch, c.Holder.Tenure, c.Prior)
				}
			}
		}
	}
	return ""
}

// formerHolderAtAnEnvoyRouteAfterTheAnswer: at each Envoy route on the list, no effect of a former
// holder commits after Envoy answered the new holder's claim.
func formerHolderAtAnEnvoyRouteAfterTheAnswer(s modelState) string {
	for _, role := range slices.Sorted(maps.Keys(s.RouteCommits)) {
		for _, c := range s.RouteCommits[role] {
			if c.Holder.Tenure < c.Prior {
				return fmt.Sprintf("at an Envoy route, %s's effect of epoch %d (tenure %d) committed after Envoy answered tenure %d",
					role, c.Holder.Epoch, c.Holder.Tenure, c.Prior)
			}
		}
	}
	return ""
}

// epochRepeatsOrFalls: the epochs given to a role rise strictly, after a restore too, and while
// Envoy serves, a role's standing claim carries the latest of them.
func epochRepeatsOrFalls(s modelState) string {
	for _, role := range slices.Sorted(maps.Keys(s.Given)) {
		given := s.Given[role]
		for i := 1; i < len(given); i++ {
			if given[i] <= given[i-1] {
				return fmt.Sprintf("%s was given epoch %d after epoch %d", role, given[i], given[i-1])
			}
		}
		if rec := s.Store[role]; s.Phase == "serving" && rec.Kind == "claim" && (len(given) == 0 || rec.Epoch != given[len(given)-1]) {
			return fmt.Sprintf("Envoy serves %s's claim at epoch %d, and the epochs given to it are %v", role, rec.Epoch, given)
		}
	}
	return ""
}

func holderChanged(s modelState) bool {
	for _, answered := range s.Answered {
		for _, h := range answered {
			if h.Session != answered[0].Session || h.Process != answered[0].Process {
				return true
			}
		}
	}
	return false
}

// restoredAndRaised: a raise lifted a restored claim from an epoch below one given before it.
func restoredAndRaised(s modelState) bool {
	for role, raises := range s.Raises {
		for _, r := range raises {
			if slices.ContainsFunc(s.Given[role], func(e int64) bool { return r.From < e && e < r.To }) {
				return true
			}
		}
	}
	return false
}

// refusedByTheEpochItRead: the destination still stores the former holder's epoch, the former
// holder's request read a newer epoch from Envoy, no effect of that epoch has committed there, and
// the commit was refused.
func refusedByTheEpochItRead(s modelState) bool {
	last, q := s.LastCommit, s.LastCommit.Request
	if last.Result != "refused" || q.Read <= q.Holder.Epoch || s.Stored[last.Dest][last.Role] != q.Holder.Epoch {
		return false
	}
	return !slices.ContainsFunc(s.Committed[last.Dest][last.Role], func(c commit) bool { return c.Holder.Epoch >= q.Read })
}

// formerHolderCommitsInsideOneRead: a former holder's effect commits at a destination after Envoy
// answered the new claim, in a request that read Envoy before that claim landed and before the new
// holder's first effect committed there.
func formerHolderCommitsInsideOneRead(s modelState) bool {
	last, q := s.LastCommit, s.LastCommit.Request
	return last.Result == "committed" && q.Holder.Tenure < maxTenure(s.Answered[last.Role], holderTenure) &&
		q.Read <= q.Holder.Epoch && last.Prior <= q.Holder.Tenure
}

const readRuleKey = "read rule"

func stepRuleKey(action string) string { return "step rule: " + action }

// checkStep checks one step: the history of epochs given only grows and the clock only goes
// forward; the step rule (a presence write, a renewal, a read and a hand-back mark leave each
// role's epoch as it was); the read rule (a destination refuses an effect older than the epoch its
// request read from Envoy, and nothing commits, whatever it has stored); and that each commit
// records the highest tenure committed or answered before it.
func checkStep(before, after decodedState, counts map[string]int) error {
	if after.Clock < before.Clock {
		return fmt.Errorf("the clock went back from %d to %d", before.Clock, after.Clock)
	}
	for role, given := range before.Given {
		if !slices.Equal(after.Given[role][:min(len(given), len(after.Given[role]))], given) {
			return fmt.Errorf("the epochs given to %s went from %v to %v", role, given, after.Given[role])
		}
	}
	switch after.action {
	case "writePresence", "renew", "readRole", "handBack":
		for role, rec := range before.Store {
			if got := after.Store[role].servedEpoch(); got != rec.servedEpoch() {
				return fmt.Errorf("%s moved %s's epoch from %d to %d", after.action, role, rec.servedEpoch(), got)
			}
			if len(after.Given[role]) != len(before.Given[role]) {
				return fmt.Errorf("%s gave %s an epoch", after.action, role)
			}
		}
		carried, err := actsOnAnEpoch(before, after)
		if err != nil {
			return err
		}
		if carried {
			counts[stepRuleKey(after.action)]++
		}
	case "destinationCommit":
		last, q := after.LastCommit, after.LastCommit.Request
		if !slices.Contains(before.Inflight[last.Dest][last.Role], q) || slices.Contains(after.Inflight[last.Dest][last.Role], q) {
			return fmt.Errorf("the commit's request %+v was not in flight at %s for %s, or still is", q, last.Dest, last.Role)
		}
		committedBefore, committedAfter := before.Committed[last.Dest][last.Role], after.Committed[last.Dest][last.Role]
		if q.Holder.Epoch < q.Read {
			counts[readRuleKey]++
			if last.Result != "refused" || !sameSet(committedBefore, committedAfter) || before.Stored[last.Dest][last.Role] != after.Stored[last.Dest][last.Role] {
				return fmt.Errorf("an effect of epoch %d whose request read epoch %d from Envoy was not refused at %s for %s: %s, committed %v -> %v, stored %d -> %d",
					q.Holder.Epoch, q.Read, last.Dest, last.Role, last.Result, committedBefore, committedAfter,
					before.Stored[last.Dest][last.Role], after.Stored[last.Dest][last.Role])
			}
		}
		if last.Result == "committed" {
			want := commit{Holder: q.Holder, Prior: maxTenure(committedBefore, commitTenure)}
			if last.Prior != want.Prior || !slices.Contains(committedAfter, want) {
				return fmt.Errorf("the commit of %+v records prior tenure %d, want %d (committed %v)", q, last.Prior, want.Prior, committedAfter)
			}
		}
	case "routeEffect":
		for role, commits := range after.RouteCommits {
			prior := maxTenure(before.Answered[role], holderTenure)
			for _, c := range commits {
				if !slices.Contains(before.RouteCommits[role], c) && c.Prior != prior {
					return fmt.Errorf("an Envoy route's commit %+v of %s records prior tenure %d, want %d", c, role, c.Prior, prior)
				}
			}
		}
	}
	return nil
}

// actsOnAnEpoch reports whether a step of the step rule acted on a role whose claim carries an
// epoch: the picked role, or for a presence write, a role the picked session holds.
func actsOnAnEpoch(before, after decodedState) (bool, error) {
	if after.action == "writePresence" {
		session, err := pickString(after, "session")
		if err != nil {
			return false, err
		}
		for _, rec := range before.Store {
			if rec.Session == session && rec.servedEpoch() > 0 {
				return true, nil
			}
		}
		return false, nil
	}
	role, err := pickString(after, "role")
	if err != nil {
		return false, err
	}
	return before.Store[role].servedEpoch() > 0, nil
}

func sameSet[T comparable](a, b []T) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(item T) bool { return !slices.Contains(b, item) })
}

// modelEntry is what this test reads of the manifest's role-epoch entry.
type modelEntry struct {
	Dir    string
	Main   string
	Faults []modelFault
}

type modelFault struct {
	Name, Patch, Violates string
}

func readModelEntry(t *testing.T, root string) modelEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, manifestPath))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Models []struct {
			ID    string `json:"id"`
			Dir   string `json:"dir"`
			Quint struct {
				Main string `json:"main"`
			} `json:"quint"`
			Faults []struct {
				Name     string `json:"name"`
				Patch    string `json:"patch"`
				Violates string `json:"violates"`
			} `json:"faults"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	for _, model := range manifest.Models {
		if model.ID != modelID {
			continue
		}
		entry := modelEntry{Dir: model.Dir, Main: model.Dir + "/" + model.Quint.Main}
		for _, fault := range model.Faults {
			if want, ok := wantFaults[fault.Name]; !ok || want != fault.Violates {
				t.Fatalf("%s lists the fault %s violating %s, want one of %v", manifestPath, fault.Name, fault.Violates, wantFaults)
			}
			entry.Faults = append(entry.Faults, modelFault{Name: fault.Name, Patch: fault.Patch, Violates: fault.Violates})
		}
		if len(entry.Faults) != len(wantFaults) {
			t.Fatalf("%s lists %d faults for %s, want %v", manifestPath, len(entry.Faults), modelID, wantFaults)
		}
		return entry
	}
	t.Fatalf("%s has no model %s", manifestPath, modelID)
	return modelEntry{}
}

// repositoryRoot is the directory above the test's that holds the Quint pins and the manifest.
func repositoryRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, manifestPath)); err == nil {
			if _, err := os.Stat(filepath.Join(dir, pinsPath)); err == nil {
				return dir
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("no directory above the test holds %s and %s", manifestPath, pinsPath)
		}
		dir = parent
	}
}

// copyModel makes a root under t.TempDir() holding the Quint pins and a copy of the model's
// directory, which is all modelreplay.Quint and the model's run read.
func copyModel(t *testing.T, root string, entry modelEntry) string {
	t.Helper()
	copied := t.TempDir()
	for _, path := range []string{pinsPath, entry.Dir} {
		from := filepath.Join(root, filepath.FromSlash(path))
		err := filepath.WalkDir(from, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, name)
			if err != nil {
				return err
			}
			to := filepath.Join(copied, rel)
			if d.IsDir() {
				return os.MkdirAll(to, 0o755)
			}
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
				return err
			}
			return os.WriteFile(to, data, 0o644)
		})
		if err != nil {
			t.Fatalf("copy %s: %v", path, err)
		}
	}
	return copied
}
