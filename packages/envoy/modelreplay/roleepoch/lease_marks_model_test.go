package roleepoch_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

type suspendMark struct {
	Binding  int64    `json:"binding"`
	N        int64    `json:"n"`
	State    string   `json:"state"`
	Projects []string `json:"projects"`
	Applied  int64    `json:"applied"`
}

type markLog struct {
	Identity   int64       `json:"identity"`
	Seq        int64       `json:"seq"`
	Record     suspendMark `json:"record"`
	Owner      suspendMark `json:"owner"`
	Present    bool        `json:"present"`
	Barrier    bool        `json:"barrier"`
	Reconciled bool        `json:"reconciled"`
	Held       bool        `json:"held"`
	Full       bool        `json:"full"`
	Cause      string      `json:"cause"`
	Repair     int64       `json:"repair"`
}

type markView struct {
	Kind     string      `json:"kind"`
	Identity int64       `json:"identity"`
	Seq      int64       `json:"seq"`
	Record   suspendMark `json:"record"`
	LeaseSeq int64       `json:"leaseSeq"`
	Indexed  []int64     `json:"indexed"`
}

type markRead struct {
	Taken  bool        `json:"taken"`
	Mode   string      `json:"mode"`
	Fence  int64       `json:"fence"`
	Landed bool        `json:"landed"`
	UpTo   int64       `json:"upTo"`
	State  string      `json:"state"`
	Record suspendMark `json:"record"`
}

type markMail struct {
	Project     string      `json:"project"`
	Stage       string      `json:"stage"`
	Seq         int64       `json:"seq"`
	Admitted    suspendMark `json:"admitted"`
	StoredAt    int64       `json:"storedAt"`
	WakePending bool        `json:"wakePending"`
	AnswerEnded bool        `json:"answerEnded"`
	Ignored     bool        `json:"ignored"`
}

type markObligation struct {
	Pub     int64 `json:"pub"`
	Binding int64 `json:"binding"`
	N       int64 `json:"n"`
}

type markWake struct {
	Pub      int64  `json:"pub"`
	Binding  int64  `json:"binding"`
	N        int64  `json:"n"`
	Project  string `json:"project"`
	Revision int64  `json:"revision"`
}

type markWork struct {
	Kind    string `json:"kind"`
	Pub     int64  `json:"pub"`
	Binding int64  `json:"binding"`
	N       int64  `json:"n"`
}

type markEvent struct {
	Kind             string      `json:"kind"`
	Result           string      `json:"result"`
	Replica          int64       `json:"replica"`
	Read             markRead    `json:"read"`
	Owner            suspendMark `json:"owner"`
	Holder           string      `json:"holder"`
	Process          string      `json:"process"`
	Pair             pair        `json:"pair"`
	Revision         int64       `json:"revision"`
	Who              string      `json:"who"`
	RequestedProcess string      `json:"requestedProcess"`
	Mode             string      `json:"mode"`
	Presence         string      `json:"presence"`
	Project          string      `json:"project"`
	Pub              int64       `json:"pub"`
	Fence            int64       `json:"fence"`
	UpTo             int64       `json:"upTo"`
	Fresh            bool        `json:"fresh"`
	PreMark          []int64     `json:"preMark"`
	StoreMark        suspendMark `json:"storeMark"`
}

type markPassState struct {
	Step       string       `json:"step"`
	Project    string       `json:"project"`
	Pub        int64        `json:"pub"`
	Lease      lease        `json:"lease"`
	Bucket     bucket       `json:"bucket"`
	Mailbox    mailbox      `json:"mailbox"`
	World      world        `json:"world"`
	Ledger     ledger       `json:"ledger"`
	Outcome    outcome      `json:"outcome"`
	Forward    forwardState `json:"forward"`
	Serving    bool         `json:"serving"`
	Recovering bool         `json:"recovering"`
	ScanTarget int64        `json:"scanTarget"`
	Wakes      []markWake   `json:"wakes"`
}

func (p markPassState) state(outer modelState) modelState {
	outer.Lease, outer.Bucket, outer.Mailbox = p.Lease, p.Bucket, p.Mailbox
	outer.World, outer.Ledger, outer.Outcome, outer.Forward = p.World, p.Ledger, p.Outcome, p.Forward
	outer.Replicas.Serving, outer.Replicas.Recovering = p.Serving, p.Recovering
	outer.Replicas.Scan.Target = p.ScanTarget
	outer.Replicas.Marks.Wakes = p.Wakes
	outer.Replicas.Marks.Witness = nil
	return outer
}

