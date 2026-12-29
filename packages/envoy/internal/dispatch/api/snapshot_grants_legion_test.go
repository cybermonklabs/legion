package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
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

func TestALegionBoardReadHoldsItsRecordedStateToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			requireTaken(t, "name the board's daemon", rig.asPerson(t, http.MethodPut,
				"/api/v1/projects/"+brokerTestProject+"/legion/daemon",
				map[string]any{"state_url": "http://legion-board.internal:13370"}), http.StatusOK)
			const title = "Snapshot board authorized card marker"
			const failure = "Snapshot board daemon failure marker"
			const setting = "Snapshot board settings marker"
			key := rig.issue(t, brokerTestProject, title, nil)
			at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			seedLegionObservation(t, rig.database, brokerTestProject, key, legion.FieldPhase, `"implementing"`, at)
			seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldSettings,
				fmt.Sprintf(`{"marker":%q}`, setting), at)
			seedLegionRead(t, rig.database, brokerTestProject, at, failure)
			path := "/api/" + version + "/projects/" + brokerTestProject + "/legion/board"
			control := func() int {
				response := rig.asPerson(t, http.MethodGet, path, nil)
				requireTaken(t, "read the authorized board", response, http.StatusOK)
				for _, marker := range []string{key, title, failure, setting} {
					if !strings.Contains(response.Body.String(), marker) {
						t.Errorf("authorized board lacks %q: %s", marker, response.Body)
					}
				}
				return response.Code
			}
			requireTwoViewerReads(t, rig.served, hook, "ordinary authorized board", control)
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, brokerTestProject)
			}
			awaitBackgroundWrites(t, rig.served)
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatal("the board did not run the grant-revocation boundary")
			}
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "PROJECT_NOT_FOUND") {
				t.Errorf("board after revoke: %d %s, want 404 PROJECT_NOT_FOUND", response.Code, response.Body)
			}
			for _, marker := range []string{key, title, failure, setting} {
				if strings.Contains(response.Body.String(), marker) {
					t.Errorf("board after revoke exposes %q: %s", marker, response.Body)
				}
			}
			requireTwoViewerReads(t, rig.served, hook, "owner's board after revoke", control)
			missing := rig.serve(withPerson(brokerRequest(t, http.MethodGet,
				"/api/"+version+"/projects/"+missingProject+"/legion/board", nil, "", ""), snapshotReader))
			if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), "PROJECT_NOT_FOUND") {
				t.Errorf("missing board: %d %s, want 404 PROJECT_NOT_FOUND", missing.Code, missing.Body)
			}
		})
	}
}

func TestALegionBoardProjectsHiddenIssueReferencesInItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			requireTaken(t, "name the board's daemon", rig.asPerson(t, http.MethodPut,
				"/api/v1/projects/"+brokerTestProject+"/legion/daemon",
				map[string]any{"state_url": "http://legion-board.internal:13370"}), http.StatusOK)
			visible := rig.issue(t, brokerTestProject, "Visible board card marker", nil)
			hidden := rig.issue(t, privateTestProject, "Hidden board card marker", nil)
			at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
			for _, key := range []string{visible, hidden} {
				seedLegionObservation(t, rig.database, brokerTestProject, key, legion.FieldPhase, `"admitted"`, at)
			}
			seedLegionObservation(t, rig.database, brokerTestProject, visible, legion.FieldTree, fmt.Sprintf("%q", hidden), at)
			seedLegionObservation(t, rig.database, brokerTestProject, legion.AdmissionKey, legion.FieldAdmission,
				fmt.Sprintf(`{"cap":2,"active":[%[1]q],"trees":[%[1]q],"waiting":[%[1]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[1]q]}]}`, hidden, visible), at)
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
			}
			awaitBackgroundWrites(t, rig.served)
			hook.armed.Store(true)
			path := "/api/" + version + "/projects/" + brokerTestProject + "/legion/board"
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			requireTaken(t, "read the visible board", response, http.StatusOK)
			if !hook.ran.Load() {
				t.Fatal("the board did not run the grant-revocation boundary")
			}
			if strings.Contains(response.Body.String(), hidden) || !strings.Contains(response.Body.String(), visible) {
				t.Errorf("board must retain %s and omit %s: %s", visible, hidden, response.Body)
			}
			board := decodeBody[legionBoardResponse](t, response)
			if board.Header.SlotsInUse != 0 || board.Header.Trees != 0 || board.Header.QueueLength != 1 {
				t.Errorf("visible board header = %+v, want no hidden slots or trees and one queued card", board.Header)
			}
			card := legionCard(t, board, visible)
			if card.Tree != visible || len(card.BlockedBy) != 0 {
				t.Errorf("visible card = %+v, want its own tree and no hidden blocker", card)
			}
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "owner reads the whole board", owner, http.StatusOK)
			if !strings.Contains(owner.Body.String(), hidden) {
				t.Errorf("owner's board lacks hidden-reference control %s: %s", hidden, owner.Body)
			}
		})
	}
}

// TestLegionObservationsHoldToTheGrantsOfTheirOwnSnapshot makes the project private after the route admitted a reader and before the
// changes are read. The answer is the one of a project that does not exist.
func TestLegionObservationsHoldToTheGrantsOfTheirOwnSnapshot(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			key := rig.issue(t, brokerTestProject, "Observed work", nil)
			seedLegionObservation(t, rig.database, brokerTestProject, key, legion.FieldPhase, `"implementing"`, time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC))
			rig.makePrivate(t)
			control := readObservationsAs(t, rig, version, "")
			requireTaken(t, "read the changes of a visible project", control, http.StatusOK)
			if !strings.Contains(control.Body.String(), key) {
				t.Fatalf("the changes of a visible project lack %s: %s", key, control.Body)
			}
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, brokerTestProject)
			}
			awaitBackgroundWrites(t, rig.served)
			hook.armed.Store(true)
			response := readObservationsAs(t, rig, version, "")
			if !hook.ran.Load() {
				t.Fatal("the read did not run the grant-revocation boundary")
			}
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "PROJECT_NOT_FOUND") || strings.Contains(response.Body.String(), key) {
				t.Errorf("changes after revoke: %d %s, want 404 PROJECT_NOT_FOUND", response.Code, response.Body)
			}
		})
	}
}
