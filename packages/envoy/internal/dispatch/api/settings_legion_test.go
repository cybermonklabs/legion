package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// legionSettingResponse is what GET and PUT /api/v1/projects/{key}/legion/daemon answer.
type legionSettingResponse struct {
	Project   string `json:"project"`
	StateURL  string `json:"state_url"`
	CreatedBy struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"created_by"`
	UpdatedAt string `json:"updated_at"`
}

// seedLegionProjects creates each project a Legion settings test writes.
func seedLegionProjects(t *testing.T, handler http.Handler, keys ...string) {
	t.Helper()
	for _, key := range keys {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create project %s: status=%d body=%s", key, created.Code, created.Body.String())
		}
	}
}

// TestALegionSettingRoundTripsAndIsRemoved: a project that names no daemon reads null, a PUT names
// its daemon, the GET reads it with the actor that set it, a second PUT moves the URL and keeps
// that actor, and the DELETE removes it, leaving every other project's alone.
func TestALegionSettingRoundTripsAndIsRemoved(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	seedLegionProjects(t, handler, "INFRA", "CORE")

	if none := strings.TrimSpace(readLegionSetting(t, handler, "/api/v1", "INFRA").Body.String()); none != "null" {
		t.Fatalf("a project with no daemon read %s, want null", none)
	}

	written := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
		map[string]any{"state_url": "http://legion-infra.internal:8080/"}, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("set INFRA's daemon: status=%d body=%s", written.Code, written.Body.String())
	}
	setting := decodeBody[legionSettingResponse](t, written)
	if setting.StateURL != "http://legion-infra.internal:8080" {
		t.Errorf("state_url = %q, want the trailing slash trimmed", setting.StateURL)
	}
	if setting.CreatedBy.Kind != "user" || setting.CreatedBy.ID != "alice" {
		t.Errorf("created_by = %+v, want the person who set it", setting.CreatedBy)
	}

	if moved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
		map[string]any{"state_url": "https://legion-infra.internal"}, "bob"); moved.Code != http.StatusOK {
		t.Fatalf("move INFRA's daemon: status=%d body=%s", moved.Code, moved.Body.String())
	}
	if again := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/legion/daemon",
		map[string]any{"state_url": "https://legion-core.internal"}, "alice"); again.Code != http.StatusOK {
		t.Fatalf("set CORE's daemon: status=%d body=%s", again.Code, again.Body.String())
	}

	infra := decodeBody[legionSettingResponse](t, readLegionSetting(t, handler, "/api/v1", "INFRA"))
	if infra.Project != "INFRA" || infra.StateURL != "https://legion-infra.internal" {
		t.Errorf("INFRA reads %+v, want its moved URL", infra)
	}
	if infra.CreatedBy.ID != "alice" {
		t.Errorf("INFRA's created_by = %q, want the actor that first set it", infra.CreatedBy.ID)
	}
	if core := decodeBody[legionSettingResponse](t, readLegionSetting(t, handler, "/api/v1", "CORE")); core.StateURL != "https://legion-core.internal" {
		t.Errorf("CORE reads %+v, want its own URL", core)
	}

	removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/INFRA/legion/daemon", nil, "alice")
	if removed.Code != http.StatusNoContent {
		t.Fatalf("remove INFRA's daemon: status=%d body=%s", removed.Code, removed.Body.String())
	}
	if again := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/INFRA/legion/daemon", nil, "alice"); again.Code != http.StatusNotFound {
		t.Errorf("removing it twice: status=%d body=%s, want 404", again.Code, again.Body.String())
	}
	if none := strings.TrimSpace(readLegionSetting(t, handler, "/api/v1", "INFRA").Body.String()); none != "null" {
		t.Errorf("INFRA read %s after the delete, want null", none)
	}
	if core := decodeBody[legionSettingResponse](t, readLegionSetting(t, handler, "/api/v1", "CORE")); core.Project != "CORE" {
		t.Errorf("CORE reads %+v after INFRA's delete, want its daemon untouched", core)
	}
}

// TestAnUnknownProjectAndABadStateURLAreRefused: a setting names a project that exists, and a URL
// every call can be built from. The project is read as every project route reads its path, so a
// badly spelled key is 400 INVALID_PROJECT and an unknown project loadProject's 404
// PROJECT_NOT_FOUND, whichever of the three daemon routes is called.
func TestAnUnknownProjectAndABadStateURLAreRefused(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	seedLegionProjects(t, handler, "INFRA")

	for _, refused := range []struct {
		project, code string
		status        int
	}{
		{"NOPE", "PROJECT_NOT_FOUND", http.StatusNotFound},
		{"infra", "INVALID_PROJECT", http.StatusBadRequest},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			var body any
			if method == http.MethodPut {
				body = map[string]any{"state_url": "https://legion.internal"}
			}
			response := dispatchRequest(t, handler, method, "/api/v1/projects/"+refused.project+"/legion/daemon", body, "alice")
			if code, _ := refusalOf(t, response); response.Code != refused.status || code != refused.code {
				t.Errorf("a %s naming %q: status=%d body=%s, want %d %s",
					method, refused.project, response.Code, response.Body.String(), refused.status, refused.code)
			}
		}
	}

	for name, value := range map[string]string{
		"nothing":      "",
		"no scheme":    "legion.internal:8080",
		"a path":       "https://legion.internal/legion",
		"a query":      "https://legion.internal?token=secret",
		"a credential": "https://user:pass@legion.internal",
	} {
		refused := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/INFRA/legion/daemon",
			map[string]any{"state_url": value}, "alice")
		if refused.Code != http.StatusBadRequest {
			t.Errorf("a state_url with %s: status=%d body=%s, want 400", name, refused.Code, refused.Body.String())
		}
	}
}

// TestALegionSettingIsRefusedToAProjectScopedToken: pointing Dispatch at a host belongs to the
// deployment, so a credential that names one project is refused both writes by name, though
// the path names that very project.
func TestALegionSettingIsRefusedToAProjectScopedToken(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "a-token-that-may-not-point-dispatch-at-a-daemon"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	seedProject(t, rig, brokerTestProject, "Broker")

	for _, write := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPut, "/api/v1/projects/" + brokerTestProject + "/legion/daemon", map[string]any{"state_url": "https://legion.internal"}},
		{http.MethodDelete, "/api/v1/projects/" + brokerTestProject + "/legion/daemon", nil},
	} {
		refused := rig.serve(caller.presenting(t, write.method, write.path, token, write.body))
		if refused.Code != http.StatusForbidden {
			t.Fatalf("%s %s under a project-scoped token: status=%d body=%s, want 403",
				write.method, write.path, refused.Code, refused.Body.String())
		}
		refusal := decodeBody[refusalAnswer](t, refused)
		if refusal.Code != apicode.ProjectScopeDeployment.V1Name() {
			t.Errorf("%s %s refusal = %+v, want %s", write.method, write.path, refusal, apicode.ProjectScopeDeployment.V1Name())
		}
		if !strings.Contains(refusal.Error, write.method+" ") {
			t.Errorf("%s %s refusal %q does not name the route", write.method, write.path, refusal.Error)
		}
	}
}

// readLegionSetting is GET <prefix>/projects/{key}/legion/daemon's answer for project, which must
// be a 200.
func readLegionSetting(t *testing.T, handler http.Handler, prefix, project string) *httptest.ResponseRecorder {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, prefix+"/projects/"+project+"/legion/daemon", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's daemon under %s: status=%d body=%s", project, prefix, response.Code, response.Body.String())
	}
	return response
}

// legionCursorRow is the part of a project's Legion cursor a write of its setting moves: the
// daemon it follows, "" for none, and the store and the daemon it recorded as the ones before
// the write, nil for none.
type legionCursorRow struct {
	stateURL                          string
	previousStateID, previousStateURL *string
}

// legionCursorOf reads project's cursor.
func legionCursorOf(t *testing.T, database *store.Store, project string) legionCursorRow {
	t.Helper()
	var row legionCursorRow
	if err := database.Pool.QueryRow(t.Context(), `
		select state_url, previous_state_id, previous_state_url from legion_event_cursors where project = $1
	`, project).Scan(&row.stateURL, &row.previousStateID, &row.previousStateURL); err != nil {
		t.Fatalf("read the Legion cursor of %s: %v", project, err)
	}
	return row
}

// seedFollowedAddress leaves project as a good read of its address leaves it: its cursor follows
// stateURL in the store the read gave it.
func seedFollowedAddress(t *testing.T, database *store.Store, project, stateURL string) {
	t.Helper()
	legionExec(t, database, `insert into legion_event_cursors (project, state_url, run, last_seq, state_id, schema_version)
		values ($1, $2, 'run-1', 7, $3, 1)`, project, stateURL, snapshotStateID)
}

// retireLegionAddress retires project's typed address as its daemon's first good snapshot answer
// does (legion's retireAddress): the row stays, with retired_at and retired_updated_at set, the
// latter to the updated_at of the row it retired.
func retireLegionAddress(t *testing.T, database *store.Store, project string) {
	t.Helper()
	legionExec(t, database, `update legion_settings set retired_at = now(), retired_updated_at = updated_at where project = $1 and retired_at is null`, project)
}

// TestAGetOfARetiredAddressAnswersNull: once its daemon's first good snapshot answer retired a
// project's typed address, the setting's GET answers null in both versions, as it answers a
// project that names none, while a project whose address is still typed answers it. Two builds
// serve one database while a release rolls, and the release before this one writes a setting by
// moving its URL and updated_at alone, naming no retirement column: its write onto a retired
// address types the address again, so the GET answers it.
func TestAGetOfARetiredAddressAnswersNull(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedLegionProjects(t, handler, "INFRA", "CORE", "LINUX")
	nameLegionDaemon(t, handler, "INFRA", "https://legion-infra.internal")
	nameLegionDaemon(t, handler, "CORE", "https://legion-core.internal")
	nameLegionDaemon(t, handler, "LINUX", "https://legion-linux.internal")
	retireLegionAddress(t, database, "INFRA")
	retireLegionAddress(t, database, "LINUX")
	const earlierURL = "https://legion-linux-2.internal"
	legionExec(t, database, `update legion_settings set state_url = $2, updated_at = now() where project = $1`, "LINUX", earlierURL)

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		if got := strings.TrimSpace(readLegionSetting(t, handler, prefix, "INFRA").Body.String()); got != "null" {
			t.Errorf("GET %s/projects/INFRA/legion/daemon of a retired address answered %s, want null", prefix, got)
		}
		if core := decodeBody[legionSettingResponse](t, readLegionSetting(t, handler, prefix, "CORE")); core.StateURL != "https://legion-core.internal" {
			t.Errorf("GET %s/projects/CORE/legion/daemon of a typed address answered %+v, want it", prefix, core)
		}
		if linux := decodeBody[legionSettingResponse](t, readLegionSetting(t, handler, prefix, "LINUX")); linux.StateURL != earlierURL {
			t.Errorf("GET %s/projects/LINUX/legion/daemon after an earlier release wrote %s onto its retired address answered %+v, want that address", prefix, earlierURL, linux)
		}
	}
}

// TestAPutOnARetiredAddressWritesItAgain: a PUT names an address for a daemon whose release does
// not answer the snapshot request. Onto a retired address it writes that address again, typed:
// the retirement is cleared and the GET answers it. A PUT of the retired address itself keeps the
// cursor where it stands, its sequence and store, and owes the read of the address. A PUT of
// another URL onto a retired address, and a PUT of an address onto a project recorded from a
// snapshot, write another URL than the cursor follows, and reset the cursor as such a write does:
// it follows no daemon, and records the store it held and the daemon it followed, the retired
// address or the bus, as the ones before the write.
func TestAPutOnARetiredAddressWritesItAgain(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedLegionProjects(t, handler, "INFRA", "LINUX", "SNAP")
	const infraURL, linuxURL = "https://legion-infra.internal", "https://legion-linux.internal"
	for project, stateURL := range map[string]string{"INFRA": infraURL, "LINUX": linuxURL} {
		nameLegionDaemon(t, handler, project, stateURL)
		seedFollowedAddress(t, database, project, stateURL)
		retireLegionAddress(t, database, project)
	}
	seedSnapshotRecorded(t, database, "SNAP", seedLegionIssue(t, database, "SNAP", 1, "The worked issue", "a", nil, ""), time.Now().UTC())

	put := func(project, stateURL string) {
		t.Helper()
		written := dispatchRequest(t, handler, http.MethodPut, "/api/v2/projects/"+project+"/legion/daemon",
			map[string]any{"state_url": stateURL}, "alice")
		if written.Code != http.StatusOK {
			t.Fatalf("PUT %s's daemon %s: status=%d body=%s", project, stateURL, written.Code, written.Body.String())
		}
		if setting := decodeBody[legionSettingResponse](t, written); setting.StateURL != stateURL {
			t.Errorf("PUT %s's daemon %s answered %+v, want the URL it wrote", project, stateURL, setting)
		}
		if read := decodeBody[legionSettingResponse](t, readLegionSetting(t, handler, "/api/v1", project)); read.StateURL != stateURL {
			t.Errorf("GET %s's daemon after the PUT of %s answered %+v, want that URL", project, stateURL, read)
		}
		setting, err := legion.GetSettings(t.Context(), database.Pool, project)
		if err != nil || setting.RetiredAt != nil {
			t.Errorf("%s's setting after the PUT is %+v (%v), want it typed, with no retirement", project, setting, err)
		}
	}

	put("INFRA", infraURL)
	var lastSeq int64
	var stateURL, stateID string
	var owed []string
	if err := database.Pool.QueryRow(t.Context(), `
		select state_url, last_seq, state_id, read_reasons from legion_event_cursors where project = 'INFRA'
	`).Scan(&stateURL, &lastSeq, &stateID, &owed); err != nil {
		t.Fatalf("read INFRA's Legion cursor: %v", err)
	}
	if stateURL != infraURL || lastSeq != 7 || stateID != snapshotStateID || !slices.Equal(owed, []string{legion.ReadReasonAddress}) {
		t.Errorf("INFRA's cursor after a PUT of its retired address is following %q at %d in %q, owing %v; want it kept following %s at 7 in %s, owing the address read",
			stateURL, lastSeq, stateID, owed, infraURL, snapshotStateID)
	}

	const movedURL = "https://legion-linux-2.internal"
	put("LINUX", movedURL)
	if c := legionCursorOf(t, database, "LINUX"); c.stateURL != "" || c.previousStateID == nil || *c.previousStateID != snapshotStateID ||
		c.previousStateURL == nil || *c.previousStateURL != linuxURL {
		t.Errorf("LINUX's cursor after a PUT of another URL onto its retired address is %+v, want it reset: following no daemon, with its store recorded as %s's", c, linuxURL)
	}

	put("SNAP", "https://legion-snap.internal")
	if c := legionCursorOf(t, database, "SNAP"); c.stateURL != "" || c.previousStateID == nil || *c.previousStateID != snapshotStateID ||
		c.previousStateURL == nil || *c.previousStateURL != legion.BusIdentity {
		t.Errorf("SNAP's cursor after a PUT onto a project recorded from a snapshot is %+v, want it reset: following no daemon, with its store recorded as the bus's", c)
	}
}

// TestTheDeleteRouteForgetsASnapshotRecordedProject: a project recorded from its daemon's
// snapshot names no address, so the setting's GET answers it null, and the DELETE still forgets
// its daemon: 204, after which the board answers 404 LEGION_NOT_CONFIGURED, the issue's Legion read
// configured false, and the cursor follows no daemon and keeps no store as one of a daemon it
// followed, so the daemon's next state message makes a starting read. A second DELETE finds
// nothing to forget: 404 NOT_FOUND.
func TestTheDeleteRouteForgetsASnapshotRecordedProject(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedLegionProjects(t, handler, "SNAP")
	issue := seedLegionIssue(t, database, "SNAP", 1, "The worked issue", "a", nil, "")
	seedSnapshotRecorded(t, database, "SNAP", issue, time.Now().UTC())

	if got := strings.TrimSpace(readLegionSetting(t, handler, "/api/v2", "SNAP").Body.String()); got != "null" {
		t.Errorf("GET the daemon of a project recorded from a snapshot answered %s, want null: it names no address", got)
	}
	if board := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/SNAP/legion/board", nil, "alice"); board.Code != http.StatusOK {
		t.Fatalf("GET SNAP's board before the DELETE: status=%d body=%s, want 200", board.Code, board.Body.String())
	}

	if forgot := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/SNAP/legion/daemon", nil, "alice"); forgot.Code != http.StatusNoContent {
		t.Fatalf("DELETE SNAP's daemon: status=%d body=%s, want 204", forgot.Code, forgot.Body.String())
	}
	board := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/SNAP/legion/board", nil, "alice")
	if code, _ := refusalOf(t, board); board.Code != http.StatusNotFound || code != apicode.LegionNotConfigured.Name() {
		t.Errorf("GET SNAP's board after the DELETE: status=%d body=%s, want 404 %s", board.Code, board.Body.String(), apicode.LegionNotConfigured.Name())
	}
	if legionIssueOf(t, handler, issue).Configured {
		t.Errorf("%s's Legion read after the DELETE answers configured true, want false", issue)
	}
	if c := legionCursorOf(t, database, "SNAP"); c.stateURL != "" || c.previousStateID != nil || c.previousStateURL != nil {
		t.Errorf("SNAP's cursor after the DELETE is %+v, want it following no daemon and recording no store before it", c)
	}
	again := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/SNAP/legion/daemon", nil, "alice")
	if code, _ := refusalOf(t, again); again.Code != http.StatusNotFound || code != apicode.NotFound.Name() {
		t.Errorf("a second DELETE of SNAP's daemon: status=%d body=%s, want 404 %s", again.Code, again.Body.String(), apicode.NotFound.Name())
	}
}

// TestADeleteOfNothingAnswersNotFound: the DELETE answers 404 NOT_FOUND, in both versions, only
// where there is nothing to forget: NONE has no address and no cursor, and FORGOTTEN's cursor
// follows no daemon, as an earlier DELETE left it. NEVER's daemon never answered a snapshot
// request, and its cursor follows the bus to make the read it owes: that is a daemon to forget,
// so its DELETE is a 204 and its second one a 404.
func TestADeleteOfNothingAnswersNotFound(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedLegionProjects(t, handler, "NONE", "FORGOTTEN", "NEVER")
	legionExec(t, database, `insert into legion_event_cursors (project, state_url) values ('FORGOTTEN', '')`)
	seedNeverAnswered(t, database, "NEVER", time.Now().UTC())

	refused := func(prefix, project string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodDelete, prefix+"/projects/"+project+"/legion/daemon", nil, "alice")
		status, want := codeAnsweredOn(prefix, apicode.NotFound)
		if got, _ := refusalOf(t, response); response.Code != status || got != want {
			t.Errorf("DELETE %s/projects/%s/legion/daemon: status=%d body=%s, want %d %s", prefix, project, response.Code, response.Body.String(), status, want)
		}
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, project := range []string{"NONE", "FORGOTTEN"} {
			refused(prefix, project)
		}
	}
	if forgot := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/projects/NEVER/legion/daemon", nil, "alice"); forgot.Code != http.StatusNoContent {
		t.Errorf("DELETE NEVER's daemon, whose cursor follows the bus: status=%d body=%s, want 204", forgot.Code, forgot.Body.String())
	}
	refused("/api/v2", "NEVER")
}
