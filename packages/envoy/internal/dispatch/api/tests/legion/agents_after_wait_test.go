//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	againLeaves, againStays, againUnplaced = "session-of-SEEN-0001", "session-of-OTHER-0001", "session-of-no-project"
	againLeavingPod, againStayingPod       = "example-pod-a", "example-pod-b"
	againRole                              = "legion-seen-tester"
)

const fileOfSession = `insert into artifacts (session_id, slug, name, kind, created_by)
	values ($1, 'photo-png', 'photo.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))`

// newAgainRig lists a session of SEEN, one of OTHER and one that no project is recorded for, which makes each read of them
// ask for the pod bindings. turn makes SEEN private.
func newAgainRig(t *testing.T, reader *eventfulPodReader, database *store.Store) (f *testserver.SightFixture, read func(target string) string, turn func()) {
	t.Helper()
	session := func(id, role string) string {
		return fmt.Sprintf(`{"session_id":%q,"title":"title of %s","machine_id":"example-listener","roles":[%s],"last_seen":200,"topics":["notifications.dispatch.issue.>"]}`, id, id, role)
	}
	listener := agentPodTestServer(t, `[`+session(againLeaves, `"`+againRole+`"`)+`,`+session(againStays, `"`+againRole+`"`)+`,`+session(againUnplaced, ``)+`]`)
	reader.BindingsField = map[string]podview.Binding{againLeaves: {Pod: againLeavingPod}, againStays: {Pod: againStayingPod}}
	f = testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, PodView: reader}), nil)
	testserver.CreateTestIssue(t, f.Rig.Handler, "OTHER", "An issue of another project")
	for id, project := range map[string]string{againLeaves: apitest.SightSeen, againStays: "OTHER"} {
		apitest.SeedExec(t, f.Rig.Database, "place a session in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, id, project)
	}
	for _, id := range []string{againLeaves, againStays, againUnplaced} {
		apitest.SeedExec(t, f.Rig.Database, "a file of a session, which makes it a known one", fileOfSession, id)
	}
	read = func(target string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightOutsider)
		apitest.WantStatus(t, "GET "+target, response, http.StatusOK)
		return response.Body.String()
	}
	return f, read, func() {
		apitest.AccessWrite(t, f.Rig.Database, "make SEEN private", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, f.Rig.Deps.Events, apitest.SightSeen, model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
		api.ServerSocketAccessForTest(f.Rig.Served).Invalidate()
	}
}

// Each read names againUnplaced, so it asks for the bindings also where it brings no pod.
func TestAReadOfAgentsDecidesAgainAfterEachWait(t *testing.T) {
	t.Parallel()
	ids := "id=" + strings.Join([]string{againLeaves, againStays, againUnplaced}, "&id=")
	byRole := "role=" + againRole
	type read struct {
		target string
		// stays is whether the session of OTHER is still in the answer, which one that is asked for by its role is not.
		stays bool
	}
	reads := []read{
		{"/api/v1/agents", true},
		{"/api/v2/agents", true},
		{"/api/v2/agents?ids=" + strings.Join([]string{againLeaves, againStays, againUnplaced}, ","), true},
		{"/api/v2/agents?ids=" + againUnplaced + "&" + byRole, false},
		{"/api/v1/issues/{key}/subscribers", true},
		{"/api/v2/issues/{key}/subscribers", true},
		{"/api/v1/agents/known?" + ids, true},
		{"/api/v2/known-sessions?" + ids, true},
	}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		reads = append(reads, read{version + "/agents/states?" + ids, true}, read{version + "/agents/states?id=" + againUnplaced + "&" + byRole, false},
			read{version + "/agents/pods?" + ids, true})
	}
	check := func(t *testing.T, asked read, during func(reader *eventfulPodReader, event func())) {
		t.Parallel()
		reader := &eventfulPodReader{}
		f, get, turn := newAgainRig(t, reader, nil)
		target := strings.ReplaceAll(asked.target, "{key}", f.Seen.Issue)
		if before := get(target); !strings.Contains(before, `"`+againLeaves+`"`) || !strings.Contains(before, `"`+againStays+`"`) {
			t.Fatalf("UNKNOWN: before the change GET %s answers %s, want both placed sessions in it", target, before)
		}
		happened := false
		during(reader, func() { turn(); happened = true })
		after := get(target)
		if !happened {
			t.Fatalf("UNKNOWN: GET %s did not make the wait that the change happens in", target)
		}
		for _, left := range []string{againLeaves, againLeavingPod, againRole} {
			if strings.Contains(after, `"`+left+`"`) {
				t.Errorf("GET %s still holds %q after the wait: %s", target, left, after)
			}
		}
		if stays := strings.Contains(after, `"`+againStays+`"`); stays != asked.stays {
			t.Errorf("GET %s holds %s after the wait: %t, want %t: %s", target, againStays, stays, asked.stays, after)
		}
	}
	for _, asked := range reads {
		t.Run("the bindings, "+asked.target, func(t *testing.T) {
			check(t, asked, func(reader *eventfulPodReader, event func()) { reader.atBindings = event })
		})
		if strings.Contains(asked.target, "/agents/pods") {
			t.Run("the series, "+asked.target, func(t *testing.T) {
				check(t, asked, func(reader *eventfulPodReader, event func()) { reader.atSeries = event })
			})
		}
	}
}

