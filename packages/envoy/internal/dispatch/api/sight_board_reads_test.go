package api

// sight_board_reads_test.go holds the architecture tree, the Legion board with its admission blocks
// and observations, and the merge bot's ranks to their caller's sight, on the org and chain seeds
// of sight_org_reads_test.go and a tree and a board of SEEN's (seedSeenTreeAndBoard): a full member
// not on HIDDEN's list reads no priority, parent or blocker that comes from an issue of HIDDEN's,
// and the control, who is on it, reads them.

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// orgSeenBlockedTitle is the title of the SEEN issue the board seed reports admitted and held by a
// blocker link on HIDDEN's P0 issue, on orgUnheldBlocker, a key of SEEN that no issue holds, and on
// orgHiddenUnheldBlocker, a key of HIDDEN that no issue holds.
const (
	orgSeenBlockedTitle    = "Seen work a private issue blocks"
	orgUnheldBlocker       = "SEEN-9999"
	orgHiddenUnheldBlocker = "HIDDEN-9999"
)

// seedSeenTreeAndBoard gives SEEN what its architecture read and its Legion board read of the
// SEEN issue under HIDDEN's P0 issue (seedHiddenOrgChain): an architecture source whose one
// component that issue names, and a Legion daemon whose read reports the issue implementing in a
// slot, and a second SEEN issue admitted and blocked on HIDDEN's P0 issue and on a key of SEEN's
// and one of HIDDEN's that no issue holds, written as the read records it (seedLegionBoard).
func seedSeenTreeAndBoard(t *testing.T, f *sightFixture) {
	t.Helper()
	underP0 := orgIssueKey(t, f, orgSeenUnderP0Title)
	// SEEN may already hold an architecture source, which another seed of the same fixture writes
	// (seedHiddenReads): its id is the sequence's, and a second source of an id of this seed's own
	// choosing would collide with it. So this seed writes one only where SEEN holds none, and the
	// component takes the source the project holds, whichever seed wrote it.
	for what, statement := range map[string]string{
		"SEEN's architecture source": `insert into architecture_sources (project_key, repo, branch, installation_id, created_by)
			select $1, 'acme/seen-model', 'main', 1, '{"kind":"system","id":"test"}'
			where not exists (select from architecture_sources where project_key = $1)`,
		"SEEN's architecture snapshot": `insert into architecture_snapshots (project_key, commit, files) values ($1, 'c1', '{}')`,
	} {
		seedExec(t, f.rig.database, what, statement, sightSeen)
	}
	seedExec(t, f.rig.database, "SEEN's component", `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id)
		select s.project_key, 'core', 'Core', '', null, s.id, (select min(a.id) from architecture_sources a where a.project_key = s.project_key)
		from architecture_snapshots s where s.project_key = $1 and s.commit = 'c1'`, sightSeen)
	seedExec(t, f.rig.database, "attach the issue", `insert into issue_components (issue_key, mode, reason) values ($1, 'explicit', null)`, underP0)
	seedExec(t, f.rig.database, "attach the issue to core", `insert into issue_component_members (issue_key, project_key, component_id)
		values ($1, $2, 'core')`, underP0, sightSeen)
	if named := dispatchRequest(t, f.rig.handler, http.MethodPut, "/api/v1/projects/"+sightSeen+"/legion/daemon",
		map[string]any{"state_url": sightHiddenDaemon(t)}, "alice"); named.Code != http.StatusOK {
		t.Fatalf("name SEEN's Legion daemon: %d %s", named.Code, named.Body.String())
	}
	blocked := seedPriorityIssue(t, f.rig.handler, sightSeen, orgSeenBlockedTitle, "", "", nil)
	p0 := orgIssueKey(t, f, orgPrivateP0Title)
	// Half an hour ago, so a read of the last hour, as the mounted walk's window of the
	// observations is, holds every observation.
	at := time.Now().UTC().Add(-30 * time.Minute)
	seedLegionObservation(t, f.rig.database, sightSeen, underP0, legion.FieldPhase, `"implementing"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, underP0, legion.FieldSlot, `0`, at)
	// SEEN's daemon runs HIDDEN's P0 issue too, and names it the root of SEEN's issue under it.
	seedLegionObservation(t, f.rig.database, sightSeen, underP0, legion.FieldTree, strconv.Quote(p0), at)
	seedLegionObservation(t, f.rig.database, sightSeen, p0, legion.FieldPhase, `"implementing"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, blocked, legion.FieldPhase, `"admitted"`, at)
	seedLegionObservation(t, f.rig.database, sightSeen, legion.AdmissionKey, legion.FieldAdmission,
		`{"cap": 4, "active": [`+strconv.Quote(underP0)+`], "waiting": [], "blocked": [{"issue": `+strconv.Quote(blocked)+
			`, "blockedBy": [`+strconv.Quote(p0)+`, `+strconv.Quote(orgUnheldBlocker)+`, `+
			strconv.Quote(orgHiddenUnheldBlocker)+`]}]}`, at)
	seedLegionRead(t, f.rig.database, sightSeen, time.Now().UTC(), "")
}

