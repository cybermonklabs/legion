//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func withoutTriggers(t *testing.T, database *store.Store, write func(tx pgx.Tx) error) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		return write(tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func emptySourceKeys(t *testing.T, database *store.Store, table, id string) {
	t.Helper()
	columns := slices.Clone(store.RowSecurityClasses.KeyColumns(table))
	if store.RowSecurityClasses[table].Writer {
		columns = append(columns, "writer_project", "writer_person", "writer_recorded", "writer_decides", "writer_project_known", "writer_origin", "recipient_project")
	}
	withoutTriggers(t, database, func(tx pgx.Tx) error {
		emptied, err := tx.Exec(t.Context(), `update `+table+` set `+strings.Join(columns, " = null, ")+` = null where id::text = $1`, id)
		if err == nil && emptied.RowsAffected() != 1 {
			err = fmt.Errorf("emptied the keys of %d rows of %s, want one", emptied.RowsAffected(), table)
		}
		return err
	})
}

func requireSourceProject(t *testing.T, database *store.Store, table, id, want string) {
	t.Helper()
	var project *string
	if err := database.Pool.QueryRow(t.Context(), `select `+store.RowSecurityClasses[table].KeyColumn()+` from `+table+` where id::text = $1`, id).Scan(&project); err != nil || core.Deref(project) != want {
		t.Fatalf("the source in %s stores the project %q, %v; want %q", table, core.Deref(project), err, want)
	}
}

func addBeforeKeys(p *core.GoingCopyProtection, source displaymodel.SearchProtection) {
	if core.Deref(source.Project) != "" {
		p.Projects = append(p.Projects, *source.Project)
	} else if source.Owner != nil {
		core.GoingCopyProtectionAddPartiesForTest(p, source.Parties)
	}
	p.Projects = append(p.Projects, source.TargetProjectKeys...)
	if source.TargetOwnerRequired {
		core.GoingCopyProtectionAddPartiesForTest(p, source.TargetParties)
	}
}

type sourceRunner struct {
	rig      *testserver.PrivateProjectRig
	client   agentwire.Client
	requests *store.Store
}

func newSourceRunner(t *testing.T, rig *testserver.PrivateProjectRig) *sourceRunner {
	t.Helper()
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob@example.com", "full", "")
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	return &sourceRunner{rig: rig, client: agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}, requests: storetest.Request(t, rig.Database)}
}

type sourceRun struct {
	*sourceRunner
	id, token string
}

func (r *sourceRunner) start(t *testing.T) sourceRun {
	t.Helper()
	return r.claim(t, r.create(t))
}

func (r *sourceRunner) create(t *testing.T) string {
	t.Helper()
	created := r.rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: "Describe the launch"}, "", ""), "bob@example.com"))
	apitest.RequireTaken(t, "create the run", created, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, created).ID
}

func (r *sourceRunner) claim(t *testing.T, id string) sourceRun {
	t.Helper()
	claim, err := r.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "source-keys"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("claim = %+v, %v; want %s", claim.Run, err, id)
	}
	return sourceRun{sourceRunner: r, id: id, token: claim.Run.LeaseToken}
}

func replyFrame(t *testing.T, words string) agentwire.Frame {
	t.Helper()
	data, err := json.Marshal(map[string]string{"text": words})
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.Frame{Name: core.GoingReplyFrameForTest, Data: data}
}

func (r sourceRun) reply(t *testing.T, words string) error {
	t.Helper()
	_, err := r.client.Step(t.Context(), agentwire.StepRequest{Run: r.id, LeaseToken: r.token, Step: 1, Kind: agentwire.StepModel,
		Body: json.RawMessage(`{}`), Frames: []agentwire.Frame{replyFrame(t, words)}})
	return err
}

func (r sourceRun) write(t *testing.T, words string) {
	t.Helper()
	if _, err := r.client.Frames(t.Context(), agentwire.FramesRequest{Run: r.id, LeaseToken: r.token, Frames: []agentwire.Frame{replyFrame(t, words)}}); err != nil {
		t.Fatalf("write the copied words: %v", err)
	}
}