// failingViewerReads closes the connection of each read of what a caller sees, once it is on.
type failingViewerReads struct{ on atomic.Bool }

func (reads *failingViewerReads) TraceQueryStart(ctx context.Context, conn *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if reads.on.Load() && strings.Contains(query.SQL, "VisibleProjectsSQL") {
		_ = conn.Close(ctx)
	}
	return ctx
}

func (*failingViewerReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// These routes read their rows after the wait, so none of them answers by what it read of its caller before.
func TestAReadOfAgentsIsAnErrorWhereItsCallerCannotBeReadAfterTheWait(t *testing.T) {
	t.Parallel()
	comma, each := strings.Join([]string{againStays, againUnplaced}, ","), "id="+againStays+"&id="+againUnplaced
	bringsPods := []string{"/api/v2/agents?include=pod&ids=" + comma, "/api/v1/agents/pods?" + each, "/api/v2/agents/pods?" + each}
	for name, world := range map[string]struct {
		public, atSeries bool
		targets          []string
	}{
		"every project is public, at the bindings": {true, false, bringsPods},
		"every project is public, at the series":   {true, true, bringsPods},
		"a project is private, at the bindings":    {false, false, append([]string{"/api/v1/agents", "/api/v2/agents", "/api/v2/agents/states?" + each}, bringsPods...)},
	} {
		for _, target := range world.targets {
			t.Run(name+", "+target, func(t *testing.T) {
				t.Parallel()
				reader, reads := &eventfulPodReader{}, &failingViewerReads{}
				f, read, _ := newAgainRig(t, reader, apitest.TracePublicSocketStore(t, storetest.Open(t), reads))
				if world.public {
					apitest.SeedExec(t, f.Rig.Database, "every project is public", `update projects set visibility = 'public'`)
				}
				read(target)
				fail := func() { reads.on.Store(true) }
				if world.atSeries {
					reader.atSeries = fail
				} else {
					reader.atBindings = fail
				}
				response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightOutsider)
				if !reads.on.Load() {
					t.Fatalf("UNKNOWN: GET %s did not make the wait that the failure happens in", target)
				}
				if response.Code < http.StatusInternalServerError || strings.Contains(response.Body.String(), againStays) {
					t.Errorf("GET %s answers %d %s, want an error that names no session", target, response.Code, response.Body)
				}
			})
		}
	}
}

