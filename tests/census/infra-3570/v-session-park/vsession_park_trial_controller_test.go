//go:build vsessionparktrial

package daemon

import (
	"cmp"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type vspAnswer struct {
	Request string          `json:"request"`
	As      string          `json:"as"`
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body,omitempty"`
	Text    string          `json:"text,omitempty"`
	At      string          `json:"at"`
}

func vspAnswered(request, as string, status int, body []byte) vspAnswer {
	answer := vspAnswer{Request: request, As: as, Status: status, At: vspNow()}
	if json.Valid(body) {
		answer.Body = json.RawMessage(body)
	} else {
		answer.Text = string(body)
	}
	return answer
}

type vspBoard struct {
	t    *testing.T
	base string
}

func (b vspBoard) person(method, path string, body any) vspAnswer {
	b.t.Helper()
	status, answer := dispatchAnswerWithClient(b.t, scratchDispatchClient, b.base, method, path, body, func(request *http.Request) {
		request.Header.Set("X-Dispatch-User", "smoke")
	})
	return vspAnswered(method+" "+path, "person", status, answer)
}

func (b vspBoard) proven(session, project string, legionStatus bool, method, path string, body any) vspAnswer {
	b.t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		b.t.Fatal(err)
	}
	token := sharedScratchBroker().mint(session, project, legionStatus, keyThumbprint(b.t, key))
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	status, answer := dispatchAnswerWithClient(b.t, client, b.base, method, path, body, func(request *http.Request) {
		request.Header.Set("Authorization", "DPoP "+token)
	})
	return vspAnswered(method+" "+path, "proven session "+session, status, answer)
}

func (b vspBoard) created(project, title, parent string) string {
	b.t.Helper()
	body := map[string]any{"project": project, "title": title, "labels": []string{"legion"}}
	if parent != "" {
		body["parent"] = parent
	}
	answer := b.person(http.MethodPost, "/api/v1/issues", body)
	var created createdIssue
	if answer.Status != http.StatusCreated || json.Unmarshal(answer.Body, &created) != nil || created.Key == "" {
		b.t.Fatalf("create %q in %s = %d %s", title, project, answer.Status, answer.Body)
	}
	return created.Key
}

func (b vspBoard) issue(key string) vspIssue {
	b.t.Helper()
	answer := b.person(http.MethodGet, "/api/v1/issues/"+key, nil)
	var issue vspIssue
	if answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &issue) != nil {
		b.t.Fatalf("read %s = %d %s", key, answer.Status, answer.Body)
	}
	return issue
}

func (b vspBoard) events(key string, after int64) []json.RawMessage {
	b.t.Helper()
	answer := b.person(http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d", key, after), nil)
	var events []json.RawMessage
	if answer.Status != http.StatusOK || json.Unmarshal(answer.Body, &events) != nil {
		b.t.Fatalf("read the events of %s after %d = %d %s", key, after, answer.Status, answer.Body)
	}
	return events
}

func (b vspBoard) event(key string, seq int64) (vspEvent, json.RawMessage) {
	for _, raw := range b.events(key, seq-1) {
		var event vspEvent
		if json.Unmarshal(raw, &event) == nil && event.Seq == seq {
			return event, raw
		}
	}
	return vspEvent{}, nil
}

func (b vspBoard) status(key, status string) {
	b.t.Helper()
	if answer := b.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": status}); answer.Status != http.StatusOK {
		b.t.Fatalf("move %s to %s as a person = %d %s", key, status, answer.Status, answer.Body)
	}
}

type vspProjectRow struct {
	Key            string `json:"key"`
	ProvenSessions bool   `json:"proven_sessions"`
}

func vspBoardProjects(b vspBoard, keys ...string) map[string]any {
	settings := map[string]any{}
	for _, path := range []string{"/api/v2/projects?limit=200", "/api/v1/projects"} {
		answer := b.person(http.MethodGet, path, nil)
		var listed struct {
			Items []vspProjectRow `json:"items"`
		}
		if json.Unmarshal(answer.Body, &listed) != nil || len(listed.Items) == 0 {
			_ = json.Unmarshal(answer.Body, &listed.Items)
		}
		for _, row := range listed.Items {
			if slices.Contains(keys, row.Key) {
				settings[row.Key] = row.ProvenSessions
			}
		}
		if len(settings) == len(keys) {
			return settings
		}
	}
	for _, key := range keys {
		if _, ok := settings[key]; !ok {
			settings[key] = "not listed"
		}
	}
	return settings
}

