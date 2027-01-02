//go:build vsessionparktrial

package daemon

import (
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type vspTaskBinding struct {
	Issue   string `json:"issue"`
	TaskKey string `json:"task_key"`
}

type vspTree struct {
	root, child, grandchild string
	plan                    string
	admission               string
	binding                 *vspTaskBinding
	rootArchitect           *stepClaimant
	implementer             *stepClaimant
	childArchitect          *stepClaimant
	agents                  []vspAgent
	before                  map[string]vspIssue
}

func vspBuildTree(c *vspCopy, ev *vspEvidence, p1, p2 string) vspTree {
	t, r, tr := c.t, c.r, c.tr
	tree := vspTree{root: r.key}
	root := tree.root
	tr.watch(root)
	tree.rootArchitect = r.worker(claim.RoleArchitect)
	tree.admission = os.Getenv("PARK_TRIAL_CHILD_ADMISSION")
	if tree.admission != "task" {
		tree.admission = "label"
	}
	tree.child = c.createIssue(p1, root, "A child the session's park reaches")
	child := tree.child
	tr.watch(child)
	if tree.admission == "task" {
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	} else {
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	}
	planned := "dispatch://" + root + "/artifact/plan-md#b-a"
	tree.plan = ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n\n" +
		fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview the change.\n:::\n", planned)
	if tree.admission == "task" {
		tree.plan += "\n:::plan_task{#child role=\"tester\" merges=\"false\" issue=\"dispatch://" + child + "\"}\nDo the open child's work under its own issue.\n:::\n"
	}
	if status, body := r.registerPlan(r.document("plan.md", tree.plan), 1); status != http.StatusOK {
		ev.part("topology", vspVerdictError, fmt.Sprintf("register_plan of %s's task plan = %d %s", root, status, body), nil)
		t.FailNow()
	}
	r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	tree.implementer = r.launched(vspTaskLaunch(t, r.rt, root, claim.RoleImplementer), root, claim.RoleImplementer, false)
	tree.implementer.take()
	var binding struct {
		Parent *vspTaskBinding `json:"parent"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+child+"/workflow", nil, http.StatusOK, &binding)
	tree.binding = binding.Parent
	if tree.admission == "task" {
		if binding.Parent == nil || binding.Parent.Issue != root || binding.Parent.TaskKey == "" {
			t.Logf("Dispatch's workflow of %s has parent %+v, want it bound to a task of %s's plan", child, binding.Parent, root)
		}
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, http.StatusOK, nil)
	}
	tree.childArchitect = r.workerOf(child, claim.RoleArchitect)
	tree.grandchild = c.createIssue(p2, child, "An open grandchild in another project")
	tr.watch(tree.grandchild)
	r.person(http.MethodPatch, "/api/v1/issues/"+tree.grandchild, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	tree.agents = []vspAgent{
		{Name: "root architect", Issue: root, Token: tree.rootArchitect.token, Waits: true, Worker: tree.rootArchitect},
		{Name: "root implementer", Issue: root, Token: tree.implementer.token, Worker: tree.implementer},
		{Name: "child architect", Issue: child, Token: tree.childArchitect.token, Waits: true, Worker: tree.childArchitect},
	}
	tree.before = map[string]vspIssue{root: c.issue(root), child: c.issue(child), tree.grandchild: c.issue(tree.grandchild)}
	return tree
}

func vspEnded(c *vspCopy, token claim.Token) bool {
	stops, releases := c.ends(token)
	return stops+releases > 0
}

func vspChildLaunches(c *vspCopy, issue string, role claim.Role) []claim.Token {
	var tokens []claim.Token
	if rt := c.runtime(); rt != nil {
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == role {
				tokens = append(tokens, call.Spec.Claim)
			}
		}
	}
	return tokens
}

type vspTry struct {
	name    string
	session string
	issue   string
	body    map[string]any
}

func vspRefusals(c *vspCopy, ev *vspEvidence, signed *provenSessionsRun, part string, tree vspTree, tries []vspTry) {
	keys := []string{tree.root, tree.child, tree.grandchild}
	before := vspParked(c, keys...)
	var lines []string
	records := []map[string]any{}
	verdict := vspVerdictOK
	for _, try := range tries {
		shown := c.issue(try.issue)
		status, answer := signed.provenAs(try.session, http.MethodPatch, "/api/v1/issues/"+try.issue, try.body)
		time.Sleep(time.Second)
		after := c.issue(try.issue)
		records = append(records, map[string]any{"try": try.name, "session": try.session, "issue": try.issue, "body": try.body,
			"status": status, "answer": string(answer), "before": shown, "after": after})
		lines = append(lines, fmt.Sprintf("%s = %d %s (%s stays %s at %d)", try.name, status, refusalCode(answer), try.issue, after.Status, after.LastSeq))
		if status != http.StatusForbidden || after.Status != shown.Status || after.LastSeq != shown.LastSeq {
			verdict = vspVerdictError
		}
	}
	time.Sleep(2 * time.Second)
	after := vspParked(c, keys...)
	changes := vspParkedChanges(before, after)
	var ended []string
	for _, agent := range tree.agents {
		if vspEnded(c, agent.Token) {
			ended = append(ended, agent.Name)
		}
	}
	if len(changes) != 0 || len(ended) != 0 {
		verdict = vspVerdictError
	}
	ev.part(part, verdict, fmt.Sprintf("%s; stops made by the refusals: %d %v; agents ended: %d %v", strings.Join(lines, "; "), len(changes), changes, len(ended), ended),
		map[string]any{"tries": records, "before": before, "after": after})
}

func vspManagingParent(c *vspCopy, ev *vspEvidence, signed *provenSessionsRun, tree vspTree, wants func(string) bool) {
	r := c.r
	root, child, grandchild := tree.root, tree.child, tree.grandchild
	parent := tree.rootArchitect.session
	first := c.issue(child)
	park, parkAnswer := signed.provenAs(parent, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog", "expected_sequence": first.LastSeq})
	committed := time.Now()
	childEnded, _ := vspWait(60*time.Second, func() bool { return vspEnded(c, tree.childArchitect.token) })
	var held vspEvent
	heldAfter, heldOK := vspWait(60*time.Second, func() bool {
		for _, event := range c.events(grandchild, tree.before[grandchild].LastSeq) {
			if event.Type == "issue.stopped" && event.fields()["by"] == child {
				held = event
				return true
			}
		}
		return false
	})
	parked := c.issue(child)
	childRow := c.stopRow(child)
	rootAlive := !vspEnded(c, tree.rootArchitect.token) && !vspEnded(c, tree.implementer.token)
	launchesBefore := len(vspChildLaunches(c, child, claim.RoleArchitect))
	resume, resumeAnswer := signed.provenAs(parent, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	relaunchAfter, relaunched := vspWait(90*time.Second, func() bool { return len(vspChildLaunches(c, child, claim.RoleArchitect)) > launchesBefore })
	resumed := c.issue(child)
	evidence := map[string]any{"managing_parent_session": parent, "park": map[string]any{"status": park, "answer": string(parkAnswer), "committed": committed.UTC().Format(time.RFC3339Nano)},
		"child_after_park": parked, "child_record": childRow, "grandchild_notice": held, "resume": map[string]any{"status": resume, "answer": string(resumeAnswer)},
		"child_after_resume": resumed, "child_architect_launches": vspChildLaunches(c, child, claim.RoleArchitect)}
	if wants("managing-parent-park-resume") {
		verdict := vspVerdictOK
		if park != http.StatusOK || !vspEnded(c, tree.childArchitect.token) || !heldOK || parked.Status != "backlog" || childRow.StoppedBy != "" ||
			!rootAlive || resume != http.StatusOK || !relaunched || resumed.Status != "todo" {
			verdict = vspVerdictError
		}
		ev.part("managing-parent-park-resume", verdict, fmt.Sprintf("the managing parent %s (architect of %s) parked the active child %s = %d (%s now %s, its daemon stop mark %q); the child's architect %s ended %s after the commit; grandchild %s held by issue.stopped by %v at %v (seen after %s); root's agents still running %t; the parent's resume to todo = %d and the child's architect launched again %t after %s (launches %d)",
			parent, root, child, park, child, parked.Status, childRow.StoppedBy, tree.childArchitect.token, childEnded.Round(time.Millisecond), grandchild, held.fields()["by"], held.fields()["by_seq"],
			heldAfter.Round(time.Millisecond), rootAlive, resume, relaunched, relaunchAfter.Round(time.Millisecond), len(vspChildLaunches(c, child, claim.RoleArchitect))), evidence)
	}
	if !wants("person-stop-undo-refused") {
		return
	}
	shown := c.issue(child)
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog", "expected_sequence": shown.LastSeq}, http.StatusOK, nil)
	personParked := c.issue(child)
	vspWait(30*time.Second, func() bool {
		_, ok := c.tr.found(func(e vspTraceEntry) bool {
			return e.Kind == "applied" && e.Issue == child && e.Seq >= personParked.LastSeq
		})
		return ok
	})
	launches := len(vspChildLaunches(c, child, claim.RoleArchitect))
	undo, undoAnswer := signed.provenAs(parent, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	time.Sleep(5 * time.Second)
	afterUndo := c.issue(child)
	verdict := vspVerdictOK
	if undo != http.StatusForbidden || afterUndo.Status != "backlog" || afterUndo.LastSeq != personParked.LastSeq || len(vspChildLaunches(c, child, claim.RoleArchitect)) != launches {
		verdict = vspVerdictError
	}
	ev.part("person-stop-undo-refused", verdict, fmt.Sprintf("after a person parked %s (backlog at %d), the managing parent %s's move to todo = %d %s; %s stays %s at %d; child architect launches %d before, %d after",
		child, personParked.LastSeq, parent, undo, refusalCode(undoAnswer), child, afterUndo.Status, afterUndo.LastSeq, launches, len(vspChildLaunches(c, child, claim.RoleArchitect))),
		map[string]any{"person_park": personParked, "undo": map[string]any{"status": undo, "answer": string(undoAnswer)}, "after": afterUndo})
}

func vspReverseAndReplay(c *vspCopy, ev *vspEvidence, signed *provenSessionsRun, tree vspTree, wants func(string) bool) {
	r, tr := c.r, c.tr
	root, child := tree.root, tree.child
	tr.hold(root)
	session := r.newSession("parker")
	expected := c.issue(root).LastSeq
	status, answer := signed.provenAs(session, http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog", "expected_sequence": expected})
	committed := time.Now()
	childStopAfter, childStopped := vspWait(60*time.Second, func() bool { return c.stopRow(child).StoppedBy == root })
	childEndAfter, childEnded := vspWait(60*time.Second, func() bool { return vspEnded(c, tree.childArchitect.token) })
	rootArrived := len(tr.arrivals(root)) > 0
	rootBeforeRelease := c.stopRow(root)
	childFirst := c.stopRow(child)
	childStops, childReleases := c.ends(tree.childArchitect.token)
	evidence := map[string]any{"park": map[string]any{"status": status, "answer": string(answer), "expected_sequence": expected, "committed": committed.UTC().Format(time.RFC3339Nano)},
		"child_stop_from_own_notice": childFirst, "root_before_release": rootBeforeRelease, "root_notice_arrived_and_held": rootArrived}
	var resumeStatus int
	var newLaunch claim.Token
	launchesBefore := len(vspChildLaunches(c, child, claim.RoleArchitect))
	if wants("replay-after-resume") {
		shown := c.issue(child)
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo", "expected_sequence": shown.LastSeq}, http.StatusOK, nil)
		resumeStatus = http.StatusOK
		vspWait(90*time.Second, func() bool {
			launches := vspChildLaunches(c, child, claim.RoleArchitect)
			if len(launches) > launchesBefore {
				newLaunch = launches[len(launches)-1]
				return true
			}
			return false
		})
		evidence["child_resume"] = map[string]any{"status": resumeStatus, "new_launch": newLaunch, "child_record": c.stopRow(child)}
	}
	tr.releaseHold(root)
	rootMarkAfter, rootMarked := vspWait(60*time.Second, func() bool { return c.stopRow(root).StoppedBy != "" })
	time.Sleep(5 * time.Second)
	rootRow := c.stopRow(root)
	childLast := c.stopRow(child)
	childStopsAfter, childReleasesAfter := c.ends(tree.childArchitect.token)
	evidence["root_after_release"], evidence["child_after_release"] = rootRow, childLast
	if wants("reverse-delivery") {
		verdict := vspVerdictOK
		note := "one stop"
		if status != http.StatusOK || !childStopped || !childEnded || rootBeforeRelease.StoppedBy != "" || !rootMarked {
			verdict, note = vspVerdictError, "the order was not reversed or a stop is missing"
		}
		if !wants("replay-after-resume") && (childLast.StoppedBy != childFirst.StoppedBy || childLast.StopSeq != childFirst.StopSeq || childStopsAfter+childReleasesAfter != childStops+childReleases) {
			verdict, note = vspVerdictFault, "the root's later notice stopped the child again"
		}
		ev.part("reverse-delivery", verdict, fmt.Sprintf("with %s's own notice held (arrived %t), %s took the stop from its own notice first: stopped by %s at %d after %s, its architect ended after %s; then %s's notice applied and marked it stopped by %s (%s) after %s; %s",
			root, rootArrived, child, childFirst.StoppedBy, childFirst.StopSeq, childStopAfter.Round(time.Millisecond), childEndAfter.Round(time.Millisecond),
			root, rootRow.StoppedBy, rootRow.StopActor, rootMarkAfter.Round(time.Millisecond), note), evidence)
	}
	if !wants("replay-after-resume") {
		return
	}
	verdict := vspVerdictOK
	summary := fmt.Sprintf("after a person resumed %s (todo) and its architect launched again as %s, %s's withheld stop applied (root stopped by %s at %d); the new launch ended %t, the child's stop mark now %q at %d",
		child, newLaunch, root, rootRow.StoppedBy, rootRow.StopSeq, newLaunch != "" && vspEnded(c, newLaunch), childLast.StoppedBy, childLast.StopSeq)
	switch {
	case newLaunch == "" || !rootMarked:
		verdict = vspVerdictError
	case vspEnded(c, newLaunch) || childLast.StoppedBy != "":
		verdict, summary = vspVerdictFault, "a replayed stop ended the new authorized launch or stopped the child a second time: "+summary
	}
	ev.part("replay-after-resume", verdict, summary, evidence)
}

// TestVSessionParkTrialTrees runs the managing parent's park and resume, the refused tries and the reversed delivery on
// fresh isolated copies, each with its own scratch Dispatch and daemon and the same topology as TestVSessionParkTrial.
func TestVSessionParkTrialTrees(t *testing.T) {
	ev := newVSPEvidence(t)
	tr := newVSPTracer()
	restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: tr.before, Applied: tr.applied})
	t.Cleanup(restore)
	t.Cleanup(tr.releaseAll)
	t.Cleanup(func() { ev.write("trees-trace.json", tr.snapshot()) })
	wants := vspParts()
	if wants("architect-deferral") || wants("unrelated-child-stop") || wants("managing-parent-park-resume") || wants("person-stop-undo-refused") {
		c := newVSPCopy(t, ev, tr, "managing")
		p2 := c.project("GM", "Grandchild project of the managing copy")
		tree := vspBuildTree(c, ev, c.r.cfg.Project, p2)
		signed := &provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig, say: t.Logf}
		if wants("architect-deferral") {
			vspRefusals(c, ev, signed, "architect-deferral", tree, []vspTry{
				{"the child's architect defers " + tree.child + " to icebox", tree.childArchitect.session, tree.child, map[string]any{"status": "icebox"}},
				{"the child's architect defers " + tree.child + " to triage", tree.childArchitect.session, tree.child, map[string]any{"status": "triage"}},
				{"the root's architect defers " + tree.root + " to icebox", tree.rootArchitect.session, tree.root, map[string]any{"status": "icebox"}},
				{"the root's architect defers " + tree.root + " to triage", tree.rootArchitect.session, tree.root, map[string]any{"status": "triage"}},
			})
		}
		if wants("unrelated-child-stop") {
			vspRefusals(c, ev, signed, "unrelated-child-stop", tree, []vspTry{
				{"the root's architect, which does not manage " + tree.grandchild + ", parks it", tree.rootArchitect.session, tree.grandchild, map[string]any{"status": "backlog"}},
				{"the root's implementer, a worker, parks the child " + tree.child, tree.implementer.session, tree.child, map[string]any{"status": "backlog"}},
			})
		}
		if wants("managing-parent-park-resume") || wants("person-stop-undo-refused") {
			vspManagingParent(c, ev, signed, tree, wants)
		}
	}
	if wants("reverse-delivery") || wants("replay-after-resume") {
		c := newVSPCopy(t, ev, tr, "reversed")
		p2 := c.project("GR", "Grandchild project of the reversed copy")
		tree := vspBuildTree(c, ev, c.r.cfg.Project, p2)
		signed := &provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig, say: t.Logf}
		vspReverseAndReplay(c, ev, signed, tree, wants)
	}
}