func TestTheBindingsAreReadOnlyWhereAPodCanAddASession(t *testing.T) {
	t.Parallel()
	const own, used, ended, never = "session-in-own-pod", "session-that-used-HIDDEN", "session-of-HIDDEN-ended", "session-never"
	listed := []string{apitest.SightHiddenSession, own, used}
	rows := make([]string, len(listed))
	bindings := map[string]podview.Binding{}
	for index, id := range listed {
		rows[index] = fmt.Sprintf(`{"session_id":%q,"title":"title of %s","machine_id":"example-listener","roles":[],"last_seen":200}`, id, id)
		bindings[id] = podview.Binding{Pod: "pod-of-" + id, Owner: apitest.SightOutsider}
	}
	listener := agentPodTestServer(t, `[`+strings.Join(rows, ",")+`]`)
	reader := &eventfulPodReader{FakePodReader: apitest.FakePodReader{BindingsField: bindings}}
	f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), nil)
	apitest.SeedExec(t, f.Rig.Database, "a project that a session used", `insert into agent_sessions (id, target_project_keys) values ($1, '{HIDDEN}')`, used)
	apitest.SeedExec(t, f.Rig.Database, "the project of the ended session", `insert into session_projects (session_id, project_key) values ($1, $2)`, ended, apitest.SightHidden)
	apitest.SeedExec(t, f.Rig.Database, "a file of the ended session", fileOfSession, ended)
	for _, read := range []string{
		"/api/v1/agents/states?id=", "/api/v2/agents/states?id=", "/api/v2/agents?ids=", "/api/v2/agents?include=pod&ids=",
		"/api/v1/agents/pods?id=", "/api/v2/agents/pods?id=", "/api/v1/agents/known?id=", "/api/v2/known-sessions?id=",
	} {
		answer := func(id string) (body string, asked int) {
			t.Helper()
			before := reader.bindingReads
			response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, read+id, nil, apitest.SightOutsider)
			apitest.WantStatus(t, "GET "+read+id, response, http.StatusOK)
			return response.Body.String(), reader.bindingReads - before
		}
		unknown, asked := answer(never)
		if asked != 0 {
			t.Errorf("GET %s%s asks %d times which session runs in which pod, want 0", read, never, asked)
		}
		if body, asked := answer(own); asked != 1 || !strings.Contains(body, `"`+own+`"`) {
			t.Errorf("GET %s%s asks %d times and answers %s, want 1 and the session", read, own, asked, body)
		}
		for _, id := range []string{apitest.SightHiddenSession, used, ended} {
			if body, asked := answer(id); asked != 0 || body != unknown {
				t.Errorf("GET %s%s asks %d times which session runs in which pod and answers %s, want 0 and %s", read, id, asked, body, unknown)
			}
		}
	}
}

// The reader is a restricted member: a full member has a session with a stored owner and no project in each list anyway.
func TestAStoredOwnerSaysWhetherAPodCanAddASession(t *testing.T) {
	t.Parallel()
	const inPod = "session-in-a-pod"
	for name, tc := range map[string]struct {
		storedOwner string
		adds        bool
	}{
		"no stored owner":                     {"", true},
		"the stored owner is the pod's owner": {apitest.SightRestricted, true},
		"the stored owner is somebody else":   {apitest.SightControl, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			listener := agentPodTestServer(t, `[{"session_id":"`+inPod+`","machine_id":"example-listener","last_seen":200,"topics":["notifications.dispatch.issue.>"]}]`)
			reader := &eventfulPodReader{FakePodReader: apitest.FakePodReader{BindingsField: map[string]podview.Binding{inPod: {Pod: "a-pod", Owner: apitest.SightRestricted}}}}
			f := testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: listener.URL, PodView: reader}), nil)
			if tc.storedOwner != "" {
				apitest.SeedExec(t, f.Rig.Database, "the stored owner of the session", `insert into session_owners (session_id, login) values ($1, $2)`, inPod, tc.storedOwner)
			}
			want := 0
			if tc.adds {
				want = 1
			}
			for _, version := range []string{"/api/v1", "/api/v2"} {
				target, before := version+"/issues/"+f.Seen.Issue+"/subscribers", reader.bindingReads
				response := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, target, nil, apitest.SightRestricted)
				apitest.WantStatus(t, "GET "+target, response, http.StatusOK)
				if asked := reader.bindingReads - before; asked != want {
					t.Errorf("GET %s asks %d times which session runs in which pod, want %d", target, asked, want)
				}
				if listed := strings.Contains(response.Body.String(), `"`+inPod+`"`); listed != tc.adds {
					t.Errorf("GET %s lists the session: %t, want %t: %s", target, listed, tc.adds, response.Body)
				}
			}
		})
	}
}

