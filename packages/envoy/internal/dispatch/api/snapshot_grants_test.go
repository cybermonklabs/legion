package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// snapshotReader is a full member who reads every public project and is listed on none: the
// reader each test below takes a project from between the sight gate's read of what it sees and
// the snapshot its route reads its rows in.
const snapshotReader = "bob@example.com"

// viewerReadKey marks, on a statement's context, a read of what a caller sees (isViewerResolve).
type viewerReadKey struct{}

// afterTheViewerRead is a tracer that runs act once, the first time after armed is set that a read
// of what a caller sees returns (isViewerResolve): the sight gate's read, which every route makes
// before its body is read and before its handler opens any snapshot. act runs in the test's own
// goroutine, the one that serves the request, so it may write through the server and fail t.
// reads counts every read of what a caller sees it traced.
type afterTheViewerRead struct {
	armed atomic.Bool
	ran   atomic.Bool
	act   func()
	reads atomic.Int64
}

func (h *afterTheViewerRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if isViewerResolve(data.SQL) {
		h.reads.Add(1)
		return context.WithValue(ctx, viewerReadKey{}, true)
	}
	return ctx
}

func (h *afterTheViewerRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if read, _ := ctx.Value(viewerReadKey{}).(bool); read && h.armed.CompareAndSwap(true, false) {
		h.act()
		h.ran.Store(true)
	}
}

// requireTwoViewerReads fails t unless send's request reads what its caller sees exactly twice:
// the sight gate's read, before the body, and the read of the snapshot the handler reads its rows
// in (snapshotViewerOf). A third read, outside the snapshot, fails, and so does a snapshot that
// reads none. It waits for the server's detached work before and after, so another request's read
// is not counted.
func requireTwoViewerReads(t *testing.T, served *server, hook *afterTheViewerRead, what string, send func() int) {
	t.Helper()
	awaitBackgroundWrites(t, served)
	before := hook.reads.Load()
	code := send()
	awaitBackgroundWrites(t, served)
	if reads := hook.reads.Load() - before; reads != 2 {
		t.Errorf("%s (status %d) read what its caller sees %d times, want 2: the gate's and its snapshot's", what, code, reads)
	}
}

// takeProjectFromTheReader makes project private, with the test's person as its owner, so the
// snapshot reader, listed on no project, no longer reads it.
func takeProjectFromTheReader(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	if err := takeProject(database, broker, project); err != nil {
		t.Fatal(err)
	}
}

// takeProject is takeProjectFromTheReader for a caller off the test's goroutine, which may not end
// the test: it answers what failed.
func takeProject(database *store.Store, broker *events.Broker, project string) error {
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the visibility write: %w", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(ctx, tx, broker, project, brokerTestPerson, by); err != nil {
		return fmt.Errorf("give %s to %s: %w", project, brokerTestPerson, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, broker, project, model.ProjectPrivate, by); err != nil {
		return fmt.Errorf("make %s private: %w", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the visibility write: %w", err)
	}
	return nil
}

// seedSnapshotReader records the snapshot reader as a full member.
func seedSnapshotReader(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the snapshot reader, a full member", `
		insert into people (email, member_kind) values ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, snapshotReader)
}

// A delivery rank holds the issues it reads to the grants of its own snapshot: the reader loses
// PRIV between the sight gate's read of what it sees and the rank's snapshot, and an issue of PRIV
// written after that, which lends its rank to the reader's issue, is not in the answer. The owner,
// who still reads PRIV, is lent that rank by the same request: the control that the lender is one
// the answer would name.
func TestADeliveryRankHoldsItsRowsToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const lenderTitle = "Lender written after the revoke"
	for _, version := range []string{"v1", "v2"} {
		for _, route := range []struct {
			name string
			path string
			body func(blocked string) any
		}{
			{"across", "/delivery-rank", func(blocked string) any { return deliveryRankOrderRequest{Issues: []string{blocked}} }},
			{"project", "/projects/" + brokerTestProject + "/delivery-rank", func(blocked string) any {
				return deliveryRankRequest{Returned: []string{}, Starting: []string{blocked}}
			}},
		} {
			t.Run(version+"/"+route.name, func(t *testing.T) {
				t.Parallel()
				hook := &afterTheViewerRead{}
				rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
				seedSnapshotReader(t, rig.database)
				blocked := rig.issue(t, brokerTestProject, "Blocked by a later lender", nil)
				setBoardRank(t, rig.database, blocked, "t")
				var lender string
				hook.act = func() {
					takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
					lender = rig.issue(t, privateTestProject, lenderTitle, map[string]any{"blocked_by": []string{blocked}})
					setBoardRank(t, rig.database, lender, "a")
				}
				path, body := "/api/"+version+route.path, route.body(blocked)
				hook.armed.Store(true)
				response := rig.serve(withPerson(brokerRequest(t, http.MethodPost, path, body, "", ""), snapshotReader))
				if !hook.ran.Load() {
					t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
						path, snapshotReader, response.Code, response.Body.String())
				}
				if response.Code != http.StatusOK {
					t.Fatalf("%s as %s: %d %s, want 200", path, snapshotReader, response.Code, response.Body.String())
				}
				for _, secret := range []string{lender, lenderTitle, privateTestProject} {
					if strings.Contains(response.Body.String(), secret) {
						t.Errorf("%s as %s, who lost %s before the rank's snapshot, names %q, written after: %s",
							path, snapshotReader, privateTestProject, secret, response.Body.String())
					}
				}
				owner := rig.asPerson(t, http.MethodPost, path, body)
				if owner.Code != http.StatusOK || !strings.Contains(owner.Body.String(), lender) {
					t.Fatalf("control: %s as %s, who reads %s: %d %s, want the lender %s in the answer",
						path, brokerTestPerson, privateTestProject, owner.Code, owner.Body.String(), lender)
				}
				requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
					return rig.asPerson(t, http.MethodPost, path, body).Code
				})
			})
		}
	}
}

