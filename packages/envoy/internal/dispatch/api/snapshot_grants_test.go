package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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

const snapshotReader = "bob@example.com"

type viewerReadKey struct{}

type afterTheViewerRead struct {
	armed     atomic.Bool
	ran       atomic.Bool
	act       func()
	reads     atomic.Int64
	snapshots atomic.Int64
}

func (h *afterTheViewerRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, carried := ctx.Value(requestViewerKey{}).(*lazyViewer); carried &&
		(strings.HasPrefix(data.SQL, "begin isolation level repeatable read") || strings.HasPrefix(data.SQL, "begin isolation level serializable")) {
		h.snapshots.Add(1)
	}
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

func (h *afterTheViewerRead) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		ctx = h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: query.SQL})
	}
	return ctx
}

func (*afterTheViewerRead) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (h *afterTheViewerRead) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	h.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func requireTwoViewerReads(t *testing.T, served *server, hook *afterTheViewerRead, what string, send func() int) {
	t.Helper()
	awaitBackgroundWrites(t, served)
	before := hook.reads.Load()
	beforeSnapshots := hook.snapshots.Load()
	code := send()
	awaitBackgroundWrites(t, served)
	snapshots := hook.snapshots.Load() - beforeSnapshots
	if reads := hook.reads.Load() - before; snapshots == 0 || reads != 1+snapshots {
		t.Errorf("%s (status %d) resolved %d times for %d independent snapshots, want one ordinary resolution plus one per snapshot", what, code, reads, snapshots)
	}
}

func takeProjectFromTheReader(t *testing.T, database *store.Store, broker *events.Broker, project string) {
	t.Helper()
	makeProjectPrivateTo(t, database, broker, project, brokerTestPerson)
}

func makeProjectPrivateTo(t *testing.T, database *store.Store, broker *events.Broker, project, owner string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the visibility write: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(ctx, tx, broker, project, owner, by); err != nil {
		t.Fatalf("give %s to %s: %v", project, owner, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, broker, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the visibility write: %v", err)
	}
}

func seedSnapshotReader(t *testing.T, database *store.Store) {
	t.Helper()
	seedExec(t, database, "the snapshot reader, a full member", `
		insert into people (email, member_kind) values ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind
	`, snapshotReader)
}

type beforeReferenceSnapshot struct{ afterTheViewerRead }

func (h *beforeReferenceSnapshot) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok &&
		strings.HasPrefix(data.SQL, "begin isolation level repeatable read") && h.armed.CompareAndSwap(true, false) {
		h.act()
		h.ran.Store(true)
	}
	return h.afterTheViewerRead.TraceQueryStart(ctx, conn, data)
}

func (*beforeReferenceSnapshot) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (*beforeReferenceSnapshot) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestReferenceSnapshotsRecheckTheirTargets(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"plain", "graph", "counts", "in", "out", "links", "linked_from", "members", "document-v1", "document-v2"} {
		t.Run(route, func(t *testing.T) {
			hook := &beforeReferenceSnapshot{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			target := rig.issue(t, privateTestProject, "Target of the read", map[string]any{"spec": "# Initial document\n"})
			other := rig.issue(t, brokerTestProject, "Visible issue", map[string]any{"spec": "# Visible member\n"})
			path := "/api/v1/issues/" + target + "/references"
			document := strings.HasPrefix(route, "document-")
			switch route {
			case "graph":
				path += "?graph=true"
			case "counts":
				path += "?counts=only"
			case "in", "out":
				path += "?direction=" + route
			case "links", "linked_from", "members":
				path = "/api/v2/issues/" + target + "/references?relation=" + route
			case "document-v1", "document-v2":
				path = "/api/" + strings.TrimPrefix(route, "document-") + "/references?to=" + url.QueryEscape("dispatch://"+target+"/spec")
				if route == "document-v1" {
					path += "&since=0"
				}
			}
			read := func(tag string) *httptest.ResponseRecorder {
				req := withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader)
				if tag != "" {
					req.Header.Set("If-None-Match", tag)
				}
				return rig.serve(req)
			}
			first := read("")
			requireTaken(t, "visible target", first, http.StatusOK)
			tag := first.Header().Get("ETag")
			if !document || tag != "" {
				if tag == "" {
					t.Fatal("missing stable validator")
				}
				requireTaken(t, "unchanged target", read(tag), http.StatusNotModified)
			}
			hook.act = func() {
				takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
				switch route {
				case "in", "linked_from":
					createReferenceAPIComment(t, rig.handler, other, "See dispatch://"+target)
				case "document-v1", "document-v2":
					createReferenceAPIComment(t, rig.handler, other, "See dispatch://"+target+"/spec")
				default:
					createReferenceAPIComment(t, rig.handler, target, "See dispatch://"+other+" and dispatch://"+other+"/spec")
				}
			}
			before := hook.reads.Load()
			hook.armed.Store(true)
			lost := read(tag)
			if !hook.ran.Load() || hook.reads.Load() <= before {
				t.Fatalf("request never reached its reader snapshot: %d %s", lost.Code, lost.Body)
			}
			if lost.Code != http.StatusNotFound || lost.Header().Get("ETag") != "" || strings.Contains(lost.Body.String(), other) {
				t.Errorf("target revoked before snapshot: status=%d, validator=%q", lost.Code, lost.Header().Get("ETag"))
			}
			hidden := read("")
			requireTaken(t, "target stays hidden", hidden, http.StatusNotFound)
			if lost.Body.String() != hidden.Body.String() {
				t.Errorf("snapshot refusal %s differs from the usual hidden response %s", lost.Body, hidden.Body)
			}
			owner := rig.asPerson(t, http.MethodGet, path, nil)
			requireTaken(t, "unchanged owner access", owner, http.StatusOK)
			if first.Body.String() == owner.Body.String() {
				t.Fatal("owner did not observe the post-revocation citation")
			}
		})
	}
}

