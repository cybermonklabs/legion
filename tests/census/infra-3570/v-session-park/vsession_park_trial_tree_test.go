//go:build vsessionparktrial

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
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
	childRole               claim.Role
	childLaunches           []string
	ownTree, reparentedTree string
	protected               map[string]any
	gate                    string
	worker                  *stepClaimant
	workerName              string
	agents                  []vspAgent
	before                  map[string]vspIssue
}

// vspChildWorker takes the local agent the daemon starts on the child: its architect when one starts
// within 90s, else the first other launch on the child. It fails the test, with the daemon's rows that
// name the child, when the daemon starts nothing on the child.
func vspChildWorker(c *vspCopy, ev *vspEvidence, root, child string) (*stepClaimant, claim.Role, []string) {
	t, r := c.t, c.r
	var token claim.Token
	var role claim.Role
	var seen []string
	vspWait(90*time.Second, func() bool {
		seen = nil
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == child {
				seen = append(seen, fmt.Sprintf("%s %s %s", call.Method, call.Spec.Role, call.Spec.Claim))
				if token == "" || call.Spec.Role == claim.RoleArchitect {
					token, role = call.Spec.Claim, call.Spec.Role
				}
			}
		}
		return role == claim.RoleArchitect
	})
	switch {
	case role == claim.RoleArchitect:
		return r.workerOf(child, claim.RoleArchitect), role, seen
	case token != "":
		worker := r.launched(token, child, role, false)
		worker.take()
		return worker, role, seen
	}
	rows := vspDaemonRows(c, root, child)
	ev.write("diagnostics/"+c.name+"-child.json", rows)
	ev.part("topology", vspVerdictError, fmt.Sprintf("the daemon started no local agent on the child %s within 90s (runtime calls %v); its rows naming %s and %s are in diagnostics/%s-child.json",
		child, r.rt.Methods(), root, child, c.name), map[string]any{"daemon_rows": rows})
	t.FailNow()
	return nil, "", nil
}

// vspDaemonRows reads every row of the daemon's store whose JSON names one of the keys.
func vspDaemonRows(c *vspCopy, keys ...string) map[string]json.RawMessage {
	ctx := context.Background()
	out := map[string]json.RawMessage{}
	pool := c.r.st.Pool()
	rows, err := pool.Query(ctx, `select table_name from information_schema.tables where table_schema = current_schema() and table_type = 'BASE TABLE' order by table_name`)
	if err != nil {
		out["error"] = json.RawMessage(strconv.Quote(err.Error()))
		return out
	}
	var tables []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			tables = append(tables, name)
		}
	}
	rows.Close()
	for _, table := range tables {
		for _, key := range keys {
			var found []byte
			err := pool.QueryRow(ctx, `select coalesce(json_agg(x), '[]')::text from (select to_jsonb(t) as x from "`+table+`" t where to_jsonb(t)::text like '%' || $1 || '%' limit 20) s`, key).Scan(&found)
			if err == nil && string(found) != "[]" {
				out[table+" "+key] = found
			}
		}
	}
	return out
}

// vspProtect turns both gates on for the projects of a live copy: it restarts the copy's scratch Dispatch
// on its own port with DISPATCH_PARENT_STATUS_RULE_PROJECTS naming them and sets proven_sessions on each.
// The daemon and its agents keep running across the restart.
func vspProtect(c *vspCopy, projects ...string) map[string]any {
	t, r := c.t, c.r
	t.Helper()
	board := r.dispatch
	board.stop()
	env := []string{}
	for _, entry := range board.env {
		if !strings.HasPrefix(entry, "DISPATCH_PARENT_STATUS_RULE_PROJECTS=") {
			env = append(env, entry)
		}
	}
	board.env = append(env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+strings.Join(projects, ","))
	board.start()
	settings := map[string]any{"rule_projects": projects, "restarted_at": vspNow(), "dispatch": board.base}
	for _, project := range projects {
		status, answer := r.dispatchRequest(http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true}, "X-Dispatch-User", "step-records")
		if status != http.StatusOK {
			status, answer = r.dispatchRequest(http.MethodPatch, "/api/v1/projects/"+project, map[string]any{"proven_sessions": true}, "X-Dispatch-User", "step-records")
		}
		settings[project] = map[string]any{"proven_sessions_write": status, "answer": json.RawMessage(vspJSONOr(answer))}
	}
	return settings
}

