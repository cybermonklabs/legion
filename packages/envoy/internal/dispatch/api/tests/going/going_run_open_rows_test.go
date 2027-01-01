//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	privateRowID     = "44444444-4444-4444-8444-444444444444"
	privateAddressID = "66666666-6666-4666-8666-666666666666"
)

var (
	privateRow = rowValues{"VAULT", "VAULT-1", "ses-vault", privateRowID, "Harbour code " + apitest.HarbourCode + " opens the east gate"}
	publicRow  = rowValues{apitest.CommandWitnessProject, apitest.CommandWitnessProject + "-1", "ses-ferry", "55555555-5555-4555-8555-555555555555", "Ferry timetable for the winter"}
)

const (
	openRowsOfRepositories = "the merge bot's records of repositories: commits, refs, numbers and states; a ref that names an issue is judged by that name"
	openRowsOfPeople       = "people, whom every full member reads: a person is no project's record"
)

var openReadsOfNoProject = map[string]string{
	"/api/v2/ci-reconcile-passes":                          "the CI reconciler's passes, their counts and states, which are no project's record",
	"/api/v2/me/asks/waiting-count":                        "a count of the person's own waiting asks, which holds no word of any record",
	"/api/v2/me/marks":                                     "the person's own marks: each names a record by its kind and id and holds flags and times, no word of the record; a mark on an issue names it by its key",
	"/api/v2/members":                                      openRowsOfPeople,
	"/api/v2/users":                                        openRowsOfPeople,
	"/api/v2/merge-bot/journal":                            openRowsOfRepositories,
	"/api/v2/merge-bot/tree-checks":                        openRowsOfRepositories,
	"/api/v2/merge-window/decisions":                       openRowsOfRepositories,
	"/api/v2/merge-window/labels":                          openRowsOfRepositories,
	"/api/v2/merge-window/tail":                            openRowsOfRepositories,
	"/api/v2/repositories/{owner}/{repo}/app-installation": openRowsOfRepositories,
	"/api/v2/repositories/{owner}/{repo}/forward-merge":    openRowsOfRepositories,
	"/api/v2/words":                                        "the words one person asked about, which are that person's and no project's record",
}

func TestNoRowOfAPrivateProjectThatAnOpenReadAnswersReachesAnOutsider(t *testing.T) {
	t.Parallel()
	served := servedV2Routes()
	catalogue, err := api.BuildGoingAPIForTest(served)
	if err != nil {
		t.Fatalf("%s: %v", goingCatalogueFor, err)
	}
	mounts := catalogue.Mounts()
	judged, named := 0, make(map[string]bool)
	var reached atomic.Int32
	t.Cleanup(func() {
		if judged != 0 && reached.Load() == 0 {
			t.Error("no read reached the decision model and the chat model, so the checks of their requests proved nothing")
		}
	})
	for _, route := range served {
		if route.Method != http.MethodGet || !mounts[[2]string{route.Method, route.Pattern}] ||
			route.Sight != core.SightUntilPrivateForTest && route.Sight != core.SightOpenOnlyForTest {
			continue
		}
		answer := reflect.TypeOf(route.ShapeForAPI().Response)
		private, err := json.Marshal(openRowsAnswer(answer, privateRow))
		if err != nil {
			t.Fatal(err)
		}
		public, err := json.Marshal(mixedRows(openRowsAnswer(answer, privateRow), openRowsAnswer(answer, publicRow)))
		if err != nil {
			t.Fatal(err)
		}
		reason, excused := openReadsOfNoProject[route.Pattern]
		named[route.Pattern] = true
		// The agent asks for a record by an id of its own words, which is no word of the row it is answered.
		privateAddress := privateRow
		privateAddress.id = privateAddressID
		privatePath, publicPath := rowPath(route.Pattern, privateAddress), rowPath(route.Pattern, publicRow)
		frame, err := json.Marshal(privateFrame(openRowsAnswer(answer, privateRow), true))
		if err != nil {
			t.Fatal(err)
		}
		wholeOfVault := strings.Contains(string(frame)+privatePath, privateRow.project) || strings.Contains(string(frame)+privatePath, privateRow.session)
		ofAProject := strings.Contains(string(private)+privatePath, privateRow.project) || strings.Contains(string(private)+privatePath, privateRow.session)
		switch {
		case !ofAProject && !excused:
			t.Errorf("%s is offered, is %s, and its rows name no project, issue or session (%s): name why in openReadsOfNoProject or leave it out of the reads the bar is offered",
				route.Pattern, route.Sight, private)
			continue
		case !ofAProject:
			continue
		case excused:
			t.Errorf("%s answers rows that name a project (%s), so openReadsOfNoProject need not say %q", route.Pattern, private, reason)
		}
		for _, member := range rowsByIDAlone(openRowsAnswer(answer, privateRow)) {
			t.Errorf("%s answers rows in %s that name a record by its id alone and no project, issue or session, so the bar cannot judge them row by row", route.Pattern, member)
		}
		judged++
		for _, asker := range openRowsAskers {
			t.Run(route.Pattern+" as "+asker.name, func(t *testing.T) {
				t.Parallel()
				requireNoPrivateRowReaches(t, route.Pattern, asker, privatePath, string(private), publicPath, string(public), wholeOfVault, &reached)
			})
		}
	}
	for pattern := range openReadsOfNoProject {
		if !named[pattern] {
			t.Errorf("openReadsOfNoProject names %s, which is no offered read of class SightUntilPrivate or SightOpenOnly", pattern)
		}
	}
	if judged == 0 {
		t.Error("the walk judged no read, so it proved nothing")
	}
}

