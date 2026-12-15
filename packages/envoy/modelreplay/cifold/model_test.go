package cifold

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/modelreplay"
)

// The constants of ci_fold_core (tests/models/ci-fold/ci_fold.qnt) the replay reads a state by.
const (
	statusAbsent     int64 = -1
	statusQueued     int64 = 0
	statusInProgress int64 = 1
	statusCompleted  int64 = 2

	timeAbsent    int64 = 0
	timeStarted   int64 = 1
	timeCompleted int64 = 2

	conclusionNone    = ""
	conclusionSuccess = "success"
	conclusionFailure = "failure"

	maxSeq      = 4
	maxReads    = 2
	maxExpiries = 2
	maxCrashes  = 1
	slots       = 2
)

// modelIDs is IDS and modelPullRequests PULL_REQUESTS of ci_fold_core.
var (
	modelIDs          = []int64{1, 2}
	modelPullRequests = []int64{1, 2}
)

// stateVariables are ci_fold_core's variables, each of which a trace carries once, qualified by
// the one instance of the core its entry module imports (`<module>::core::<name>`).
var stateVariables = []string{
	"events", "github", "legacySettlements", "mbtStep", "projections", "reached", "reads", "record",
	"sender", "seq", "settlementEmissions", "settlements",
}

// driverVariables are the variables a generated schedule driver declares beside the core's
// (driverModule): no other variable of a driver's trace is read or allowed.
var driverVariables = []string{"expectedCall", "schedulePosition"}

// leaves are the 19 protocol leaves of ci_fold_core's step, and initialization: each owns the one
// assignment of mbtStep its transition makes (tests/models/ci-fold/README.md, "Concrete replay
// diagnostics").
var leaves = []string{
	"init", "advance", "changeConclusion", "rerun", "secondApp", "listOnSecondPullRequest", "recreate",
	"observe", "expire", "startRead", "answerRead", "answerPartialRead", "answerUnreadable",
	"legacyWrite", "legacyObserve", "legacyCarryMasked", "publishRevision", "crashBeforeRevisionMark",
	"publishSettlements", "crashBeforeSettlementMark",
}

type modelRunState struct {
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
}

type modelObservation struct {
	ID         int64  `json:"id"`
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
}

type modelGitHub struct {
	Runs         map[int64]modelRunState `json:"runs"`
	Changed      bool                    `json:"changed"`
	Inflight     []modelObservation      `json:"inflight"`
	PullRequests []int64                 `json:"pullRequests"`
	Shared       bool                    `json:"shared"`
}

type modelRunText struct {
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved"`
}

// modelRun is one run of the record; Boundary is the boundary of the read whose time Read keeps.
type modelRun struct {
	Status     int64        `json:"status"`
	Conclusion string       `json:"conclusion"`
	Unresolved bool         `json:"unresolved"`
	Read       int64        `json:"read"`
	Boundary   int64        `json:"boundary"`
	Seq        int64        `json:"seq"`
	Provenance int64        `json:"provenance"`
	Held       bool         `json:"held"`
	Full       modelRunText `json:"full"`
	Guard      int64        `json:"guard"`
	Covered    bool         `json:"covered"`
}

// modelRecord is the head's evidence record. First is S1, the version of the series' first commit;
// Bridged the pull requests a committing change of the series bridged or wrote; CarriedConflicts the
// carried concluded values the series took as second completions of their runs.
type modelRecord struct {
	Present          bool               `json:"present"`
	Series           int64              `json:"series"`
	Runs             map[int64]modelRun `json:"runs"`
	Named            int64              `json:"named"`
	Complete         bool               `json:"complete"`
	ReadAsked        bool               `json:"readAsked"`
	First            int64              `json:"first"`
	Bridged          []int64            `json:"bridged"`
	CarriedConflicts []modelConcluded   `json:"carriedConflicts"`
}

type modelReached struct {
	Series      int64           `json:"series"`
	Status      map[int64]int64 `json:"status"`
	Failed      []int64         `json:"failed"`
	Named       int64           `json:"named"`
	NamedStatus int64           `json:"namedStatus"`
}

type modelRead struct {
	Time     int64                   `json:"time"`
	Boundary int64                   `json:"boundary"`
	Answer   map[int64]modelRunState `json:"answer"`
}

