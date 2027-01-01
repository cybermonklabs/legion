//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func openChildOfAHiddenParent(t *testing.T) (rig *testserver.BrokerTokenRig, parent, child string) {
	t.Helper()
	rig = testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	parent = testserver.SeedProject(t, rig, repeatsHidden, "Hidden").Issue
	testserver.SeedProject(t, rig, repeatsOpen, "Open")
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+parent, "verification.md", apitest.TwoChecks)
	child = apitest.CreatedIssue(t, "a child of the hidden issue", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": repeatsOpen, "title": "An open child", "parent": parent, "force": true}, apitest.BrokerTestPerson)).Key
	return rig, parent, child
}

func requireWithheld(t *testing.T, sender repeatSender, path string, body map[string]any, key string, status int) {
	t.Helper()
	if again := sender.send(t, path, body, key); again.Code != status || !strings.Contains(again.Body.String(), contracts.IdempotencyAnswerNotKept) || strings.Contains(again.Body.String(), repeatsHidden) {
		t.Errorf("%s: %s repeats: %d %s, want %d %s without the parent", path, sender.name, again.Code, again.Body.String(), status, contracts.IdempotencyAnswerNotKept)
	}
}

func TestAKeptResultOfAHiddenCheckIsNotRepeated(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	member := agentOfThePerson(t, rig, "an agent whose token lists both projects", repeatsHidden, repeatsOpen)
	other := agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		path, key := version+"/issues/"+child+"/results", uuid.NewString()
		first := member.send(t, path, result, key)
		requireWritten(t, "a result of the parent's check", first, http.StatusCreated)
		if !strings.Contains(first.Body.String(), parent) {
			t.Fatalf("the result names no check of the parent: %s", first.Body.String())
		}
		if again := member.send(t, path, result, key); !isKeptAnswer(again, http.StatusCreated) || again.Body.String() != first.Body.String() {
			t.Errorf("%s repeats: %d %s, want the first answer %s", member.name, again.Code, again.Body.String(), first.Body.String())
		}
		requireWithheld(t, other, path, result, key, http.StatusCreated)
	}
}