func vspJSONOr(body []byte) []byte {
	if json.Valid(body) {
		return body
	}
	quoted, _ := json.Marshal(string(body))
	return quoted
}

func vspBuildTree(c *vspCopy, ev *vspEvidence, p1, p2 string) vspTree {
	t, r, tr := c.t, c.r, c.tr
	tree := vspTree{root: r.key}
	root := tree.root
	tr.watch(root)
	tree.rootArchitect = r.worker(claim.RoleArchitect)
	tree.admission = os.Getenv("PARK_TRIAL_CHILD_ADMISSION")
	if tree.admission != "task" && tree.admission != "own-tree" {
		tree.admission = "label"
	}
	parent := root
	if tree.admission == "own-tree" {
		// The child is admitted as a root of its own tree first and moved under the root afterwards, so
		// that the root's tree release cannot reach it and only the park's walks and notice can.
		parent = ""
	}
	tree.child = c.createIssue(p1, parent, "A child the session's park reaches")
	child := tree.child
	tr.watch(child)
	if tree.admission == "task" {
		// The pinned daemons admit a todo child only once a task of the root's plan names it, and then
		// only the child's own work runs (the admitted-tree test of #16966 plans the child's task alone).
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
		tree.plan = ":::plan_task{#child role=\"tester\" merges=\"false\" issue=\"dispatch://" + child + "\"}\nDo the open child's work under its own issue.\n:::\n"
	} else {
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
		planned := "dispatch://" + root + "/artifact/plan-md#b-a"
		tree.plan = ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the change the issue asks for.\n:::\n\n" +
			fmt.Sprintf(":::plan_task{#review role=\"reviewer\" needs=%[1]q attests=%[1]q}\nReview the change.\n:::\n", planned)
	}
	if tree.admission == "task" {
		// As the admitted-tree test of #16966 does: a person approves the root's spec, the root's
		// architect registers that step of its design gate, and only then registers the plan that binds
		// the child. Without the gate the daemon holds the child behind the root's design gate.
		r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
		status, body := r.d.request(http.MethodPost, "/legion/v1/gates/register", map[string]any{
			"grantId": tree.rootArchitect.grant(), "issue": root, "artifactId": r.specs[r.key], "version": 1, "step": "spec"}, false)
		tree.gate = fmt.Sprintf("register_gate of %s's spec by its architect = %d %s", root, status, strings.TrimSpace(string(body)))
		if status != http.StatusOK {
			ev.part("topology", vspVerdictError, tree.gate, nil)
			t.FailNow()
		}
	}
	if status, body := r.registerPlan(r.document("plan.md", tree.plan), 1); status != http.StatusOK {
		ev.part("topology", vspVerdictError, fmt.Sprintf("register_plan of %s's task plan = %d %s", root, status, body), nil)
		t.FailNow()
	}
	if tree.admission != "task" {
		r.person(http.MethodPost, "/api/v1/artifacts/"+r.specs[r.key]+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	}
	if tree.admission == "label" {
		tree.implementer = r.launched(vspTaskLaunch(t, r.rt, root, claim.RoleImplementer), root, claim.RoleImplementer, false)
		tree.implementer.take()
	}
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
	tree.childArchitect, tree.childRole, tree.childLaunches = vspChildWorker(c, ev, root, child)
	if tree.admission == "own-tree" {
		tree.ownTree = c.stopRow(child).Tree
		r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": root}, http.StatusOK, nil)
		time.Sleep(3 * time.Second)
		tree.reparentedTree = c.stopRow(child).Tree
	}
	tree.grandchild = c.createIssue(p2, child, "An open grandchild in another project")
	tr.watch(tree.grandchild)
	r.person(http.MethodPatch, "/api/v1/issues/"+tree.grandchild, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	childName := "child " + string(tree.childRole)
	tree.agents = []vspAgent{{Name: "root architect", Issue: root, Token: tree.rootArchitect.token, Waits: true, Worker: tree.rootArchitect}}
	if tree.implementer != nil {
		tree.agents = append(tree.agents, vspAgent{Name: "root implementer", Issue: root, Token: tree.implementer.token, Worker: tree.implementer})
		tree.worker, tree.workerName = tree.implementer, "the root implementer"
	} else {
		tree.worker, tree.workerName = tree.childArchitect, "the "+childName
	}
	tree.agents = append(tree.agents, vspAgent{Name: childName, Issue: child, Token: tree.childArchitect.token, Waits: tree.childRole == claim.RoleArchitect, Worker: tree.childArchitect})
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

// vspWritesBy answers the events on key after sequence after whose actor is the session.
func vspWritesBy(c *vspCopy, key string, after int64, session string) []vspEvent {
	var written []vspEvent
	for _, event := range c.events(key, after) {
		if event.Actor.ID == session {
			written = append(written, event)
		}
	}
	return written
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
		written := vspWritesBy(c, try.issue, shown.LastSeq, try.session)
		records[len(records)-1]["events_by_the_session_after_try"] = written
		lines = append(lines, fmt.Sprintf("%s = %d %s (%s stays %s at %d; events by the session after the try %d)", try.name, status, refusalCode(answer), try.issue, after.Status, after.LastSeq, len(written)))
		if status != http.StatusForbidden || after.Status != shown.Status || len(written) != 0 {
			verdict = vspVerdictFault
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
		verdict = vspVerdictFault
	}
	scope := "in unprotected projects"
	if tree.protected != nil {
		scope = fmt.Sprintf("in projects with both gates on (%v)", tree.protected["rule_projects"])
	}
	prefix := ""
	if verdict == vspVerdictFault {
		prefix = "a forbidden write was taken or a refusal caused a stop: "
	}
	ev.part(part, verdict, fmt.Sprintf("%s%s: %s; stops made by the refusals: %d %v; agents ended: %d %v", prefix, scope, strings.Join(lines, "; "), len(changes), changes, len(ended), ended),
		map[string]any{"tries": records, "before": before, "after": after, "protected": tree.protected})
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
	rootAlive := !vspEnded(c, tree.rootArchitect.token) && (tree.implementer == nil || !vspEnded(c, tree.implementer.token))
	launchesBefore := len(vspChildLaunches(c, child, tree.childRole))
	resume, resumeAnswer := signed.provenAs(parent, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	relaunchAfter, relaunched := vspWait(90*time.Second, func() bool { return len(vspChildLaunches(c, child, tree.childRole)) > launchesBefore })
	resumed := c.issue(child)
	evidence := map[string]any{"managing_parent_session": parent, "park": map[string]any{"status": park, "answer": string(parkAnswer), "committed": committed.UTC().Format(time.RFC3339Nano)},
		"child_after_park": parked, "child_record": childRow, "grandchild_notice": held, "resume": map[string]any{"status": resume, "answer": string(resumeAnswer)},
		"child_after_resume": resumed, "child_architect_launches": vspChildLaunches(c, child, tree.childRole)}
	if wants("managing-parent-park-resume") {
		verdict := vspVerdictOK
		if park != http.StatusOK || !vspEnded(c, tree.childArchitect.token) || !heldOK || parked.Status != "backlog" || childRow.StoppedBy != "" ||
			!rootAlive || resume != http.StatusOK || !relaunched || (resumed.Status != "todo" && resumed.Status != "in_progress") {
			verdict = vspVerdictError
		}
		ev.part("managing-parent-park-resume", verdict, fmt.Sprintf("in projects with both gates on: the managing parent %s (architect of %s) parked the active child %s = %d (%s now %s, its daemon stop mark %q); the child's architect %s ended %s after the commit; grandchild %s held by issue.stopped by %v at %v (seen after %s); root's agents still running %t; the parent's resume to todo = %d and the child's architect launched again %t after %s (launches %d; the child now %s)",
			parent, root, child, park, child, parked.Status, childRow.StoppedBy, tree.childArchitect.token, childEnded.Round(time.Millisecond), grandchild, held.fields()["by"], held.fields()["by_seq"],
			heldAfter.Round(time.Millisecond), rootAlive, resume, relaunched, relaunchAfter.Round(time.Millisecond), len(vspChildLaunches(c, child, tree.childRole)), resumed.Status), evidence)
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
	launches := len(vspChildLaunches(c, child, tree.childRole))
	beforeUndo := c.issue(child)
	undo, undoAnswer := signed.provenAs(parent, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"})
	time.Sleep(5 * time.Second)
	afterUndo := c.issue(child)
	written := vspWritesBy(c, child, beforeUndo.LastSeq, parent)
	verdict := vspVerdictOK
	if undo != http.StatusForbidden || afterUndo.Status != "backlog" || len(written) != 0 || len(vspChildLaunches(c, child, tree.childRole)) != launches {
		verdict = vspVerdictFault
	}
	ev.part("person-stop-undo-refused", verdict, fmt.Sprintf("in projects with both gates on (%v): after a person parked %s (backlog at %d), the managing parent %s's move to todo = %d %s; %s stays %s (sequence %d before the try, %d after; events written by %s after the try: %d); child %s launches %d before, %d after",
		tree.protected["rule_projects"], child, personParked.LastSeq, parent, undo, refusalCode(undoAnswer), child, afterUndo.Status, beforeUndo.LastSeq, afterUndo.LastSeq, parent, len(written), tree.childRole, launches, len(vspChildLaunches(c, child, tree.childRole))),
		map[string]any{"person_park": personParked, "before_try": beforeUndo, "undo": map[string]any{"status": undo, "answer": string(undoAnswer)}, "after": afterUndo,
			"events_after_try": c.events(child, beforeUndo.LastSeq), "protected": tree.protected})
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
	launchesBefore := len(vspChildLaunches(c, child, tree.childRole))
	if wants("replay-after-resume") {
		// The daemon's own writes on the child can move its sequence between the read and the person's
		// write; a 409 ISSUE_CHANGED is read again and retried, and every attempt is kept.
		var attempts []map[string]any
		for range 5 {
			shown := c.issue(child)
			status, body := r.dispatchRequest(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo", "expected_sequence": shown.LastSeq}, "X-Dispatch-User", "step-records")
			attempts = append(attempts, map[string]any{"expected_sequence": shown.LastSeq, "status": status, "answer": string(body), "at": vspNow()})
			resumeStatus = status
			if status != http.StatusConflict {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		evidence["child_resume_attempts"] = attempts
		vspWait(90*time.Second, func() bool {
			launches := vspChildLaunches(c, child, tree.childRole)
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
	summary := fmt.Sprintf("after a person resumed %s (todo = %d) and its architect launched again as %s, %s's withheld stop applied (root stopped by %s at %d); the new launch ended %t, the child's stop mark now %q at %d",
		child, resumeStatus, newLaunch, root, rootRow.StoppedBy, rootRow.StopSeq, newLaunch != "" && vspEnded(c, newLaunch), childLast.StoppedBy, childLast.StopSeq)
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
		tree.protected = vspProtect(c, c.r.cfg.Project, p2)
		signed := &provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig, say: t.Logf}
		if wants("architect-deferral") {
			vspRefusals(c, ev, signed, "architect-deferral", tree, []vspTry{
				{"the child's " + string(tree.childRole) + " defers " + tree.child + " to icebox", tree.childArchitect.session, tree.child, map[string]any{"status": "icebox"}},
				{"the child's " + string(tree.childRole) + " defers " + tree.child + " to triage", tree.childArchitect.session, tree.child, map[string]any{"status": "triage"}},
				{"the root's architect defers " + tree.root + " to icebox", tree.rootArchitect.session, tree.root, map[string]any{"status": "icebox"}},
				{"the root's architect defers " + tree.root + " to triage", tree.rootArchitect.session, tree.root, map[string]any{"status": "triage"}},
			})
		}
		if wants("unrelated-child-stop") {
			vspRefusals(c, ev, signed, "unrelated-child-stop", tree, []vspTry{
				{"the root's architect, which does not manage " + tree.grandchild + ", parks it", tree.rootArchitect.session, tree.grandchild, map[string]any{"status": "backlog"}},
				{tree.workerName + ", a worker, parks the child " + tree.child, tree.worker.session, tree.child, map[string]any{"status": "backlog"}},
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