type modelReads struct {
	Started int64       `json:"started"`
	Pending []modelRead `json:"pending"`
}

type modelText struct {
	Named int64                  `json:"named"`
	Runs  map[int64]modelRunText `json:"runs"`
}

type modelRevision struct {
	Series int64     `json:"series"`
	Seq    int64     `json:"seq"`
	Text   modelText `json:"text"`
}

type modelSender struct {
	Owed      []modelRevision `json:"owed"`
	Unmarked  modelRevision   `json:"unmarked"`
	Published modelRevision   `json:"published"`
}

type modelProjected struct {
	ID         int64  `json:"id"`
	Status     int64  `json:"status"`
	Conclusion string `json:"conclusion"`
	Guarded    bool   `json:"guarded"`
}

// modelConcluded is a projection's stored concluded run: the run below the name's own whose
// conclusion its write derived, ID 0 for none.
type modelConcluded struct {
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
}

type modelProjection struct {
	ID         int64          `json:"id"`
	Status     int64          `json:"status"`
	Conclusion string         `json:"conclusion"`
	TimeClass  int64          `json:"timeClass"`
	Guarded    bool           `json:"guarded"`
	Legacy     bool           `json:"legacy"`
	Other      modelProjected `json:"other"`
	Concluded  modelConcluded `json:"concluded"`
}

type modelEntry struct {
	ID         int64  `json:"id"`
	Conclusion string `json:"conclusion"`
	Unresolved bool   `json:"unresolved"`
}

type modelPublished struct {
	Generation int64      `json:"generation"`
	Entry      modelEntry `json:"entry"`
}

type modelClaim struct {
	Present bool  `json:"present"`
	Gen     int64 `json:"gen"`
}

type modelSettlement struct {
	Generation int64          `json:"generation"`
	Entry      modelEntry     `json:"entry"`
	Claim      modelClaim     `json:"claim"`
	Top        int64          `json:"top"`
	Published  modelPublished `json:"published"`
	PassSafe   bool           `json:"passSafe"`
}

type modelEvents struct {
	Expiries int64 `json:"expiries"`
	Crashes  int64 `json:"crashes"`
}

// modelCall is MBTStep: the one leaf a transition took and only its explicit arguments, every other
// field at MBT_IDLE's neutral value.
type modelCall struct {
	Leaf        string           `json:"leaf"`
	ID          int64            `json:"id"`
	P           int64            `json:"p"`
	Observation modelObservation `json:"observation"`
	Read        modelRead        `json:"read"`
}

type modelEmission struct {
	Pull      int64          `json:"pull"`
	Published modelPublished `json:"published"`
}

// modelState is one state of a concrete ci_fold_core instance, each variable as the model names it
// (tests/models/ci-fold/README.md, "State and actions").
type modelState struct {
	Events              modelEvents               `json:"events"`
	GitHub              modelGitHub               `json:"github"`
	LegacySettlements   map[int64]modelPublished  `json:"legacySettlements"`
	MBTStep             modelCall                 `json:"mbtStep"`
	Projections         map[int64]modelProjection `json:"projections"`
	Reached             modelReached              `json:"reached"`
	Reads               modelReads                `json:"reads"`
	Record              modelRecord               `json:"record"`
	Sender              modelSender               `json:"sender"`
	Seq                 int64                     `json:"seq"`
	SettlementEmissions []modelEmission           `json:"settlementEmissions"`
	Settlements         map[int64]modelSettlement `json:"settlements"`
}

// expectedCall is a schedule driver's own record of the call its step makes (driverModule): the
// leaf the parsed chain names and the arguments Quint evaluated from the chain's own expressions.
// readTime is the argument of an `...Of(t)` helper, whose full read the replay resolves from the
// pre-state's one pending read of that time.
type expectedCall struct {
	Leaf        string           `json:"leaf"`
	ID          int64            `json:"id"`
	P           int64            `json:"p"`
	Observation modelObservation `json:"observation"`
	ReadTime    int64            `json:"readTime"`
}

// The neutral values of ci_fold_core.
var (
	notCreated  = modelRunState{Status: statusAbsent, Conclusion: conclusionNone}
	noRunText   = modelRunText{Status: statusAbsent, Conclusion: conclusionNone}
	noProjected = modelProjected{Status: statusAbsent, Conclusion: conclusionNone}
	noEntry     = modelEntry{}
	noPublished = modelPublished{}
)