func (r sourceRun) read(t *testing.T, tool, arguments string) string {
	t.Helper()
	answer, err := r.client.Call(t.Context(), agentwire.CallRequest{Run: r.id, LeaseToken: r.token, Kind: agentwire.KindRoute, Tool: tool, Arguments: json.RawMessage(arguments)})
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("read %s %s = %d %s, %v", tool, arguments, answer.Status, answer.Body, err)
	}
	result, err := json.Marshal(map[string]string{"result": string(answer.Body)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Step(t.Context(), agentwire.StepRequest{Run: r.id, LeaseToken: r.token, Step: 1, Kind: agentwire.StepTool, Body: result}); err != nil {
		t.Fatalf("save the answer of %s: %v", tool, err)
	}
	return string(answer.Body)
}

func (r sourceRun) end(t *testing.T) {
	t.Helper()
	if err := r.client.End(t.Context(), agentwire.EndRequest{Run: r.id, LeaseToken: r.token, State: agentwire.StateDone}); err != nil {
		t.Fatalf("end the run: %v", err)
	}
}

func (r sourceRun) copied(t *testing.T) []string {
	t.Helper()
	var projects []string
	if err := r.rig.Database.Pool.QueryRow(t.Context(), `select coalesce(copied_project_keys, '{}') from going_runs where id = $1::uuid`, r.id).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	return projects
}

func (r *sourceRunner) get(t *testing.T, id string) *httptest.ResponseRecorder {
	t.Helper()
	return r.rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, apitest.CommandBarRuns+"/"+id, nil, "", ""), "bob@example.com"))
}

func (r sourceRun) requireRead(t *testing.T, what string, readable bool) {
	t.Helper()
	run, missing := r.get(t, r.id), r.get(t, apitest.MissingResult)
	var stored int
	if err := r.requests.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob@example.com", Sees: []string{apitest.BrokerTestProject}, Open: true}),
		`select (select count(*) from going_run_steps where run_id = $1::uuid) + (select count(*) from going_run_events where run_id = $1::uuid)`, r.id).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if readable {
		if run.Code != http.StatusOK || stored == 0 {
			t.Errorf("%s: bob reads the run as %d with %d stored rows, want 200 and its rows", what, run.Code, stored)
		}
		return
	}
	if missing.Code != http.StatusNotFound || run.Code != missing.Code || run.Body.String() != missing.Body.String() || stored != 0 {
		t.Errorf("%s: bob reads the run as %d %s with %d stored rows; a missing run answers %d %s", what, run.Code, run.Body, stored, missing.Code, missing.Body)
	}
}

type keptRun struct {
	what     string
	run      sourceRun
	readable bool
}

func requireRunsOncePrivate(t *testing.T, rig *testserver.PrivateProjectRig, runs []keptRun) {
	t.Helper()
	rig.MakePrivate(t)
	for _, kept := range runs {
		kept.run.requireRead(t, kept.what, kept.readable)
	}
}

// TestARunKeepsTheProjectOfASourceFromBeforeTheKeys: the key fill has not started. A reply that links a source copies
// it through the worker's step; no reply links a direct message or a file of a conversation, so those take the function
// that every collector uses.
func TestARunKeepsTheProjectOfASourceFromBeforeTheKeys(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Files: filestest.NewMemory()})
	runner := newSourceRunner(t, rig)
	issue := rig.Issue(t, apitest.PrivateTestProject, "The launch", nil)
	upload := apitest.MultipartRequest(t, rig.Handler, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "launch.md"}, "launch.md", "text/markdown", []byte("The launch window.\n"), "alice")
	apitest.RequireTaken(t, "upload the document", upload, http.StatusCreated)
	document := apitest.DecodeBody[core.ArtifactUploadResponse](t, upload).Artifact
	question := rig.OpenAsk(t, issue)
	comment := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "The launch comment."}, "alice").ID
	message := testserver.CreatedID(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "The launch message."}, "alice"))
	const direct, file, version = "9e000000-0000-4000-8000-000000000001", "9e000000-0000-4000-8000-000000000002", "9e000000-0000-4000-8000-000000000003"
	const writer = `{"kind":"session","id":"ses-launch","project":"` + apitest.PrivateTestProject + `"}`
	apitest.SeedExec(t, rig.Database, "a direct message", `insert into messages (id, target, author, body) values ($1, 'session:ses-reader', $2, 'The direct launch message.')`, direct, writer)
	apitest.SeedExec(t, rig.Database, "a file of a conversation", `insert into artifacts (id, session_id, slug, name, kind, created_by, ref_key)
		values ($1, 'ses-launch', 'launch', 'launch.txt', 'file', $2, 'agent/ses-launch/launch')`, file, writer)
	apitest.SeedExec(t, rig.Database, "the file's version", `insert into artifact_versions (id, artifact_id, number, authors) values ($1, $2, 1, jsonb_build_array($3::jsonb))`, version, file, writer)

	var runs []keptRun
	ctx := store.WithSystemWork(t.Context())
	pool := rig.Served.Deps.Store.Pool
	for _, source := range []struct{ name, table, id, link string }{
		{"a question", "asks", question, "dispatch://" + issue + "/ask/" + question},
		{"a document", "artifacts", document.ID, "dispatch://" + issue + "/artifact/" + document.Slug},
		{"a comment", "comments", comment, "dispatch://" + issue + "/comment/" + comment},
		{"a message on an issue", "messages", message, "dispatch://" + issue + "/message/" + message},
		{"a direct message", "messages", direct, ""},
		{"a file of a conversation", "artifacts", file, ""},
	} {
		empty := func() {
			emptySourceKeys(t, rig.Database, source.table, source.id)
			if source.id == file {
				emptySourceKeys(t, rig.Database, "artifact_versions", version)
			}
			requireSourceProject(t, rig.Database, source.table, source.id, "")
		}
		unknown := store.SourceOf(source.table, source.id, displaymodel.SearchProtection{})
		words := "The run read " + source.name + "."

		empty()
		control := runner.start(t)
		var before core.GoingCopyProtection
		addBeforeKeys(&before, unknown)
		if err := core.KeepGoingCopyProtection(ctx, pool, core.KeepGoingRunProtectionForTest, control.id, before); err != nil {
			t.Fatal(err)
		}
		control.write(t, words)
		control.end(t)
		runs = append(runs, keptRun{"control: " + source.name, control, true})

		empty()
		run := runner.start(t)
		if source.link != "" {
			if err := run.reply(t, "It is all described [plainly here]("+source.link+")."); err != nil {
				t.Fatalf("reply with a link to %s: %v", source.name, err)
			}
		} else {
			var protection core.GoingCopyProtection
			protection.Add(unknown)
			filled, err := rig.Served.FillGoingSources(ctx, &protection)
			if err != nil {
				t.Fatalf("fill %s: %v", source.name, err)
			}
			if err := core.KeepGoingCopyProtection(filled, pool, core.KeepGoingRunProtectionForTest, run.id, protection); err != nil {
				t.Fatalf("keep a copy of %s: %v", source.name, err)
			}
			run.write(t, words)
		}
		if got := run.copied(t); !slices.Equal(got, []string{apitest.PrivateTestProject}) {
			t.Errorf("the run that copied %s names the projects %v, want the source's own", source.name, got)
		}
		// A question takes its project from its issue, so a copy of it fills no keys.
		if source.table != "asks" {
			requireSourceProject(t, rig.Database, source.table, source.id, apitest.PrivateTestProject)
		}
		run.end(t)
		runs = append(runs, keptRun{source.name, run, false})
	}
	requireRunsOncePrivate(t, rig, runs)
}

