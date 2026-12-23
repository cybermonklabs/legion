package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// A Legion read of one issue holds the state the daemon recorded to the grants of its own
// snapshot: the reader loses PRIV between the sight gate's read of what it sees and that snapshot,
// and BRK's issue, which the daemon records as held by an issue of PRIV, behind that issue in its
// waiting line and waiting on an ask of it, names neither that issue nor that ask to the reader at
// either version, and its place is counted over the line the reader still reads. The daemon wrote
// all of it while PRIV was public, so the gate's read, which saw PRIV, is the read that would
// admit it. The owner, who still reads PRIV, is named the blocker, the ask and the whole line by
// the same request: the control that each is what the answer would name.
func TestALegionIssueReadHoldsItsStateToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			requireTaken(t, "name "+brokerTestProject+"'s daemon", rig.asPerson(t, http.MethodPut,
				"/api/v1/projects/"+brokerTestProject+"/legion/daemon", map[string]any{"state_url": "http://legion-brk.internal:13370"}),
				http.StatusOK)
			held := rig.issue(t, brokerTestProject, "Held by work of another project", nil)
			blocker := rig.issue(t, privateTestProject, "The work that holds it", nil)
			requireTaken(t, "ask on "+blocker, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+blocker+"/asks",
				map[string]any{"question": "Which way?"}), http.StatusCreated)
			var ask string
			if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, blocker).Scan(&ask); err != nil {
				t.Fatalf("read the ask on %s: %v", blocker, err)
			}
			at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			seedLegionObservation(t, rig.database, brokerTestProject, held, legion.FieldPhase, `"awaiting_person"`, at)
			seedLegionObservation(t, rig.database, brokerTestProject, held, legion.FieldWaitingOn,
				fmt.Sprintf(`{"kind":"ask","ask":%q}`, ask), at)
			seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
				fmt.Sprintf(`{"cap":1,"active":[],"waiting":[%[1]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[1]q]}]}`, blocker, held), at)
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
			}
			path := "/api/v1/issues/" + held + "/legion"
			if version == "v2" {
				path = "/api/v2/issues/" + held + "?include=legion"
			}
			// stateOf is the state of held an answer of path holds: the whole body at /api/v1, and
			// its legion member at /api/v2.
			stateOf := func(t *testing.T, what string, body []byte) *wireLegionIssueState {
				t.Helper()
				raw := body
				if version == "v2" {
					var issue struct {
						Legion json.RawMessage `json:"legion"`
					}
					if err := json.Unmarshal(body, &issue); err != nil || issue.Legion == nil {
						t.Fatalf("%s carries no legion member (%v): %s", what, err, body)
					}
					raw = issue.Legion
				}
				state := decodeLegionIssue(t, raw).State
				if state == nil {
					t.Fatalf("%s holds no state of %s, which the daemon records: %s", what, held, body)
				}
				return state
			}
			// The ask's detached work ends before the hook is armed, so the read it acts after is
			// the reader's gate's and no other.
			awaitBackgroundWrites(t, rig.served)
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, snapshotReader, response.Code, response.Body.String())
			}
			if response.Code != http.StatusOK {
				t.Fatalf("%s as %s: %d %s, want 200", path, snapshotReader, response.Code, response.Body.String())
			}
			for _, secret := range []string{blocker, ask, privateTestProject} {
				if strings.Contains(response.Body.String(), secret) {
					t.Errorf("%s as %s, who lost %s before the Legion read's snapshot, names %q: %s",
						path, snapshotReader, privateTestProject, secret, response.Body.String())
				}
			}
			read := stateOf(t, path+" as "+snapshotReader, response.Body.Bytes())
			if len(read.BlockedBy) != 0 || string(read.WaitingOn) != "null" ||
				read.WaitingLine == nil || *read.WaitingLine != (wireLegionWaitingLine{Place: 1, Length: 1}) {
				t.Errorf("%s as %s holds blocked_by %v, waiting_on %s and waiting_line %+v; want [], null and place 1 of 1, "+
					"the line without %s's issue", path, snapshotReader, read.BlockedBy, read.WaitingOn, read.WaitingLine, privateTestProject)
			}
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "control: "+path+" as "+brokerTestPerson, owner, http.StatusOK)
			whole := stateOf(t, "control: "+path+" as "+brokerTestPerson, owner.Body.Bytes())
			if !slices.Equal(whole.BlockedBy, []string{blocker}) || !strings.Contains(string(whole.WaitingOn), ask) ||
				whole.WaitingLine == nil || *whole.WaitingLine != (wireLegionWaitingLine{Place: 2, Length: 2}) {
				t.Fatalf("control: %s as %s, who reads %s, holds blocked_by %v, waiting_on %s and waiting_line %+v; "+
					"want [%s], the ask %s and place 2 of 2", path, brokerTestPerson, privateTestProject,
					whole.BlockedBy, whole.WaitingOn, whole.WaitingLine, blocker, ask)
			}
			requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}
