//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	"/api/v2/credential-requests":                          "the deployment's pending credential requests, which are no project's record",
	"/api/v2/me/asks/waiting-count":                        "a count of the person's own waiting asks, which holds no word of any record",
	"/api/v2/me/marks":                                     "the person's own marks: each names a record by its kind and id and holds flags and times, no word of the record; a mark on an issue names it by its key",
	"/api/v2/members":                                      openRowsOfPeople,
	"/api/v2/users":                                        openRowsOfPeople,
	"/api/v2/merge-bot/journal":                            openRowsOfRepositories,
	"/api/v2/merge-bot/tree-checks":                        openRowsOfRepositories,
	"/api/v2/merge-window/decisions":                       openRowsOfRepositories,
	"/api/v2/merge-window/labels":                          openRowsOfRepositories,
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
		private, err := json.Marshal(builtAnswer(answer, "", 0, privateRow.text))
		if err != nil {
			t.Fatal(err)
		}
		public, err := json.Marshal(mixedRows(builtAnswer(answer, "", 0, privateRow.text), builtAnswer(answer, "", 0, publicRow.text)))
		if err != nil {
			t.Fatal(err)
		}
		reason, excused := openReadsOfNoProject[route.Pattern]
		named[route.Pattern] = true
		// The agent asks for a record by an id of its own words, which is no word of the row it is answered.
		privateAddress := privateRow
		privateAddress.id = privateAddressID
		privatePath, publicPath := rowPath(route.Pattern, privateAddress)+"&row=private", rowPath(route.Pattern, publicRow)+"&row=public"
		frame, err := json.Marshal(privateFrame(builtAnswer(answer, "", 0, privateRow.text), true))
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
		for _, member := range rowsByIDAlone(builtAnswer(answer, "", 0, privateRow.text)) {
			t.Errorf("%s answers rows in %s that name a record by its id alone and no project, issue or session, so the bar cannot judge them row by row", route.Pattern, member)
		}
		judged++
		t.Run(route.Pattern, func(t *testing.T) {
			t.Parallel()
			requireNoPrivateRowReaches(t, privatePath, string(private), publicPath, string(public), wholeOfVault, &reached)
		})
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

func requireNoPrivateRowReaches(t *testing.T, privatePath, private, publicPath, public string, wholeOfVault bool, reached *atomic.Int32) {
	t.Helper()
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
	answers := map[string]string{privatePath: private, publicPath: public}
	reads := api.ServerAgentReadsForTest(w.Server)
	routes := *reads
	*reads = http.HandlerFunc(func(out http.ResponseWriter, in *http.Request) {
		if body, crafted := answers[in.URL.RequestURI()]; crafted {
			out.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(out, body)
			return
		}
		routes.ServeHTTP(out, in)
	})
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
	run, writer := w.Claimed(t, w.Bob, "what does the harbour hold"), &apitest.RecordedWriter{Answer: "The ferry runs at nine."}
	run.Agent.Writer, run.Agent.Proser = writer, nil
	api.ServerDepsForTest(w.Server).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}})
	given, paths := "", []string{publicPath}
	if wholeOfVault {
		paths = append(paths, privatePath)
	}
	for _, path := range paths {
		read, err := run.Get(t.Context(), "Read what the harbour holds", path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		if path == publicPath && (read.Unread != "" || !strings.Contains(string(read.Body), publicRow.words) && !strings.Contains(string(read.Body), publicRow.project) &&
			!strings.Contains(string(read.Body), publicRow.session) && !strings.Contains(string(read.Body), publicRow.id)) {
			t.Fatalf("bob reads the rows of %s, which he sees, at %s as %d %q: %s", publicRow.project, path, read.Status, read.Unread, read.Body)
		}
		given += string(read.Body)
	}
	state, err := json.Marshal(map[string]string{"request": given})
	if err != nil {
		t.Fatal(err)
	}
	answered := ""
	var refusal *agentwire.Error
	switch _, err := run.Decide(t.Context(), state, question.AsksQuestions()); {
	case errors.As(err, &refusal) && refusal.Reason == core.GoingGrantSourceLostForTest:
		t.Logf("the run ends before a model is asked: the public row names a record that this test does not make, which bob may not read")
	case err != nil:
		t.Fatalf("the decision model on what bob read: %v", err)
	default:
		if answered, err = run.Write(t.Context(), "rules", given, nil); err != nil {
			t.Fatalf("the chat model on what bob read: %v", err)
		}
		reached.Add(1)
	}
	var steps, sources string
	if err := w.Db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body::text, ' '), ''),
		coalesce(string_agg((body->'made_from')::text, ' ') filter (where body ? 'made_from'), '')
		from going_run_steps where run_id = $1::uuid`, run.RunField.ID).Scan(&steps, &sources); err != nil {
		t.Fatal(err)
	}
	asked := strings.Join(paths, " and ")
	for _, name := range []string{privateRow.project, privateRow.session} {
		if strings.Contains(sources, name) {
			t.Errorf("the run's sources name %s of private VAULT, which bob, on no list, read at %s: %s", name, asked, sources)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for name, words := range map[string]string{"the agent": given, "the decision model's request": strings.Join(decisions, " "),
		"the chat model's request": writer.Since(0), "the saved steps and their sources": steps, "the answer": answered} {
		for _, secret := range []string{apitest.HarbourCode, privateRowID} {
			if strings.Contains(words, secret) {
				t.Errorf("%s is given %s of a row of private VAULT, which bob, on no list, read at %s: %s", name, secret, asked, words)
			}
		}
	}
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
	return strings.Join(segments, "/") + "?limit=50"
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