// TestARunKeepsTheProjectThatAnOldWriterNotedElsewhere: the key fill is paused, and the message itself notes no project.
// The control stores the keys of such a message without its writer's session, and then a run copies it.
func TestARunKeepsTheProjectThatAnOldWriterNotedElsewhere(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	runner := newSourceRunner(t, rig)
	apitest.SeedExec(t, rig.Database, "the pause of the key fill", `update key_fill_control set paused = true`)
	const copied, alone = "9e000000-0000-4000-8000-000000000011", "9e000000-0000-4000-8000-000000000012"
	withoutTriggers(t, rig.Database, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at)
			select n, 'issue.updated', jsonb_build_object('kind', 'session', 'id', 'ses-old') || noted, '{}', false, '2020-01-01'::timestamptz + n * interval '1 second'
			from (values (1, '{}'::jsonb), (2, jsonb_build_object('project', $1::text))) entry (n, noted)`, apitest.PrivateTestProject)
		return err
	})
	for _, id := range []string{copied, alone} {
		withoutTriggers(t, rig.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `insert into messages (id, target, author, body)
				values ($1, 'session:ses-reader', '{"kind":"session","id":"ses-old"}', 'The direct launch message.')`, id)
			return err
		})
	}
	ctx := store.WithSystemWork(t.Context())
	keep := func(run sourceRun, source displaymodel.SearchProtection) {
		t.Helper()
		var protection core.GoingCopyProtection
		protection.Add(source)
		filled, err := rig.Served.FillGoingSources(ctx, &protection)
		if err != nil {
			t.Fatalf("fill the message: %v", err)
		}
		if err := core.KeepGoingCopyProtection(filled, rig.Served.Deps.Store.Pool, core.KeepGoingRunProtectionForTest, run.id, protection); err != nil {
			t.Fatalf("keep a copy of the message: %v", err)
		}
	}

	apitest.SeedExec(t, rig.Database, "the keys of the message alone", `update messages set body = body where id = $1`, alone)
	requireSourceProject(t, rig.Database, "messages", alone, "")
	control := runner.start(t)
	owner := "session:ses-old"
	keep(control, store.SourceOf("messages", alone, displaymodel.SearchProtection{Owner: &owner, TargetProjectKeys: []string{}}))
	if got := control.copied(t); len(got) != 0 {
		t.Errorf("control: the run names the projects %v, want none", got)
	}
	control.end(t)

	run := runner.start(t)
	keep(run, store.SourceOf("messages", copied, displaymodel.SearchProtection{}))
	run.write(t, "The run read an old message.")
	if got := run.copied(t); !slices.Equal(got, []string{apitest.PrivateTestProject}) {
		t.Errorf("the run that copied the message names the projects %v, want the one that its writer noted", got)
	}
	requireSourceProject(t, rig.Database, "messages", copied, apitest.PrivateTestProject)
	run.end(t)
	requireRunsOncePrivate(t, rig, []keptRun{{"a message of an old writer", run, false}})
}

// TestAnEarlierRunKeepsTheProjectsOfWhatItReadsNow: a server that noted no sources stored the run, whose row has no keys.
// A server that notes them goes on with it.
func TestAnEarlierRunKeepsTheProjectsOfWhatItReadsNow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	runner := newSourceRunner(t, rig)
	type earlier struct {
		what, project string
		run           sourceRun
	}
	var runs []earlier
	for _, read := range []struct{ what, project string }{
		{"an earlier run that reads an issue of the project", apitest.PrivateTestProject},
		{"control: an earlier run that reads an issue of another project", apitest.BrokerTestProject},
	} {
		issue := rig.Issue(t, read.project, "The launch", nil)
		id := runner.create(t)
		emptySourceKeys(t, rig.Database, "going_runs", id)
		withoutTriggers(t, rig.Database, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `update going_runs set shape = $2 where id = $1::uuid`, id, store.GoingRunShapeWithSources-1)
			return err
		})
		run := runner.claim(t, id)
		run.read(t, agentwire.ReadProgress, `{"issue":"`+issue+`"}`)
		if got := run.copied(t); !slices.Equal(got, []string{read.project}) {
			t.Errorf("%s names the projects %v, want %s", read.what, got, read.project)
		}
		run.end(t)
		if answer := runner.get(t, id); answer.Code != http.StatusOK {
			t.Errorf("%s answers its person %d %s while every project is public, want 200", read.what, answer.Code, answer.Body)
		}
		runs = append(runs, earlier{read.what, read.project, run})
	}
	rig.MakePrivate(t)
	missing := runner.get(t, apitest.MissingResult)
	for _, kept := range runs {
		answer := runner.get(t, kept.run.id)
		if kept.project == apitest.PrivateTestProject {
			if missing.Code != http.StatusNotFound || answer.Code != missing.Code || answer.Body.String() != missing.Body.String() {
				t.Errorf("%s answers its person %d %s; a missing run answers %d %s", kept.what, answer.Code, answer.Body, missing.Code, missing.Body)
			}
		} else if answer.Code != http.StatusOK {
			t.Errorf("%s answers its person %d %s, want 200", kept.what, answer.Code, answer.Body)
		}
	}
}

// TestACopyOfASourceThatCannotBeFilledIsForReadersOfEveryProject: a transaction holds the source, so nobody can tell its
// project. While nothing is hidden the run keeps the copy, and is marked for good. Once something is hidden, it keeps none.
func TestACopyOfASourceThatCannotBeFilledIsForReadersOfEveryProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	runner := newSourceRunner(t, rig)
	issue := rig.Issue(t, apitest.PrivateTestProject, "The launch", nil)
	comment := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "The launch comment."}, "alice").ID
	words := "It is all described [plainly here](dispatch://" + issue + "/comment/" + comment + ")."
	holdSource := func() (release func()) {
		t.Helper()
		emptySourceKeys(t, rig.Database, "comments", comment)
		holder, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(t.Context(), `select from comments where id = $1 for update`, comment); err != nil {
			t.Fatal(err)
		}
		return func() {
			t.Helper()
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	requireCopied := func(what string, run sourceRun, want ...string) {
		t.Helper()
		if got := run.copied(t); !slices.Equal(got, want) {
			t.Errorf("%s names the projects %v, want %v", what, got, want)
		}
	}

	release := holdSource()
	marked := runner.start(t)
	if err := marked.reply(t, words); err != nil {
		t.Fatalf("reply with a link to the held comment: %v", err)
	}
	requireCopied("the run that copied the held comment", marked, store.EveryProjectTarget)
	marked.end(t)
	release()
	filled := runner.start(t)
	if err := filled.reply(t, words); err != nil {
		t.Fatalf("reply with a link to the comment after its holder ended: %v", err)
	}
	requireCopied("control: the run that copied the comment afterwards", filled, apitest.PrivateTestProject)
	filled.end(t)
	requireCopied("the first run, whose source has its keys by now,", marked, store.EveryProjectTarget)
	requireRunsOncePrivate(t, rig, []keptRun{{"a run marked for every project", marked, false}, {"a run of the private project", filled, false}})

	release = holdSource()
	refused := runner.start(t)
	keep := func() error {
		t.Helper()
		var protection core.GoingCopyProtection
		protection.Add(store.SourceOf("comments", comment, displaymodel.SearchProtection{}))
		ctx, err := rig.Served.FillGoingSources(store.WithSystemWork(t.Context()), &protection)
		if err != nil {
			t.Fatalf("fill the held comment: %v", err)
		}
		return core.KeepGoingCopyProtection(ctx, rig.Served.Deps.Store.Pool, core.KeepGoingRunProtectionForTest, refused.id, protection)
	}
	if err := keep(); err == nil || !strings.Contains(err.Error(), "try again") {
		t.Errorf("a copy of the held comment while a project is private = %v, want a refusal that says to try again", err)
	}
	requireCopied("the run whose copy was refused", refused)
	release()
	if err := keep(); err != nil {
		t.Fatalf("the same copy after the holder ended: %v", err)
	}
	requireCopied("the run whose second try was kept", refused, apitest.PrivateTestProject)
}

// TestOnlyASearchWhoseHitsARunCopiesFillsThem holds the short card's search to the owner rules of its own route.
func TestOnlyASearchWhoseHitsARunCopiesFillsThem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob@example.com", "full", "")
	issue := rig.Issue(t, apitest.PrivateTestProject, "The launch", nil)
	comment := apitest.CreateThreadComment(t, rig.Handler, issue, map[string]any{"body": "The astrolabium calibration comment."}, "alice").ID
	emptySourceKeys(t, rig.Database, "comments", comment)
	plain := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/search?q=astrolabium+calibration", nil, "", ""), "bob@example.com"))
	apitest.RequireTaken(t, "search without a run", plain, http.StatusOK)
	if !strings.Contains(plain.Body.String(), comment) {
		t.Fatalf("the plain search did not find the comment: %s", plain.Body)
	}
	requireSourceProject(t, rig.Database, "comments", comment, "")

	const asking = "/api/v2/going-requests"
	rules := slices.Clone(api.EveryRouteOwnerRulesForTest)
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Method == http.MethodPost && route.Pattern == asking {
			rules = append(rules, route.OwnerRules...)
		}
	}
	system := store.WithSystemWork(t.Context())
	question, err := api.ServerRecordGoingRequestForTest(rig.Served, system, model.Actor{Kind: "user", ID: "bob@example.com"}, apitest.BrokerTestProject, "Explain the calibration")
	if err != nil {
		t.Fatal(err)
	}
	caller := model.BrowserActor("bob@example.com")
	answering := store.WithOwnerRules(rig.Served.RequestContext(core.WithRequestViewer(t.Context(), caller)), "POST "+asking, rules)
	origin := searchorigin.ForAnswerRun(httptest.NewRequest(http.MethodPost, asking, nil))
	found, err := api.ServerGoingSearchForRequestForTest(rig.Served, origin, "", question.Author, caller, question.ID)(answering, "astrolabium calibration")
	if err != nil || !slices.ContainsFunc(found.Hits, func(hit going.Hit) bool { return hit.Kind == "comment" && hit.ID == comment }) {
		t.Fatalf("the card's search = %+v, %v; want the comment", found.Hits, err)
	}
	requireSourceProject(t, rig.Database, "comments", comment, apitest.PrivateTestProject)
	if !slices.ContainsFunc(found.Hits, func(hit going.Hit) bool { return hit.Kind == "issue" }) {
		if found, err = api.ServerGoingSearchForRequestForTest(rig.Served, origin, "", question.Author, caller, question.ID)(answering, "launch"); err != nil ||
			!slices.ContainsFunc(found.Hits, func(hit going.Hit) bool { return hit.Kind == "issue" && hit.ID == issue }) {
			t.Fatalf("the card's search for the issue = %+v, %v; want the issue", found.Hits, err)
		}
	}
	var copied []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select copied_project_keys from going_requests where id = $1::uuid`, question.ID).Scan(&copied); err != nil || !slices.Equal(copied, []string{apitest.PrivateTestProject}) {
		t.Errorf("the card that found the comment and its issue names the projects %v, %v; want the private one alone", copied, err)
	}
	if _, err := api.AppendGoingEventForTest(system, rig.Database.Pool, question.ID, going.Text(found.Hits[0].Snippet)); err != nil {
		t.Fatal(err)
	}
	if _, err := api.EndGoingRunForTest(system, rig.Database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	stream := func(id string) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, asking+"/"+id+"/stream", nil, "", ""), "bob@example.com"))
	}
	apitest.RequireTaken(t, "read the card before the project is private", stream(question.ID), http.StatusOK)
	rig.MakePrivate(t)
	if hidden, missing := stream(question.ID), stream(apitest.MissingResult); hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("the card answers %d %s once its hit is private; a missing card answers %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}

// TestAPlanKeepsTheProjectOfAQuestionFromBeforeTheKeys: the question's row has no keys, and its issue tells the project.
func TestAPlanKeepsTheProjectOfAQuestionFromBeforeTheKeys(t *testing.T) {
	t.Parallel()
	for _, control := range []bool{false, true} {
		t.Run(map[bool]string{false: "the question is protected", true: "control: the question needs no protection"}[control], func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
			runner := newSourceRunner(t, rig)
			shown := rig.Issue(t, apitest.BrokerTestProject, "The public target", nil)
			question := rig.OpenAsk(t, rig.Issue(t, apitest.PrivateTestProject, "The launch", nil))
			emptySourceKeys(t, rig.Database, "asks", question)
			run := runner.start(t)
			ctx := store.WithSystemWork(t.Context())
			proposal := agentwire.PlanProposal{Summary: "Rename the public target", Changes: []agentwire.PlanChange{apitest.E4Rename(t, shown, "The proposed title")}}
			if err := core.ServerWithGoingSourcesForTest(rig.Served.Server, ctx, func(ctx context.Context) error {
				return goingrun.WithLeasedPlan(ctx, rig.Database.Pool, run.id, run.token, func(tx pgx.Tx) (int, error) {
					held, err := goingrun.Read(ctx, tx, run.id, "bob@example.com")
					if err != nil {
						return 0, err
					}
					backend, err := rig.Served.GoingPlanBackend(ctx, tx, model.BrowserActor("bob@example.com"))
					if err != nil {
						return 0, err
					}
					if _, err := core.PlanBackendAskForTest(backend, ctx, question); err != nil {
						return 0, err
					}
					if control {
						*core.PlanBackendProtectionForTest(backend) = core.GoingCopyProtection{}
						addBeforeKeys(core.PlanBackendProtectionForTest(backend), displaymodel.SearchProtection{})
					}
					plan, _, err := goingplan.KeepPlan(ctx, tx, run.id, "bob@example.com", 1, proposal, func() (goingplan.Plan, error) {
						return goingplan.Build(ctx, held, proposal, backend)
					})
					if err != nil {
						return 0, err
					}
					return plan.Number, core.KeepGoingPlanProtectionForTest(ctx, tx, run.id, plan.Number, *core.PlanBackendProtectionForTest(backend))
				}, func(pgx.Tx) error { return nil })
			}); err != nil {
				t.Fatal(err)
			}
			rig.MakePrivate(t)
			want := http.StatusNotFound
			if control {
				want = http.StatusOK
			}
			apitest.RequireTaken(t, "read the plan once its question is private",
				rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, apitest.CommandBarRuns+"/"+run.id+"/plan", nil, "", ""), "bob@example.com")), want)
		})
	}
}