// A read of a project's controller holds the project to the grants of the snapshot it reads the
// binding in: the reader loses the project between the sight gate's read of what it sees and that
// snapshot, and the binding written after is not answered; the project answers as one that does
// not exist. The owner reads the new binding: the control that it was written.
func TestAControllerReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot(t *testing.T) {
	t.Parallel()
	const before, after = "controller-before-the-revoke", "controller-after-the-revoke"
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			hook := &afterTheViewerRead{}
			rig := newControllerAPIRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			rig.publishRevision(t, brokerTestProject, nil, 0)
			rig.publishRevision(t, brokerTestProject, new(before), 1)
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, brokerTestProject)
				seedExec(t, rig.database, "a binding written after the revoke",
					`update project_controllers set session = $2, status_session = $2 where project_key = $1`, brokerTestProject, after)
			}
			path := "/api/" + version + "/projects/" + brokerTestProject + "/controller"
			hook.armed.Store(true)
			response := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			if !hook.ran.Load() {
				t.Fatalf("%s as %s read nothing of what its caller sees, so nothing was taken from it: %d %s",
					path, snapshotReader, response.Code, response.Body.String())
			}
			if strings.Contains(response.Body.String(), after) {
				t.Errorf("%s as %s, who lost %s before the binding's snapshot, answers the binding written after: %d %s",
					path, snapshotReader, brokerTestProject, response.Code, response.Body.String())
			}
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "PROJECT_NOT_FOUND") {
				t.Errorf("%s as %s: %d %s, want 404 PROJECT_NOT_FOUND, as for a project that does not exist",
					path, snapshotReader, response.Code, response.Body.String())
			}
			if owner := rig.readController(t, brokerTestProject); owner.Session == nil || *owner.Session != after {
				t.Fatalf("control: %s's read of the controller answers %+v, want the binding %s", brokerTestPerson, owner, after)
			}
			requireTwoViewerReads(t, rig.served, hook, path+" as "+brokerTestPerson, func() int {
				return rig.asPerson(t, http.MethodGet, path, nil).Code
			})
		})
	}
}

// TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld: snapshotViewerOf reads what the request's
// caller sees again, on the snapshot it is given, and answers that person's own read, which no
// project the caller lost since the gate's read is in. A project-scoped credential's write keeps
// the project its token lists on the context (holdListedProject, R-35), so the holds behind it
// (viewerFrom) read that project as the gate's read held it; a request with no hold holds none. A
// viewer held for no credential is answered as it stands, with no read; a context that carries no
// read, and a carried read that failed, fail closed.
func TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	reader := model.BrowserActor(snapshotReader)
	read := func(hold bool) (model.Viewer, model.Viewer) {
		t.Helper()
		ctx := withRequestViewer(context.Background(), reader)
		gate, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatalf("the gate's read of %s: %v", snapshotReader, err)
		}
		if hold {
			holdListedProject(ctx, gate, privateTestProject)
		}
		ctx, own, err := snapshotViewerOf(ctx, rig.database.Pool)
		if err != nil {
			t.Fatalf("the snapshot's read of %s: %v", snapshotReader, err)
		}
		held, carried := viewerFrom(ctx)
		if !carried {
			t.Fatalf("the context the snapshot's read answers carries no read")
		}
		return own, held
	}
	own, held := read(true)
	if slices.Contains(own.Sees, privateTestProject) || !slices.Contains(own.Sees, brokerTestProject) {
		t.Errorf("the snapshot's read answers %v, want %s's own read: %s and not %s", own.Sees, snapshotReader, brokerTestProject, privateTestProject)
	}
	if !slices.Contains(held.Sees, privateTestProject) {
		t.Errorf("the holds behind a token's write read %v after the snapshot's read, want the listed %s kept (R-35)", held.Sees, privateTestProject)
	}
	if _, unheld := read(false); slices.Contains(unheld.Sees, privateTestProject) {
		t.Errorf("control: a request that holds no project reads %v after the snapshot's read, want no %s", unheld.Sees, privateTestProject)
	}
	stands := model.Viewer{Sees: []string{brokerTestProject}, AnyPrivate: true}
	if _, viewer, err := snapshotViewerOf(withHeldViewer(context.Background(), stands), nil); err != nil || !slices.Equal(viewer.Sees, stands.Sees) {
		t.Errorf("a held viewer answers %v, %v, want %v as it stands, read on nothing", viewer.Sees, err, stands.Sees)
	}
	if _, _, err := snapshotViewerOf(context.Background(), rig.database.Pool); !errors.Is(err, errNoRequestViewer) {
		t.Errorf("a context that carries no read answers %v, want %v", err, errNoRequestViewer)
	}
	mismatched := withRequestViewer(withRequestViewer(context.Background(), reader), model.BrowserActor(brokerTestPerson))
	if _, _, err := snapshotViewerOf(mismatched, rig.database.Pool); !errors.Is(err, errViewerCallerMismatch) {
		t.Errorf("a carried read that failed answers %v, want %v", err, errViewerCallerMismatch)
	}
}
