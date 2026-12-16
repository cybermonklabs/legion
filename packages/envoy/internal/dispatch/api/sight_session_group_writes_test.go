package api

// sight_session_group_writes_test.go holds the session group writes, and the rows a session writes,
// to their caller's sight, on the org seeds of sight_org_reads_test.go: a group write answers a
// full member not on HIDDEN's list as if HIDDEN's sessions did not exist and changes nothing of
// them, and a row HIDDEN's session wrote answers that member with its writer blank, where the
// control, who is on HIDDEN's list, reads the session.

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The sessions the group tests place besides the org seeds' (orgPlaceGroupSessions), and the id
// orgNobodySession of one nobody holds.
const (
	orgHiddenOtherSession = "session-of-HIDDEN-0002"
	orgSeenFirstSession   = "session-of-SEEN-0002"
	orgSeenSecondSession  = "session-of-SEEN-0003"
	orgNobodySession      = "session-nobody-holds"
	orgGroups             = "/api/v1/delivery/session-groups"
)

// orgPlaceGroupSessions places a second session in HIDDEN and two in SEEN.
func orgPlaceGroupSessions(t *testing.T, f *sightFixture) {
	t.Helper()
	for session, project := range map[string]string{orgHiddenOtherSession: sightHidden, orgSeenFirstSession: sightSeen, orgSeenSecondSession: sightSeen} {
		seedExec(t, f.rig.database, "place "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
	}
}

// orgGroupWrite is one group write's answer to login.
func orgGroupWrite(t *testing.T, f *sightFixture, method, target string, body any, login string) *deliveryGroupAnswer {
	t.Helper()
	response := dispatchRequest(t, f.rig.handler, method, target, body, login)
	answer := &deliveryGroupAnswer{status: response.Code, body: response.Body.String()}
	if response.Code < 300 && response.Code != http.StatusNoContent {
		answer.group = decodeBody[delivery.SessionGroup](t, response)
	} else if response.Code >= 400 {
		answer.code, answer.text = refusalOf(t, response)
	}
	return answer
}

// sameRefusal is whether two answers are the one answer: one status, one code and one text.
func (a *deliveryGroupAnswer) sameRefusal(b *deliveryGroupAnswer) bool {
	return a.status == b.status && a.code == b.code && a.text == b.text
}

// TestASessionGroupWriteNamesNoSessionTheCallerDoesNotSee: a group write answers sightOutsider as
// if HIDDEN's sessions did not exist. A name that is the title of HIDDEN's session is refused the
// control and taken from the outsider; a create naming HIDDEN's grouped session alone is refused
// the control as SESSION_IN_GROUP naming its group, and answers the outsider as one naming a
// session nobody holds; an edit of a group holding a session of HIDDEN's and one of SEEN's answers
// the outsider SEEN's alone and the control both; and a group holding HIDDEN's session alone
// answers the outsider's edit and delete as a group nobody holds.
//
// Control: in refuseTitleClash, pass nil in place of writer to sessionsSeenByWriter; the
// outsider's create of the title is then 409 and the test fails at "the outsider's create of a
// group named as HIDDEN's session answered 409".
func TestASessionGroupWriteNamesNoSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	const (
		title          = "Private planner"
		titleRefusal   = "SESSION_GROUP_NAME_IS_SESSION_TITLE"
		inGroupRefusal = "SESSION_IN_GROUP"
	)
	seedExec(t, f.rig.database, "title HIDDEN's session", `insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`,
		f.hiddenSession, title)
	orgPlaceGroupSessions(t, f)

	titled := map[string]any{"name": title, "sessions": []string{orgSeenFirstSession}}
	if refused := orgGroupWrite(t, f, http.MethodPost, orgGroups, titled, sightControl); refused.code != titleRefusal || !strings.Contains(refused.text, f.hiddenSession) {
		t.Errorf("the control's create of a group named as HIDDEN's session answered %d %s, want 409 %s naming it", refused.status, refused.body, titleRefusal)
	}
	if taken := orgGroupWrite(t, f, http.MethodPost, orgGroups, titled, sightOutsider); taken.status != http.StatusCreated {
		t.Errorf("the outsider's create of a group named as HIDDEN's session answered %d %s, want 201: no session it sees has that title",
			taken.status, taken.body)
	} else {
		requireOrgTexts(t, "the outsider's created group", taken.body, false, f.hiddenSession)
	}

	grouping := func(session string) map[string]any {
		return map[string]any{"name": "Crew of one", "sessions": []string{session}}
	}
	if refused := orgGroupWrite(t, f, http.MethodPost, orgGroups, grouping(f.hiddenSession), sightControl); refused.code != inGroupRefusal ||
		!strings.Contains(refused.text, orgPrivateCrew) {
		t.Errorf("the control's create naming HIDDEN's grouped session answered %d %s, want 409 %s naming %q", refused.status, refused.body, inGroupRefusal, orgPrivateCrew)
	}
	hidden := orgGroupWrite(t, f, http.MethodPost, orgGroups, grouping(f.hiddenSession), sightOutsider)
	missing := orgGroupWrite(t, f, http.MethodPost, orgGroups, grouping(orgNobodySession), sightOutsider)
	if !hidden.sameRefusal(missing) || hidden.status != http.StatusBadRequest {
		t.Errorf("the outsider's create naming HIDDEN's grouped session answered %d %s, want 400 as a create naming a session nobody holds answers, %d %s",
			hidden.status, hidden.body, missing.status, missing.body)
	}

	mixed := orgGroupWrite(t, f, http.MethodPost, orgGroups, map[string]any{"name": "Mixed crew", "sessions": []string{orgHiddenOtherSession, orgSeenSecondSession}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	if renamed := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+mixed.group.ID, map[string]any{"name": "Mixed crew renamed"}, sightOutsider); renamed.status != http.StatusOK ||
		!slices.Equal(renamed.group.Sessions, []string{orgSeenSecondSession}) {
		t.Errorf("the outsider's rename of the mixed group answered %d %s, want 200 holding %s alone", renamed.status, renamed.body, orgSeenSecondSession)
	}
	if renamed := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+mixed.group.ID, map[string]any{"name": "Mixed crew"}, sightControl); renamed.status != http.StatusOK ||
		!slices.Contains(renamed.group.Sessions, orgHiddenOtherSession) {
		t.Errorf("the control's rename of the mixed group answered %d %s, want 200 holding %s", renamed.status, renamed.body, orgHiddenOtherSession)
	}

	private := f.lookup(`select id::text from delivery_session_groups where name = $1`, orgPrivateCrew)
	nobody := "00000000-0000-4000-8000-000000000000"
	for _, method := range []string{http.MethodPatch, http.MethodDelete} {
		var body any
		if method == http.MethodPatch {
			body = map[string]any{"name": "Renamed crew"}
		}
		hidden, missing := orgGroupWrite(t, f, method, orgGroups+"/"+private, body, sightOutsider), orgGroupWrite(t, f, method, orgGroups+"/"+nobody, body, sightOutsider)
		if !hidden.sameRefusal(missing) {
			t.Errorf("%s of the group holding HIDDEN's session alone answered the outsider %d %s, want what one nobody holds answers, %d %s",
				method, hidden.status, hidden.body, missing.status, missing.body)
		}
	}
	if renamed := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+private, map[string]any{"name": "Private crew renamed"}, sightControl); renamed.status != http.StatusOK ||
		!slices.Equal(renamed.group.Sessions, []string{f.hiddenSession}) {
		t.Errorf("the control's rename of the group holding HIDDEN's session alone answered %d %s, want 200 holding %s",
			renamed.status, renamed.body, f.hiddenSession)
	}
}