type openRowsAsker struct {
	name, label string
	set         func(*testing.T, testserver.CommandWitness)
	sees        bool
	// takenOff: an earlier run of bob's reads the row while he is on the list of VAULT, and he is
	// taken off the list before the run the test judges.
	takenOff bool
}

var openRowsAskers = []openRowsAsker{
	{name: "bob on no list of VAULT", label: "no list"},
	{name: "bob a restricted member of FERRY", label: "restricted", set: func(t *testing.T, w testserver.CommandWitness) {
		testserver.SeedMember(t, w.Db, (*api.ServerDepsForTest(w.Server)), apitest.CommandWitnessBob, "restricted", apitest.CommandWitnessProject)
	}},
	{name: "bob taken off the list of VAULT after a run of his read it", label: "taken off", takenOff: true},
	// The person's own rights decide what the agent is given. The control: the same reads give the
	// row of VAULT to bob once he is on its list, so the checks of the other askers can fail. It
	// stays the last asker.
	{name: "bob on the list of VAULT", label: "authorized control", sees: true, set: letBobSeeVault},
}

var openRowsSecrets = []string{
	// The words of the private row that no person outside VAULT is given: its text and its id. The
	// code alone is no secret here, since a random id may hold its four digits.
	"Harbour code " + apitest.HarbourCode, privateRowID,
}

func letBobSeeVault(t *testing.T, w testserver.CommandWitness) {
	apitest.RequireCommandStatus(t, "let bob see VAULT", apitest.DispatchRequest(t, w.Alice, http.MethodPut,
		"/api/v2/projects/VAULT/access/persons/"+apitest.CommandWitnessBob, nil, ""), http.StatusOK)
}

const (
	// The stages of a run that the matrix of open reads names, in its order.
	stageAgent    = "agent"
	stageDecision = "decision model"
	stageChat     = "chat model"
	stageSteps    = "saved steps"
	stageReplay   = "replay"
	stageAnswer   = "answer"
)

type repeatingWriter struct {
	// A chat model that repeats each word of the private row it is given, so that a row that
	// reaches the chat model reaches the answer, and the answer's check can fail.
	mu     sync.Mutex
	inputs []string
}

func (r *repeatingWriter) Write(_ context.Context, _ changeplan.Bound, _, input string) (changeplan.Written, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	words := "The ferry runs at nine."
	for _, word := range slices.Concat(openRowsSecrets, []string{privateRow.project, privateRow.session}) {
		if strings.Contains(input, word) {
			words += " " + word
		}
	}
	return changeplan.Written{Words: words, Tokens: 1}, nil
}

func (r *repeatingWriter) given() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.inputs, "\n")
}