// idleCall is MBT_IDLE with leaf: the carrier a leaf with no arguments writes.
func idleCall(leaf string) modelCall {
	return modelCall{
		Leaf:        leaf,
		Observation: modelObservation{Status: statusAbsent, Conclusion: conclusionNone},
		Read:        modelRead{Answer: map[int64]modelRunState{1: notCreated, 2: notCreated}},
	}
}

func notHeld() modelRun {
	return modelRun{Status: statusAbsent, Conclusion: conclusionNone, Full: noRunText}
}

func noRecord(series int64) modelRecord {
	return modelRecord{Series: series, Runs: map[int64]modelRun{1: notHeld(), 2: notHeld()}}
}

func noProjection() modelProjection {
	return modelProjection{Status: statusAbsent, Conclusion: conclusionNone, TimeClass: timeAbsent, Other: noProjected}
}

func noRevision() modelRevision {
	return modelRevision{Text: textOf(noRecord(0))}
}

// textOf is the model's text(r): each run's last full row, and the name's run among those rows.
func textOf(r modelRecord) modelText {
	text := modelText{Runs: map[int64]modelRunText{}}
	for _, id := range modelIDs {
		text.Runs[id] = r.Runs[id].Full
		if id > text.Named && r.Runs[id].Full.Status != statusAbsent {
			text.Named = id
		}
	}
	return text
}

func runText(run modelRun) modelRunText {
	return modelRunText{Status: run.Status, Conclusion: run.Conclusion, Unresolved: run.Unresolved}
}

func anyHeld(runs map[int64]modelRun) bool {
	for _, id := range modelIDs {
		if runs[id].Held {
			return true
		}
	}
	return false
}

// checkOf and otherCheckOf are a projection's snapshot entries (checkOf, otherCheckOf).
func checkOf(o modelProjection) modelObservation {
	return modelObservation{ID: o.ID, Status: o.Status, Conclusion: o.Conclusion}
}

func otherCheckOf(o modelProjection) modelObservation {
	return modelObservation{ID: o.Other.ID, Status: o.Other.Status, Conclusion: o.Other.Conclusion}
}

// groupOf is the name's group of a projection (groupOf).
func groupOf(o modelProjection) string {
	if o.Other.ID > 0 && o.Other.Conclusion == conclusionFailure {
		return conclusionFailure
	}
	return o.Conclusion
}

// legacySettled is the model's legacySettled: the build before settled s's current generation.
func legacySettled(s modelSettlement, l modelPublished) bool {
	return l.Entry.ID > 0 && l.Generation == s.Generation
}

// settled is the single SettledEmitted flag both builds consult, regardless of the last writer.
func settled(s modelSettlement, l modelPublished) bool {
	return !s.Claim.Present && (s.Published.Entry.ID > 0 && s.Published.Generation == s.Generation || legacySettled(s, l))
}

func settles(o modelProjection) bool {
	return o.Status == statusCompleted && (o.Other.ID == 0 || o.Other.Status == statusCompleted)
}

// rearms is the model's rearms: whether a write of a pull request's record re-arms it.
func rearms(before, after modelProjection, settledBefore bool) bool {
	if before.Legacy || after.Legacy {
		return checkOf(before) != checkOf(after) ||
			(before.Legacy && !after.Legacy && settledBefore && groupOf(before) != groupOf(after))
	}
	return checkOf(before) != checkOf(after) || otherCheckOf(before) != otherCheckOf(after)
}

// concludedRearms is the model's concludedRearms: this build's write moves the stored concluded run,
// which its snapshot hashes and the build before neither keeps nor hashes.
func concludedRearms(before, after modelProjection) bool {
	return !after.Legacy && before.Concluded != after.Concluded
}

// timeClassOf derives the primary entry's time from its own unmasked source status.
func timeClassOf(status int64) int64 {
	switch status {
	case statusCompleted:
		return timeCompleted
	case statusInProgress:
		return timeStarted
	default:
		return timeAbsent
	}
}

// runOrder is the model's order of a run's state against an incoming one (compareRun).
type runOrder int

const (
	orderOlder runOrder = iota
	orderEqual
	orderUnresolved
	orderNewer
)