type replacedRoster struct{ sessions atomic.Value }

func (l *replacedRoster) serve(t *testing.T) string {
	t.Helper()
	l.sessions.Store(`[]`)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(l.sessions.Load().(string)))
	}))
	testcleanup.Add(t, envoy.Close)
	return envoy.URL
}

// TestARostersTitlesAreCopiedOnlyWithTheirProtection: a session from before the release has no row until the fill
// reads its events. One that wrote nothing gets no row at all, so the run names it by its id alone.
func TestARostersTitlesAreCopiedOnlyWithTheirProtection(t *testing.T) {
	t.Parallel()
	roster := &replacedRoster{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: roster.serve(t)})
	runner := newSourceRunner(t, rig)
	claimed := rig.Issue(t, apitest.BrokerTestProject, "A public claim", nil)
	withoutTriggers(t, rig.Database, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at)
			select 900000 + n, 'session.updated', jsonb_build_object('kind', 'session', 'id', id, 'project', $1::text, 'origin', jsonb_build_object('session_title', title)),
				'{}', false, '2026-01-01' from (values (1, 'ses-listed', 'The listed launch'), (2, 'ses-gone', 'The departed launch')) old (n, id, title)`, apitest.PrivateTestProject); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `insert into session_titles (session_id, title, titled_at) values ('ses-gone', 'The departed launch', '2026-01-01')`)
		return err
	})
	var runs []keptRun
	for _, session := range []struct {
		what, listed, claim, shows, omits string
		private                           bool
	}{
		{"a listed session without a row", `[{"session_id":"ses-listed","title":"The listed launch","last_seen":100}]`, "", "The listed launch", "The departed launch", true},
		{"a session without a row or an event", `[{"session_id":"ses-silent","title":"The silent launch","last_seen":100}]`, "", "ses-silent", "The silent launch", false},
		{"the stored title of a departed session", `[]`, "ses-gone", "The departed launch", "The listed launch", true},
	} {
		roster.sessions.Store(session.listed)
		testserver.ExpireStoredRoster(t, rig.Served)
		if session.claim != "" {
			apitest.SeedExec(t, rig.Database, "the departed session's claim", `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, claimed, session.claim)
		}
		run := runner.start(t)
		if body := run.read(t, agentwire.ReadRoster, `{}`); !strings.Contains(body, session.shows) || strings.Contains(body, session.omits) {
			t.Errorf("%s: the roster holds %s, want %q without %q", session.what, body, session.shows, session.omits)
		}
		if got := run.copied(t); slices.Contains(got, apitest.PrivateTestProject) != session.private {
			t.Errorf("%s: the run names the projects %v, want %s among them: %t", session.what, got, apitest.PrivateTestProject, session.private)
		}
		run.end(t)
		runs = append(runs, keptRun{session.what, run, !session.private})
	}
	requireRunsOncePrivate(t, rig, runs)
}