func TestRawReferencesRecheckMembershipDespiteAnExplicitGrant(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			hook := &beforeReferenceSnapshot{}
			rig := newPrivateProjectRig(t, testServerOptions{tracer: hook})
			seedSnapshotReader(t, rig.database)
			target := rig.issue(t, privateTestProject, "Granted target", nil)
			rig.makePrivate(t)
			ctx := t.Context()
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			by := model.Actor{Kind: "user", ID: brokerTestPerson}
			if _, _, err := access.AddPrincipal(ctx, tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, snapshotReader, by); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			read := func(path string) *httptest.ResponseRecorder {
				return rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), snapshotReader))
			}
			raw := "/api/" + version + "/references?to=" + url.QueryEscape("dispatch://"+target)
			requireTaken(t, "full member reads the raw graph", read(raw), http.StatusOK)
			hook.act = func() {
				seedExec(t, rig.database, "keep the project grant but end full membership",
					"update people set member_kind = 'restricted' where email = $1", snapshotReader)
			}
			hook.armed.Store(true)
			changed := read(raw)
			if !hook.ran.Load() {
				t.Fatal("grant never changed before the snapshot")
			}
			restricted := read(raw)
			requireTaken(t, "ordinary restricted refusal", restricted, http.StatusForbidden)
			if changed.Code != restricted.Code || changed.Body.String() != restricted.Body.String() || changed.Header().Get("ETag") != "" {
				t.Errorf("the raw snapshot did not enforce restricted membership: %d, expected %d %s", changed.Code, restricted.Code, restricted.Body)
			}
			for _, path := range []string{"/api/v1/issues/" + target + "/references?graph=true", "/api/v2/issues/" + target + "/references?relation=links"} {
				requireTaken(t, "the same project grant still permits scoped reads", read(path), http.StatusOK)
			}
		})
	}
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

func TestASnapshotsReadOfTheCallerKeepsWhatTheGatesReadHeld(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedSnapshotReader(t, rig.database)
	takeProjectFromTheReader(t, rig.database, rig.deps.Events, privateTestProject)
	reader := model.BrowserActor(snapshotReader)
	read := func(hold, transaction bool) (model.Viewer, model.Viewer) {
		t.Helper()
		ctx := withRequestViewer(context.Background(), reader)
		gate, err := rig.served.requestViewer(ctx)
		if err != nil {
			t.Fatalf("the gate's read of %s: %v", snapshotReader, err)
		}
		if hold {
			holdListedProject(ctx, gate, privateTestProject)
		}
		var q store.Queryer = rig.database.Pool
		if transaction {
			tx, err := rig.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.WithoutCancel(ctx))
			q = tx
		}
		ctx, own, err := snapshotViewerOf(ctx, q)
		if err != nil {
			t.Fatalf("the snapshot's read of %s: %v", snapshotReader, err)
		}
		held, resolved := resolvedViewer(ctx, true)
		if !resolved {
			t.Fatalf("the context the snapshot's read answers carries no read")
		}
		return own, held
	}
	for _, transaction := range []bool{true, false} {
		own, held := read(true, transaction)
		if slices.Contains(own.Sees, privateTestProject) || !slices.Contains(own.Sees, brokerTestProject) {
			t.Errorf("transaction %t: the snapshot's read answers %v, want %s's own read: %s and not %s", transaction, own.Sees, snapshotReader, brokerTestProject, privateTestProject)
		}
		if slices.Contains(held.Sees, privateTestProject) || !slices.Equal(held.Sees, own.Sees) {
			t.Errorf("transaction %t: the snapshot context kept a write-only listed hold: %v, want raw %v", transaction, held.Sees, own.Sees)
		}
		if _, unheld := read(false, transaction); slices.Contains(unheld.Sees, privateTestProject) {
			t.Errorf("control, transaction %t: a request that holds no project reads %v after the snapshot's read, want no %s", transaction, unheld.Sees, privateTestProject)
		}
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