// modelIncoming is the model's Incoming: one state of a run, a read answer's where Read > 0.
type modelIncoming struct {
	Status     int64
	Conclusion string
	Read       int64
	Boundary   int64
}

// compareRun is the model's compareRun.
func compareRun(held modelRun, in modelIncoming) runOrder {
	switch {
	case in.Status > held.Status:
		return orderNewer
	case in.Status < held.Status:
		return orderOlder
	case held.Status < statusCompleted:
		return orderEqual
	case held.Unresolved && in.Read > 0:
		return settledByRead(held, in.Boundary)
	case held.Conclusion == in.Conclusion:
		return orderEqual
	case held.Read > 0 && in.Read > 0 && in.Read > held.Read:
		return orderNewer
	case held.Read > 0 && in.Read > 0 && in.Read < held.Read:
		return orderOlder
	case held.Read > 0 && in.Read > 0:
		return orderUnresolved
	case in.Read > 0:
		return settledByRead(held, in.Boundary)
	}
	return orderUnresolved
}

// settledByRead is the model's settledByRead.
func settledByRead(held modelRun, boundary int64) runOrder {
	if held.Seq <= boundary {
		return orderNewer
	}
	return orderUnresolved
}

// takeSource is the model's takeSource on the fields compareRun reads; the held flag and full row,
// which order nothing, stay as they were.
func takeSource(held modelRun, in modelIncoming, at int64) modelRun {
	switch order := compareRun(held, in); {
	case order == orderNewer && in.Status < statusCompleted:
		held.Status, held.Conclusion, held.Unresolved, held.Read, held.Boundary, held.Seq, held.Provenance =
			in.Status, conclusionNone, false, 0, 0, 0, 0
	case order == orderNewer:
		held.Status, held.Conclusion, held.Unresolved, held.Read, held.Boundary, held.Seq, held.Provenance =
			statusCompleted, in.Conclusion, false, in.Read, in.Boundary, at, 0
	case order == orderUnresolved && !held.Unresolved:
		held.Conclusion, held.Unresolved, held.Read, held.Boundary, held.Seq = conclusionNone, true, 0, 0, at
	case order == orderEqual && in.Status != statusAbsent && held.Provenance > 0:
		held.Provenance = 0
	}
	return held
}

// bridgedRuns is the runs the model's bridgedRecord leaves record r at the version at, on the
// fields compareRun reads: each pull request's entries in PR order, the name's entry then the other
// App's run, a display through importDisplay and a source fact through importRun, folded into a
// fresh record where r is none.
func bridgedRuns(r modelRecord, ps map[int64]modelProjection, at int64) map[int64]modelRun {
	runs := make(map[int64]modelRun, len(modelIDs))
	for _, id := range modelIDs {
		runs[id] = notHeld()
		if r.Present {
			runs[id] = r.Runs[id]
		}
	}
	for _, p := range modelPullRequests {
		o := ps[p]
		for _, e := range []modelProjected{{ID: o.ID, Status: o.Status, Conclusion: o.Conclusion}, o.Other} {
			held := runs[e.ID]
			in := modelIncoming{Status: e.Status, Conclusion: e.Conclusion}
			switch order := compareRun(held, in); {
			case e.ID == 0:
			case e.Status == statusInProgress && e.Conclusion == conclusionNone:
				if held.Status == statusAbsent {
					held.Status, held.Provenance = statusQueued, at
					runs[e.ID] = held
				}
			case order == orderNewer || order == orderUnresolved:
				runs[e.ID] = takeSource(held, in, at)
			}
		}
	}
	return runs
}

// classRearms is the model's conditional class-only increment, separate from tuple re-arms.
func classRearms(before, after modelProjection, s modelSettlement, l modelPublished) bool {
	return checkOf(before) == checkOf(after) && before.TimeClass != after.TimeClass &&
		(before.Legacy && !after.Legacy && after.Other.ID > 0 ||
			settled(s, l) || s.Claim.Present && s.Claim.Gen == s.Generation)
}

// rearmed is the model's rearmProjections for one pull request's settlement.
func rearmed(s modelSettlement, before, after modelProjection, l modelPublished) modelSettlement {
	if !rearms(before, after, legacySettled(s, l)) && !concludedRearms(before, after) && !classRearms(before, after, s, l) {
		return s
	}
	s.Generation++
	return s
}

