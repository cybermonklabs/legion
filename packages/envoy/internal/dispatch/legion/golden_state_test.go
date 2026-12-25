package legion

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// daemonAPIFixture is the path of name in packages/contracts/fixtures/daemon-api, which the Legion
// daemon's own tests write: internal/daemon's state_fixtures_test.go builds the daemon's state
// source over a seeded database and writes state.json from what the state route serves from it
// (TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds), and internal/api's goldens write
// their views of it, so its bytes are the daemon's wire shape rather than a reading of it.
// dispatch://INFRA-1077's acceptance A4 asks for a test on this side that reads such a document,
// because a Dispatch-side decoder held only to hand-written literals cannot tell when the
// daemon's own shape moves.
func daemonAPIFixture(name string) string {
	return filepath.Join("..", "..", "..", "..", "contracts", "fixtures", "daemon-api", name)
}

// narrowedStatePath is the state the Legion daemon serves a caller at contract 199, below the P0
// start's entry: `packages/daemon/internal/api/state_golden_test.go`'s
// TestStateNarrowedRepositoriesGolden asks the daemon's own route for it and writes it here, so
// these bytes are what the daemon's shaping leaves out for such a caller rather than a reading of
// it.
func narrowedStatePath() string {
	return daemonAPIFixture("state-narrowed-repositories.json")
}