// A session that joins the list during the read of the pods was not asked for, and one that leaves it takes what could not
// be read with it.
func TestUnreadNamesPodWhereAListedSessionWasNotAskedFor(t *testing.T) {
	t.Parallel()
	list := func(t *testing.T, read func(string) string) (answer agentsListAnswer) {
		t.Helper()
		body := read("/api/v2/agents?include=pod&ids=" + againLeaves + "," + againStays)
		if err := json.Unmarshal([]byte(body), &answer); err != nil {
			t.Fatalf("decode the list %s: %v", body, err)
		}
		return answer
	}
	t.Run("a session joins the list", func(t *testing.T) {
		t.Parallel()
		reader := &eventfulPodReader{}
		f, read, turn := newAgainRig(t, reader, nil)
		turn()
		if before := list(t, read); !slices.Equal(before.sessionIDs(), []string{againStays}) || before.Unread != nil {
			t.Fatalf("UNKNOWN: before the session joins, the list is %+v, want %s alone and nothing unread", before, againStays)
		}
		reader.atSeries = func() {
			apitest.SeedExec(t, f.Rig.Database, "make SEEN public again", `update projects set visibility = 'public' where key = $1`, apitest.SightSeen)
		}
		after := list(t, read)
		joined, listed := after.item(againLeaves)
		stays, _ := after.item(againStays)
		if !listed || joined["pod"] != nil || stays["pod"] == nil || !slices.Equal(after.Unread, []string{"pod"}) {
			t.Errorf("the list is %+v, want %s without its pod, %s with its pod, and pod unread", after, againLeaves, againStays)
		}
	})
	t.Run("the one session with a pod leaves the list of a failed read", func(t *testing.T) {
		t.Parallel()
		reader := &eventfulPodReader{FakePodReader: apitest.FakePodReader{Err: errors.New("Monitoring failed")}}
		_, read, turn := newAgainRig(t, reader, nil)
		delete(reader.BindingsField, againStays)
		if before := list(t, read); before.Total != 2 || !slices.Equal(before.Unread, []string{"pod"}) {
			t.Fatalf("UNKNOWN: before the session leaves, the list is %+v, want both and pod unread", before)
		}
		reader.atSeries = turn
		if after := list(t, read); !slices.Equal(after.sessionIDs(), []string{againStays}) || after.Unread != nil {
			t.Errorf("the list is %+v, want %s, which runs in no pod, and nothing unread", after, againStays)
		}
	})
}

func TestTheAgentsListReadsThePodsOfItsPageAlone(t *testing.T) {
	t.Parallel()
	var sessions []map[string]any
	var ids []string
	bindings := map[string]podview.Binding{}
	for index := range contracts.KnownSessionsMax {
		id := fmt.Sprintf("ses-many-%03d", index)
		ids, sessions = append(ids, id), append(sessions, apitest.StatesSession(id, apitest.StatesSeen))
		bindings[id] = podview.Binding{Pod: "pod-of-" + id}
	}
	reader := &eventfulPodReader{FakePodReader: apitest.FakePodReader{BindingsField: bindings}}
	rig := newAgentsListRig(t, testserver.TestServerOptions{PodView: reader}, sessions...)
	for query, want := range map[string][]string{
		"ids=" + strings.Join(ids, ","):                   ids[:core.DefaultListLimit],
		"limit=7&offset=90&ids=" + strings.Join(ids, ","): ids[90:97],
		"offset=1&ids=" + ids[0]:                          nil,
	} {
		before, bindingReads := len(reader.Asked), reader.bindingReads
		answer := rig.list(t, "include=pod&"+query)
		var asked []string
		for _, sessions := range reader.Asked[before:] {
			for _, session := range sessions {
				asked = append(asked, session.ID)
			}
		}
		if !slices.Equal(asked, want) || (reader.bindingReads > bindingReads) != (want != nil) || answer.Unread != nil {
			t.Errorf("GET /api/v2/agents?include=pod&%.40s… reads the pods of %v and could not read %v, want those of its page: %v", query, asked, answer.Unread, want)
		}
	}
}