// statusRank is frozen main's rank at an equal valid observation time.
func statusRank(status int64) int {
	if status == statusCompleted {
		return 1
	}
	return 0
}

// observationMayReplace orders the rig's natural incoming time against the persisted class.
func observationMayReplace(e modelProjection, o modelObservation) bool {
	at := timeClassOf(o.Status)
	switch {
	case e.TimeClass == timeAbsent:
		return true
	case at == timeAbsent:
		return false
	case at != e.TimeClass:
		return at > e.TimeClass
	default:
		return statusRank(o.Status) >= statusRank(e.Status)
	}
}

// legacyReplaces is the model's legacyReplaces: the build before's fold of o changes e.
func legacyReplaces(e modelProjection, o modelObservation) bool {
	return o.ID > e.ID || o.ID == e.ID && observationMayReplace(e, o) &&
		(o.Status != e.Status || o.Conclusion != e.Conclusion || timeClassOf(o.Status) != e.TimeClass)
}

// normal is s with each of its sets in one order, so two states with the same sets compare equal.
func (s modelState) normal() modelState {
	s.GitHub.Inflight = sortedObservations(s.GitHub.Inflight)
	s.GitHub.PullRequests = sortedInts(s.GitHub.PullRequests)
	s.Reached.Failed = sortedInts(s.Reached.Failed)
	s.Record.Bridged = sortedInts(s.Record.Bridged)
	s.Record.CarriedConflicts = slices.Clone(s.Record.CarriedConflicts)
	slices.SortFunc(s.Record.CarriedConflicts, func(a, b modelConcluded) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), strings.Compare(a.Conclusion, b.Conclusion))
	})
	s.Reads.Pending = slices.Clone(s.Reads.Pending)
	slices.SortFunc(s.Reads.Pending, func(a, b modelRead) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.Boundary, b.Boundary))
	})
	return s
}

func sortedObservations(set []modelObservation) []modelObservation {
	set = slices.Clone(set)
	slices.SortFunc(set, func(a, b modelObservation) int {
		return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Status, b.Status), strings.Compare(a.Conclusion, b.Conclusion))
	})
	return set
}

func sortedInts(set []int64) []int64 {
	set = slices.Clone(set)
	slices.Sort(set)
	return set
}

// variable is the value of name, one of stateVariables, in s.
func (s modelState) variable(name string) any {
	switch name {
	case "events":
		return s.Events
	case "github":
		return s.GitHub
	case "legacySettlements":
		return s.LegacySettlements
	case "mbtStep":
		return s.MBTStep
	case "projections":
		return s.Projections
	case "reached":
		return s.Reached
	case "reads":
		return s.Reads
	case "record":
		return s.Record
	case "sender":
		return s.Sender
	case "seq":
		return s.Seq
	case "settlementEmissions":
		return s.SettlementEmissions
	case "settlements":
		return s.Settlements
	}
	panic("cifold: no variable " + name)
}

// framed reports the first of names, each a variable, whose value post holds differently from pre,
// sets compared as sets.
func framed(pre, post modelState, names ...string) error {
	a, b := pre.normal(), post.normal()
	for _, name := range names {
		if !same(a.variable(name), b.variable(name)) {
			return fmt.Errorf("the transition changed %s, which it leaves as it is: %+v, then %+v", name, a.variable(name), b.variable(name))
		}
	}
	return nil
}

// same reports whether a and b are the same model value: the same JSON, an empty list and an absent
// one alike, since a decoded state's empty list and one the replay builds may differ only so.
func same(a, b any) bool {
	x, errA := sameForm(a)
	y, errB := sameForm(b)
	return errA == nil && errB == nil && bytes.Equal(x, y)
}

func sameForm(v any) ([]byte, error) {
	text, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return nil, err
	}
	return json.Marshal(replaceNulls(parsed))
}

// replaceNulls turns nil JSON values (from empty Go slices) into empty arrays so a nil slice and
// an allocated zero-length slice compare equal without rewriting string contents.
func replaceNulls(v any) any {
	switch x := v.(type) {
	case nil:
		return []any{}
	case []any:
		for i := range x {
			x[i] = replaceNulls(x[i])
		}
		return x
	case map[string]any:
		for k, val := range x {
			x[k] = replaceNulls(val)
		}
		return x
	default:
		return x
	}
}