// TestASessionGroupWriteChangesNoMembershipOfASessionTheCallerDoesNotSee: sightOutsider's writes
// of a group holding a session of HIDDEN's and one of SEEN's change nothing of HIDDEN's session.
// An edit that removes HIDDEN's session from it, or adds HIDDEN's session another group holds,
// answers as the same edit naming a session nobody holds and leaves both groups as they stood, as
// sightControl reads them. The outsider's delete of the mixed group answers 204, takes out SEEN's
// session alone, and leaves the group to HIDDEN's session under its name, which the control reads
// and the outsider's next edit of it answers as a group nobody holds.
//
// Controls, each a scratch change that fails the test:
//   - in UpdateSessionGroup, drop `seen[session] &&` from the loop that collects removed: failing
//     at "after the outsider's edits the mixed group holds [session-of-SEEN-0003] to the control";
//   - in DeleteSessionGroupAs, return DeleteSessionGroup(ctx, tx, id) first: failing at "after the
//     outsider's delete the control's read of the mixed group answered 404".
func TestASessionGroupWriteChangesNoMembershipOfASessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	orgPlaceGroupSessions(t, f)
	mixed := orgGroupWrite(t, f, http.MethodPost, orgGroups, map[string]any{"name": "Mixed crew", "sessions": []string{orgHiddenOtherSession, orgSeenSecondSession}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	path := orgGroups + "/" + mixed.group.ID
	private := orgGroups + "/" + f.lookup(`select id::text from delivery_session_groups where name = $1`, orgPrivateCrew)
	sessionsOf := func(target, login string) []string {
		t.Helper()
		read := orgGroupWrite(t, f, http.MethodPatch, target, map[string]any{}, login)
		if read.status != http.StatusOK {
			t.Fatalf("an edit that changes nothing of %s answered %s %d %s, want 200", target, login, read.status, read.body)
		}
		return read.group.Sessions
	}

	for field, session := range map[string]string{"remove": orgHiddenOtherSession, "add": f.hiddenSession} {
		hidden := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{field: []string{session}}, sightOutsider)
		missing := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{field: []string{orgNobodySession}}, sightOutsider)
		if !hidden.sameRefusal(missing) || !slices.Equal(hidden.group.Sessions, missing.group.Sessions) || hidden.status != http.StatusOK {
			t.Errorf("the outsider's edit with %s naming HIDDEN's session answered %d %s, want 200 as the edit naming a session nobody holds answers, %d %s",
				field, hidden.status, hidden.body, missing.status, missing.body)
		}
	}
	if sessions := sessionsOf(path, sightControl); !slices.Contains(sessions, orgHiddenOtherSession) || slices.Contains(sessions, f.hiddenSession) {
		t.Errorf("after the outsider's edits the mixed group holds %v to the control, want %s in it and %s not", sessions, orgHiddenOtherSession, f.hiddenSession)
	}
	if sessions := sessionsOf(private, sightControl); !slices.Equal(sessions, []string{f.hiddenSession}) {
		t.Errorf("after the outsider's edits the group holding HIDDEN's session holds %v to the control, want %s alone", sessions, f.hiddenSession)
	}

	if deleted := orgGroupWrite(t, f, http.MethodDelete, path, nil, sightOutsider); deleted.status != http.StatusNoContent {
		t.Fatalf("the outsider's delete of the mixed group answered %d %s, want 204", deleted.status, deleted.body)
	}
	read := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{}, sightControl)
	if read.status != http.StatusOK || !slices.Equal(read.group.Sessions, []string{orgHiddenOtherSession}) || read.group.Name != "Mixed crew" {
		t.Errorf("after the outsider's delete the control's read of the mixed group answered %d %s, want 200 Mixed crew holding %s alone",
			read.status, read.body, orgHiddenOtherSession)
	}
	again := orgGroupWrite(t, f, http.MethodPatch, path, map[string]any{"name": "Mixed crew again"}, sightOutsider)
	nobody := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/00000000-0000-4000-8000-000000000000", map[string]any{"name": "Mixed crew again"}, sightOutsider)
	if !again.sameRefusal(nobody) {
		t.Errorf("after its delete the outsider's edit of the mixed group answered %d %s, want what a group nobody holds answers, %d %s",
			again.status, again.body, nobody.status, nobody.body)
	}
}