// TestARunKeepsNoProjectOfASessionThatItsRosterLeftOut: the roster shows a run at most 50 sessions, and lists more. The
// control reads a roster that shows the same session, and keeps its project.
func TestARunKeepsNoProjectOfASessionThatItsRosterLeftOut(t *testing.T) {
	t.Parallel()
	const leftOut = "zz-past-the-cut"
	roster := &replacedRoster{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: roster.serve(t)})
	runner := newSourceRunner(t, rig)
	apitest.SeedExec(t, rig.Database, "the sessions", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
		select 'ses-' || lpad(n::text, 2, '0'), $1::text, true, array[$1::text] from generate_series(1, 50) n
		union all select $3::text, $2::text, true, array[$2::text]`, apitest.BrokerTestProject, apitest.PrivateTestProject, leftOut)
	last := `{"session_id":"` + leftOut + `","title":"The hidden launch","last_seen":300}`
	rows := []string{last}
	for n := range 50 {
		rows = append(rows, fmt.Sprintf(`{"session_id":"ses-%02d","title":"An open launch","last_seen":200}`, n+1))
	}
	read := func(run sourceRun) string {
		t.Helper()
		answer, err := run.client.Call(t.Context(), agentwire.CallRequest{Run: run.id, LeaseToken: run.token, Kind: agentwire.KindRoute, Tool: agentwire.ReadRoster})
		if err != nil || answer.Status != http.StatusOK {
			t.Fatalf("read the roster = %d %s, %v", answer.Status, answer.Body, err)
		}
		return string(answer.Body)
	}
	var runs []keptRun
	for _, listed := range []struct {
		what, sessions string
		shown          bool
	}{
		{"control: a roster that shows the session", "[" + last + "]", true},
		{"a roster that leaves the session out", "[" + strings.Join(rows, ",") + "]", false},
	} {
		roster.sessions.Store(listed.sessions)
		testserver.ExpireStoredRoster(t, rig.Served)
		run := runner.start(t)
		if body := read(run); strings.Contains(body, leftOut) != listed.shown {
			t.Fatalf("%s: the roster holds %s, naming %s: want %t", listed.what, body, leftOut, listed.shown)
		}
		run.write(t, "The launches are listed.")
		if got := run.copied(t); slices.Contains(got, apitest.PrivateTestProject) != listed.shown {
			t.Errorf("%s: the run names the projects %v, want %s among them: %t", listed.what, got, apitest.PrivateTestProject, listed.shown)
		}
		runs = append(runs, keptRun{listed.what, run, !listed.shown})
	}
	requireRunsOncePrivate(t, rig, runs)
	if body := read(runs[1].run); strings.Contains(body, leftOut) {
		t.Errorf("once the project is private, the roster holds %s", body)
	}
}

func seedLaunchPad(t *testing.T, database *store.Store, project string, snapshot int) {
	t.Helper()
	apitest.SeedExec(t, database, "the architecture source of "+project, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by) values ($1, 1, 'example/launch', 'main', 1, '{"kind":"system","id":"test"}')`, project)
	apitest.SeedExec(t, database, "the architecture snapshot of "+project, `insert into architecture_snapshots (id, project_key, commit, files) values ($2, $1, 'c1', '{}')`, project, snapshot)
	apitest.SeedExec(t, database, "the component of "+project, `insert into components (project_key, id, title, prose, parent, snapshot_id, source_id) values ($1, 'pad', 'The launch pad', '', null, $2, 1)`, project, snapshot)
}