// decodedTrace is a trace of a concrete ci_fold_core instance, each state decoded and checked
// against the state before it before any of it is replayed against Go.
type decodedTrace struct {
	name   string
	raw    modelreplay.Trace
	states []modelState
	picks  []modelreplay.Record
	// schedule is the parsed chain a driver's trace executes, nil for a sampled trace; expected is
	// each state's expectedCall.
	schedule *chainSchedule
	expected []expectedCall
}

// decodeTrace decodes trace, whose variables must be exactly one qualified instance of the core in
// module (`<module>::core::<name>` for each of stateVariables) and, for a schedule driver, its own
// driverVariables; any other or ambiguous name fails the trace. modelreplay.ReadITF has already
// refused a trace whose vars list a variable twice (the two MBT names Quint 0.35.0 lists twice
// excepted), whose JSON names an object member twice, or whose state holds an unlisted member.
func decodeTrace(trace modelreplay.Trace, module string, schedule *chainSchedule) (decodedTrace, error) {
	d := decodedTrace{name: trace.Name, raw: trace, schedule: schedule}
	prefix, err := corePrefix(trace.Vars, module, schedule != nil)
	if err != nil {
		return d, err
	}
	for i, state := range trace.States {
		if state.Index != i {
			return d, fmt.Errorf("state %d carries the index %d", i, state.Index)
		}
		vars := modelreplay.Record{}
		for _, name := range stateVariables {
			vars[name] = state.Vars[prefix+name]
		}
		var decoded modelState
		if err := strictDecode(vars, &decoded); err != nil {
			return d, fmt.Errorf("state %d: %w", i, err)
		}
		if err := checkDomains(decoded); err != nil {
			return d, fmt.Errorf("state %d: %w", i, err)
		}
		d.states = append(d.states, decoded)
		d.picks = append(d.picks, state.NondetPicks)
		if schedule != nil {
			var call expectedCall
			if err := strictDecode(state.Vars["expectedCall"], &call); err != nil {
				return d, fmt.Errorf("state %d: expectedCall: %w", i, err)
			}
			var position int64
			if err := strictDecode(state.Vars["schedulePosition"], &position); err != nil {
				return d, fmt.Errorf("state %d: schedulePosition: %w", i, err)
			}
			if position != int64(i) {
				return d, fmt.Errorf("state %d is the driver's position %d", i, position)
			}
			d.expected = append(d.expected, call)
		}
	}
	return d, nil
}

// corePrefix is the qualified prefix of the one core instance whose variables vars names, which must
// be module's: vars holds each of stateVariables under it, and nothing else but a driver's own
// variables.
func corePrefix(vars []string, module string, driver bool) (string, error) {
	prefixes := map[string]bool{}
	for _, name := range vars {
		if i := strings.LastIndex(name, "::core::"); i >= 0 {
			prefixes[name[:i+len("::core::")]] = true
		}
	}
	if len(prefixes) != 1 {
		return "", fmt.Errorf("the trace's variables %q name %d core instances, want one", vars, len(prefixes))
	}
	prefix := slices.Collect(maps.Keys(prefixes))[0]
	if prefix != module+"::core::" {
		return "", fmt.Errorf("the trace's core instance is %q, want %q", prefix, module+"::core::")
	}
	want := make([]string, 0, len(stateVariables)+len(driverVariables))
	for _, name := range stateVariables {
		want = append(want, prefix+name)
	}
	if driver {
		want = append(want, driverVariables...)
	}
	got := slices.Clone(vars)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		return "", fmt.Errorf("the trace's variables are %q, want exactly %q", got, want)
	}
	return prefix, nil
}

