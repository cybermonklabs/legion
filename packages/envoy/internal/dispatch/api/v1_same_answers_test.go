package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const v1CorpusSize = 1000

type v1AnswerState struct {
	Keys                             driveKeys
	Machine                          driveMachineTokens
	PersonalReadOnly, PersonalWriter string
	Cut                              time.Time
	Bindings                         []map[string]string
	Largest, ResultIssues            map[string]string
	ControlReply                     string
}

// Body is encoded as base64 by encoding/json. The comparison must keep even non-JSON bytes,
// and must not round numbers, reorder JSON keys or change whitespace around a masked value.
type v1AnswerLine struct {
	Row        string            `json:"row"`
	Target     string            `json:"target"`
	Object     string            `json:"object,omitempty"`
	Credential string            `json:"credential"`
	Trees      bool              `json:"trees"`
	Cut        bool              `json:"cut"`
	Status     int               `json:"status"`
	Masked     map[string]string `json:"masked,omitempty"`
	Body       []byte            `json:"body"`
}

// TestDumpTheV1Answers seeds a template or reads one copy of it. The same source is built at
// both commits by loadtest/compare-answers.sh; no production route is replaced.
// CI leaves V1_ANSWERS_OUT and V1_ANSWERS_DATABASE_URL unset, so the test skips there
// (database-skips.sh's EXPECTED_SKIPS names it).
func TestDumpTheV1Answers(t *testing.T) {
	t.Parallel()
	out, dsn := os.Getenv("V1_ANSWERS_OUT"), os.Getenv("V1_ANSWERS_DATABASE_URL")
	if out == "" || dsn == "" {
		t.Skip("set V1_ANSWERS_OUT and V1_ANSWERS_DATABASE_URL to dump the /api/v1 answers")
	}
	statePath := os.Getenv("V1_ANSWERS_STATE")
	if statePath == "" {
		t.Fatal("set V1_ANSWERS_STATE to the seed state file")
	}
	if os.Getenv("V1_ANSWERS_SEED") == "1" {
		seedV1AnswerState(t, dsn, statePath)
		return
	}
	state := readV1AnswerState(t, statePath)
	server, err := url.Parse(dsn)
	if err != nil || server.Scheme == "" {
		t.Fatal("V1_ANSWERS_DATABASE_URL must be a PostgreSQL URL")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse V1_ANSWERS_DATABASE_URL")
	}
	adminURL := testdb.DatabaseURL(*server, "postgres")
	rows := make([]apiRoute, 0)
	writeDBs := map[string]string{}
	leftOut := map[string]bool{}
	for _, route := range readOnlyTable() {
		if route.Method != http.MethodGet || (route.Pattern != "/api/v1" && !strings.HasPrefix(route.Pattern, "/api/v1/")) {
			continue
		}
		if reason, left := v1AnswerLeftOut[route.Pattern]; left {
			leftOut[route.Pattern] = true
			t.Logf("left out GET %s: %s", route.Pattern, reason)
			continue
		}
		rows = append(rows, route)
		// GET /api/v1/issues/{key}/results reconciles CI results on a non-read-only call and
		// records an event on the issue at the replay's clock, advancing issues.last_seq that
		// GET /api/v1/priorities later reads as work.newest_event_at. Give it a clone too so
		// later reads see the seeded events alone.
		if route.Read.Writes == readWritesState || route.Pattern == "/api/v1/issues/{key}/results" {
			// CREATE DATABASE ... TEMPLATE requires that our source has no open sessions.
			writeDBs[route.Pattern] = testdb.DatabaseOn(t, adminURL, cfg.Database, "v1_same")
		}
	}
	for pattern := range v1AnswerLeftOut {
		if !leftOut[pattern] {
			t.Fatalf("left out GET %s: the server serves no such /api/v1 GET row", pattern)
		}
	}
	if len(rows) == 0 {
		t.Fatal("the route table has no /api/v1 GET rows")
	}
	world := replayV1World(t, dsn, state)
	if os.Getenv("V1_ANSWERS_CHANGE_REPLY") == "1" {
		if tag, err := world.raw.Pool.Exec(t.Context(), `update comments set body = body || ' Changed reply in the comparison control.' where id = $1`, state.ControlReply); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change the negative-control reply %s: %v (%d rows)", state.ControlReply, err, tag.RowsAffected())
		}
		t.Logf("negative control: changed reply %s in GET /api/v1/asks/%s", state.ControlReply, state.Largest["ask"])
	}
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("open answers file: %v", err)
	}
	defer func() { _ = file.Close() }()
	buf := bufio.NewWriter(file)
	encoder := json.NewEncoder(buf)
	answers := 0
	for _, route := range rows {
		row := "GET " + route.Pattern
		drive, ok := readRowDrives[row]
		if route.Read.Writes == readWritesState {
			drive, ok = getWriteDrives[row]
		}
		if !ok {
			t.Fatalf("%s: no drive", row)
		}
		t.Run(row, func(t *testing.T) {
			reader := world
			if source := writeDBs[route.Pattern]; source != "" {
				reader = replayV1World(t, source, state)
			}
			answers += dumpV1Row(t, reader, state, route, drive, encoder)
		})
	}
	if err := buf.Flush(); err != nil {
		t.Fatalf("flush answers file: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close answers file: %v", err)
	}
	t.Logf("wrote %d answers from %d GET rows", answers, len(rows))
}