// TestEveryReadOfTheAgentKeepsTheProjectsThatItsAnswerShows goes over the routes that goingAgentReadRoute admits, so a
// route added there fails until it has its reads here. A read that shows nothing says that no answer of the route holds
// an item of a project.
func TestEveryReadOfTheAgentKeepsTheProjectsThatItsAnswerShows(t *testing.T) {
	t.Parallel()
	roster := &replacedRoster{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: roster.serve(t)})
	runner := newSourceRunner(t, rig)
	const goal = "launch-goal"
	apitest.RequireTaken(t, "write the priority", rig.AsPerson(t, http.MethodPost, "/api/v1/priorities", map[string]any{"id": goal, "title": "Launch"}), http.StatusCreated)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "The hidden launch", nil)
	below := rig.Issue(t, apitest.BrokerTestProject, "Below the launch", map[string]any{"parent": hidden})
	blocked := rig.Issue(t, apitest.BrokerTestProject, "Blocked by the launch", map[string]any{"blocked_by": []string{hidden}})
	apitest.SeedExec(t, rig.Database, "the listed session", `insert into agent_sessions (id, target_project_keys) values ('ses-launch', array[$1::text])`, apitest.PrivateTestProject)
	roster.sessions.Store(`[{"session_id":"ses-launch","title":"The launch session","last_seen":100}]`)
	testserver.ExpireStoredRoster(t, rig.Served)
	for snapshot, project := range map[int]string{904: apitest.PrivateTestProject, 905: apitest.BrokerTestProject} {
		seedLaunchPad(t, rig.Database, project, snapshot)
	}
	change := func(fields map[string]any) func() {
		return func() {
			apitest.RequireTaken(t, fmt.Sprintf("change the hidden issue: %v", fields), rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, fields), http.StatusOK)
		}
	}

	type read struct {
		what, tool, arguments string
		before                func()
		shows                 string
	}
	reads := map[string][]read{
		"/api/v1/whoami": {{what: "the caller alone", tool: "dispatch_whoami"}},
		"/api/v1/limits": {{what: "the server's limits", tool: "dispatch_limits"}},
		"/api/v1/agents": {{what: "a session's title", tool: agentwire.ReadRoster, shows: "The launch session"}},
		"/api/v2/priorities": {
			{what: "work under no priority", tool: "dispatch_priorities", before: change(map[string]any{"status": "in_progress"}), shows: `"` + apitest.PrivateTestProject + `":1`},
			{what: "work under a priority", tool: "dispatch_priorities", before: change(map[string]any{"advances": []string{goal}}), shows: `"in_progress":1`},
			{what: "work of a priority in the backlog", tool: "dispatch_priorities", before: change(map[string]any{"status": "backlog"}), shows: `"` + goal + `":1`},
		},
		"/api/v2/issues/{key}": {
			{what: "an issue", tool: agentwire.ReadProgress, arguments: `{"issue":"` + hidden + `"}`, shows: "The hidden launch"},
			{what: "the issue above an issue", tool: agentwire.ReadProgress, arguments: `{"issue":"` + below + `"}`, shows: hidden},
			{what: "the blocker of an issue", tool: agentwire.ReadProgress, arguments: `{"issue":"` + blocked + `"}`, shows: hidden},
		},
		"/api/v2/projects/{key}/issues": {
			{what: "the issues of a project", tool: agentwire.ReadProgress, arguments: `{"project":"` + apitest.PrivateTestProject + `"}`, shows: "The hidden launch"},
			{what: "the parent and the blocker of listed issues", tool: agentwire.ReadProgress, arguments: `{"project":"` + apitest.BrokerTestProject + `"}`, shows: hidden},
		},
		"/api/v2/projects/{key}/architecture": {
			{what: "the components of a project", tool: agentwire.ReadArchitecture, arguments: `{"project":"` + apitest.PrivateTestProject + `"}`, shows: "The launch pad"},
			{what: "an issue of no component, below a priority that its row does not show", tool: agentwire.ReadArchitecture, before: change(map[string]any{"priority": 1}), arguments: `{"project":"` + apitest.BrokerTestProject + `"}`},
			{what: "the parent of an issue under a component", tool: agentwire.ReadArchitecture, before: func() {
				apitest.RequireTaken(t, "attach the issue", apitest.PatchComponents(t, rig.Handler, below, map[string]any{"mode": "explicit", "ids": []string{"pad"}}), http.StatusOK)
			}, arguments: `{"project":"` + apitest.BrokerTestProject + `"}`, shows: hidden},
		},
	}
	reading := api.ServerAgentReadsForTest(rig.Served)
	under := *reading
	var served atomic.Value
	*reading = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		under.ServeHTTP(w, r)
		served.Store(r.Pattern)
	})
	var runs []keptRun
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Method != http.MethodGet || !api.GoingAgentReadRouteForTest(route.Pattern) {
			continue
		}
		if len(reads[route.Pattern]) == 0 {
			t.Errorf("the agent may read %s, and this test reads no answer of it", route.Pattern)
		}
		for _, read := range reads[route.Pattern] {
			if read.before != nil {
				read.before()
			}
			run := runner.start(t)
			arguments := read.arguments
			if arguments == "" {
				arguments = `{}`
			}
			body := run.read(t, read.tool, arguments)
			if got := served.Load(); got != http.MethodGet+" "+route.Pattern {
				t.Errorf("%s: the agent read %v, want %s", read.what, got, route.Pattern)
			}
			if !strings.Contains(body, read.shows) {
				t.Errorf("%s: %s answers %s, want %q", read.what, route.Pattern, body, read.shows)
			}
			if got := run.copied(t); slices.Contains(got, apitest.PrivateTestProject) != (read.shows != "") {
				t.Errorf("%s: the run names the projects %v after %s, want %s among them: %t", read.what, got, route.Pattern, apitest.PrivateTestProject, read.shows != "")
			}
			run.end(t)
			runs = append(runs, keptRun{route.Pattern + ", " + read.what, run, read.shows == ""})
		}
	}
	requireRunsOncePrivate(t, rig, runs)
}
