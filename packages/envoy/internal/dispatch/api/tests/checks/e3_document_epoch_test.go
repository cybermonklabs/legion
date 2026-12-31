//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestDocumentAdmissionRenewsSocketViewerAfterAnAccessNotice(t *testing.T) {
	t.Parallel()
	const (
		login       = "bob"
		roomProject = "OPEN"
		newProject  = "NEWPUBLIC"
	)
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	notices := apitest.NewNoticeHub(database)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: apitest.TracePublicSocketStore(t, database, gate), Notices: notices.Hub,
		DocumentSocket: true, CredentialCheck: time.Hour, Settle: time.Hour,
	})
	issue := testserver.CreatePlainIssue(t, handler, roomProject)
	document := testserver.CreateIssueDocument(t, handler, issue, "notes", "# Notes\n")
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)

	ready := make(chan struct{}, 1)
	notices.Hub.OnConnected(func() { apitest.SignalOnce(ready) })
	notices.Run(t)
	testwait.Receive(t, "the server to start listening for access notices", ready)

	ctx := testwait.Context(t)
	checkVisibility := func(when string, seesNew bool) {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve %s's project access %s: %v", login, when, err)
		}
		if !viewer.Open || viewer.AnyPrivate || !slices.Contains(viewer.Sees, roomProject) || slices.Contains(viewer.Sees, newProject) != seesNew {
			t.Fatalf("fixture %s: %s sees %v (open=%t, any private=%t); want an all-public viewer with %s and %s present=%t",
				when, login, viewer.Sees, viewer.Open, viewer.AnyPrivate, roomProject, newProject, seesNew)
		}
	}
	checkVisibility("before the upgrade", false)

	forRoom := func(query pgx.TraceQueryStartData, statement string) bool {
		return len(query.Args) == 1 && query.Args[0] == document.ID && strings.Contains(query.SQL, statement)
	}
	changed := make(chan error, 1)
	admission := make(chan model.Actor, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return forRoom(query, "select coalesce(a.project_key, ''), coalesce(p.visibility")
	}, func(context.Context, *pgx.Conn) {
		gate.Arm(func(query pgx.TraceQueryStartData) bool {
			return forRoom(query, "select coalesce(i.closed_at is null, true)")
		}, func(ctx context.Context, _ *pgx.Conn) {
			reader, _ := model.SocketReader(ctx)
			admission <- reader
		})
		epoch := api.ServerSocketAccessForTest(served).Epoch()
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee, visibility) values ($1, 'Later public project', 'alice', 'public')`, newProject); err != nil {
				return err
			}
			return store.AnnounceAccessChange(ctx, tx)
		}); err != nil {
			changed <- err
			return
		}
		select {
		case <-epoch:
			changed <- nil
		case <-ctx.Done():
			changed <- fmt.Errorf("wait for the access notice to expire the socket viewer: %w", ctx.Err())
		}
	})

	peer := apitest.OpenRigRoom(t, server, document.ID, apitest.AsUser(login), "the public document reader")
	apitest.RequireRoomOpen(t, "the document socket after the access notice", peer)
	select {
	case err := <-changed:
		if err != nil {
			t.Fatalf("change project access at the room-project guard: %v", err)
		}
	default:
		t.Fatal("the upgrade did not reach the room-project guard")
	}
	checkVisibility("after the notice", true)

	select {
	case reader := <-admission:
		if reader.Kind != "user" || reader.ID != login || reader.Viewer == nil || reader.Viewer.Person != login {
			t.Fatalf("document admission read as %+v with viewer %+v, want %s's viewer", reader, reader.Viewer, login)
		}
		if !slices.Contains(reader.Viewer.Sees, roomProject) || !slices.Contains(reader.Viewer.Sees, newProject) {
			t.Fatalf("document admission viewer sees %v after the access notice, want %s and %s", reader.Viewer.Sees, roomProject, newProject)
		}
	default:
		t.Fatal("the upgrade did not read the document's issue at admission")
	}
}