func openV1AnswersDB(t *testing.T, dsn string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, database.Pool.Close)
	if err := database.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate comparison database: %v", err)
	}
	return database
}

func seedV1AnswerState(t *testing.T, dsn, statePath string) {
	t.Helper()
	state := v1AnswerState{Keys: newDriveKeys(t)}
	world := newDriveRigOn(t, openV1AnswersDB(t, dsn), state.Keys, v1SampleSize, false)
	seedPeople(t, world.raw, drivePerson)
	state.Machine = world.mintTokens(t, time.Now().Add(30*24*time.Hour))
	for i := range v1SampleSize {
		world.values = make(map[string]string)
		world.seedSample(t, i)
		seedV1DeploysAndResults(t, world, i)
		state.Bindings = append(state.Bindings, world.values)
	}
	world.values = state.Bindings[0]
	state.ControlReply, state.Largest = seedV1LargeSample(t, world)
	for _, values := range state.Bindings[1:] {
		for _, name := range []string{"timelineFrom", "timelineTo", "measuresFrom", "measuresTo", "pipelineAt"} {
			values[name] = world.values[name]
		}
	}
	state.ResultIssues = world.resultIssues
	state.PersonalReadOnly, state.PersonalWriter = world.personalReadOnly, world.personalWriter
	awaitSettledDocuments(t, world.raw)
	world.as(t, "alice", http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, http.StatusOK)
	awaitSettledDocuments(t, world.raw)
	fillCoverageCounts(t, world.raw)
	world.tracer.settle(t, "before saving the template")
	cut := databaseCut(t, world.raw)
	fillTextVersionsPast(t, world.raw, cut)
	state.Cut = cut.Time()
	for _, table := range []string{"agent_tokens", "agent_read_tokens"} {
		if _, err := world.raw.Pool.Exec(t.Context(), "update "+table+" set last_used_at = $1", state.Cut.Add(30*24*time.Hour)); err != nil {
			t.Fatalf("stage last use of %s: %v", table, err)
		}
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(statePath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatalf("create seed state (must not already exist): %v", err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.Write(data); err != nil {
		t.Fatalf("write seed state: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("close seed state: %v", err)
	}
	t.Logf("seeded %d samples and the %d-item corpus", len(state.Bindings), v1CorpusSize)
}

func readV1AnswerState(t *testing.T, statePath string) v1AnswerState {
	t.Helper()
	data, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatalf("read seed state: %v", err)
	}
	var state v1AnswerState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatalf("decode seed state: %v", err)
	}
	if len(state.Bindings) != v1SampleSize || state.Cut.IsZero() || state.ControlReply == "" || state.Machine.ReadOnly == "" ||
		state.Machine.Writer == "" || state.PersonalReadOnly == "" || state.PersonalWriter == "" {
		t.Fatal("the seed state lacks the sample bindings, cut, control reply or credentials")
	}
	return state
}

func replayV1World(t *testing.T, dsn string, state v1AnswerState) *driveWorld {
	t.Helper()
	world := newDriveRigOn(t, openV1AnswersDB(t, dsn), state.Keys, v1SampleSize, false)
	world.stageMachineTokens(state.Machine)
	world.personalReadOnly, world.personalWriter = state.PersonalReadOnly, state.PersonalWriter
	world.github.serveDriveResults(state.ResultIssues)
	world.tracer.settle(t, "before reading the comparison copy")
	return world
}

func seedV1DeploysAndResults(t *testing.T, w *driveWorld, i int) {
	t.Helper()
	project, session, _ := driveSampleIdentity(i)
	owner, repo := driveRepository(i)
	name := owner + "/" + repo
	const commit = "0123456789abcdef0123456789abcdef01234567"
	count := 1
	if i == 0 {
		count = v1SampleSize
	}
	for j := range count {
		w.as(t, "alice", http.MethodPost, "/api/v1/deploys", map[string]string{
			"repo": name, "program": fmt.Sprintf("program-%02d", j), "commit": commit,
		}, http.StatusCreated)
	}
	if _, err := w.raw.Pool.Exec(t.Context(), `
		insert into spec_check_results (project_key, repository, check_id, commit_sha, procedure_digest,
		    job, leg, check_run_id, run_id, attempt, verdict, attestation, session)
		values ($1, $2, 'drive', $3, 'seed', 'checks', '', 1, 1, 1, 'pass', '{}', $4)`,
		project, name, commit, session); err != nil {
		t.Fatalf("seed %s's result at %s: %v", project, commit, err)
	}
	if i != 0 {
		issue := w.values["issue"]
		createThreadComment(t, w.rig.handler, issue, map[string]any{"body": "Read dispatch://" + issue + "."}, "bob")
	}
}

// Grow the first sample, rather than assigning a large case a second set of unrelated bindings.
// The thread shapes are the round-trip corpus: a long ask, two replies per issue ask, an
// unlinked document's own asks, a long comment and the caller with both kinds of thread.
func seedV1LargeSample(t *testing.T, w *driveWorld) (string, map[string]string) {
	t.Helper()
	h, values := w.rig.handler, w.values
	issue, document := "/api/v1/issues/"+values["issue"], "/api/v1/artifacts/"+values["guide"]
	ask := createPartAsk(t, h, values["issue"], "The large comparison ask", map[string]string{"label": "Yes"})
	values["ask"] = ask.ID
	askPath := "/api/v1/asks/" + ask.ID
	askRef := " dispatch://" + values["issue"] + "/ask/" + ask.ID
	var controlReply string
	for i := range v1CorpusSize {
		text := fmt.Sprintf("Comparison corpus %04d", i)
		reply := sessionComment(t, h, issue+"/comments", map[string]any{"body": text + " ask reply" + askRef, "ask_id": ask.ID, "reply_to_block": "b1"})
		if i == 0 {
			controlReply = reply.ID
		}
		ask = decodeBody[model.Ask](t, w.asSession(t, sessionActor()["id"].(string), http.MethodPatch, askPath,
			map[string]any{"question": text + " wording"}, http.StatusOK))
		createThreadComment(t, h, values["issue"], map[string]any{
			"body": text + " comment reply", "reply_to": values["comment"], "reply_to_block": "b1",
		}, "bob")
		listed := createAnswerListAsk(t, h, values["issue"], text+" issue ask")
		for _, side := range []string{" first reply", " second reply"} {
			sessionComment(t, h, issue+"/comments", map[string]any{"body": text + side, "ask_id": listed.ID})
		}
		created := w.asSession(t, driveSession, http.MethodPost, document+"/asks", map[string]any{"question": text + " document ask"}, http.StatusCreated)
		sessionComment(t, h, document+"/comments", map[string]any{"body": text + " document reply", "ask_id": idOf(t, "document ask", created)})
	}
	// The first answer closes the ask to edits. Write every wording before its answers.
	var previous *string
	for i := range v1CorpusSize {
		answer := decodeBody[model.Ask](t, w.as(t, drivePerson, http.MethodPost, askPath+"/answer", map[string]any{
			"selected": []string{"Yes"}, "text": fmt.Sprintf("Corpus answer %03d", i%100),
			"expected_edited_at": ask.EditedAt, "expected_answer_at": previous,
		}, http.StatusOK)).Answer
		if answer == nil {
			t.Fatal("the corpus answer write returned no answer")
		}
		previous = new(timestampValue(answer.At))
	}
	personal := &dismissedScaleShape{database: w.raw, issue: values["issue"]}
	dismissedScaleCommentPairs(t, personal, "Comparison personal", v1CorpusSize, 2)
	dismissedScaleMessagePairs(t, personal, "Comparison direct", v1CorpusSize, 2)
	// The bulk fixture uses Alice. Move the caller-owned root authors and their projection to
	// the first sample's person, so the largest caller is the same object in every caller row.
	for _, statement := range []string{
		`update comments set author = jsonb_set(author, '{id}', to_jsonb($1::text)) where issue_key = $2 and body like 'Comparison personal root %'`,
		`update user_threads set login = $1 where thread_id in (select id from comments where issue_key = $2 and body like 'Comparison personal root %')`,
		`update messages set author = jsonb_set(author, '{id}', to_jsonb($1::text)) where body like 'Comparison direct ask %'`,
	} {
		args := []any{drivePerson}
		if strings.Contains(statement, "$2") {
			args = append(args, values["issue"])
		}
		if _, err := w.raw.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("bind the largest caller's threads: %v", err)
		}
	}
	// Keep the fan-in on a separate root: the scalar references read must see all its edges,
	// but the issue's closure has another limit and its drive expects a successful answer.
	root := decodeBody[model.Issue](t, w.as(t, "alice", http.MethodPost, "/api/v1/issues", map[string]string{
		"project": values["project"], "title": "Reference comparison target",
	}, http.StatusCreated)).Key
	// Long comment and message sources exercise both excerpt loaders in the same batch.
	ref := " dispatch://" + root
	long := strings.Repeat("é", 230) + " `" + strings.Repeat("x", 1023) + "`" + ref
	createThreadComment(t, h, root, map[string]any{"body": long}, "bob")
	createIssueMessage(t, h, root, map[string]any{"body": long}, "alice")
	if _, err := w.raw.Pool.Exec(t.Context(), `
		with sources as (
		    insert into comments (issue_key, author, body)
		    select $1, '{"kind":"user","id":"alice"}', 'Reference source ' || n
		    from generate_series(1, $2::int) n returning id
		)
		insert into refs (from_kind, from_id, to_kind, to_id, source_seq)
		select 'comment', id::text, 'issue', $1, (select max(id) from events where issue_key = $1)
		from sources`, root, v1CorpusSize-2); err != nil {
		t.Fatalf("seed the largest references node: %v", err)
	}
	issueRef := url.QueryEscape("dispatch://" + root)
	values["issueRef"] = issueRef
	return controlReply, map[string]string{
		"ask": ask.ID, "comment": values["comment"], "issue": values["issue"],
		"guide": values["guide"], "person": drivePerson, "issueRef": issueRef,
		"project": values["project"], "githubOwner": values["githubOwner"], "githubRepo": values["githubRepo"],
	}
}

// A query key not named here selects an object. A literal added to a drive cannot silently
// turn 30 samples into 30 reads of one object.
var v1AnswerQueryFilters = map[string]map[string]string{
	"/api/v1/artifacts/{id}/changes":                         {"from": "source version", "to": "destination version"},
	"/api/v1/search-records":                                 {"from": "window start", "to": "window end", "real_callers": "caller form"},
	"/api/v1/delivery/measures":                              {"from": "window start", "to": "window end"},
	"/api/v1/delivery/timeline":                              {"from": "window start", "to": "window end"},
	"/api/v1/delivery/pipeline":                              {"at": "window end"},
	"/api/v1/agents/{session_id}/answers":                    {"since": "window start"},
	"/api/v1/events/log":                                     {"after": "log position"},
	"/api/v1/references":                                     {"since": "log position"},
	"/api/v1/credential-grants":                              {"approver": "me selects the caller"},
	"/api/v1/credential-requests":                            {"approver": "me selects the caller"},
	"/api/v1/artifacts/{id}/text":                            {"blocks": "answer form"},
	"/api/v1/issues/{key}/asks":                              {"thread": "answer form"},
	"/api/v1/references/questions":                           {"kind": "selected node kind"},
	"/api/v1/me/replies":                                     {"state": "selected list"},
	"/api/v1/search":                                         {"q": "search words"},
	"/api/v1/search/results":                                 {"q": "search words"},
	"/api/v1/projects/{key}/related":                         {"title": "search words", "text": "search words"},
	"/api/v1/projects/{key}/results":                         {"commit": "commit of the selected project"},
	"/api/v1/artifacts/{id}/spec-form":                       {"version": "version of the selected artifact"},
	"/api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {"wait": "test hook wait"},
	"/api/v1/agents/pods":                                    {"id": "the drive session whose pod is read"},
	"/api/v1/inbox":                                          {"assignee": "me selects the caller"},
	"/api/v1/projects/{key}/legion/observations":             {"from": "window start", "to": "window end"},
	"/api/v1/agents/{session_id}/stream/history":             {"before": "history cursor: probe asks for support and reads no turn"},
	"/api/v1/repositories/{owner}/{repo}/snippet":            {"blob": "file at the link's commit", "from": "first line", "to": "last line"},
	"/api/v1/ci-verification":                                {"number": "pull request of the stamp", "sha": "head the stamp names"},
	"/api/v1/github/_test/authority":                         {"kind": "authority record kind"},
}

var v1AnswerLeftOut = map[string]string{
	"/api/v1/artifacts/{id}/_test/hold-verdicts":         "a document test hook added after main 51ca960d; this change reaches neither its handler nor the docs service hooks it reads",
	"/api/v1/artifacts/{id}/_test/socket-pauses/{point}": "a document test hook added after main 51ca960d; this change reaches neither its handler nor the docs service hooks it reads",
	"/api/v1/artifacts/{id}/_test/write-pauses/{point}":  "a document test hook added after main 51ca960d; this change reaches neither its handler nor the docs service hooks it reads",
	"/api/v1/definitions/{id}/stream":                    "added after main 51ca960d; this change reaches neither streamDefinition nor the definition reads it calls (checkDefinitionAccess, viewerOf)",
	"/api/v1/me/push":                                    "added after main 51ca960d; getPush answers the deployment's public key from memory behind the browser gate, neither of which this change reaches",
	"/api/v1/projects/{key}/privacy-state":               "added after main 51ca960d; this change reaches neither getProjectPrivacyState nor the one statement it reads",
	"/api/v1/request-keys/{key}/received":                "added after main 51ca960d; getRequestKeyReceived answers this process's count of a keyed body from memory, which this change does not reach",
}

var v1AnswerPathParts = map[string]string{
	"{phase}":  "phase of the selected issue's handoffs",
	"{number}": "version of the selected object",
	"{point}":  "test hook's pause point",
}

var v1Binding = regexp.MustCompile(`^\$([A-Za-z][A-Za-z0-9]*)$`)

// v1AnswerNestedReads are query keys whose every value is a read of another route: the $names
// written anywhere in such a read select the objects.
var v1AnswerNestedReads = map[string]string{"/api/v1/reference-reads": "read"}

var v1NestedBinding = regexp.MustCompile(`\$([A-Za-z][A-Za-z0-9]*)`)

type v1Target struct {
	path, person, object string
}

func v1AnswerTargets(t *testing.T, world *driveWorld, state v1AnswerState, pattern, template string) []v1Target {
	t.Helper()
	u, err := url.Parse(template)
	if err != nil {
		t.Fatalf("%s: invalid drive target %s: %v", pattern, template, err)
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		t.Fatalf("%s: invalid drive query %q: %v", pattern, u.RawQuery, err)
	}
	var selectors []string
	bind := func(parameter, value string) {
		t.Helper()
		for part := range strings.SplitSeq(value, "/") {
			match := v1Binding.FindStringSubmatch(part)
			if match == nil {
				t.Fatalf("%s: selector %s uses a literal in %q; bind an object with $name", pattern, parameter, value)
			}
			selectors = append(selectors, match[1])
		}
	}
	parts, target := strings.Split(pattern, "/"), strings.Split(u.Path, "/")
	if len(parts) != len(target) {
		t.Fatalf("%s: drive path %s has the wrong number of segments", pattern, u.Path)
	}
	partOfObject := false
	for i, part := range parts {
		if strings.HasPrefix(part, "{") {
			if v1AnswerPathParts[part] == "" {
				bind(part, target[i])
			} else {
				partOfObject = true
			}
		}
	}
	if partOfObject && len(selectors) == 0 {
		t.Fatalf("%s: its path names a part of an object but selects no object", pattern)
	}
	for _, name := range slices.Sorted(maps.Keys(query)) {
		for _, value := range query[name] {
			switch {
			case v1AnswerNestedReads[pattern] == name:
				for _, match := range v1NestedBinding.FindAllStringSubmatch(value, -1) {
					selectors = append(selectors, match[1])
				}
			case v1AnswerQueryFilters[pattern][name] == "" || ((name == "approver" || name == "assignee") && value != "me"):
				bind(name, value)
			}
		}
	}
	// A definition answers its own person alone, and seedSample writes each sample's $definition
	// as its $person, so the definition is read as that person.
	caller := strings.HasPrefix(pattern, "/api/v1/me/") || pattern == "/api/v1/whoami" || pattern == "/api/v1/definitions/{id}" ||
		query.Get("approver") == "me" || query.Get("assignee") == "me"
	if caller {
		selectors = append(selectors, "person")
	}
	if len(selectors) == 0 {
		world.values = state.Bindings[0]
		return []v1Target{{path: world.fill(t, template)}}
	}
	for _, name := range selectors {
		seen := make(map[string]bool, v1SampleSize)
		for _, values := range state.Bindings {
			if value := values[name]; value != "" {
				seen[value] = true
			}
		}
		if len(seen) != v1SampleSize {
			t.Fatalf("%s: selector $%s binds %d distinct values, want %d", pattern, name, len(seen), v1SampleSize)
		}
		if largest, grown := state.Largest[name]; grown && !seen[largest] {
			t.Fatalf("%s: selector $%s omits the largest seeded case %q", pattern, name, largest)
		}
	}
	result := make([]v1Target, 0, v1SampleSize)
	objects := make(map[string]bool, v1SampleSize)
	for _, values := range state.Bindings {
		world.values = values
		selected := v1Target{path: world.fill(t, template)}
		ids := make([]string, 0, len(selectors))
		for _, name := range selectors {
			ids = append(ids, values[name])
		}
		selected.object = strings.Join(ids, " / ")
		if caller {
			selected.person = values["person"]
		}
		objects[selected.object] = true
		result = append(result, selected)
	}
	if len(objects) != v1SampleSize {
		t.Fatalf("%s: %d distinct targets, want %d", pattern, len(objects), v1SampleSize)
	}
	return result
}

func dumpV1Row(t *testing.T, world *driveWorld, state v1AnswerState, route apiRoute, drive rowDrive, encoder *json.Encoder) int {
	t.Helper()
	row := "GET " + route.Pattern
	forms := []string{drive.target}
	if route.Pattern == "/api/v1/inbox" {
		forms = append(forms, drive.target+"?assignee=me", drive.target+"?project=$project")
	}
	if route.Pattern == "/api/v1/github/app-installation/{owner}/{repo}" {
		world.github.mu.Lock()
		world.github.installationReads = map[string]bool{}
		world.github.mu.Unlock()
	}
	deployRepos := map[string]bool{}
	pairs := world.pairs()
	sends := []driveSend{pairs[0][0], pairs[0][1], pairs[1][0], pairs[1][1]}
	if route.Read.Writes == readWritesState {
		sends = []driveSend{pairs[0][1]}
	}
	count := 0
	for _, form := range forms {
		for i, target := range v1AnswerTargets(t, world, state, route.Pattern, form) {
			credentials := sends
			if target.person != "" {
				person := driveSend{who: v1HeaderIdentity(target.person), request: func(_ *testing.T, path string) *http.Request {
					request := httptest.NewRequest(http.MethodGet, path, nil)
					request.Header.Set("X-Dispatch-User", target.person)
					return request
				}}
				credentials = []driveSend{person}
				if i == 0 {
					credentials = append(credentials, sends...)
				}
			}
			if !sendsItsRow(route.Pattern, target.path) {
				t.Fatalf("%s: filled target %s goes to a different row", row, target.path)
			}
			for _, credential := range credentials {
				for _, cut := range []bool{false, true} {
					path := target.path
					if cut {
						separator := "?"
						if strings.Contains(path, "?") {
							separator = "&"
						}
						path += separator + "as_of=" + url.QueryEscape(state.Cut.Format(time.RFC3339Nano))
					}
					for _, trees := range []bool{false, true} {
						request := credential.request(t, path)
						if trees {
							request.Header.Set(displayTreesHeader, "1")
						} else {
							request.Header.Del(displayTreesHeader)
						}
						response := world.rig.serve(request)
						checkV1AnswerStatus(t, route, drive, credential, path, cut, response)
						if route.Pattern == "/api/v1/deploys" && !cut && !trees && response.Code == http.StatusOK {
							got := decodeBody[deploysResponse](t, response)
							if got.Repo != request.URL.Query().Get("repo") || len(got.Deploys) == 0 {
								t.Errorf("%s %s: answer has repo %q and %d deploys", row, path, got.Repo, len(got.Deploys))
							}
							deployRepos[got.Repo] = true
						}
						body, masked := maskV1Answer(t, response.Body.Bytes(), drive.volatile)
						if body == nil {
							body = []byte{}
						}
						answer := v1AnswerLine{Row: row, Target: path, Object: target.object, Credential: credential.who,
							Trees: trees, Cut: cut, Status: response.Code, Masked: masked, Body: body}
						if err := encoder.Encode(answer); err != nil {
							t.Fatalf("write %s %s: %v", row, path, err)
						}
						count++
					}
				}
			}
		}
	}
	if route.Pattern == "/api/v1/deploys" && len(deployRepos) != v1SampleSize {
		t.Errorf("%s: answers named %d deployed repositories, want %d", row, len(deployRepos), v1SampleSize)
	}
	if route.Pattern == "/api/v1/github/app-installation/{owner}/{repo}" {
		world.github.mu.Lock()
		reads := world.github.installationReads
		world.github.installationReads = nil
		world.github.mu.Unlock()
		if got := len(reads); got != v1SampleSize {
			t.Errorf("%s: the stand-in was asked about %d repositories, want %d", row, got, v1SampleSize)
		}
		for _, values := range state.Bindings {
			repo := values["githubOwner"] + "/" + values["githubRepo"]
			if !reads[repo] {
				t.Errorf("%s: the stand-in was not asked about %s", row, repo)
			}
		}
	}
	world.tracer.settle(t, "after "+row)
	return count
}

func v1HeaderIdentity(person string) string { return "header identity: " + person }

// v1AnswerPrincipalStatus is the status a row answers P's header identity where it differs from
// what the row's drive answers its tokens: P's sign-in holds a verified browser principal
// (drivePrincipal, onePrincipalIdentity), and every other person's names none.
var v1AnswerPrincipalStatus = map[string]int{"/api/v1/me/github-account": http.StatusOK}

func checkV1AnswerStatus(t *testing.T, route apiRoute, drive rowDrive, credential driveSend, path string, cut bool, response *httptest.ResponseRecorder) {
	t.Helper()
	want := drive.status
	if status, held := v1AnswerPrincipalStatus[route.Pattern]; held && credential.who == v1HeaderIdentity(drivePerson) {
		want = status
	}
	if want == 0 {
		want = http.StatusOK
	}
	var code string
	if cut && !rowAnswersAsOf(route) {
		want, code = http.StatusBadRequest, contracts.DispatchAsOfNotServed
		if route.decoded() {
			code, _ = renderCode(route.Version, apicode.QueryKeyUnknown, 0)
		}
	}
	// The live socket's credential boundary refuses read-only tokens before checking the query.
	if drive.readOnlyRefused && credential.readOnly {
		want, code = http.StatusForbidden, contracts.DispatchReadOnlyToken
	}
	if response.Code != want || (code != "" && gateRefusalOf(response).Code != code) {
		t.Errorf("GET %s target %s as %s: status %d, want %d %s; body: %s", route.Pattern, path, credential.who, response.Code, want, code, cutBody(response.Body.String()))
	}
}

type v1MaskedSpan struct {
	start, end int
	path       string
}

func maskV1Answer(t *testing.T, body []byte, members []volatileMember) ([]byte, map[string]string) {
	t.Helper()
	var spans []v1MaskedSpan
	masked := map[string]string{}
	for _, member := range members {
		if member.path == "" || member.reason == "" {
			t.Fatal("a volatile member needs a path and a reason")
		}
		before := len(spans)
		decoder := json.NewDecoder(bytes.NewReader(body))
		if err := v1FindMaskedSpans(decoder, body, strings.Split(member.path, "."), member.path, &spans); err != nil {
			t.Fatalf("find volatile member %s: %v", member.path, err)
		}
		if len(spans) > before {
			masked[member.path] = member.reason
		}
	}
	if len(spans) == 0 {
		return body, nil
	}
	slices.SortFunc(spans, func(a, b v1MaskedSpan) int { return a.start - b.start })
	var result bytes.Buffer
	last := 0
	for _, span := range spans {
		if span.start < last {
			t.Fatalf("overlapping volatile members at %s", span.path)
		}
		result.Write(body[last:span.start])
		mark, _ := json.Marshal("<volatile: " + span.path + ">")
		result.Write(mark)
		last = span.end
	}
	result.Write(body[last:])
	return result.Bytes(), masked
}

// The decoder supplies offsets into the original JSON. Copy every byte outside the selected
// values verbatim instead of re-encoding the answer.
func v1FindMaskedSpans(d *json.Decoder, body []byte, path []string, name string, spans *[]v1MaskedSpan) error {
	start := int(d.InputOffset())
	for start < len(body) && bytes.IndexByte([]byte(" \n\r\t,:"), body[start]) >= 0 {
		start++
	}
	var value json.RawMessage
	if start == len(body) || len(path) == 0 || body[start] != '{' && (body[start] != '[' || path[0] != "*") {
		if err := d.Decode(&value); err != nil {
			return err
		}
		if len(path) == 0 {
			*spans = append(*spans, v1MaskedSpan{start, int(d.InputOffset()), name})
		}
		return nil
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	for d.More() {
		match := path[0] == "*"
		if body[start] == '{' {
			key, err := d.Token()
			if err != nil {
				return err
			}
			match = match || key == path[0]
		}
		if match {
			if err := v1FindMaskedSpans(d, body, path[1:], name, spans); err != nil {
				return err
			}
		} else if err := d.Decode(&value); err != nil {
			return err
		}
	}
	_, err := d.Token()
	return err
}

func TestV1AnswerMaskKeepsEveryOtherByte(t *testing.T) {
	t.Parallel()
	const before = "{ \"items\" : [{\"at\": \"before\", \"n\":1e+00},{\"at\":null}],\"scopes\": [\"person\", \"read\"] }\n"
	const mark = `"\u003cvolatile: items.*.at\u003e"`
	const want = "{ \"items\" : [{\"at\": " + mark + ", \"n\":1e+00},{\"at\":" + mark + "}],\"scopes\": [\"person\", \"read\"] }\n"
	body, masked := maskV1Answer(t, []byte(before), []volatileMember{{"items.*.at", readTime}, {"missing", readTime}})
	if string(body) != want {
		t.Fatalf("masked bytes:\n got %q\nwant %q", body, want)
	}
	if !maps.Equal(masked, map[string]string{"items.*.at": readTime}) {
		t.Fatalf("mask report = %v, want just items.*.at and its reason", masked)
	}
}