func TestAKeptCarryOrDryRunOfAHiddenCheckIsNotRepeated(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	apitest.WriteHeadOf(t, rig.Database, apitest.MarksOwnRepo, 70, parent, apitest.PrEventOf("opened", apitest.FormerA, 0))
	apitest.WriteHeadOf(t, rig.Database, apitest.MarksOwnRepo, 70, parent, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	requireWritten(t, "the pass to carry", person.send(t, "/api/v2/issues/"+child+"/results", apitest.ResultBody("k1", "pass", apitest.FormerA, nil), uuid.NewString()),
		http.StatusCreated)
	result := apitest.ResultBody("k1", "pass", apitest.FormerA, nil)
	carry := map[string]any{"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "Nothing that the check reads changed."}
	type write struct {
		path, key string
		body      map[string]any
		status    int
		first     string
	}
	var writes []write
	for _, version := range []string{"/api/v1", "/api/v2"} {
		of := version + "/issues/" + child
		writes = append(writes,
			write{path: of + "/results/dry-run", body: result, status: http.StatusOK},
			write{path: of + "/result-carries/dry-run", body: carry, status: http.StatusOK},
			write{path: of + "/result-carries", body: carry, status: http.StatusCreated})
	}
	keeps := func(sender repeatSender, write write) {
		t.Helper()
		if again := sender.send(t, write.path, write.body, write.key); !isKeptAnswer(again, write.status) || again.Body.String() != write.first {
			t.Errorf("%s: %s repeats: %d %s, want the first answer %s", write.path, sender.name, again.Code, again.Body.String(), write.first)
		}
	}
	for at := range writes {
		write := &writes[at]
		write.key = uuid.NewString()
		first := person.send(t, write.path, write.body, write.key)
		requireWritten(t, write.path, first, write.status)
		write.first = first.Body.String()
		keeps(other, *write)
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	unlisted := agentOfThePerson(t, rig, "an agent whose token lists nothing")
	for _, write := range writes {
		keeps(person, write)
		for _, agent := range []repeatSender{other, unlisted} {
			requireWithheld(t, agent, write.path, write.body, write.key, write.status)
			if again := agent.send(t, write.path, write.body, write.key); write.status == http.StatusOK && !strings.Contains(again.Body.String(), "the request wrote nothing") {
				t.Errorf("%s: %s repeats a dry run: %s, want to read that it wrote nothing", write.path, agent.name, again.Body.String())
			}
		}
	}
	apitest.SeedExec(t, rig.Database, "the person leaves HIDDEN", `with gone as (delete from project_access where project_key = $1)
		update projects set owner = 'stranger@example.com' where key = $1`, repeatsHidden)
	limited := agentHolding(t, rig, "a token limited to the project that its person left", func(says *ciphertoken.Introspection) {
		says.ProjectScope, says.Projects = cipheroauth.ProjectScopeNamed, []string{repeatsHidden}
	})
	for _, write := range writes {
		requireWithheld(t, limited, write.path, write.body, write.key, write.status)
		requireWithheld(t, person, write.path, write.body, write.key, write.status)
	}
}

func TestAKeptRefusalOfAResultNamesNoHiddenParent(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+child, "verification.md", apitest.TwoChecks)
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	result := apitest.ResultBody("k1", "pass", apitest.HeadCommit, nil)
	carry := map[string]any{"check": "k1", "commit": apitest.HeadCommit, "carried_from": strings.Repeat("2", 40), "reason": "Nothing that the check reads changed."}
	writes := []struct {
		path string
		body map[string]any
		key  string
	}{
		{"/api/v1/issues/" + child + "/results", result, uuid.NewString()},
		{"/api/v2/issues/" + child + "/results", result, uuid.NewString()},
		{"/api/v2/issues/" + child + "/results/dry-run", result, uuid.NewString()},
		{"/api/v2/issues/" + child + "/result-carries", carry, uuid.NewString()},
		{"/api/v2/issues/" + child + "/result-carries/dry-run", carry, uuid.NewString()},
	}
	var kept []string
	for _, write := range writes {
		refused := person.send(t, write.path, write.body, write.key)
		kept = append(kept, refused.Body.String())
		requireWritten(t, "a result of a check that both issues have", refused, http.StatusConflict)
		if body := refused.Body.String(); !strings.Contains(body, "CHECK_AMBIGUOUS") || !strings.Contains(body, parent) {
			t.Fatalf("%s: %s, want CHECK_AMBIGUOUS with the parent", write.path, body)
		}
		if again := other.send(t, write.path, write.body, write.key); !isKeptAnswer(again, http.StatusConflict) || again.Body.String() != refused.Body.String() {
			t.Errorf("%s: while every project is public, the repeat answers %d %s, want the kept refusal %s", write.path, again.Code, again.Body.String(), refused.Body.String())
		}
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	for at, write := range writes {
		if again := person.send(t, write.path, write.body, write.key); !isKeptAnswer(again, http.StatusConflict) || again.Body.String() != kept[at] {
			t.Errorf("%s: the person, who sees the parent, repeats: %d %s, want the kept refusal %s", write.path, again.Code, again.Body.String(), kept[at])
		}
		requireWithheld(t, other, write.path, write.body, write.key, http.StatusConflict)
	}
}

func TestAKeptRefusalOfAResultTellsNoCheckOfAHiddenParent(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	person, other := personAtSignIn(rig.Handler), agentOfThePerson(t, rig, "an agent with a token for another project", repeatsOpen)
	var document string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'verification.md'`, parent).Scan(&document); err != nil {
		t.Fatal(err)
	}
	testserver.AwaitSettled(t, rig.Database, document)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	ofParent := func(block string, pin int) string {
		reference, ok := text.FormatBlockRef(text.Ref{Kind: "block", IssueKey: parent, ID: "verification-md", Block: block, Pin: pin})
		if !ok {
			t.Fatalf("no reference names %s of %s", block, parent)
		}
		return reference
	}
	carry := map[string]any{"check": "k1", "commit": apitest.HeadCommit, "carried_from": strings.Repeat("2", 40), "reason": "Nothing that the check reads changed."}
	for _, refusal := range []struct {
		name, path string
		body       map[string]any
		code       string
	}{
		{"a screenshot that isn't there, on v1", "/api/v1/issues/" + child + "/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
			map[string]any{"screenshots": []string{"dispatch://" + child + "/artifact/no-such-image"}}), "RESULT_INPUT"},
		{"a pass without its control", "/api/v2/issues/" + child + "/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
			map[string]any{"negative_control": ""}), "NEGATIVE_CONTROL_REQUIRED"},
		{"its dry run", "/api/v2/issues/" + child + "/results/dry-run", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
			map[string]any{"negative_control": ""}), "NEGATIVE_CONTROL_REQUIRED"},
		{"a carry from an unknown head", "/api/v2/issues/" + child + "/result-carries", carry, "CARRY_SOURCE_NOT_IN_PULL_REQUEST"},
		{"a version that the parent's document doesn't have", "/api/v2/issues/" + child + "/results",
			apitest.ResultBody(ofParent("k1", 99), "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK"},
		{"a check that nobody has", "/api/v2/issues/" + child + "/results", apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			key := uuid.NewString()
			refused := person.send(t, refusal.path, refusal.body, key)
			if code, _ := testserver.RefusalOf(t, refused); refused.Code < http.StatusBadRequest || code != refusal.code {
				t.Fatalf("%d %s, want %s", refused.Code, refused.Body.String(), refusal.code)
			}
			if again := person.send(t, refusal.path, refusal.body, key); !isKeptAnswer(again, refused.Code) || again.Body.String() != refused.Body.String() {
				t.Errorf("the person, who sees the parent, repeats: %d %s, want the kept refusal %s", again.Code, again.Body.String(), refused.Body.String())
			}
			requireWithheld(t, other, refusal.path, refusal.body, key, refused.Code)
		})
	}

	path, body, key := "/api/v1/issues/"+child+"/results", apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil), uuid.NewString()
	person.send(t, path, body, key)
	apitest.SeedExec(t, rig.Database, "the issue was gone when the result was sent", `update request_keys
		set status = 404, response = convert_to('{"code":"NOT_FOUND","error":"issue not found"}', 'UTF8') where idempotency_key = $1`, key)
	if again := other.send(t, path, body, key); !isKeptAnswer(again, http.StatusNotFound) || !strings.Contains(again.Body.String(), "issue not found") {
		t.Errorf("%s repeats a kept 404: %d %s, want its words", other.name, again.Code, again.Body.String())
	}
}

// One agent, with a new key for each name, asks about things that it may not see. Each has to answer as one that isn't
// there does: the first answers alike, and the repeats alike.
func TestARepeatedResultTellsItsSenderNothingThatIsHidden(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	own := apitest.CreatedIssue(t, "an open issue with checks of its own", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": repeatsOpen, "title": "An issue with checks of its own", "force": true}, apitest.BrokerTestPerson)).Key
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+own, "verification.md", apitest.TwoChecks)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	agent := agentOfThePerson(t, rig, "an agent with a token for the open project", repeatsOpen)

	type answers struct{ first, again string }
	ask := func(path string, body map[string]any, name, code string) answers {
		t.Helper()
		key := uuid.NewString()
		first, again := agent.send(t, path, body, key), agent.send(t, path, body, key)
		told, _ := testserver.RefusalOf(t, first)
		if code == "" && first.Code != http.StatusNotFound || code != "" && told != code {
			t.Fatalf("%s about %s: %d %s, want the code %q or else a 404", path, name, first.Code, first.Body.String(), code)
		}
		if first.Code != again.Code || code != "" && !strings.Contains(again.Body.String(), contracts.IdempotencyAnswerNotKept) {
			t.Errorf("%s about %s repeats: %d %s, want %d and %s for all but a 404", path, name, again.Code, again.Body.String(), first.Code, contracts.IdempotencyAnswerNotKept)
		}
		but := strings.NewReplacer(key, "the key", name, "the name")
		return answers{but.Replace(first.Body.String()), but.Replace(again.Body.String())}
	}
	requireAlike := func(what string, hidden, missing answers) {
		t.Helper()
		if hidden != missing {
			t.Errorf("%s: the hidden one answers\n%s\nthen\n%s\nand the one that isn't there\n%s\nthen\n%s", what, hidden.first, hidden.again, missing.first, missing.again)
		}
	}

	result := func(check string) map[string]any { return apitest.ResultBody(check, "pass", apitest.HeadCommit, nil) }
	carry := func(check string) map[string]any {
		return map[string]any{"check": check, "commit": apitest.HeadCommit, "carried_from": strings.Repeat("2", 40), "reason": "Nothing that the check reads changed."}
	}
	for _, write := range []struct {
		path string
		body func(check string) map[string]any
	}{
		{"/api/v1/issues/%s/results", result},
		{"/api/v2/issues/%s/results", result},
		{"/api/v2/issues/%s/results/dry-run", result},
		{"/api/v2/issues/%s/result-carries", carry},
		{"/api/v2/issues/%s/result-carries/dry-run", carry},
	} {
		of := func(issue string) string { return fmt.Sprintf(write.path, issue) }
		requireAlike(of("a child")+", a check of the hidden parent",
			ask(of(child), write.body("k1"), "k1", "UNKNOWN_CHECK"), ask(of(child), write.body("k9"), "k9", "UNKNOWN_CHECK"))
		requireAlike(of("a hidden issue"),
			ask(of(parent), write.body("k1"), parent, ""), ask(of("NOWHERE-1"), write.body("k1"), "NOWHERE-1", ""))
	}

	quoted := func() (told []answers) {
		for _, name := range []string{"GUESS", "GUESS-1"} {
			for _, version := range []string{"v1", "v2"} {
				told = append(told, ask("/api/"+version+"/issues/"+own+"/results", apitest.ResultBody("k1", "pass", apitest.HeadCommit,
					map[string]any{"screenshots": []string{name}}), name, "RESULT_INPUT"))
			}
		}
		return told
	}
	nowhere := quoted()
	requireWritten(t, "the project GUESS", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "GUESS", "name": "Guess"}), http.StatusCreated)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "GUESS")
	empty := quoted()
	guessed := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": "GUESS", "title": "The first one", "force": true})
	requireWritten(t, "the issue GUESS-1", guessed, http.StatusCreated)
	if !strings.Contains(guessed.Body.String(), `"GUESS-1"`) {
		t.Fatalf("the first issue of GUESS is %s", guessed.Body.String())
	}
	for at, hidden := range quoted() {
		requireAlike("a name of a hidden project without that issue", empty[at], nowhere[at])
		requireAlike("a name of a hidden project with that issue", hidden, nowhere[at])
	}
}

func TestAKeptPlanNamesNoHiddenIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := testserver.TourSteps()
	at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == "PUT /api/v2/issues/{key}/plans/{id}" })
	if at < 0 {
		t.Fatal("the tour writes no plan")
	}
	route := tour.StepRoute(t, steps[at])
	tour, request := steps[at].SetupMethod(t, tour)
	hidden := tour.Issue(t).Key
	const later, firstTask, noNeeds = `{"later_member":true,`, `"tasks":[{`, `"needs":null`
	plants := []struct {
		name, in, with, left string
		key, held, want      string
	}{
		{name: "a child issue", in: firstTask, with: firstTask + `"child_issue":"` + hidden + `",`, left: firstTask},
		{name: "a need", in: noNeeds, with: `"needs":["own","` + hidden + `#a"],"qualified_needs":[{"reference":"` + hidden + `#a","issue":"` + hidden + `","task":"a"}]`,
			left: `"needs":["own"]`},
	}
	for at := range plants {
		plant := &plants[at]
		plant.key = uuid.NewString()
		first := tour.Send(t, route, request, plant.key)
		requireWritten(t, "a plan", first, http.StatusOK)
		whole := later + first.Body.String()[1:]
		if !strings.Contains(whole, plant.in) {
			t.Fatalf("the plan has no place for %s: %s", plant.name, whole)
		}
		plant.held, plant.want = strings.Replace(whole, plant.in, plant.with, 1), strings.Replace(whole, plant.in, plant.left, 1)
		apitest.SeedExec(t, tour.Database, "the kept plan holds "+plant.name+" of another project",
			`update request_keys set response = convert_to($2, 'UTF8') where idempotency_key = $1`, plant.key, plant.held)
		if again := tour.Send(t, route, request, plant.key); !isKeptAnswer(again, http.StatusOK) || again.Body.String() != plant.held {
			t.Fatalf("while every project is public, the repeat answers %d %s, want the kept plan with %s, %s", again.Code, again.Body.String(), plant.name, plant.held)
		}
	}
	hideProjectOf(t, tour.Database, hidden)
	for _, plant := range plants {
		if again := tour.Send(t, route, request, plant.key); !isKeptAnswer(again, http.StatusOK) || again.Body.String() != plant.want {
			t.Errorf("the repeat answers %d %q, want the kept plan without %s of %s and with every other byte, %q", again.Code, again.Body.String(), plant.name, hidden, plant.want)
		}
	}
}

func finalizedOn(t *testing.T, tour *testserver.RouteTour, issue string) string {
	t.Helper()
	tx, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	event, err := api.ServerDepsForTest(tour.Served).Events.Append(t.Context(), tx, core.OwnerEventForTest(core.IssueOwnerForTest(issue),
		"pull_request.finalized", model.Actor{Kind: "system", ID: "fixture-delivery"}, model.PullRequestFinalizedEventPayload{
			Repository: apitest.ProtectedDeliveryRepo, Number: 1, Head: apitest.DeliveryHeadSHA(1), Base: "main",
			Merge: strings.Repeat("d", 40), State: "merged", Protected: true,
		}))
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return strconv.FormatInt(event.ID, 10)
}

func dependencyEvidence(t *testing.T, plan []byte) (evidence [][]string) {
	t.Helper()
	var read struct {
		Tasks []struct {
			DependencyInputs []struct {
				Evidence string `json:"evidence"`
			} `json:"dependency_inputs"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(plan, &read); err != nil {
		t.Fatalf("read the dependency inputs of a plan: %v\n%s", err, plan)
	}
	for _, task := range read.Tasks {
		named := []string{}
		for _, input := range task.DependencyInputs {
			named = append(named, input.Evidence)
		}
		evidence = append(evidence, named)
	}
	return evidence
}

// TestAKeptPlanHoldsNoInputThatAHiddenIssueDelivered keeps a plan whose task holds an input of its own issue, with
// the evidence that a merge of another project's issue delivered it, as a pull request that lands in another issue's
// does, and stores the plan with that input too. The task workflow's read leaves out such an input for a reader who
// doesn't see that other issue, and so must the repeat.
func TestAKeptPlanHoldsNoInputThatAHiddenIssueDelivered(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	steps := testserver.TourSteps()
	at := slices.IndexFunc(steps, func(step testserver.TourStep) bool { return step.NameMethod() == "PUT /api/v2/issues/{key}/plans/{id}" })
	if at < 0 {
		t.Fatal("the tour writes no plan")
	}
	route := tour.StepRoute(t, steps[at])
	tour, request := steps[at].SetupMethod(t, tour)
	hidden, key := tour.Issue(t).Key, uuid.NewString()
	first := tour.Send(t, route, request, key)
	requireWritten(t, "a plan", first, http.StatusOK)
	whole, evidence := first.Body.String(), finalizedOn(t, tour, hidden)
	input := fmt.Sprintf(`{"issue":%q,"repository":%q,"revision":%q,"evidence":%q}`,
		request.Path["key"], apitest.ProtectedDeliveryRepo, strings.Repeat("d", 40), evidence)
	held := strings.Replace(whole, `"tasks":[{`, `"tasks":[{"dependency_inputs":[`+input+`],`, 1)
	apitest.SeedExec(t, tour.Database, "the kept plan holds an input that the other project's merge delivered",
		`update request_keys set response = convert_to($2, 'UTF8') where idempotency_key = $1`, key, held)
	stored, err := tour.Database.Pool.Exec(t.Context(), `update workflow_nodes
		set attributes = jsonb_set(attributes, '{tasks,0,dependency_inputs}', jsonb_build_array($2::jsonb))
		where kind = 'plan' and id = $1`, request.Path["id"], input)
	if err != nil || stored.RowsAffected() != 1 {
		t.Fatalf("store the plan with the input: %v, %d rows", err, stored.RowsAffected())
	}
	workflow := func() [][]string {
		read := apitest.DispatchRequest(t, tour.Handler, http.MethodGet, "/api/v2/issues/"+request.Path["key"]+"/workflow", nil, "alice")
		var answer struct {
			Plan json.RawMessage `json:"plan"`
		}
		if err := json.Unmarshal(read.Body.Bytes(), &answer); err != nil || read.Code != http.StatusOK || answer.Plan == nil {
			t.Fatalf("read the issue's workflow: %d %s (%v)", read.Code, read.Body.String(), err)
		}
		return dependencyEvidence(t, answer.Plan)
	}
	if read := workflow(); len(read) == 0 || !slices.Equal(read[0], []string{evidence}) {
		t.Fatalf("while every project is public, the workflow read holds the inputs %q, want the input %s in the first task", read, input)
	}
	if again := tour.Send(t, route, request, key); !isKeptAnswer(again, http.StatusOK) || !strings.Contains(again.Body.String(), `"evidence":"`+evidence+`"`) {
		t.Fatalf("while every project is public, the repeat answers %d %s, want the kept plan with the input %s", again.Code, again.Body.String(), input)
	}
	hideProjectOf(t, tour.Database, hidden)
	again, read := tour.Send(t, route, request, key), workflow()
	if !isKeptAnswer(again, http.StatusOK) {
		t.Fatalf("the repeat answers %d %s, want the kept plan", again.Code, again.Body.String())
	}
	if got := dependencyEvidence(t, again.Body.Bytes()); !slices.EqualFunc(got, read, slices.Equal[[]string]) {
		t.Errorf("the repeat's tasks hold inputs of the evidence %q, want the workflow read's %q", got, read)
	}
	if again.Body.String() != whole {
		t.Errorf("the repeat answers %q, want the kept plan without the input whose evidence %s recorded, %q", again.Body.String(), hidden, whole)
	}
}

// A write that is repeated under its Idempotency-Key at the other address of its entry gets the first
// answer, less the parent that its caller no longer sees.
func TestARepeatAtTheOtherAddressLeavesOutWhatItsCallerNoLongerSees(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	entry := testserver.ServedRow(t, rig.Served, http.MethodPatch, "/issues/{key}")
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/made-up-issues/{key}", Versions: core.OnlyV2ForAPI,
		Query: entry.Query, Body: entry.Body, Shape: entry.Shape, NoSession: entry.NoSession, Refusals: entry.Refusals,
		Cases: core.Cases{"issue": {Entry: entry}},
	})
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	changing := func(projects ...string) func(address, key string, body map[string]any) *httptest.ResponseRecorder {
		caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
		says := apitest.PersonScopedTokenAnswer(caller.Jkt)
		says.Session, says.Projects = "ses-"+uuid.NewString(), projects
		rig.Broker.Says(token, says)
		return func(address, key string, body map[string]any) *httptest.ResponseRecorder {
			request := caller.Presenting(t, http.MethodPatch, address, token, body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return rig.Serve(request)
		}
	}
	member, other := changing(repeatsHidden, repeatsOpen), changing(repeatsOpen)
	addresses := []string{"/api/v2/issues/" + child, "/api/v2/made-up-issues/" + child}
	for _, address := range addresses {
		key, body := uuid.NewString(), map[string]any{"title": "Title " + address}
		first := member(address, key, body)
		requireWritten(t, address, first, http.StatusOK)
		if !strings.Contains(first.Body.String(), parent) {
			t.Fatalf("%s answered %s, want the parent", address, first.Body.String())
		}
		for _, again := range addresses {
			if kept := member(again, key, body); !isKeptAnswer(kept, http.StatusOK) || kept.Body.String() != first.Body.String() {
				t.Errorf("a repeat of %s at %s: %d %s, want the first answer %s", address, again, kept.Code, kept.Body.String(), first.Body.String())
			}
			kept := other(again, key, body)
			if !isKeptAnswer(kept, http.StatusOK) || strings.Contains(kept.Body.String(), parent) || !strings.Contains(kept.Body.String(), `"parent":null`) {
				t.Errorf("an agent with a token for another project repeats %s at %s: %d %s, want the answer without the parent", address, again, kept.Code, kept.Body.String())
			}
		}
	}
}