func checkMarkBaseline(s modelState) string {
	for _, property := range modelProperties {
		if broken := property.check(s); broken != "" {
			return property.name + ": " + broken
		}
	}
	for i, state := range s.Replicas.Marks.Witness {
		if state.World.Object.Generation != s.World.Object.Generation {
			return fmt.Sprintf("minute witness %d (%s): generation %d differs from the outer generation %d", i, state.Step, state.World.Object.Generation, s.World.Object.Generation)
		}
		at := state.state(s)
		for _, property := range modelProperties {
			if broken := property.check(at); broken != "" {
				return fmt.Sprintf("minute witness %d (%s): %s: %s", i, state.Step, property.name, broken)
			}
		}
	}
	return ""
}

type markState struct {
	Corpus      string             `json:"corpus"`
	Scenario    int64              `json:"scenario"`
	Phase       int64              `json:"phase"`
	Log         markLog            `json:"log"`
	Previous    suspendMark        `json:"previous"`
	Views       map[int64]markView `json:"views"`
	Fences      map[int64]int64    `json:"fences"`
	FenceIDs    map[int64]int64    `json:"fenceIDs"`
	Mail        map[int64]markMail `json:"mail"`
	Wakes       []markWake         `json:"wakes"`
	Obligations []markObligation   `json:"obligations"`
	Excused     []markObligation   `json:"excused"`
	Withheld    []markWork         `json:"withheld"`
	Settled     []markWork         `json:"settled"`
	Presence    string             `json:"presence"`
	PendingSoft bool               `json:"pendingSoft"`
	FailedSoft  bool               `json:"failedSoft"`
	RetriedSoft bool               `json:"retriedSoft"`
	SoftReady   bool               `json:"softReady"`
	SoftDone    bool               `json:"softDone"`
	Last        markEvent          `json:"last"`
	Witness     []markPassState    `json:"witness"`
}

const (
	markPhases       = 24
	markSteps        = 36
	markFaultSamples = 256
)

var markScenarios = map[string]int{"suspend": 10, "markread": 18}

var markFaults = map[string]struct{ property, focus string }{
	"soft-claim-takes-marked-holder":        {"suspendMarkClaims", "suspend"},
	"reap-takes-marked-holder":              {"suspendMarkClaims", "suspend"},
	"mark-protects-after-end":               {"suspendMarkClaims", "suspend"},
	"wake-scoped-by-other-mark":             {"suspendMarkWakes", "suspend"},
	"same-n-retry-wakes-again":              {"suspendMarkWakes", "suspend"},
	"lagging-lease-read":                    {"P0", "markread"},
	"stale-none-waits-fence":                {"P0", "markread"},
	"wake-at-admission":                     {"P1a", "markread"},
	"missing-stream-as-no-mark":             {"P2", "markread"},
	"withheld-wake-never-given":             {"P1b", "markread"},
	"soft-claim-on-unread-mark":             {"P2", "markread"},
	"soft-claim-on-stale-ended-mark":        {"P2", "markread"},
	"wake-dropped-on-lagging-mark-read":     {"P1b", "markread"},
	"role-taken-without-f-at-full-bucket":   {"P4", "markread"},
	"role-taken-at-full-bucket":             {"P4", "markread"},
	"takeover-stays-unavailable-after-room": {"P5", "markread"},
}

var markSafetyChecks = map[string]func(modelState) string{
	"suspendMarkClaims": checkSuspendClaims,
	"suspendMarkWakes":  checkSuspendWakes,
	"P0":                checkMarkP0,
	"P1a":               checkMarkP1a,
	"P2":                checkMarkP2,
	"P4":                checkMarkP4,
}

func markLive(age string) bool { return age == "299" || age == "300" }