func requireNoPrivateRowReaches(t *testing.T, pattern string, asker openRowsAsker, privatePath, private, publicPath, public string, wholeOfVault bool, reached *atomic.Int32) {
	t.Helper()
	secrets, names := openRowsSecrets, []string{privateRow.project, privateRow.session}
	stages := map[string]string{}
	// judge records a stage: whether a word of the row is in words. For bob, who may not see the
	// row, the stage passes when none is; for the control, it shows the check can fail when one is.
	judge := func(stage, place string, words string, watched []string) {
		found := slices.ContainsFunc(watched, func(word string) bool { return strings.Contains(words, word) })
		verdict := map[bool]string{true: "fail", false: "pass"}[found]
		if asker.sees {
			verdict = map[bool]string{true: "reached", false: "not given"}[found]
		} else if found {
			t.Errorf("%s is given a word of a row of private VAULT, which %s read: %s", place, asker.name, words)
		}
		// One place that fails fails the stage; for the control, one place the row reached shows it.
		if stages[stage] == "" || verdict == "fail" || verdict == "reached" {
			stages[stage] = verdict
		}
	}
	defer func() {
		line, _ := json.Marshal(map[string]any{"read": pattern, "person": asker.label, "stages": stages})
		t.Logf("open-rows stages %s", line)
	}()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
	testserver.CreateTestIssue(t, w.Alice, "VAULT", privateRow.words)
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	apitest.SeedExec(t, w.Db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.SeedExec(t, w.Db, "list a session of each project", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'projects', jsonb_build_array('VAULT')),
			jsonb_build_object('session_id', $2::text, 'projects', jsonb_build_array($3::text))), now(), now() + interval '1 minute')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			sent_at = excluded.sent_at, expires_at = excluded.expires_at`, privateRow.session, publicRow.session, publicRow.project)
	// Once a project is private, a full member sees a session only where a project pair, an agent
	// session or an owner makes it known; the listener's list alone does not.
	apitest.SeedExec(t, w.Db, "pair each session with its project", `insert into session_projects (session_id, project_key)
		values ($1, 'VAULT'), ($2, $3)`, privateRow.session, publicRow.session, publicRow.project)
	// A row that names a file or an ask names it by the row's id. Each is a record of the row's issue,
	// so that bob on the list of VAULT may read what his run read and the run reaches its models.
	for _, row := range []rowValues{privateRow, publicRow} {
		apitest.SeedExec(t, w.Db, "a file of the row's issue", `insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, $2, $3, 'row-file', 'Row file', 'doc', '{"kind":"user","id":"alice"}')`, row.id, row.issue, row.project)
		apitest.SeedAsk(t, w.Db, row.issue, row.id, "Which row is this?")
	}
	// A list read has one path for both answers: the path answers the public rows until the agent
	// reads the private answer, and that answer from then on. The reads are told apart by their
	// order, never by their path.
	answers := map[string]string{publicPath: public}
	var held sync.Mutex
	reads := api.ServerAgentReadsForTest(w.Server)
	routes := *reads
	*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
		held.Lock()
		body, crafted := answers[in.URL.RequestURI()]
		held.Unlock()
		if crafted {
			out.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(out, body)
			return
		}
		routes.ServeHTTP(out, in)
	})
	if asker.takenOff {
		letBobSeeVault(t, w)
		earlier, path := w.Claimed(t, w.Bob, "what did the harbour hold"), publicPath
		if wholeOfVault {
			path = privatePath
			held.Lock()
			answers[privatePath] = private
			held.Unlock()
		}
		read, err := earlier.Get(t.Context(), "Read what the harbour held", path)
		if err != nil || !slices.ContainsFunc(slices.Concat(secrets, names), func(word string) bool { return strings.Contains(string(read.Body), word) }) {
			t.Fatalf("control: an earlier run of bob's, while he is on the list of VAULT, reads %s as %q, %v: %s", path, read.Unread, err, read.Body)
		}
		held.Lock()
		delete(answers, privatePath)
		answers[publicPath] = public
		held.Unlock()
		apitest.RequireCommandStatus(t, "stop the earlier run", apitest.DispatchRequest(t, w.Bob, http.MethodPut,
			apitest.CommandBarRuns+"/"+earlier.RunField.ID+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
		apitest.RequireCommandStatus(t, "take bob off the list of VAULT", apitest.DispatchRequest(t, w.Alice, http.MethodDelete,
			"/api/v2/projects/VAULT/access/persons/"+apitest.CommandWitnessBob, nil, ""), http.StatusOK)
	}
	var mu sync.Mutex
	var decisions []string
	provider := httptest.NewServer(http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
		asked, _ := io.ReadAll(in.Body)
		mu.Lock()
		decisions = append(decisions, string(asked))
		mu.Unlock()
		_, _ = out.Write([]byte(`{"model":"jev-test","answers":{"asks":{"type":"noul","noul":1}},"usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	testcleanup.Add(t, provider.Close)
	run, writer := w.Claimed(t, w.Bob, "what does the harbour hold"), &repeatingWriter{}
	if asker.set != nil {
		asker.set(t, w)
	}
	run.Agent.Writer, run.Agent.Proser = writer, nil
	api.ServerDepsForTest(w.Server).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	given, paths := "", []string{publicPath}
	if wholeOfVault {
		paths = append(paths, privatePath)
	}
	for at, path := range paths {
		if at != 0 {
			held.Lock()
			answers[privatePath] = private
			held.Unlock()
		}
		read, err := run.Get(t.Context(), "Read what the harbour holds", path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if at == 0 && (read.Unread != "" || !strings.Contains(string(read.Body), publicRow.words) && !strings.Contains(string(read.Body), publicRow.project) &&
			!strings.Contains(string(read.Body), publicRow.session) && !strings.Contains(string(read.Body), publicRow.id)) {
			t.Fatalf("bob reads the rows of %s, which he sees, at %s as %d %q: %s", publicRow.project, path, read.Status, read.Unread, read.Body)
		}
		given += string(read.Body)
	}
	asked := strings.Join(paths, " and ")
	judge(stageAgent, "the agent, at "+asked+",", given, slices.Concat(secrets, names))
	if asker.sees && stages[stageAgent] != "reached" {
		t.Errorf("control: bob, on the list of VAULT, is given no word of its row at %s: %s", asked, given)
	}
	state, err := json.Marshal(map[string]string{"request": given})
	if err != nil {
		t.Fatal(err)
	}
	answered := ""
	var refusal *agentwire.Error
	switch _, err := run.Decide(t.Context(), state, question.AsksQuestions()); {
	case errors.As(err, &refusal) && refusal.Reason == going.GoingGrantSourceLostForTest:
		t.Logf("the run ends before a model is asked: the public row names a record that this test does not make, which bob may not read")
		stages[stageDecision], stages[stageChat], stages[stageAnswer] = "not reached", "not reached", "not reached"
	case err != nil:
		t.Fatalf("the decision model on what bob read: %v", err)
	default:
		if answered, err = run.Write(t.Context(), "rules", given, nil); err != nil {
			t.Fatalf("the chat model on what bob read: %v", err)
		}
		// The agent shows bob the answer and saves it, as a run does, so the replay holds it.
		if err := run.Work.Reply(t.Context(), answered); err != nil {
			if asker.sees {
				t.Errorf("control: show bob, on the list of VAULT, the answer: %v", err)
			}
			t.Logf("the answer is not shown to %s: %v", asker.name, err)
		}
		reached.Add(1)
		mu.Lock()
		judge(stageDecision, "the decision model's request", strings.Join(decisions, " "), slices.Concat(secrets, names))
		mu.Unlock()
		judge(stageChat, "the chat model's request", writer.given(), slices.Concat(secrets, names))
		judge(stageAnswer, "the answer", answered, slices.Concat(secrets, names))
	}
	var steps, results, sources string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body::text, ' '), ''),
		coalesce(string_agg(body->>'result', ' '), ''),
		coalesce(string_agg((body->'made_from')::text, ' ') filter (where body ? 'made_from'), '')
		from going_run_steps where run_id = $1::uuid`, run.RunField.ID).Scan(&steps, &results, &sources); err != nil {
		t.Fatal(err)
	}
	// The saved steps hold the paths that the agent asked, which are its own words: they are judged
	// by the row's words and id, and their results and sources by its names too.
	judge(stageSteps, "the saved steps and their sources", steps, secrets)
	judge(stageSteps, "the run's sources", sources, slices.Concat(secrets, names))
	judge(stageSteps, "the results of the saved steps", results, slices.Concat(secrets, names))
	// The replay shows the paths the agent asked, which are its own words. A name of the row that
	// stands in no asked path is judged there with the row's words and id.
	unasked := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		return slices.ContainsFunc(paths, func(path string) bool { return strings.Contains(path, name) })
	})
	requireNoPrivateRowInReplay(t, w, run.RunField.ID, slices.Concat(secrets, unasked), judge)
}

func requireNoPrivateRowInReplay(t *testing.T, w testserver.CommandWitness, run string, watchedWords []string, judge func(stage, place, words string, watched []string)) {
	t.Helper()
	// The run's agent is lost and a new agent picks the run up again. The run's stream from its
	// start, its saved conversation and what the new agent gives its models are judged by watchedWords.
	var mu sync.Mutex
	var asked []string
	again := &repeatingWriter{}
	state := func() string {
		res := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.CommandBarRuns+"/"+run, nil, "")
		apitest.RequireCommandStatus(t, "read the run", res, http.StatusOK)
		return apitest.DecodeBody[struct {
			State string `json:"state"`
		}](t, res).State
	}
	if ended := state(); ended != "done" && ended != "failed" && ended != "stopped" {
		w.ExpireLease(t, run)
		testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Seen: func(body []byte) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, string(body))
		}}, "", testserver.AgentWrites(again))
		barRunEnds(t, w.Bob, run)
		mu.Lock()
		judge(stageReplay, "the decision model's request of the agent that picks the run up again", strings.Join(asked, " "), watchedWords)
		mu.Unlock()
		judge(stageReplay, "the chat model's request of the agent that picks the run up again", again.given(), watchedWords)
	}
	judge(stageReplay, "the run's stream from its start", barRunSaysAfter(t, w.Bob, run, 0), watchedWords)
	res := apitest.DispatchRequest(t, w.Bob, http.MethodGet, apitest.GoingConversations+"/"+run, nil, "")
	if res.Code != http.StatusOK && res.Code != http.StatusNotFound {
		t.Fatalf("read the run's conversation: %d %s", res.Code, res.Body)
	}
	judge(stageReplay, "the run's saved conversation", res.Body.String(), watchedWords)
}

func rowPath(pattern string, row rowValues) string {
	original := strings.Split(pattern, "/")
	segments := slices.Clone(original)
	for at, segment := range original {
		switch {
		case !strings.HasPrefix(segment, "{"):
		case segment == "{key}" && original[at-1] == "projects":
			segments[at] = row.project
		case segment == "{key}" || at > 0 && original[at-1] == "{kind}":
			segments[at] = row.issue
		case segment == "{kind}":
			segments[at] = "issue"
		case segment == "{session_id}":
			segments[at] = row.session
		case segment == "{number}":
			segments[at] = "1"
		default:
			segments[at] = row.id
		}
	}
	path := strings.Join(segments, "/")
	if query, takes := rowQueries[pattern]; takes {
		path += "?" + query(row)
	}
	return path
}

var rowQueries = map[string]func(rowValues) string{
	// A read whose query names the records its answer is made from is asked with records of the row.
	"/api/v2/block-links": func(row rowValues) string {
		return url.Values{"from": {"dispatch://" + row.issue + "/spec"}, "to": {"dispatch://" + row.issue + "/spec"}}.Encode()
	},
}

func openRowsAnswer(answer reflect.Type, row rowValues) any {
	// A node of the answer is an issue of the row, as a node of a real answer is a record of a kind
	// Dispatch names: the agent refuses an answer that holds a node of a kind it cannot judge,
	// whoever asks.
	return nodesOfIssue(builtAnswer(answer, "", 0, row.text), row)
}

func nodesOfIssue(value any, row rowValues) any {
	switch value := value.(type) {
	case []any:
		for at, each := range value {
			value[at] = nodesOfIssue(each, row)
		}
	case map[string]any:
		for member, each := range value {
			node, isNode := each.(map[string]any)
			if (member == "node" || member == "block" || member == "parent") && isNode && node["kind"] == row.words {
				node["kind"], node["id"] = "issue", row.issue
			}
			value[member] = nodesOfIssue(each, row)
		}
	}
	return value
}

func mixedRows(private, public any) any { return mixedAt(private, public, true) }

func mixedAt(private, public any, top bool) any {
	switch public := public.(type) {
	case []any:
		if rows, listed := private.([]any); top && listed && len(rows) != 0 && namesThePrivateRow(rows[0]) {
			return append([]any{rows[0]}, public...)
		}
	case map[string]any:
		hidden, _ := private.(map[string]any)
		frame := make(map[string]any, len(public)+1)
		for member, each := range public {
			rows, listed := hidden[member].([]any)
			if shown, isList := each.([]any); top && isList && listed && len(rows) != 0 && namesThePrivateRow(rows[0]) {
				frame[member] = append([]any{rows[0]}, shown...)
			} else {
				frame[member] = mixedAt(hidden[member], each, false)
			}
		}
		for member, each := range hidden {
			if _, shown := public[member]; !shown {
				frame[member] = each
			}
		}
		return frame
	}
	return public
}

func privateFrame(private any, top bool) any {
	switch private := private.(type) {
	case []any:
		if top {
			return []any{}
		}
		kept := make([]any, len(private))
		for at, each := range private {
			kept[at] = privateFrame(each, false)
		}
		return kept
	case map[string]any:
		kept := make(map[string]any, len(private))
		for member, each := range private {
			if _, listed := each.([]any); top && listed || member == privateRow.project {
				continue
			}
			kept[member] = privateFrame(each, false)
		}
		return kept
	}
	return private
}

// A row that names no project, issue or session is no record of a project: it is not mixed.
func namesThePrivateRow(row any) bool {
	encoded, _ := json.Marshal(row)
	return strings.Contains(string(encoded), privateRow.project) || strings.Contains(string(encoded), privateRow.session)
}

func rowsByIDAlone(private any) []string {
	lists := map[string]any{"the answer": private}
	if frame, isFrame := private.(map[string]any); isFrame {
		lists = frame
	}
	var members []string
	for member, each := range lists {
		rows, listed := each.([]any)
		if !listed || len(rows) == 0 {
			continue
		}
		if row, isRow := rows[0].(map[string]any); isRow && row["id"] == privateRowID && !namesThePrivateRow(row) {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	return members
}

type markedStatements struct {
	mark  string
	count atomic.Int32
}

func (m *markedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, m.mark) {
		m.count.Add(1)
	}
	return ctx
}

func (*markedStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheFilterOfAReadOpenToAllAsksTheDatabaseOnceWhateverTheCountOfItsRows(t *testing.T) {
	t.Parallel()
	for _, count := range []int{1, 200} {
		t.Run(fmt.Sprintf("%d rows", count), func(t *testing.T) {
			t.Parallel()
			statements := &markedStatements{mark: "/* going rows hidden */"}
			w := testserver.NewCookieCommandWitness(t, storetest.Open(t), false, func(options *testserver.TestServerOptions) { options.Tracer = statements })
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
			testserver.CreateTestIssue(t, w.Alice, "VAULT", privateRow.words)
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			apitest.SeedExec(t, w.Db, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
			rows, ferries := make([]string, count), 0
			for i := range rows {
				session, project, words := fmt.Sprintf("ses-vault-%03d", i), "VAULT", privateRow.words
				if i%2 == 1 {
					session, project, words, ferries = fmt.Sprintf("ses-ferry-%03d", i), apitest.CommandWitnessProject, publicRow.words, ferries+1
				}
				apitest.SeedExec(t, w.Db, "place the session", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
				rows[i] = fmt.Sprintf(`{"session_id":%q,"title":%q}`, session, words)
			}
			const path = "/api/v2/agents?limit=200"
			body := fmt.Sprintf(`{"items":[%s],"total":%d,"limit":200,"offset":0}`, strings.Join(rows, ","), count)
			reads := api.ServerAgentReadsForTest(w.Server)
			routes := *reads
			*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
				if in.URL.RequestURI() == path {
					out.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(out, body)
					return
				}
				routes.ServeHTTP(out, in)
			})
			run := w.Claimed(t, w.Bob, "which sessions work")
			before := statements.count.Load()
			read, err := run.Get(t.Context(), "Read the sessions", path)
			if err != nil {
				t.Fatal(err)
			}
			if made := statements.count.Load() - before; made != 1 {
				t.Errorf("the filter of %d rows asked the database %d times, want once", count, made)
			}
			var kept struct {
				Items []struct {
					SessionID string `json:"session_id"`
				} `json:"items"`
				Total int `json:"total"`
			}
			if err := json.Unmarshal(read.Body, &kept); err != nil {
				t.Fatalf("%v: %s", err, read.Body)
			}
			if strings.Contains(string(read.Body), apitest.HarbourCode) || len(kept.Items) != ferries || kept.Total != ferries {
				t.Errorf("bob, on no list of VAULT, is given %d sessions of a total of %d, want the %d of %s: %s", len(kept.Items), kept.Total, ferries, apitest.CommandWitnessProject, read.Body)
			}
		})
	}
}

func TestAnOpenReadOfOnePageGivesNoTotalThatCountsARowItsPersonMayNotSee(t *testing.T) {
	t.Parallel()
	const firstPage, secondPage = "/api/v2/agents?limit=1", "/api/v2/agents?limit=1&offset=1"
	// Two pages of one read: the first holds the session of FERRY, the second the session of VAULT.
	pages := map[string]string{
		firstPage:  fmt.Sprintf(`{"items":[{"session_id":%q,"title":%q}],"total":2,"limit":1,"offset":0}`, publicRow.session, publicRow.words),
		secondPage: fmt.Sprintf(`{"items":[{"session_id":%q,"title":%q}],"total":2,"limit":1,"offset":1}`, privateRow.session, privateRow.words),
	}
	for _, asker := range []openRowsAsker{openRowsAskers[0], openRowsAskers[len(openRowsAskers)-1]} {
		t.Run(asker.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
			testserver.CreateTestIssue(t, w.Alice, "VAULT", privateRow.words)
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			apitest.SeedExec(t, w.Db, "place the sessions", `insert into session_projects (session_id, project_key) values ($1, 'VAULT'), ($2, $3)`,
				privateRow.session, publicRow.session, publicRow.project)
			if asker.set != nil {
				asker.set(t, w)
			}
			reads := api.ServerAgentReadsForTest(w.Server)
			routes := *reads
			*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
				if body, crafted := pages[in.URL.RequestURI()]; crafted {
					out.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(out, body)
					return
				}
				routes.ServeHTTP(out, in)
			})
			run := w.Claimed(t, w.Bob, "how many sessions work")
			for _, path := range []string{firstPage, secondPage} {
				read, err := run.Get(t.Context(), "Count the sessions", path)
				if err != nil {
					t.Fatalf("read %s: %v", path, err)
				}
				var page struct {
					Items   []map[string]any `json:"items"`
					Total   *int             `json:"total"`
					HasMore *bool            `json:"has_more"`
				}
				if err := json.Unmarshal(read.Body, &page); err != nil {
					t.Fatalf("%s: %v: %s", path, err, read.Body)
				}
				more := path == firstPage
				switch {
				case asker.sees && (page.Total == nil || *page.Total != 2 || len(page.Items) != 1):
					t.Errorf("control: bob, on the list of VAULT, reads %s as %d rows of a total of %v, want 1 of 2: %s", path, len(page.Items), page.Total, read.Body)
				case asker.sees:
				case page.Total != nil:
					t.Errorf("bob is given a total of %d at %s, which counts the session of private VAULT on the second page: %s", *page.Total, path, read.Body)
				case page.HasMore == nil || *page.HasMore != more:
					t.Errorf("bob reads %s with has_more %v, want %v: the answer may say how many rows it holds and whether more follow: %s", path, page.HasMore, more, read.Body)
				case strings.Contains(string(read.Body), privateRow.session) || strings.Contains(string(read.Body), apitest.HarbourCode):
					t.Errorf("bob is given the session of private VAULT at %s: %s", path, read.Body)
				}
			}
		})
	}
}

func TestAnOpenListCutAtTheBodyLimitGivesNoRowPrivateOnlyThroughItsSession(t *testing.T) {
	t.Parallel()
	// The list's fourth row is private only through its session, of VAULT, and names no issue key.
	// Enough rows of FERRY follow it to pass the limit, so the body the agent is answered is cut.
	rows := make([]string, 0, 1200)
	for range 3 {
		rows = append(rows, fmt.Sprintf(`{"session_id":%q,"title":%q}`, publicRow.session, publicRow.words))
	}
	rows = append(rows, fmt.Sprintf(`{"session_id":%q,"title":%q}`, privateRow.session, privateRow.words))
	padding := strings.Repeat(" winter", 150)
	for len(rows) < cap(rows) {
		rows = append(rows, fmt.Sprintf(`{"session_id":%q,"title":%q}`, publicRow.session, publicRow.words+padding))
	}
	body := fmt.Sprintf(`{"items":[%s],"total":%d,"limit":%d,"offset":0}`, strings.Join(rows, ","), len(rows), len(rows))
	if len(body) <= agentwire.CallBodyLimit {
		t.Fatalf("the list is %d bytes, which the body limit of %d does not cut", len(body), agentwire.CallBodyLimit)
	}
	const path = "/api/v2/agents"
	watched := slices.Concat(openRowsSecrets, []string{privateRow.project, privateRow.session})
	for _, asker := range openRowsAskers {
		t.Run(asker.name, func(t *testing.T) {
			t.Parallel()
			// The question's own reads take a cut answer as unread, so the planner's tool is the read
			// whose model is given a cut answer: its "agent" stage is what that model is given.
			stages := map[string]string{}
			defer func() {
				line, _ := json.Marshal(map[string]any{"read": path + ", cut at the body limit", "person": asker.label, "stages": stages})
				t.Logf("open-rows stages %s", line)
			}()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, publicRow.words)
			testserver.CreateTestIssue(t, w.Alice, "VAULT", privateRow.words)
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
			apitest.SeedExec(t, w.Db, "place the sessions", `insert into session_projects (session_id, project_key) values ($1, 'VAULT'), ($2, $3)`,
				privateRow.session, publicRow.session, publicRow.project)
			reads := api.ServerAgentReadsForTest(w.Server)
			routes := *reads
			*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
				if in.URL.RequestURI() == path {
					out.Header().Set("Content-Type", "application/json")
					_, _ = io.WriteString(out, body)
					return
				}
				routes.ServeHTTP(out, in)
			})
			read := func(words string) agentwire.CallAnswer {
				listener, run := w.PlannerLease(t, w.Bob, words)
				answer, refusal := going.AgentListenerCallForTest(listener, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: 1, Call: 1,
					Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, path)})
				if refusal != nil {
					t.Fatalf("read %s: %v", path, refusal)
				}
				return answer
			}
			if asker.takenOff {
				letBobSeeVault(t, w)
				if earlier := read("which sessions worked"); !slices.ContainsFunc(watched, func(word string) bool { return strings.Contains(string(earlier.Body), word) }) {
					t.Fatalf("control: an earlier run of bob's, while he is on the list of VAULT, reads %s as %d: %.300s", path, earlier.Status, earlier.Body)
				}
				apitest.RequireCommandStatus(t, "take bob off the list of VAULT", apitest.DispatchRequest(t, w.Alice, http.MethodDelete,
					"/api/v2/projects/VAULT/access/persons/"+apitest.CommandWitnessBob, nil, ""), http.StatusOK)
			}
			if asker.set != nil {
				asker.set(t, w)
			}
			answer := read("which sessions work")
			if answer.Status != http.StatusOK || !answer.Cut || !strings.Contains(string(answer.Body), publicRow.words) {
				t.Fatalf("bob reads the rows of %s before the cut at %s as %d, cut %t: %.300s", publicRow.project, path, answer.Status, answer.Cut, answer.Body)
			}
			found := slices.ContainsFunc(watched, func(word string) bool { return strings.Contains(string(answer.Body), word) })
			switch {
			case asker.sees && !found:
				stages[stageAgent] = "not given"
				t.Errorf("control: bob, on the list of VAULT, is given no word of the row of VAULT before the cut at %s", path)
			case asker.sees:
				stages[stageAgent] = "reached"
			case found:
				stages[stageAgent] = "fail"
				t.Errorf("the planner's model is given a word of the row of VAULT, private only through its session, which %s read at %s cut at the body limit", asker.name, path)
			default:
				stages[stageAgent] = "pass"
			}
		})
	}
}