// checkDomains reports a map of s keyed outside its domain: IDS for runs and answers, PULL_REQUESTS
// for each pull request's map.
func checkDomains(s modelState) error {
	ids := func(what string, keys []int64) error {
		slices.Sort(keys)
		if !slices.Equal(keys, modelIDs) {
			return fmt.Errorf("%s is keyed by %v, want IDS %v", what, keys, modelIDs)
		}
		return nil
	}
	pulls := func(what string, keys []int64) error {
		slices.Sort(keys)
		if !slices.Equal(keys, modelPullRequests) {
			return fmt.Errorf("%s is keyed by %v, want PULL_REQUESTS %v", what, keys, modelPullRequests)
		}
		return nil
	}
	checks := []error{
		ids("github.runs", slices.Collect(maps.Keys(s.GitHub.Runs))),
		ids("record.runs", slices.Collect(maps.Keys(s.Record.Runs))),
		ids("reached.status", slices.Collect(maps.Keys(s.Reached.Status))),
		ids("mbtStep.read.answer", slices.Collect(maps.Keys(s.MBTStep.Read.Answer))),
		ids("sender.unmarked.text.runs", slices.Collect(maps.Keys(s.Sender.Unmarked.Text.Runs))),
		ids("sender.published.text.runs", slices.Collect(maps.Keys(s.Sender.Published.Text.Runs))),
		pulls("projections", slices.Collect(maps.Keys(s.Projections))),
		pulls("settlements", slices.Collect(maps.Keys(s.Settlements))),
		pulls("legacySettlements", slices.Collect(maps.Keys(s.LegacySettlements))),
	}
	for p, projection := range s.Projections {
		if projection.TimeClass < timeAbsent || projection.TimeClass > timeCompleted {
			return fmt.Errorf("pull request %d has invalid primary timeClass %d", p, projection.TimeClass)
		}
		if err := concludedDomain(projection); err != nil {
			return fmt.Errorf("pull request %d: %w", p, err)
		}
	}
	for p, settlement := range s.Settlements {
		claim := settlement.Claim
		if claim.Present && (claim.Gen < 1 || claim.Gen > settlement.Generation || claim.Gen != settlement.Published.Generation) ||
			!claim.Present && claim.Gen != 0 {
			return fmt.Errorf("pull request %d has invalid claim %+v on settlement %+v", p, claim, settlement)
		}
	}
	for _, read := range s.Reads.Pending {
		checks = append(checks, ids("a pending read's answer", slices.Collect(maps.Keys(read.Answer))))
	}
	for _, revision := range s.Sender.Owed {
		checks = append(checks, ids("an owed revision's text", slices.Collect(maps.Keys(revision.Text.Runs))))
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}
	return recordDomain(s.Record, s.Seq)
}

// recordDomain reports a value of record r no series at head sequence seq holds: S1 without a
// record or past seq, a bridged pull request outside PULL_REQUESTS or listed twice, a carried
// conflict that is no run's conclusion or is listed twice, and a read boundary with no read or past
// seq.
func recordDomain(r modelRecord, seq int64) error {
	if r.Present != (r.First > 0) || r.First > seq {
		return fmt.Errorf("the record (present %t) has S1 %d at head sequence %d", r.Present, r.First, seq)
	}
	if !r.Present && (len(r.Bridged) != 0 || len(r.CarriedConflicts) != 0) {
		return fmt.Errorf("no record, but bridged %v and carried conflicts %+v", r.Bridged, r.CarriedConflicts)
	}
	unique := slices.Compact(sortedInts(r.Bridged))
	if len(unique) != len(r.Bridged) || slices.ContainsFunc(unique, func(p int64) bool { return !slices.Contains(modelPullRequests, p) }) {
		return fmt.Errorf("the record's bridged pull requests %v are not a set of PULL_REQUESTS %v", r.Bridged, modelPullRequests)
	}
	for i, c := range r.CarriedConflicts {
		if !slices.Contains(modelIDs, c.ID) || c.Conclusion != conclusionSuccess && c.Conclusion != conclusionFailure ||
			slices.Contains(r.CarriedConflicts[i+1:], c) {
			return fmt.Errorf("the record's carried conflicts %+v are not a set of completed runs of IDS", r.CarriedConflicts)
		}
	}
	for _, id := range modelIDs {
		if run := r.Runs[id]; run.Read == 0 && run.Boundary != 0 || run.Boundary > seq {
			return fmt.Errorf("run %d keeps the read boundary %d with read %d at head sequence %d", id, run.Boundary, run.Read, seq)
		}
	}
	return nil
}