func checkSuspendClaims(s modelState) string {
	e := s.Replicas.Marks.Last
	took := s.Lease.Holder != e.Holder || s.Lease.Process != e.Process
	claim := e.Kind == "markClaim"
	other := e.Holder != "" && e.Who != e.Holder
	marked := e.Holder == "s1" && e.Owner.State == "standing"
	read := (e.Owner.State == "ended" || e.Owner.State == "absent") && e.Read.State != "unknown"
	switch {
	case slices.Contains([]string{"markApply", "markRewrite", "markEnd", "markAbsent"}, e.Kind) && (s.Lease.Pair != e.Pair || s.Lease.Holder != e.Holder || s.Lease.Rev != e.Revision):
		return fmt.Sprintf("%s changed the lease from %s at %+v to %s at %+v", e.Kind, e.Holder, e.Pair, s.Lease.Holder, s.Lease.Pair)
	case claim && other && marked && took && e.Mode != "hard":
		return fmt.Sprintf("the %s claim of %s took the role from the marked holder", e.Mode, e.Who)
	case e.Kind == "markReap" && marked && took:
		return "a reap took the role from the marked holder"
	case claim && other && e.Mode == "soft" && read:
		want := "granted"
		if markLive(e.Presence) {
			want = "held"
		}
		if e.Result != want {
			return fmt.Sprintf("with the mark %s and presence %s, a soft claim answered %s, want %s", e.Owner.State, e.Presence, e.Result, want)
		}
	case e.Kind == "markReap" && e.Holder != "" && read && (e.Presence == "missing" || e.Presence == "gone") && e.Result != "released":
		return fmt.Sprintf("with the mark %s, the reap of a holder with no presence answered %s", e.Owner.State, e.Result)
	case claim && e.Holder == e.Who && e.Process == e.RequestedProcess && (e.Result != "granted" || s.Lease.Pair != e.Pair):
		return fmt.Sprintf("the holder's own claim answered %s and left the pair %+v, want %+v", e.Result, s.Lease.Pair, e.Pair)
	}
	if want := (pair{Generation: e.Pair.Generation, Count: e.Pair.Count + 1}); (e.Kind == "markRelease" || claim && took) && s.Lease.Pair != want {
		return fmt.Sprintf("%s changed the holder and left the pair %+v, want %+v", e.Kind, s.Lease.Pair, want)
	}
	return ""
}

func checkSuspendWakes(s modelState) string {
	m := s.Replicas.Marks
	seen := map[markObligation]bool{}
	for _, w := range m.Wakes {
		if m.Mail[w.Pub].Project != w.Project {
			return fmt.Sprintf("the wake %+v names another project than its message's %s", w, m.Mail[w.Pub].Project)
		}
		id := markObligation{Pub: w.Pub, Binding: w.Binding, N: w.N}
		if seen[id] {
			return fmt.Sprintf("message %d has two wakes for binding %d's mark %d", w.Pub, w.Binding, w.N)
		}
		seen[id] = true
		for _, mark := range []suspendMark{m.Log.Owner, m.Previous} {
			if w.Binding == mark.Binding && w.N == mark.N && !slices.Contains(mark.Projects, w.Project) {
				return fmt.Sprintf("the wake %+v is outside its mark's projects %v", w, mark.Projects)
			}
		}
	}
	return ""
}

func markWoke(m markState, pub, binding, n int64) bool {
	return slices.ContainsFunc(m.Wakes, func(w markWake) bool { return w.Pub == pub && w.Binding == binding && w.N == n })
}

func checkMarkP0(s modelState) string {
	e := s.Replicas.Marks.Last
	if e.Kind != "noneWaits" || e.Result != "none" {
		return ""
	}
	if len(e.PreMark) != 0 || !e.Fresh || e.UpTo < e.Fence {
		return fmt.Sprintf("none waits was answered at %d for the fence %d (fresh %t) while the messages %v waited from before the mark", e.UpTo, e.Fence, e.Fresh, e.PreMark)
	}
	return ""
}

func checkMarkP1a(s modelState) string {
	m := s.Replicas.Marks
	e := m.Last
	if e.Kind != "markStored" || e.Holder != "s1" || e.StoreMark.State != "standing" || !slices.Contains(e.StoreMark.Projects, e.Project) {
		return ""
	}
	if !markWoke(m, e.Pub, e.StoreMark.Binding, e.StoreMark.N) {
		return fmt.Sprintf("message %d was stored under binding %d's standing mark %d with no wake", e.Pub, e.StoreMark.Binding, e.StoreMark.N)
	}
	return ""
}

func markTook(s modelState) bool {
	e := s.Replicas.Marks.Last
	switch e.Kind {
	case "markClaim":
		return e.Mode == "soft" && e.Who != e.Holder && s.Lease.Holder != e.Holder
	case "markReap":
		return s.Lease.Holder != e.Holder
	case "markGone":
		return e.Result == "gone"
	}
	return false
}

func checkMarkP2(s modelState) string {
	m := s.Replicas.Marks
	e := m.Last
	if markTook(s) && e.Holder == "s1" && e.Owner.State == "standing" && e.Owner.Applied <= m.Phase {
		return fmt.Sprintf("%s answered %s over the standing mark %+v", e.Kind, e.Result, e.Owner)
	}
	return ""
}