// TestAWriterThatIsASessionTheCallerDoesNotSeeAnswersBlank: where HIDDEN's session made the idle
// priority, wrote each of its acts, claimed a SEEN issue in flight under no priority, and created
// and last edited a group holding a session of HIDDEN's and one of SEEN's, sightOutsider reads each
// of those rows with that writer blank (a session with no id) and sightControl reads HIDDEN's session as
// the writer: the priority list's maker and its fault row's claimer, the history's acts, the
// timeline's group and an edit's answer, and a priority edit's answer.
//
// Control: make holdAnswers (answer_hold.go) hand next the writer unwrapped for every caller:
// every subtest fails, the first at "the idle priority's made_by answers the outsider session
// session-...".
func TestAWriterThatIsASessionTheCallerDoesNotSeeAnswersBlank(t *testing.T) {
	t.Parallel()
	f := newOrgSightFixture(t)
	orgPlaceGroupSessions(t, f)
	mixed := orgGroupWrite(t, f, http.MethodPost, orgGroups, map[string]any{"name": "Mixed crew", "sessions": []string{orgHiddenOtherSession, orgSeenSecondSession}}, sightControl)
	if mixed.status != http.StatusCreated {
		t.Fatalf("the control's create of a mixed group answered %d %s", mixed.status, mixed.body)
	}
	claimed := seedPriorityIssue(t, f.rig.handler, sightSeen, "Seen work HIDDEN's session claimed", "in_progress", "", nil)
	writer := `{"kind":"session","id":"` + f.hiddenSession + `"}`
	seedExec(t, f.rig.database, "make the idle priority HIDDEN's session's", `update priority_nodes set made_by = $1::jsonb where id = $2`, writer, orgIdlePriority)
	seedExec(t, f.rig.database, "write the idle priority's acts as HIDDEN's session", `update priority_tuples set who = $1::jsonb where from_id = $2 or to_id = $2`,
		writer, orgIdlePriority)
	seedExec(t, f.rig.database, "write the mixed group as HIDDEN's session", `update delivery_session_groups set created_by = $1::jsonb, updated_by = $1::jsonb where id = $2::uuid`,
		writer, mixed.group.ID)
	seedExec(t, f.rig.database, "claim SEEN's issue as HIDDEN's session", `update issues set claimed_by = $1::jsonb, claimed_at = now() where key = $2`,
		writer, claimed)
	logins := []string{sightControl, sightOutsider}
	// writtenBy is whether actor is what login reads of HIDDEN's session's writes.
	writtenBy := func(login string, actor model.Actor) bool {
		if login == sightControl {
			return actor.Kind == "session" && actor.ID == f.hiddenSession
		}
		return actor.Kind == "session" && actor.ID == ""
	}

	t.Run("the priority list", func(t *testing.T) {
		for _, login := range logins {
			body := orgPriorities(t, f, "", login)
			if made := priorityRow(t, body, orgIdlePriority).MadeBy; !writtenBy(login, made) {
				t.Errorf("the idle priority's made_by answers the %s %s %s", login, made.Kind, made.ID)
			}
			index := slices.IndexFunc(body.WorkUnderNoPriority.Issues, func(issue model.PriorityIssue) bool { return issue.Key == claimed })
			if index < 0 {
				t.Fatalf("the work under no priority lists the %s no %s: %+v", login, claimed, body.WorkUnderNoPriority.Issues)
			}
			if claim := body.WorkUnderNoPriority.Issues[index].Claim; claim == nil || !writtenBy(login, claim.Actor) {
				t.Errorf("the claim of %s answers the %s %+v", claimed, login, claim)
			}
		}
	})

	t.Run("the priority history", func(t *testing.T) {
		for _, login := range logins {
			response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v1/priorities/"+orgIdlePriority+"/history", nil, login)
			acts := decodeBody[[]model.PriorityAct](t, response)
			if len(acts) == 0 {
				t.Fatalf("the idle priority's history answers the %s no act: %s", login, response.Body.String())
			}
			for _, act := range acts {
				if !writtenBy(login, act.Actor) {
					t.Errorf("the idle priority's %s act answers the %s the writer %s %s", act.Field, login, act.Actor.Kind, act.Actor.ID)
				}
			}
		}
	})

	t.Run("the session group", func(t *testing.T) {
		for _, login := range logins {
			timeline := orgTimeline(t, f, "/api/v1/delivery/timeline", login)
			index := slices.IndexFunc(timeline.SessionGroups, func(group delivery.SessionGroup) bool { return group.ID == mixed.group.ID })
			if index < 0 {
				t.Fatalf("the timeline lists the %s no mixed group", login)
			}
			edited := orgGroupWrite(t, f, http.MethodPatch, orgGroups+"/"+mixed.group.ID, map[string]any{}, login)
			for what, group := range map[string]delivery.SessionGroup{"the timeline's": timeline.SessionGroups[index], "an edit's answer's": edited.group} {
				if !writtenBy(login, group.CreatedBy) || !writtenBy(login, group.UpdatedBy) {
					t.Errorf("%s mixed group answers the %s the writers %+v and %+v", what, login, group.CreatedBy, group.UpdatedBy)
				}
			}
		}
	})

	t.Run("a priority edit's answer", func(t *testing.T) {
		for _, login := range logins {
			response := dispatchRequest(t, f.rig.handler, http.MethodPatch, "/api/v1/priorities/"+orgIdlePriority,
				map[string]any{"title": "Work nobody advances, as " + login + " names it"}, login)
			if response.Code != http.StatusOK {
				t.Fatalf("the %s's edit of the idle priority answered %d %s", login, response.Code, response.Body.String())
			}
			if made := decodeBody[displaymodel.Priority](t, response).MadeBy; !writtenBy(login, made) {
				t.Errorf("the idle priority's made_by answers the %s's edit %s %s", login, made.Kind, made.ID)
			}
		}
	})
}

// deliveryGroupAnswer is one group write's answer: its status and body, the group a success
// answers, and a refusal's code and text.
type deliveryGroupAnswer struct {
	status     int
	body       string
	group      delivery.SessionGroup
	code, text string
}
