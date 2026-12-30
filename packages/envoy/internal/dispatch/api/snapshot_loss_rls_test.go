package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var wholeUUID = regexp.MustCompile(`([0-9a-f]{8})-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

func TestEveryV1ReadGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, false, hiddenAncestorsProject)
}

func TestEveryV2ReadGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, true, hiddenAncestorsProject)
}

func TestEveryV1ReadOfALostProjectGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, false, driveProject)
}

func TestEveryV2ReadOfALostProjectGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	loseAProjectBeforeTheSnapshot(t, true, driveProject)
}

func loseAProjectBeforeTheSnapshot(t *testing.T, v2 bool, lost string) {
	world := newWorldBelowAnotherProject(t)
	hook := &afterTheViewerRead{}
	server := newAllPublicPairOn(t, world.rig.deps, storetest.TracedStore(t, world.raw, hook)).request
	seedExec(t, world.raw, "admit the lost project's holder", `insert into people (email, member_kind) values ($1, 'full')`, everyProjectsHolder)
	var owner *string
	if err := world.raw.Pool.QueryRow(t.Context(), `select owner from projects where key = $1`, lost).Scan(&owner); err != nil {
		t.Fatalf("read who holds %s: %v", lost, err)
	}
	give := func(owner *string, visibility string) error {
		_, err := world.raw.Pool.Exec(t.Context(), `update projects set owner = $2, visibility = $3 where key = $1`, lost, owner, visibility)
		return err
	}
	lose := func() error { return give(new(everyProjectsHolder), model.ProjectPrivate) }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("change who sees %s: %v", lost, err)
		}
	}
	var lossFailed error
	hook.act = func() { lossFailed = lose() }

	drives := maps.Clone(readRowDrives)
	maps.Copy(drives, getWriteDrives)
	senders := []driveSend{world.brokerSend("a session's token", world.writer), personalSend("a person's token", world.personalWriter)}
	snapshots, unread := 0, map[string]bool{}
	for _, route := range server.served.routes() {
		name := route.Method + " " + route.Pattern
		if route.Method != http.MethodGet || strings.HasPrefix(route.Pattern, "/api/v2/") != v2 {
			continue
		}
		drive, driven := drives[name]
		if !driven {
			t.Errorf("%s has no drive, so nothing takes a project from its caller", name)
			continue
		}
		for _, sender := range senders {
			whole := world.fill(t, drive.target)
			path, query, _ := strings.Cut(whole, "?")
			targets := []string{whole}
			if short := wholeUUID.ReplaceAllString(path, "$1"); short != path {
				targets = append(targets, strings.TrimSuffix(short+"?"+query, "?"))
			}
			for _, target := range targets {
				send := func() *httptest.ResponseRecorder {
					response := server.serve(t, sender.request(t, target))
					server.awaitWork(t)
					return response
				}
				must(lose())
				without := send()
				must(give(owner, model.ProjectPublic))

				hook.ran.Store(false)
				before := hook.snapshots.Load()
				hook.armed.Store(true)
				answer := send()
				hook.armed.Store(false)
				opened := hook.snapshots.Load() - before
				must(lossFailed)
				must(give(owner, model.ProjectPublic))
				if !hook.ran.Load() {
					unread[name] = true
					continue
				}
				if opened == 0 {
					continue
				}
				snapshots++
				if difference := allPublicDifference(answer, without, drive.volatile); difference != "" {
					t.Errorf("%s of %s by %s, which lost %s between its gates and its snapshot, does not answer as without it:\n%s", name, target, sender.who, lost, difference)
				}
				if got, want := answer.Header()["Link"], without.Header()["Link"]; !slices.Equal(got, want) {
					t.Errorf("%s of %s by %s, which lost %s between its gates and its snapshot, answers the header Link %q, and %q as without it", name, target, sender.who, lost, got, want)
				}
			}
		}
	}
	if snapshots == 0 {
		t.Error("no read opened a snapshot, so the sweep proves nothing")
	}
	t.Logf("%d answers from a snapshot after the loss; reads that resolve no grants: %v", snapshots, slices.Sorted(maps.Keys(unread)))
}

func TestIssueListsStartAgainWithTheGrantsOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	hook := &afterTheViewerRead{}
	mounted := newRLSServer(t, database, true, testServerOptions{tracer: hook})
	createTestPriority(t, mounted.handler, map[string]any{"id": "harbour", "title": "The harbour"}, "alice")
	create := func(project, title string, more map[string]any) model.Issue {
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, more)
		return createAdvancingIssue(t, mounted.handler, body, "alice")
	}
	parent := create("PRIV", "Amber bridge above", map[string]any{"priority": 1, "advances": []string{"harbour"}})
	blocker := create("PRIV", "Violet harbor before", nil)
	child := create("PUB", "Quartz lantern below", map[string]any{"parent": parent.Key, "blocked_by": []string{blocker.Key}})
	var beforeAll int64
	if err := database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&beforeAll); err != nil {
		t.Fatal(err)
	}
	retitle := func(key, title string) {
		t.Helper()
		requireTaken(t, "retitle "+key, issueWriteRequest(t, mounted, "alice", http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title}), http.StatusOK)
	}
	retitle(parent.Key, "Amber bridge above, retitled")
	retitle(child.Key, "Quartz lantern below, retitled")

	hook.act = func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Error(err)
		}
	}
	afterTheLoss := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		seedExec(t, database, "make PRIV public again", `update projects set visibility = 'public' where key = 'PRIV'`)
		hook.ran.Store(false)
		hook.armed.Store(true)
		response := issueWriteRequest(t, mounted, "bob", http.MethodGet, path, nil)
		requireTaken(t, path, response, http.StatusOK)
		if !hook.ran.Load() {
			t.Fatalf("%s read no grants, so PRIV was not lost during it", path)
		}
		if strings.Contains(response.Body.String(), "PRIV-") {
			t.Errorf("%s names an issue of PRIV: %s", path, response.Body)
		}
		return response
	}
	requireChild := func(path string, rows []displaymodel.IssueSummary, total int) {
		t.Helper()
		if len(rows) != 1 || total != 1 || rows[0].Key != child.Key || rows[0].ResolvedPriority == nil || *rows[0].ResolvedPriority != 1 {
			t.Errorf("%s answers %s and a total of %d, want %s alone with the priority 1 it inherits", path, jsonOf(rows), total, child.Key)
		}
	}
	for _, path := range []string{"/api/v1/issues?project=PUB", "/api/v1/issues"} {
		rows := decodeBody[[]displaymodel.IssueSummary](t, afterTheLoss(path))
		requireChild(path, rows, len(rows))
	}
	for _, path := range []string{
		"/api/v2/issues", "/api/v2/issues?project=PUB", "/api/v2/issues?roots=true", "/api/v2/issues?priority=1", "/api/v2/issues?advances=none",
		"/api/v2/issues?key=" + child.Key, "/api/v2/projects/PUB/issues",
		"/api/v2/issues?sort=rank", "/api/v2/projects/PUB/issues?sort=rank",
	} {
		listed := decodeBody[page[displaymodel.IssueSummary]](t, afterTheLoss(path))
		requireChild(path, listed.Items, listed.Total)
	}
	if listed := decodeBody[page[displaymodel.IssueSummary]](t, afterTheLoss("/api/v2/issues?advances=harbour")); len(listed.Items) != 0 || listed.Total != 0 {
		t.Errorf("advances=harbour finds %s and a total of %d by an entry that only the hidden parent states", jsonOf(listed.Items), listed.Total)
	}
	changed := "/api/v2/issues?changed_after=" + strconv.FormatInt(beforeAll, 10)
	later := decodeBody[page[displaymodel.IssueSummary]](t, afterTheLoss(changed)).Items
	if len(later) != 1 || later[0].Key != child.Key {
		t.Errorf("%s answers %s, want the change of %s, which stands behind one that the caller lost", changed, jsonOf(later), child.Key)
	}
	for _, path := range []string{"/api/v2/projects/PRIV/issues", "/api/v2/projects/PRIV/issues?sort=rank"} {
		seedExec(t, database, "make PRIV public again", `update projects set visibility = 'public' where key = 'PRIV'`)
		hook.ran.Store(false)
		hook.armed.Store(true)
		gone := issueWriteRequest(t, mounted, "bob", http.MethodGet, path, nil)
		if code, _ := refusalOf(t, gone); gone.Code != http.StatusNotFound || code != "PROJECT_NOT_FOUND" || !hook.ran.Load() {
			t.Errorf("%s lost its project during its read and answered %d %s, want 404 PROJECT_NOT_FOUND", path, gone.Code, cutBody(gone.Body.String()))
		}
	}
}

type snapshotIssueListPage struct {
	Items      []issueListItemV2 `json:"items"`
	Total      *int              `json:"total"`
	NextCursor *string           `json:"next_cursor"`
	Limit      int               `json:"limit"`
	Offset     int               `json:"offset"`
}

func (p snapshotIssueListPage) keys() []string {
	keys := make([]string, len(p.Items))
	for i, item := range p.Items {
		keys[i] = item.Key
	}
	return keys
}

func TestIssueListReferenceUsesTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
	seedIssueWriteRow(t, database, "PUB-2", "", "triage", "C", nil)
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "B", nil)
	seedExec(t, database, "make PRIV private to alice",
		`update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	hook := &afterTheViewerRead{}
	mounted := newRLSServer(t, database, true, testServerOptions{tracer: hook})
	send := func(path string) snapshotIssueListPage {
		t.Helper()
		response := issueWriteRequest(t, mounted, "bob", http.MethodGet, path, nil)
		requireTaken(t, path, response, http.StatusOK)
		return decodeBody[snapshotIssueListPage](t, response)
	}
	hook.act = func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'bob' where key = 'PRIV'`); err != nil {
			t.Error(err)
		}
	}
	first := send("/api/v2/issues?sort=rank&limit=1")
	if len(first.Items) != 1 || first.Items[0].Key != "PUB-1" || first.NextCursor == nil {
		t.Fatalf("control: the list cannot continue from PUB-1: %s", jsonOf(first))
	}
	for _, path := range []string{"/api/v2/issues?ref=PRIV-1&offset=0", "/api/v2/issues?ref=PRIV-1&sort=rank&cursor=" + *first.NextCursor} {
		seedExec(t, database, "make PRIV private to alice again",
			`update projects set owner = 'alice' where key = 'PRIV'`)
		without := send(path)
		if without.Total == nil || *without.Total != 0 || len(without.Items) != 0 {
			t.Fatalf("control: %s before the grant returned %s, want zero matching issues", path, jsonOf(without))
		}
		hook.ran.Store(false)
		hook.armed.Store(true)
		answer := send(path)
		if !hook.ran.Load() {
			t.Fatalf("%s read no grants, so it gained access to PRIV at no point during the read", path)
		}
		if answer.Total == nil || *answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Key != "PRIV-1" {
			t.Errorf("%s after the grant returned %s, want total 1 and PRIV-1", path, jsonOf(answer))
		}
	}
}

func TestIssueListStepsUseTheAnsweringSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PUB-1", "", "triage", "A", nil)
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "C", new(1))
	seedIssueWriteRow(t, database, "PUB-2", "PRIV-1", "triage", "B", nil)
	mounted := newRLSServer(t, database, true, testServerOptions{})
	run := startRun(t, mounted.handler, "PUB", "PUB-2", "a", "implementer", 1, 1, stepStart)

	send := func(path string, observe func(context.Context, store.RequestViewerStateForTest)) snapshotIssueListPage {
		t.Helper()
		request := withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob")
		if observe != nil {
			request = request.WithContext(store.WithRequestViewerObserverForTest(request.Context(), observe))
		}
		response := mounted.serve(t, request)
		requireTaken(t, path, response, http.StatusOK)
		return decodeBody[snapshotIssueListPage](t, response)
	}
	for _, base := range []string{"/api/v2/issues", "/api/v2/projects/PUB/issues"} {
		for _, cursor := range []bool{false, true} {
			path := base + "?limit=1&offset=1&include=steps"
			seedExec(t, database, "restore the visible parent and original run",
				`update projects set visibility = 'public' where key = 'PRIV'`)
			seedExec(t, database, "clear the report", `update workflow_nodes set attributes = attributes - 'report' where id = $1`, run)
			if cursor {
				first := send(base+"?sort=rank&limit=1", nil)
				if len(first.Items) != 1 || first.Items[0].Key != "PUB-1" || first.NextCursor == nil {
					t.Fatalf("control: %s cannot continue from PUB-1: %s", base, jsonOf(first))
				}
				path = base + "?sort=rank&limit=1&include=steps&cursor=" + *first.NextCursor
			}
			cut := false
			const later = "Report written after the page snapshot"
			answer := send(path, func(_ context.Context, snapshot store.RequestViewerStateForTest) {
				if cut || !strings.HasPrefix(snapshot.SQL, "begin isolation level repeatable read") {
					return
				}
				cut = true
				if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
					t.Error(err)
				}
				if _, err := database.Pool.Exec(t.Context(), `update workflow_nodes set attributes = jsonb_set(attributes, '{report}', to_jsonb($2::text)) where id = $1`, run, later); err != nil {
					t.Error(err)
				}
			})
			if !cut {
				t.Fatalf("%s opened no answering snapshot", path)
			}
			requireRun := func(page snapshotIssueListPage, total int) model.StepRecord {
				t.Helper()
				if page.Total == nil || *page.Total != total || len(page.Items) != 1 || page.Items[0].Key != "PUB-2" {
					t.Fatalf("%s answered %s, want total %d and PUB-2", path, jsonOf(page), total)
				}
				row := page.Items[0]
				if row.ResolvedPriority == nil || *row.ResolvedPriority != 1 || row.StepCount == nil || *row.StepCount != 1 ||
					row.Steps == nil || len(*row.Steps) != 1 || (*row.Steps)[0].ID != run {
					t.Fatalf("%s answered %s, want PUB-2 with inherited priority 1 and its one run %s", path, jsonOf(row), run)
				}
				return (*row.Steps)[0]
			}
			total := 2
			if base == "/api/v2/issues" {
				total = 3
			}
			if report := requireRun(answer, total).Report; report != nil {
				t.Errorf("%s returned %q for the run in its page snapshot, want no report", path, *report)
			}
			if parent := answer.Items[0].Parent; parent == nil || *parent != "PRIV-1" {
				t.Errorf("%s did not return the parent PRIV-1 that the answering snapshot still admitted: %s", path, jsonOf(answer))
			}
			fresh := send(path, nil)
			if report := requireRun(fresh, 2).Report; report == nil || *report != later || fresh.Items[0].Parent != nil || fresh.Items[0].PriorityFrom != nil {
				t.Errorf("control: %s after the write and revocation returned %s, want the new report with both parent and priority source hidden", path, jsonOf(fresh))
			}
		}
	}
}

func TestAnUnchangedSetOfRoleHoldersGoesByTheGrantsOfItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssueWriteProjects(t, database)
	seedIssueWriteRow(t, database, "PRIV-1", "", "triage", "A", nil)
	hook := &afterTheViewerRead{}
	mounted := newRLSServer(t, database, true, testServerOptions{tracer: hook})
	put := func() *httptest.ResponseRecorder {
		t.Helper()
		return bearerRequest(t, mounted.handler, http.MethodPut, "/api/v2/issues/PRIV-1/role-holder-set", map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": "session-0123456789abcdef"}}, "actor": daemonSessionOf("PRIV"),
		})
	}
	requireTaken(t, "record the holder", put(), http.StatusOK)
	requireTaken(t, "record it again", put(), http.StatusOK)
	hook.act = func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`); err != nil {
			t.Error(err)
		}
	}
	hook.armed.Store(true)
	lost := put()
	if code, _ := refusalOf(t, lost); !hook.ran.Load() || lost.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Errorf("the same set once its project is lost (%t): %d %s, want 404 ISSUE_NOT_FOUND", hook.ran.Load(), lost.Code, lost.Body)
	}
}