// TestVSessionParkTrialController runs the controller parts of check v-session-park against the
// scratch Dispatch that PARK_TRIAL_DISPATCH_BINARY names, in a fresh project with no daemon of its
// own: the Dispatch writes are real, and this package's engine takes the events Dispatch logged.
func TestVSessionParkTrialController(t *testing.T) {
	ev := newVSPEvidence(t)
	wants := vspParts()
	binary, root := os.Getenv("PARK_TRIAL_DISPATCH_BINARY"), os.Getenv("PARK_TRIAL_DISPATCH_ROOT")
	if binary == "" || root == "" {
		t.Fatal("PARK_TRIAL_DISPATCH_BINARY and PARK_TRIAL_DISPATCH_ROOT must name the Dispatch the trial runs against")
	}
	logFile, err := os.Create(filepath.Join(ev.dir, "copies", "controller-dispatch.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{binary: binary, root: root, log: logFile, env: vspDispatchEnv})
	b := vspBoard{t: t, base: scratch.base}
	dispatchRevision := vspDispatchRevision(binary)
	project, open := "CT"+randomSuffix(t)[:6], "CO"+randomSuffix(t)[:6]
	for key, name := range map[string]string{project: "Protected controller parts", open: "Open controller parts"} {
		if answer := b.person(http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": name}); answer.Status != http.StatusCreated {
			t.Fatalf("create %s = %d %s", key, answer.Status, answer.Body)
		}
	}
	scratch.stop()
	scratch.env = append(scratch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+project)
	scratch.start()
	b.base = scratch.base
	provenOn := b.person(http.MethodPatch, "/api/v2/projects/"+project, map[string]any{"proven_sessions": true})
	if provenOn.Status != http.StatusOK {
		provenOn = b.person(http.MethodPatch, "/api/v1/projects/"+project, map[string]any{"proven_sessions": true})
	}
	protectedSettings := vspBoardProjects(b, project, open)
	controllerA := "ses_controller_a_" + randomSuffix(t)[:6]
	controllerB := "ses_controller_b_" + randomSuffix(t)[:6]
	publishPrefix := cmp.Or(os.Getenv("PARK_TRIAL_CONTROLLER_PREFIX"), "/api/internal/projects/")
	publish := func(key string, session *string, revision int64) vspAnswer {
		daemonSession := dispatch.DaemonSessionPrefix + key
		return b.proven(daemonSession, key, true, http.MethodPut, publishPrefix+key+"/controller", map[string]any{
			"session": session, "status_session": session, "revision": revision, "actor": map[string]any{"kind": "session", "id": daemonSession}})
	}
	readController := func(key string) vspAnswer {
		return b.person(http.MethodGet, "/api/v2/projects/"+key+"/controller", nil)
	}

	published := publish(project, &controllerA, 1)
	publishedOpen := publish(open, &controllerA, 1)

	rootKey := b.created(project, "Verifying root", "")
	child := b.created(project, "Verifying child", rootKey)
	labelled := b.created(project, "Label probe held by the controller", "")
	former := b.created(open, "Label probe of the former controller", "")
	b.status(rootKey, "in_progress")
	b.status(child, "testing")
	b.status(labelled, "todo")
	b.status(former, "todo")

	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, project, quietLogger())
	entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: 1,
		Checks: []record.WaitCheck{{ID: "c-child", When: "merge", Answer: "no result", Since: entered}}})
	if err != nil {
		t.Fatal(err)
	}
	rootBefore := b.issue(rootKey)
	ordinary := "ses_ordinary_" + randomSuffix(t)[:6]
	refused := b.proven(ordinary, project, false, http.MethodPatch, "/api/v1/issues/"+rootKey, map[string]any{"status": "backlog", "expected_sequence": rootBefore.LastSeq})
	rootShown, childShown := b.issue(rootKey), b.issue(child)
	if wants("protected-park-refused") {
		verdict := vspVerdictOK
		if refused.Status != http.StatusForbidden || rootShown.Status != rootBefore.Status || rootShown.LastSeq != rootBefore.LastSeq || protectedSettings[project] != true {
			verdict = vspVerdictError
		}
		ev.part("protected-park-refused", verdict, fmt.Sprintf("in %s, which DISPATCH_PARENT_STATUS_RULE_PROJECTS names (proven_sessions %v), the ordinary proven session %s's PATCH /api/v1/issues/%s {status: backlog, expected_sequence: %d} = %d %s; %s stays %s at sequence %d",
			project, protectedSettings[project], ordinary, rootKey, rootBefore.LastSeq, refused.Status, refused.Body, rootKey, rootShown.Status, rootShown.LastSeq),
			map[string]any{"projects": protectedSettings, "proven_sessions_write": provenOn, "answer": refused, "before": rootBefore, "after": rootShown})
	}
	parent := rootKey
	putOutboxIssue(t, pool, records, record.Issue{Key: rootKey, Project: project, Tree: rootKey, Title: "Verifying root",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, HandedOver: true,
		Status: "in_progress", DispatchStatus: rootShown.Status, Phase: phase.Implementing, Rank: "U", LastDispatchSeq: rootShown.LastSeq})
	putOutboxIssue(t, pool, records, record.Issue{Key: child, Project: project, Tree: rootKey, Parent: &parent, Title: "Verifying child",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, HandedOver: true,
		Status: "testing", DispatchStatus: childShown.Status, Phase: phase.Verifying, Rank: "V", LastDispatchSeq: childShown.LastSeq,
		CloseWaitSince: &entered, CloseWait: wait})
	holdSlot(t, pool, rootKey)
	openTree(t, pool, project, rootKey)
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into controllers (project, capability_hash, generation, session, secret_hash, registered_at)
		values ($1, $2, 1, $3, $4, now())`, token, []byte("capability"), controllerA, []byte("secret")); err != nil {
		t.Fatalf("register %s as the daemon's controller of %s: %v", controllerA, project, err)
	}

	positive := b.proven(controllerA, project, false, http.MethodPatch, "/api/v1/issues/"+labelled, map[string]any{"labels": []string{}})
	park := b.proven(controllerA, project, false, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "backlog", "expected_sequence": childShown.LastSeq})
	parkEvent, parkRaw := b.event(child, childShown.LastSeq+1)
	parkRole := parkEvent.fields()["status_role"]
	changed := publish(project, &controllerB, 2)
	if _, err := pool.Exec(ctx, `update controllers set session = $2, generation = generation + 1 where project = $1`, token, controllerB); err != nil {
		t.Fatalf("change the daemon's controller of %s to %s: %v", project, controllerB, err)
	}
	afterChange := readController(project)
	var applied intake.Result
	var applyErr error
	deliveredAt := vspNow()
	if parkRaw != nil {
		fact, _, err := intake.DecodeDispatchEvent(project, child, parkRaw)
		if err != nil {
			applyErr = err
		} else {
			applied, applyErr = intake.ApplyFact(ctx, pool, "dispatch", fmt.Sprintf("dispatch-%d", parkEvent.ID), fact, engine, admission)
			settleOwedPasses(t, pool, engine, admission)
		}
	}
	got := storedIssueOf(t, ctx, pool, records, child)
	if wants("controller-event-withheld") {
		evidence := map[string]any{"project": project, "dispatch": dispatchRevision, "publish_a": published, "controller_a": controllerA, "controller_b": controllerB, "label_removal_as_a": positive,
			"park": park, "park_event": json.RawMessage(parkRaw), "controller_change": changed, "controller_after_change": afterChange,
			"delivered_at": deliveredAt, "apply_error": fmt.Sprint(applyErr), "apply_refusal": fmt.Sprintf("%+v", applied.Refusal),
			"child_after": map[string]any{"phase": got.Phase, "status": got.Status, "dispatch_status": got.DispatchStatus, "stopped_by": got.StoppedBy,
				"verification_parked": record.VerificationParked(*got), "generation": got.Generation}}
		parked := got.Phase == phase.Verifying && got.Status == "backlog" && record.VerificationParked(*got) && got.StoppedBy == child
		line := fmt.Sprintf("%s's park of the verifying %s = %d, stored at sequence %d with status_role %v, committed %s; the event was withheld while the controller changed to %s (publication %d, the daemon's record); delivered at %s, %s stands %s/%s, verification parked %t, stopped by %q",
			controllerA, child, park.Status, parkEvent.Seq, parkRole, parkEvent.CreatedAt, controllerB, changed.Status, deliveredAt, child, got.Phase, got.Status,
			record.VerificationParked(*got), got.StoppedBy)
		switch {
		case published.Status != http.StatusOK || positive.Status != http.StatusOK || park.Status != http.StatusOK || parkRole != "controller" || changed.Status != http.StatusOK || applyErr != nil:
			ev.part("controller-event-withheld", vspVerdictError, "premise failed: "+line, evidence)
		case parked:
			ev.part("controller-event-withheld", vspVerdictOK, line, evidence)
		case !record.VerificationParked(*got):
			ev.part("controller-event-withheld", vspVerdictFault, "the withheld controller park was rechecked against the new controller: "+line, evidence)
		default:
			ev.part("controller-event-withheld", vspVerdictError, line, evidence)
		}
	}

	changedOpen := publish(open, &controllerB, 2)
	formerA := b.proven(controllerA, open, false, http.MethodPatch, "/api/v1/issues/"+former, map[string]any{"labels": []string{}})
	cleared := b.person(http.MethodPut, "/api/v2/projects/"+open+"/controller", map[string]any{"session": nil})
	afterClear := readController(open)
	formerB := b.proven(controllerB, open, false, http.MethodPatch, "/api/v1/issues/"+former, map[string]any{"labels": []string{}})
	formerShown := b.issue(former)
	formerPark := b.proven(controllerB, open, false, http.MethodPatch, "/api/v1/issues/"+former, map[string]any{"status": "backlog", "expected_sequence": formerShown.LastSeq})
	formerEvent, _ := b.event(former, formerShown.LastSeq+1)
	formerRole, roleCarried := formerEvent.fields()["status_role"]
	if wants("former-controller-write") {
		evidence := map[string]any{"project": open, "publish_a": publishedOpen, "publish_b": changedOpen, "label_removal_as_a_after_change": formerA, "person_clear": cleared, "controller_after_clear": afterClear,
			"label_removal_as_b_after_clear": formerB, "park_as_b_after_clear": formerPark, "park_event": formerEvent, "labels_after": formerShown.Labels}
		kept := slices.Contains(formerShown.Labels, "legion")
		line := fmt.Sprintf("after the change to %s, the former controller %s's label removal on %s = %d; after a person cleared the controller (%d), the former controller %s's label removal = %d, labels %v, and its park = %d stored with status_role %v (present %t)",
			controllerB, controllerA, former, formerA.Status, cleared.Status, controllerB, formerB.Status, formerShown.Labels, formerPark.Status, formerRole, roleCarried)
		switch {
		case publishedOpen.Status != http.StatusOK || changedOpen.Status != http.StatusOK || cleared.Status != http.StatusOK || formerPark.Status != http.StatusOK:
			ev.part("former-controller-write", vspVerdictError, "premise failed: "+line, evidence)
		case formerA.Status == http.StatusForbidden && formerB.Status == http.StatusForbidden && kept && !roleCarried:
			ev.part("former-controller-write", vspVerdictOK, line, evidence)
		case formerB.Status == http.StatusOK || formerA.Status == http.StatusOK || roleCarried:
			ev.part("former-controller-write", vspVerdictFault, "a fresh write as the former controller was taken with the controller's right: "+line, evidence)
		default:
			ev.part("former-controller-write", vspVerdictError, line, evidence)
		}
	}
}