func checkMarkP4(s modelState) string {
	e := s.Replicas.Marks.Last
	if markTook(s) && (!e.Read.Landed || e.Read.Mode != "fresh" || e.Read.Fence == 0 || e.Read.UpTo < e.Read.Fence || e.Read.State == "unknown") {
		return fmt.Sprintf("%s answered %s on the read %+v, which is not at or above a fence of its own", e.Kind, e.Result, e.Read)
	}
	return ""
}

func markRunOptions(main, focus string) modelreplay.RunOptions {
	return modelreplay.RunOptions{Main: main, Module: focusModule(focus), Seed: modelSeed, Traces: modelTraces, Samples: modelTraces, Steps: markSteps}
}

func markTraces(t *testing.T, focus string) map[int64][][]decodedState {
	t.Helper()
	entry := readModelEntry(t, repositoryRoot(t))
	traces := map[int64][][]decodedState{}
	for _, trace := range modelreplay.Quint(t).Run(t, markRunOptions(entry.Main, focus)) {
		states := decodeTrace(t, trace)
		last := states[len(states)-1].Replicas.Marks
		if last.Phase != markPhases {
			t.Fatalf("%s: scenario %d of %s stopped after step %d of its %d", trace.Name, last.Scenario, focus, last.Phase, markPhases)
		}
		traces[last.Scenario] = append(traces[last.Scenario], states)
	}
	if len(traces) != markScenarios[focus] {
		t.Fatalf("the traces reach the scenarios %v of %s, want all %d", slices.Sorted(maps.Keys(traces)), focus, markScenarios[focus])
	}
	return traces
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItSuspendMarks(t *testing.T) {
	t.Parallel()
	checkMarkCorpus(t, "suspend")
}

func TestTheOneHolderModelHoldsAndEachPlantedFaultBreaksItMarkReads(t *testing.T) {
	t.Parallel()
	checkMarkCorpus(t, "markread")
}

func checkMarkCorpus(t *testing.T, focus string) {
	t.Helper()
	for scenario, traces := range markTraces(t, focus) {
		for _, states := range traces {
			for _, state := range states {
				if broken := checkMarkBaseline(state.modelState); broken != "" {
					t.Fatalf("scenario %d, state %d (%s): %s", scenario, state.index, state.Replicas.Marks.Last.Kind, broken)
				}
				for name, check := range markSafetyChecks {
					if broken := check(state.modelState); broken != "" {
						t.Fatalf("scenario %d, state %d (%s): %s breaks: %s", scenario, state.index, state.Replicas.Marks.Last.Kind, name, broken)
					}
				}
			}
		}
	}
	root := repositoryRoot(t)
	entry := readModelEntry(t, root)
	patches := markFaultPatches(t, root)
	for _, name := range slices.Sorted(maps.Keys(markFaults)) {
		fault := markFaults[name]
		check, safety := markSafetyChecks[fault.property]
		if fault.focus != focus || !safety {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			copied := copyModel(t, root, entry)
			apply := exec.CommandContext(t.Context(), "git", "apply", "-p1", filepath.FromSlash(patches[name]))
			apply.Dir = copied
			if out, err := apply.CombinedOutput(); err != nil {
				t.Fatalf("git apply -p1 %s: %v\n%s", patches[name], err, out)
			}
			opts := markRunOptions(entry.Main, focus)
			opts.Invariant, opts.Traces, opts.Samples = fault.property, 1, markFaultSamples
			for _, trace := range modelreplay.Quint(t).WithModelRoot(copied).Run(t, opts) {
				for _, state := range decodeTrace(t, trace) {
					if broken := check(state.modelState); broken != "" {
						t.Logf("state %d breaks %s: %s", state.index, fault.property, broken)
						return
					}
				}
			}
			t.Fatalf("no state of %d samples breaks %s", markFaultSamples, fault.property)
		})
	}
}

func markFaultPatches(t *testing.T, root string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, manifestPath))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Models []struct {
			ID     string       `json:"id"`
			Faults []modelFault `json:"faults"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatalf("read %s: %v", manifestPath, err)
	}
	patches := map[string]string{}
	for _, model := range manifest.Models {
		if model.ID != modelID {
			continue
		}
		for _, fault := range model.Faults {
			if want, ok := markFaults[fault.Name]; ok && want.property == fault.Violates {
				patches[fault.Name] = fault.Patch
			}
		}
	}
	if len(patches) != len(markFaults) {
		t.Fatalf("%s maps the mark faults %v to their properties, want %v", manifestPath, slices.Sorted(maps.Keys(patches)), markFaults)
	}
	return patches
}
