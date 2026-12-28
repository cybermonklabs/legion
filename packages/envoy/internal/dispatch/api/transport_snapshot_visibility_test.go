package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type transportSnapshotState struct {
	Role       string   `json:"role"`
	Isolation  string   `json:"isolation"`
	Sees       string   `json:"sees"`
	Person     string   `json:"person"`
	Session    string   `json:"session"`
	Project    string   `json:"project"`
	Open       string   `json:"open"`
	Superuser  bool     `json:"superuser"`
	Bypass     bool     `json:"bypass"`
	OwnsIssues bool     `json:"owns_issues"`
	Issues     []string `json:"issues"`
}

type transportSnapshotRead struct {
	reader    model.Actor
	grants    int
	protected int
	state     transportSnapshotState
	probeErr  error
	injected  bool
	injectErr error
	failure   string
	finished  bool
}

type transportSnapshotEndKey struct{}

type transportSnapshotTrace struct {
	mu       sync.Mutex
	active   map[*pgx.Conn]*transportSnapshotRead
	reads    []*transportSnapshotRead
	ordinary int
	armed    bool
	failure  string
	entered  chan model.Actor
	release  chan struct{}
}

func (h *transportSnapshotTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	sql := strings.ToLower(strings.Join(strings.Fields(data.SQL), " "))
	if strings.HasPrefix(sql, "begin isolation level repeatable read") {
		if reader, ok := model.SocketReader(ctx); ok {
			read := &transportSnapshotRead{reader: reader}
			h.mu.Lock()
			if h.active == nil {
				h.active = make(map[*pgx.Conn]*transportSnapshotRead)
			}
			h.active[conn] = read
			h.reads = append(h.reads, read)
			held := h.armed && reader.Viewer != nil && reader.Viewer.Person == snapshotReader
			if held {
				h.armed = false
				read.failure = h.failure
			}
			h.mu.Unlock()
			if held {
				h.entered <- reader
				select {
				case <-h.release:
				case <-ctx.Done():
				}
			}
		}
		return ctx
	}
	h.mu.Lock()
	read := h.active[conn]
	h.mu.Unlock()
	if sql == "commit" || sql == "rollback" {
		return context.WithValue(ctx, transportSnapshotEndKey{}, read)
	}
	if isViewerResolve(data.SQL) {
		h.grant(ctx, conn, read)
	}
	if read == nil || !(strings.Contains(sql, "from issues") || strings.Contains(sql, "from public.issues") ||
		strings.Contains(sql, "from legion_reads") || strings.Contains(sql, "from legion_current")) {
		return ctx
	}
	h.mu.Lock()
	read.protected++
	first := read.protected == 1
	h.mu.Unlock()
	if first {
		results, err := conn.PgConn().Exec(ctx, `select json_build_object(
			'role', current_user::text,
			'isolation', current_setting('transaction_isolation'),
			'sees', current_setting('dispatch.viewer_sees', true),
			'person', current_setting('dispatch.viewer_person', true),
			'session', current_setting('dispatch.viewer_session', true),
			'project', current_setting('dispatch.viewer_project', true),
			'open', current_setting('dispatch.viewer_open', true),
			'superuser', (select rolsuper from pg_roles where rolname = current_user),
			'bypass', (select rolbypassrls from pg_roles where rolname = current_user),
			'owns_issues', (select relowner = current_user::regrole from pg_class where oid = 'public.issues'::regclass),
			'issues', array(select key from public.issues order by key))::text`).ReadAll()
		var state transportSnapshotState
		if err == nil {
			if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
				err = fmt.Errorf("snapshot probe returned %d result sets instead of one scalar", len(results))
			} else {
				err = json.Unmarshal(results[0].Rows[0][0], &state)
			}
		}
		h.mu.Lock()
		read.state, read.probeErr = state, err
		h.mu.Unlock()
	}
	return ctx
}

func (h *transportSnapshotTrace) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if read, ok := ctx.Value(transportSnapshotEndKey{}).(*transportSnapshotRead); ok {
		h.mu.Lock()
		if read != nil {
			read.finished = true
		}
		if h.active[conn] == read {
			delete(h.active, conn)
		}
		h.mu.Unlock()
	}
}

func (h *transportSnapshotTrace) grant(ctx context.Context, conn *pgx.Conn, read *transportSnapshotRead) {
	h.mu.Lock()
	if read != nil {
		read.grants++
	} else if _, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok {
		h.ordinary++
	}
	fail := read != nil && read.failure == "grant_refresh" && !read.injected
	h.mu.Unlock()
	if fail {
		h.inject(ctx, conn, read)
	}
}