// goldenAdmission is the admission block of a state document, key by key as the daemon wrote it,
// so a test reads what the golden carries without going through the decode it is testing.
func goldenAdmission(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var document struct {
		Admission map[string]json.RawMessage `json:"admission"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("read the golden's admission block: %v", err)
	}
	if document.Admission == nil {
		t.Fatal("the golden carries no admission block, so this test proves nothing")
	}
	return document.Admission
}

// goldenIssues is each issue of a state document, member by member as the daemon wrote it, so a
// test reads what the golden carries without going through the decode it is testing.
func goldenIssues(t *testing.T, body []byte) map[string]map[string]json.RawMessage {
	t.Helper()
	var document struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("read the golden's issues: %v", err)
	}
	if len(document.Issues) == 0 {
		t.Fatal("the golden carries no issue, so this test proves nothing")
	}
	return document.Issues
}

// recordedMembers is the issues a read wrote a value for, by observation field, leaving out the
// `null` of a member the issue carries none of and the project's own rows: the question each
// member below asks is which issues reached legion_observations with a value.
func recordedMembers(observations []Observation) map[string]map[string]bool {
	recorded := map[string]map[string]bool{}
	for _, observation := range observations {
		if observation.IssueKey == AdmissionKey || string(observation.Value) == "null" {
			continue
		}
		if recorded[observation.Field] == nil {
			recorded[observation.Field] = map[string]bool{}
		}
		recorded[observation.Field][observation.IssueKey] = true
	}
	return recorded
}

// TestAReadOfTheObservedGoldenRecordsEveryMemberDispatchTakesFromIt: the observed view
// (`?view=observed`, stateView) is the only document Dispatch's Legion intake reads, and
// legion_observations is the only place its members reach a reader of Dispatch, so a member the
// daemon stops serving in that view is a reader of Dispatch left with nothing at all rather than
// with an older value: an issue's member that is absent decodes as the zero value, and a zero
// generation or an empty role writes no row (Observations), so nothing in the store says the read
// found none.
//
// Each row below names a member of the view, the field a read writes it under, and the reader
// that field is owed to. The rows are this test's own, not the golden's, so emptying the member
// from the daemon's view fails here: that is the whole point of a golden the daemon writes and
// this side reads. `everyIssue` holds where the daemon serves the member for every issue it
// reports — its phase, its tree root and its generation, which the daemon numbers from the
// issue's admission — and the rest are carried by the issues they apply to, of which the golden
// must hold at least one.
func TestAReadOfTheObservedGoldenRecordsEveryMemberDispatchTakesFromIt(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(daemonAPIFixture("observed-state.json"))
	if err != nil {
		t.Fatalf("read the daemon's observed state golden: %v", err)
	}
	issues := goldenIssues(t, body)
	server := stateServer(t, string(body))

	state, _, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("decode the daemon's observed state document: %v", err)
	}
	recorded := recordedMembers(state.Observations())
	for _, member := range []struct {
		name       string
		field      string
		reader     string
		everyIssue bool
	}{
		{name: "phase", field: FieldPhase, reader: "the board's cards and every metric's phase spans", everyIssue: true},
		{name: "tree", field: FieldTree, reader: "the board's grouping of an issue under its tree root", everyIssue: true},
		{name: "generation", field: FieldGeneration, everyIssue: true,
			reader: "`include=blocker_evidence` of Dispatch's issue read, which answers when a blocker's next change began (api/issue_blocker_evidence.go)"},
		{name: "stepRole", field: FieldStepRole, reader: "metric 2, which puts a step's hours on its role"},
		{name: "slot", field: FieldSlot, reader: "the metrics' slot waits"},
		{name: "waitingOn", field: FieldWaitingOn, reader: "the board's card for an issue waiting on a person"},
	} {
		t.Run(member.name, func(t *testing.T) {
			t.Parallel()
			carried := map[string]bool{}
			for key, issue := range issues {
				if raw, held := issue[member.name]; held && string(raw) != "null" {
					carried[key] = true
				}
			}
			switch {
			case member.everyIssue && len(carried) != len(issues):
				t.Fatalf("the observed golden carries %s for %d of its %d issues, want every one: %s reads it",
					member.name, len(carried), len(issues), member.reader)
			case len(carried) == 0:
				t.Fatalf("the observed golden carries %s for no issue, want at least one: %s reads it", member.name, member.reader)
			}
			for key := range carried {
				if !recorded[member.field][key] {
					t.Errorf("a read of the observed golden writes no %s row for %s, whose %s the golden carries: %s is left with nothing",
						member.field, key, member.name, member.reader)
				}
			}
			for key := range recorded[member.field] {
				if !carried[key] {
					t.Errorf("a read of the observed golden writes a %s row for %s, whose %s the golden carries none of", member.field, key, member.name)
				}
			}
		})
	}
	t.Run("claims", func(t *testing.T) {
		t.Parallel()
		claimed := map[string]bool{}
		for key, issue := range issues {
			var architect json.RawMessage
			var workers map[string]json.RawMessage
			if err := json.Unmarshal(issue["workers"], &workers); len(issue["workers"]) > 0 && err != nil {
				t.Fatalf("read %s's workers %s: %v", key, issue["workers"], err)
			}
			architect = issue["architect"]
			for role := range workers {
				claimed[ClaimFieldPrefix+role] = true
			}
			if len(architect) > 0 {
				claimed[ClaimFieldPrefix+"architect"] = true
			}
		}
		if len(claimed) == 0 {
			t.Fatal("the observed golden names no claim of any issue, want at least one: the board's cards and every metric's working time read them")
		}
		for field := range claimed {
			if len(recorded[field]) == 0 {
				t.Errorf("a read of the observed golden writes no %s row, though the golden names such a claim", field)
			}
		}
	})
}

// TestTheDecodeReadsTheStateDocumentTheDaemonWrote: a whole read's decode reads the daemon's own
// goldens of its state document: state.json, the whole state, which
// `packages/daemon/internal/daemon`'s TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds
// composes over a seeded database and which a daemon of an earlier build serves to a whole read,
// and observed-state.json, the observed view (`?view=observed`) a whole read asks for
// (stateView), which `packages/daemon/internal/api`'s TestObservedStateGolden writes from
// state.json. dispatch://INFRA-1077's acceptance A4 asks for a test
// on this side that reads such a document, because a Dispatch-side decoder held only to
// hand-written literals cannot tell when the daemon's own shape moves. Of each golden, every field
// the Legion board and the four metrics take from a read survives the decode — the settings the
// board carries, the admission block its header and queue are drawn from, the number of P0
// holders its header copies, and each issue's phase and claims — and so does every field a whole
// read needs to be a good read: daemon.project, which must name the setting's project,
// daemon.stateSeq, the cursor's starting point, and the dispatch_url of the settings
// (fetchWhole); so does daemon.stateRun, which a good read takes as the cursor's run
// (recordWhole). Of the pull request the decode keeps nothing, though state.json carries one:
// cybermonklabs/legion#2539 (main's contract 86) took the CI verdict out of the daemon's state
// and deleted the record its required-check mark was read from, so metric 2's CI-wait segment is
// not measured, a board card carries no CI verdict, and no reader is left for the pull request's
// state.
func TestTheDecodeReadsTheStateDocumentTheDaemonWrote(t *testing.T) {
	t.Parallel()
	for _, golden := range []string{"state.json", "observed-state.json"} {
		t.Run(golden, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(daemonAPIFixture(golden))
			if err != nil {
				t.Fatalf("read the daemon's state golden: %v", err)
			}
			server := stateServer(t, string(body))

			state, size, err := New(server.URL).State(t.Context())
			if err != nil {
				t.Fatalf("decode the daemon's own state document: %v", err)
			}
			if int64(size) != int64(len(body)) {
				t.Errorf("read %d bytes of a %d-byte document", size, len(body))
			}
			if len(state.Settings) == 0 {
				t.Fatalf("settings = %d keys, want the daemon's own", len(state.Settings))
			}
			if state.Admission.Cap == nil || *state.Admission.Cap == 0 {
				t.Errorf("admission.cap = 0: the board's header counts the slots in use against it")
			}
			// The daemon's number of P0 holders, which the board's header gives beside the cap
			// (dispatch://INFRA-5636): the decode keeps the golden's own value.
			raw, carried := goldenAdmission(t, body)["p0Holders"]
			if !carried {
				t.Fatal("the golden's admission carries no p0Holders, so the P0 holders' decode proves nothing")
			}
			var held int
			if err := json.Unmarshal(raw, &held); err != nil {
				t.Fatalf("the golden's admission.p0Holders %s is no number: %v", raw, err)
			}
			if state.Admission.P0Holders == nil || *state.Admission.P0Holders != held {
				t.Errorf("admission.p0Holders decodes to %v, want the golden's %d", state.Admission.P0Holders, held)
			}
			if len(state.Issues) == 0 {
				t.Fatalf("the golden carries no issue, so this test proves nothing")
			}

			// The daemon block a whole read judges: the project it names and the state sequence it serves.
			if state.Daemon == nil || state.Daemon.Project == "" {
				t.Fatalf("daemon = %+v, want the project the daemon serves: a whole read of a state that names none is a failed read", state.Daemon)
			}
			if state.Daemon.StateSeq == nil || *state.Daemon.StateSeq == 0 {
				t.Fatalf("daemon.stateSeq = %v, want the state sequence the state reflects: a whole read of a state without one is no starting point", state.Daemon.StateSeq)
			}
			read := fetchWhole(t.Context(), Settings{Project: state.Daemon.Project, StateURL: server.URL}, StateReaders{}, time.Now(), time.Now)
			if read.failure != nil || !read.observed || read.stateSeq == nil || *read.stateSeq != *state.Daemon.StateSeq {
				t.Errorf("a whole read of the golden for project %s = failure %v, observed %v, stateSeq %v; want a good read at stateSeq %d",
					state.Daemon.Project, read.failure, read.observed, read.stateSeq, *state.Daemon.StateSeq)
			}
			if state.Daemon.StateRun == "" || read.stateRun == nil || *read.stateRun != state.Daemon.StateRun {
				t.Errorf("daemon.stateRun = %q and the whole read keeps %s, want the run the golden serves, which a good read takes as the cursor's run",
					state.Daemon.StateRun, orNone(read.stateRun))
			}

			// The observations a read of this document writes: the two project rows the board's header
			// and its settings are read from, a phase for each issue, and nothing of the pull request.
			fields := map[string]int{}
			for _, observation := range state.Observations() {
				fields[observation.Field]++
				if observation.Field == FieldAdmission {
					got := goldenAdmission(t, []byte(`{"admission":`+string(observation.Value)+`}`))
					assertAdmissionRankJSON(t, got["rank"], goldenAdmission(t, body)["rank"])
				}
			}
			for _, field := range []string{FieldAdmission, FieldSettings} {
				if fields[field] != 1 {
					t.Errorf("observations of %s = %d, want exactly one project row", field, fields[field])
				}
			}
			if fields[FieldPhase] != len(state.Issues) {
				t.Errorf("phase observations = %d, want one per issue (%d)", fields[FieldPhase], len(state.Issues))
			}
			for field := range fields {
				if strings.HasPrefix(field, "pull_request") || field == "status" {
					t.Errorf("a read of the golden observes %s, want nothing of the issue's status or its pull request: neither the board nor the metrics reads either", field)
				}
			}

			// The role of the running step of an issue at step, a role the issue's plan defines, which
			// metric 2 puts that step's hours on: each golden's LEGION-240 stands at the checker's
			// step, and LEGION-241 is held from it, its step's role kept. An issue at no such step
			// observes none.
			roles := map[string]string{}
			for _, observation := range state.Observations() {
				if observation.Field == FieldStepRole {
					roles[observation.IssueKey] = JSONString(observation.Value)
				}
			}
			if roles["LEGION-240"] != "checker" || roles["LEGION-241"] != "checker" {
				t.Errorf("the step roles observed = %v, want the checker for LEGION-240 and LEGION-241", roles)
			}
			if fields[FieldStepRole] != len(state.Issues) {
				t.Errorf("step_role observations = %d, want one per issue (%d), null where it runs no such step", fields[FieldStepRole], len(state.Issues))
			}
		})
	}
}

// TestTheDecodeOfADaemonBelowTheEntryHasNoP0Holders: the daemon's own body for a caller below the
// P0 start's entry carries no `admission.p0Holders`, as no state of a daemon before that entry
// does, and the decode reads it, and the read records it, as no number rather than 0, so the
// board's header gives null for it (dispatch://INFRA-5636). The rest of the block still decodes,
// so what is absent is the number alone.
func TestTheDecodeOfADaemonBelowTheEntryHasNoP0Holders(t *testing.T) {
	t.Parallel()
	body, err := os.ReadFile(narrowedStatePath())
	if err != nil {
		t.Fatalf("read the daemon's narrowed state golden: %v", err)
	}
	if _, carried := goldenAdmission(t, body)["p0Holders"]; carried {
		t.Fatal("the narrowed golden's admission carries p0Holders, so it is no body of a caller below the P0 start's entry and this test proves nothing")
	}
	server := stateServer(t, string(body))

	state, _, err := New(server.URL).State(t.Context())
	if err != nil {
		t.Fatalf("decode the daemon's narrowed state document: %v", err)
	}
	if state.Admission == nil || state.Admission.Cap == nil || len(state.Admission.Active) == 0 {
		t.Fatalf("the admission block decodes to %+v, want the daemon's cap and slot holders", state.Admission)
	}
	if state.Admission.P0Holders != nil {
		t.Errorf("admission.p0Holders decodes to %d, want none: the daemon sent no number", *state.Admission.P0Holders)
	}
	for _, observation := range state.Observations() {
		if observation.IssueKey != AdmissionKey || observation.Field != FieldAdmission {
			continue
		}
		if recorded := AdmissionOf(observation.Value); recorded == nil || recorded.P0Holders != nil {
			t.Errorf("the read records the admission block %s, want it with no number of P0 holders", observation.Value)
		}
		return
	}
	t.Fatal("the read records no admission block, so this test proves nothing")
}