// concludedDomain reports a concluded run projection o cannot store: one under a primary that
// concludes, or in a record the build before wrote, which keep none, or one that is not a lower run
// of the name with a conclusion.
func concludedDomain(o modelProjection) error {
	c := o.Concluded
	switch {
	case c.ID == 0 && c.Conclusion == conclusionNone:
		return nil
	case o.Legacy:
		return fmt.Errorf("the build before's record %+v stores a concluded run", o)
	case o.Status == statusCompleted:
		return fmt.Errorf("the concluding primary of %+v stores a concluded run", o)
	case !slices.Contains(modelIDs, c.ID) || c.ID >= o.ID:
		return fmt.Errorf("the concluded run of %+v is not a lower run of the name", o)
	case c.Conclusion != conclusionSuccess && c.Conclusion != conclusionFailure:
		return fmt.Errorf("the concluded run of %+v has no conclusion", o)
	}
	return nil
}

// strictDecode decodes an ITF value into target, which must take the value whole: a field the
// target does not declare, a field the value lacks, a value of another type or a number outside the
// target's range fails it. It decodes through JSON (plainValue) and then encodes target again: the
// two must be the same JSON.
func strictDecode(value modelreplay.Value, target any) error {
	plain, err := plainValue(value)
	if err != nil {
		return err
	}
	text, err := json.Marshal(plain)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(target); err != nil {
		return fmt.Errorf("the value %s is not a %T: %w", text, target, err)
	}
	back, err := json.Marshal(target)
	if err != nil {
		return err
	}
	want, err := canonicalJSON(text)
	if err != nil {
		return err
	}
	got, err := canonicalJSON(back)
	if err != nil {
		return err
	}
	if !bytes.Equal(want, got) {
		return fmt.Errorf("the value %s is not exactly a %T, which reads it as %s", want, target, got)
	}
	return nil
}

// canonicalJSON is text with each object's keys in order and each number as written.
func canonicalJSON(text []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(text))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// plainValue is an ITF value as JSON: a record or a map is an object (a map's integer keys become
// the object's keys), a list, a tuple or a set is an array, an integer is a number and a variant is
// an object of its tag and value.
func plainValue(value modelreplay.Value) (any, error) {
	switch v := value.(type) {
	case bool, string:
		return v, nil
	case *big.Int:
		return json.Number(v.String()), nil
	case modelreplay.List:
		return plainValues(v)
	case modelreplay.Tuple:
		return plainValues(v)
	case modelreplay.Set:
		return plainValues(v)
	case modelreplay.Record:
		object := make(map[string]any, len(v))
		for name, field := range v {
			plain, err := plainValue(field)
			if err != nil {
				return nil, err
			}
			object[name] = plain
		}
		return object, nil
	case modelreplay.Map:
		object := make(map[string]any, len(v))
		for _, entry := range v {
			key, err := plainValue(entry.Key)
			if err != nil {
				return nil, err
			}
			name := fmt.Sprint(key)
			if _, dup := object[name]; dup {
				return nil, fmt.Errorf("the map holds the key %s twice", name)
			}
			plain, err := plainValue(entry.Value)
			if err != nil {
				return nil, err
			}
			object[name] = plain
		}
		return object, nil
	case modelreplay.Variant:
		plain, err := plainValue(v.Value)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tag": v.Tag, "value": plain}, nil
	}
	return nil, fmt.Errorf("no JSON form of the ITF value %T", value)
}

func plainValues(values []modelreplay.Value) ([]any, error) {
	plain := make([]any, 0, len(values))
	for _, value := range values {
		p, err := plainValue(value)
		if err != nil {
			return nil, err
		}
		plain = append(plain, p)
	}
	return plain, nil
}

// pick is the nondeterministic pick name of picks: its value where Quint recorded Some of one, into
// target, and false where it recorded None. Any other shape fails.
func pick(picks modelreplay.Record, name string, target any) (bool, error) {
	variant, ok := picks[name].(modelreplay.Variant)
	if !ok {
		return false, fmt.Errorf("the nondeterministic pick %s is %v, not a variant", name, picks[name])
	}
	switch variant.Tag {
	case "None":
		if tuple, ok := variant.Value.(modelreplay.Tuple); !ok || len(tuple) != 0 {
			return false, fmt.Errorf("the pick %s is None of %v, not of the empty tuple", name, variant.Value)
		}
		return false, nil
	case "Some":
		if err := strictDecode(variant.Value, target); err != nil {
			return false, fmt.Errorf("the pick %s: %w", name, err)
		}
		return true, nil
	}
	return false, fmt.Errorf("the pick %s is the variant %q", name, variant.Tag)
}