func (h *transportSnapshotTrace) inject(ctx context.Context, conn *pgx.Conn, read *transportSnapshotRead) {
	_, err := conn.PgConn().Exec(ctx, `select 1 / 0`).ReadAll()
	h.mu.Lock()
	read.injected, read.injectErr = true, err
	h.mu.Unlock()
}

func (h *transportSnapshotTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	h.mu.Lock()
	read := h.active[conn]
	h.mu.Unlock()
	callers, _ := store.CallersStatements(data.Batch)
	for _, query := range callers {
		if isViewerResolve(query.SQL) {
			h.grant(ctx, conn, read)
		}
	}
	h.mu.Lock()
	fail := read != nil && read.failure == "viewer_installation" && read.grants != 0 && !read.injected && len(callers) == 0
	h.mu.Unlock()
	if fail {
		h.inject(ctx, conn, read)
	}
	return ctx
}

func (*transportSnapshotTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*transportSnapshotTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (h *transportSnapshotTrace) recorded(person string) []transportSnapshotRead {
	h.mu.Lock()
	defer h.mu.Unlock()
	var reads []transportSnapshotRead
	for _, read := range h.reads {
		if read.reader.Viewer != nil && read.reader.Viewer.Person == person {
			reads = append(reads, *read)
		}
	}
	return reads
}

func requireTransportSnapshotState(t *testing.T, read transportSnapshotRead, person, sees, open string, issues []string) {
	t.Helper()
	state := read.state
	if read.probeErr != nil {
		t.Errorf("content snapshot probe failed: %v", read.probeErr)
	}
	if read.grants != 1 {
		t.Errorf("content snapshot resolved authoritative grants %d times, want once inside its own transaction", read.grants)
	}
	if state.Role != store.RequestRole || state.Isolation != "repeatable read" || state.Superuser || state.Bypass || state.OwnsIssues {
		t.Errorf("content snapshot role/isolation = %+v, want non-owner NOBYPASSRLS dispatch_app in repeatable read", state)
	}
	if state.Sees != sees || state.Person != person || state.Session != "" || state.Project != "" || state.Open != open {
		t.Errorf("content snapshot raw viewer = (%q, %q, %q, %q, %q), want (%q, %q, empty session, empty project, %q)",
			state.Sees, state.Person, state.Session, state.Project, state.Open, sees, person, open)
	}
	if !slices.Equal(state.Issues, issues) {
		t.Errorf("unfiltered issues in actual content snapshot = %v, want %v", state.Issues, issues)
	}
}

func TestTransportSnapshotsUseCurrentGrants(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{issueLegionKind, legionBoardView} {
		for _, change := range []string{"project_grants", "membership", "grant_refresh", "viewer_installation"} {
			t.Run(kind+"/"+change, func(t *testing.T) {
				system := storetest.Open(t)
				seedPeople(t, system, "alice", snapshotReader)
				hook := &transportSnapshotTrace{entered: make(chan model.Actor, 1), release: make(chan struct{})}
				release := sync.OnceFunc(func() { close(hook.release) })
				defer release()
				fake := clocktest.New(time.Now().UTC())
				rig := newLiveSocketRig(t, testServerOptions{
					store: tracePublicSocketStore(t, system, hook), clock: fake,
					liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
				}, nil)
				hub := rig.hubOnClock(fake)
				visible := createPlainIssue(t, rig.handler, "OPEN")
				hidden := createPlainIssue(t, rig.handler, "VAULT")
				seedLegionProjects(t, rig.handler, "SEALED")
				by := model.Actor{Kind: "user", ID: "alice"}
				accessWrite(t, system, "give the reader OPEN and keep an unrelated project private", func(tx pgx.Tx) error {
					if _, _, err := access.AddPrincipal(t.Context(), tx, rig.served.deps.Events, "OPEN", access.PrincipalPerson, snapshotReader, by); err != nil {
						return err
					}
					if _, _, err := access.SetOwner(t.Context(), tx, rig.served.deps.Events, "SEALED", "alice", by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "SEALED", model.ProjectPrivate, by, noWaitRestriction)
					return err
				})
				nameLegionDaemon(t, rig.handler, "OPEN", "http://legion-snapshot.internal:13370")
				at := fake.Now().Add(-time.Hour)
				for _, key := range []string{visible, hidden} {
					seedLegionObservation(t, system, "OPEN", key, legion.FieldPhase, `"admitted"`, at)
				}
				seedLegionObservation(t, system, "OPEN", visible, legion.FieldTree, fmt.Sprintf("%q", hidden), at)
				seedLegionObservation(t, system, "OPEN", legion.AdmissionKey, legion.FieldAdmission,
					fmt.Sprintf(`{"cap":2,"active":[%[1]q],"trees":[%[1]q],"waiting":[%[1]q,%[2]q],"blocked":[{"issue":%[2]q,"blockedBy":[%[1]q]}]}`, hidden, visible), at)
				awaitBackgroundWrites(t, rig.served)
				hook.mu.Lock()
				before := hook.ordinary
				hook.mu.Unlock()
				ordinary := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/issues/"+visible+"?exclude=artifacts", nil, snapshotReader)
				requireTaken(t, "ordinary authorized issue read", ordinary, http.StatusOK)
				hook.mu.Lock()
				resolved := hook.ordinary - before
				hook.mu.Unlock()
				if resolved != 1 {
					t.Fatalf("ordinary issue request resolved %d times, want one reused viewer", resolved)
				}
				view := legionIssueSubscription(visible)
				if kind == legionBoardView {
					view = legionView("OPEN")
				}
				client := rig.dialBuild(t, "dev", asUser(snapshotReader))
				hook.mu.Lock()
				hook.armed, hook.failure = true, change
				hook.mu.Unlock()
				start := hub.mark()
				client.send(t, deliverySubscribe("snapshot", view))
				admitted := testwait.Receive(t, "the socket content snapshot after its admission viewer was resolved", hook.entered)
				if admitted.Credential == nil || admitted.Viewer == nil || admitted.Viewer.Person != snapshotReader ||
					!slices.Equal(admitted.Viewer.Sees, []string{"OPEN", "VAULT"}) || !admitted.Viewer.Open {
					t.Fatalf("snapshot admission did not carry the earlier authenticated allow: %+v", admitted)
				}
				if change == "membership" {
					accessWrite(t, system, "restrict the socket reader before snapshot admission", func(tx pgx.Tx) error {
						_, err := access.SetMemberKind(t.Context(), tx, snapshotReader, model.MemberRestricted, noWaitRestriction)
						return err
					})
				} else {
					hideSocketProject(t, rig)
				}
				release()
				hub.waitFor(t, start, "the socket snapshot attempt to finish", func(note deliveryHubNote) bool {
					return note.what == "recompute end" && strings.HasPrefix(note.view, kind+"|")
				})
				reads := hook.recorded(snapshotReader)
				if len(reads) == 0 {
					t.Fatal("socket reached no independent content snapshot")
				}
				if change == "grant_refresh" || change == "viewer_installation" {
					read := reads[0]
					if !read.injected || read.injectErr == nil {
						t.Errorf("the actual %s boundary was not reached and failed by PostgreSQL: injected=%t err=%v", change, read.injected, read.injectErr)
					}
					if read.protected != 0 {
						t.Errorf("failed %s continued to %d protected content reads under an earlier allow", change, read.protected)
					}
				} else {
					open := "true"
					if change == "membership" {
						open = "false"
					}
					requireTransportSnapshotState(t, reads[0], snapshotReader, "OPEN", open, []string{visible})
					snapshot := client.snapshot(t, "snapshot")
					if strings.Contains(string(snapshot.Body), hidden) || !strings.Contains(string(snapshot.Body), visible) {
						t.Errorf("socket snapshot must retain %s and omit revoked %s: %s", visible, hidden, snapshot.Body)
					}
					for _, later := range hook.recorded(snapshotReader)[1:] {
						if later.finished && later.protected != 0 {
							requireTransportSnapshotState(t, later, snapshotReader, "OPEN", open, []string{visible})
						}
					}
				}
				owner := rig.dialBuild(t, "dev", asUser("alice"))
				owner.send(t, deliverySubscribe("authorized", view))
				control := owner.snapshot(t, "authorized")
				if !strings.Contains(string(control.Body), hidden) || !strings.Contains(string(control.Body), visible) {
					t.Fatalf("authorized socket must retain both fixture rows %s and %s: %s", visible, hidden, control.Body)
				}
				ownerReads := hook.recorded("alice")
				if len(ownerReads) == 0 {
					t.Fatal("authorized socket reached no content snapshot")
				}
				sees := store.EveryProjectTarget + ",OPEN,SEALED,VAULT"
				for _, read := range ownerReads {
					if read.finished && read.protected != 0 {
						requireTransportSnapshotState(t, read, "alice", sees, "true", []string{visible, hidden})
					}
				}
			})
		}
	}
}