// TestAPriorityFromAnIssueTheCallerDoesNotSeeAnswersNoneOnEveryReader: the architecture tree, the
// Legion board and the merge bot's ranks answer the priority of the SEEN issue under HIDDEN's P0
// issue (seedHiddenOrgChain) as the delivery reads do (priorityFromSeen): P0 from HIDDEN's issue to
// sightControl, and no priority and no source to sightOutsider, whom each read of SEEN otherwise
// serves, and the tree names no parent of the issue to the outsider either. The board's card of a
// SEEN issue blocked on HIDDEN's P0 issue names that blocker, in its blockers, needs and waiting
// lists, to the control alone, as it does a key of HIDDEN's that no issue holds, and a key of
// SEEN's that no issue holds to both.
//
// Controls, each a scratch change that fails the test:
//   - in priorityFromSeen, return resolved, from first: the tree, board and merge bot subtests
//     fail at "... answers the outsider 0 from HIDDEN-...";
//   - in getArchitectureTree, delete the call of treeIssuesSeen: the tree subtest fails;
//   - in getLegionBoard, delete the call of legionBoardCardsSeen: both board subtests fail;
//   - in legionBoardCardsSeen, make seenKeys return keys as they are: the blockers subtest fails
//     at "the board's card of SEEN-... names the outsider the blockers [HIDDEN-... SEEN-9999
//     HIDDEN-9999], want no HIDDEN-...";
//   - in issueKeyHiddenSQL (sight.go), write `false` for the else arm's `exists (...)`: the
//     blockers subtest fails at "the board's card of SEEN-... names the outsider the blockers
//     [SEEN-9999 HIDDEN-9999], want no HIDDEN-9999". The predicate is every hidden-key reader's
//     (issueKeysHiddenFrom, the observations' statement), so the board, admission blocks and
//     observations subtests fail too, each at its "... to the outsider holds \"HIDDEN\"" line;
//   - in admissionBlocksSeen, return nil first: the admission blocks subtest fails at "SEEN's
//     admission block to the outsider holds \"HIDDEN\"";
//   - in listLegionObservations, write `held := false`: the observations subtest fails at "SEEN's
//     observations to the outsider holds \"HIDDEN\"" and at its count of HIDDEN's observation;
//   - in legionObservationsSeen, return nil first: the observations subtest fails at "SEEN's
//     observations to the outsider holds \"HIDDEN\"", from the admission block and the tree;
//   - in holdMergeBotPrioritySources, return nil first: the merge bot subtest fails.
func TestAPriorityFromAnIssueTheCallerDoesNotSeeAnswersNoneOnEveryReader(t *testing.T) {
	t.Parallel()
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{testHooks: true}), func(f *sightFixture) {
		seedHiddenOrgReads(t, nil, f)
		seedHiddenOrgChain(t, f)
		seedSeenTreeAndBoard(t, f)
	})
	p0, underP0 := orgIssueKey(t, f, orgPrivateP0Title), orgIssueKey(t, f, orgSeenUnderP0Title)
	number := func(p *int) string {
		if p == nil {
			return "none"
		}
		return strconv.Itoa(*p)
	}
	// requireSource fails t unless what answers the control P0 from HIDDEN's issue and the outsider
	// no priority and no source.
	requireSource := func(t *testing.T, what, login string, resolved *int, from *string) {
		t.Helper()
		if login == sightControl && (number(resolved) != "0" || orgPointed(from) != p0) {
			t.Errorf("%s answers the control %s from %s, want 0 from %s", what, number(resolved), orgPointed(from), p0)
		}
		if login == sightOutsider && (resolved != nil || from != nil) {
			t.Errorf("%s answers the outsider %s from %s, want no priority and no source", what, number(resolved), orgPointed(from))
		}
	}

	t.Run("the architecture tree", func(t *testing.T) {
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/architecture", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's architecture as %s answered %d %s", login, response.Code, response.Body.String())
			}
			if login == sightOutsider {
				requireOrgTexts(t, "SEEN's architecture to the outsider", response.Body.String(), false, orgHiddenTexts(f)...)
			}
			var found *model.ArchitectureTreeIssue
			for _, component := range decodeBody[architectureTreeRead](t, response).Components {
				for index, issue := range component.Issues {
					if issue.Key == underP0 {
						found = &component.Issues[index]
					}
				}
			}
			if found == nil {
				t.Fatalf("SEEN's architecture lists no %s to %s under its component", underP0, login)
			}
			requireSource(t, "the tree's row of "+underP0, login, found.ResolvedPriority, found.PriorityFrom)
			if parent := orgPointed(found.Parent); (login == sightControl) != (parent == p0) {
				t.Errorf("the tree's row of %s names %s the parent %s, want %s to the control alone", underP0, login, parent, p0)
			}
		}
	})

	t.Run("the Legion board", func(t *testing.T) {
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/legion/board", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's board as %s answered %d %s", login, response.Code, response.Body.String())
			}
			if login == sightOutsider {
				requireOrgTexts(t, "SEEN's board to the outsider", response.Body.String(), false, orgHiddenTexts(f)...)
			}
			card := legionCard(t, decodeBody[legionBoardResponse](t, response), underP0)
			requireSource(t, "the board's card of "+underP0, login, card.ResolvedPriority, card.PriorityFrom)
		}
	})

	t.Run("the Legion board's blockers", func(t *testing.T) {
		blocked := orgIssueKey(t, f, orgSeenBlockedTitle)
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/projects/"+sightSeen+"/legion/board", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's board as %s answered %d %s", login, response.Code, response.Body.String())
			}
			card := legionCard(t, decodeBody[legionBoardResponse](t, response), blocked)
			if login == sightControl && (!slices.Contains(card.BlockedBy, p0) || !slices.Contains(card.BlockedBy, orgHiddenUnheldBlocker)) {
				t.Errorf("the board's card of %s names the control the blockers %v, want %s and %s among them", blocked, card.BlockedBy, p0, orgHiddenUnheldBlocker)
			}
			lists := map[string][]string{"blockers": card.BlockedBy, "needs": card.Needs}
			if card.Waiting != nil {
				lists["waiting blockers"], lists["waiting needs"] = card.Waiting.BlockedBy, card.Waiting.Needs
			}
			for what, keys := range lists {
				for _, hidden := range []string{p0, orgHiddenUnheldBlocker} {
					if login == sightOutsider && slices.Contains(keys, hidden) {
						t.Errorf("the board's card of %s names the outsider the %s %v, want no %s", blocked, what, keys, hidden)
					}
				}
			}
			if !slices.Contains(card.BlockedBy, orgUnheldBlocker) {
				t.Errorf("the board's card of %s names %s the blockers %v, want %s, which no issue holds, kept", blocked, login, card.BlockedBy, orgUnheldBlocker)
			}
		}
	})

	t.Run("the admission blocks", func(t *testing.T) {
		blocked := orgIssueKey(t, f, orgSeenBlockedTitle)
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/legion/admission-blocks", nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET the admission blocks as %s answered %d %s", login, response.Code, response.Body.String())
			}
			var seen *legion.AdmissionBlock
			for _, block := range decodeBody[legionAdmissionBlocksResponse](t, response).Projects {
				if block.Project == sightSeen {
					seen = &block
				}
			}
			if seen == nil || seen.Admission == nil {
				t.Fatalf("the admission blocks name the %s no block of SEEN: %s", login, response.Body.String())
			}
			index := slices.IndexFunc(seen.Admission.Blocked, func(entry legion.BlockedIssue) bool { return entry.Issue == blocked })
			if index < 0 {
				t.Fatalf("SEEN's admission block names the %s no blocked entry of %s: %+v", login, blocked, seen.Admission.Blocked)
			}
			blockers := seen.Admission.Blocked[index].BlockedBy
			if login == sightControl && (!slices.Contains(blockers, p0) || !slices.Contains(blockers, orgHiddenUnheldBlocker)) {
				t.Errorf("SEEN's admission block names the control the blockers %v of %s, want %s and %s among them", blockers, blocked, p0, orgHiddenUnheldBlocker)
			}
			if login == sightOutsider {
				requireOrgTexts(t, "SEEN's admission block to the outsider", response.Body.String(), false, orgHiddenTexts(f)...)
			}
			if !slices.Contains(blockers, orgUnheldBlocker) {
				t.Errorf("SEEN's admission block names the %s the blockers %v of %s, want %s, which no issue holds, kept", login, blockers, blocked, orgUnheldBlocker)
			}
		}
	})

	t.Run("the observations", func(t *testing.T) {
		window := url.Values{
			"from": {time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)},
			"to":   {time.Now().UTC().Add(time.Hour).Format(time.RFC3339)},
		}
		target := "/api/v1/projects/" + sightSeen + "/legion/observations?" + window.Encode()
		type observations struct {
			Items []legionObservationItem `json:"items"`
			Total int                     `json:"total"`
		}
		read := map[string]observations{}
		for _, login := range []string{sightControl, sightOutsider} {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
			if response.Code != http.StatusOK {
				t.Fatalf("GET SEEN's observations as %s answered %d %s", login, response.Code, response.Body.String())
			}
			body := response.Body.String()
			if login == sightControl {
				requireOrgTexts(t, "SEEN's observations to the control", body, true, p0, orgHiddenUnheldBlocker)
			} else {
				requireOrgTexts(t, "SEEN's observations to the outsider", body, false, orgHiddenTexts(f)...)
			}
			requireOrgTexts(t, "SEEN's observations to "+login, body, true, orgUnheldBlocker)
			read[login] = decodeBody[observations](t, response)
		}
		of := func(answer observations) int {
			return len(slices.DeleteFunc(slices.Clone(answer.Items), func(item legionObservationItem) bool { return item.Issue != p0 }))
		}
		control, outsider := read[sightControl], read[sightOutsider]
		if of(control) != 1 || of(outsider) != 0 || control.Total-outsider.Total != 1 || outsider.Total != len(outsider.Items) {
			t.Errorf("SEEN's observations of %s: the control reads %d of %d, the outsider %d of %d in %d items, want 1, 0 and one fewer counted",
				p0, of(control), control.Total, of(outsider), outsider.Total, len(outsider.Items))
		}
	})

	t.Run("the merge bot's ranks", func(t *testing.T) {
		// The rank records the priority and not its source, so the control reads the 0 the bot
		// recorded and the outsider none.
		for login, sees := range map[string][]string{sightControl: {sightSeen, sightHidden}, sightOutsider: {sightSeen}} {
			zero := 0
			groups := []mergeBotGroupV2{{Members: []mergeBotMemberV2{{Number: 903, Head: "head-903", Rank: mergeBotRankV2{
				Known: true, HasIssue: true, IssueKey: underP0, Project: sightSeen, ResolvedPriority: &zero,
			}}}}}
			viewer := model.Viewer{Person: login, Open: true, Sees: sees, AnyPrivate: true}
			if err := holdMergeBotPrioritySources(context.Background(), f.rig.database.Pool, viewer, groups); err != nil {
				t.Fatalf("hold the ranks to %s: %v", login, err)
			}
			got, want := number(groups[0].Members[0].Rank.ResolvedPriority), "0"
			if login == sightOutsider {
				want = "none"
			}
			if got != want {
				t.Errorf("the merge bot's rank of %s answers %s the priority %s, want %s", underP0, login, got, want)
			}
		}
	})
}
