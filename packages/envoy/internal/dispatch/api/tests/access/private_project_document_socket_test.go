//go:build testhooks

package access_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The first project read after access changes drops the two sockets that lost access without
// a close frame and leaves the owner's open. Each socket checks and reads its project at the same
// moments, a roomReadInterval apart, and the access writes come between two of them. The reads at
// the first moment after the writes are held (lockArtifacts) until every socket's check there has
// returned, since a socket whose read refuses before its check answers closes without taking that
// answer, which heartbeatChecks then never counts; the server's bound on a check and a read
// (socketCheckBound) is an hour, so a held read ends only with its answer.
func TestAnOpenDocumentSocketClosesOnceItsPersonNoLongerReadsTheProject(t *testing.T) {
	t.Parallel()
	testDocumentSocketProjectLoss(t, false)
}

func TestADocumentSocketRefusesUpdatesBeforeItsNextProjectRead(t *testing.T) {
	t.Parallel()
	testDocumentSocketProjectLoss(t, true)
}

func TestADocumentSocketProjectReadLogsADatabaseErrorUnlessItsClientLeft(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	for _, row := range []struct {
		name   string
		of     func(context.Context) context.Context
		errors int
	}{
		{"a read that ends for another reason", func(ctx context.Context) context.Context { return ctx }, 1},
		{"a read that ends with its socket", accesslog.EndsWithItsClient, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var log bytes.Buffer
			server := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: rig.Database, Logger: slog.New(slog.NewJSONHandler(&log, nil))}})
			request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+rig.Private.Document, nil)
			request.SetPathValue("room", rig.Private.Document)
			ctx, err := documents.WithDocumentSocketCallerForTest(request.Context(), docs.PersonCaller(apitest.BrokerTestPerson), model.BrowserActor(apitest.BrokerTestPerson))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(ctx)
			cancel()
			if err := api.ServerDocumentSocketStillReadsRoomForTest(server, request.WithContext(row.of(ctx))); err == nil {
				t.Fatal("the canceled database read succeeded")
			}
			if got := strings.Count(log.String(), `"level":"ERROR"`); got != row.errors {
				t.Fatalf("the failed project read logged %d ERROR lines, want %d: %s", got, row.errors, &log)
			}
		})
	}
}

// TestTheCheckOfAnOpenDocumentCarriesItsRuleInItsStatement checks on a pool that no row policy holds. So the one statement of a
// check must read what its reader may see now, and judge the document by it.
func TestTheCheckOfAnOpenDocumentCarriesItsRuleInItsStatement(t *testing.T) {
	t.Parallel()
	const newcomer = "newcomer@example.com"
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	testserver.SeedMember(t, rig.Database, rig.Deps, newcomer, "full", "")
	statements := &apitest.PoolStatements{}
	server := api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{Store: storetest.TracedStore(t, rig.Database, statements)}})
	admitted := func(login, room string) *http.Request {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/ws/doc/"+room, nil)
		request.SetPathValue("room", room)
		ctx, err := documents.WithDocumentSocketCallerForTest(request.Context(), docs.PersonCaller(login), model.BrowserActor(login))
		if err != nil {
			t.Fatal(err)
		}
		return request.WithContext(ctx)
	}
	check := func(what string, socket *http.Request, reads bool) {
		t.Helper()
		from := statements.Count()
		err := api.ServerDocumentSocketStillReadsRoomForTest(server, socket)
		if sent := statements.Since(from); len(sent) != 1 {
			t.Errorf("the check of %s sent %d statements, want one that holds the whole rule: %+v", what, len(sent), sent)
		}
		if reads {
			if err != nil {
				t.Errorf("the check of %s: %v, want the document still read", what, err)
			}
			return
		}
		if refused, ok := errors.AsType[*apicode.Refused](err); !ok || refused.Code != apicode.ArtifactNotFound {
			t.Errorf("the check of %s: %v, want %s", what, err, apicode.ArtifactNotFound.Name())
		}
	}
	listed := admitted(apitest.ListedPerson, rig.Private.Document)
	unlisted := admitted(newcomer, rig.Private.Document)
	public := admitted(apitest.UnlistedPerson, rig.Public.Document)
	check("the listed person's private document", listed, true)
	check("the unlisted person's private document", unlisted, false)
	check("a full member's public document", public, true)

	testserver.SeedMember(t, rig.Database, rig.Deps, limitedReader, "restricted", apitest.BrokerTestProject)
	others := documentOfAgent(t, rig, "an-agent-of-alice", apitest.BrokerTestPerson)
	own := documentOfAgent(t, rig, "an-agent-of-the-limited-member", limitedReader)
	check("a document of the limited member's own project", admitted(limitedReader, rig.Public.Document), true)
	check("a document of a project that the limited member is not on the list of", admitted(limitedReader, rig.Private.Document), false)
	check("a document of the limited member's own agent", admitted(limitedReader, own), true)
	check("a document of another person's agent, for a limited member", admitted(limitedReader, others), false)
	check("a document of another person's agent, for a full member", admitted(apitest.UnlistedPerson, others), true)
	hidden := documentOfHiddenAgent(t, rig)
	check("a document of an agent of the private project, for a full member who is not on its list", admitted(apitest.UnlistedPerson, hidden), false)
	check("a document of an agent of the private project, for the listed person", admitted(apitest.ListedPerson, hidden), true)

	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "exchange the two persons on the private project's list", func(tx pgx.Tx) error {
		if _, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson, by); err != nil {
			return err
		}
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, newcomer, by)
		return err
	})
	apitest.AccessWrite(t, rig.Database, "make the public project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.BrokerTestProject, model.ProjectPrivate, by)
		return err
	})
	check("the private document of a person taken off its project's list", listed, false)
	check("the private document of a person put on its project's list", unlisted, true)
	check("a full member's document after its project became private", public, false)
}

const limitedReader = "limited@example.com"

func documentOfAgent(t *testing.T, rig *testserver.PrivateDocumentRig, session, owner string) string {
	t.Helper()
	apitest.SeedSession(t, rig.Database, session, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "tie "+session+" to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, session, owner)
	var document string
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'notes-md', 'notes.md', 'doc', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, session).Scan(&document); err != nil {
		t.Fatalf("store a document of %s: %v", session, err)
	}
	return document
}

func documentOfHiddenAgent(t *testing.T, rig *testserver.PrivateDocumentRig) string {
	t.Helper()
	const agent = "an-agent-of-the-private-project"
	document := documentOfAgent(t, rig, agent, apitest.BrokerTestPerson)
	apitest.SeedSession(t, rig.Database, agent, apitest.PrivateTestProject)
	return document
}

func openDocumentPage(t *testing.T, server *httptest.Server, login, room string) *docstest.Peer {
	t.Helper()
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?"+apitest.BrowserPageQuery(),
		http.Header{"X-Dispatch-User": {login}}, room, crdt.New())
	if _, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion())); err != nil {
		t.Fatalf("authenticate %s's socket of %s: %v", login, room, err)
	}
	testwait.Receive(t, "the room's first state answer", peer.Answers)
	return peer
}

func testDocumentSocketProjectLoss(t *testing.T, write bool) {
	t.Helper()
	const check = requestkit.RoomReadIntervalForTest
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: check})
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	listed := openDocumentPage(t, server, apitest.ListedPerson, rig.Private.Document)
	public := openDocumentPage(t, server, apitest.UnlistedPerson, rig.Public.Document)
	owner := openDocumentPage(t, server, apitest.BrokerTestPerson, rig.Private.Document)
	var next time.Time
	if !write {
		apitest.AwaitArmedCountAt(t, fake, "the three sockets' project reads and checks", opened.Add(check), 6)
		next = testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), 2, check, 3)
		apitest.AwaitArmedCountAt(t, fake, "the three sockets' next project reads and checks", next, 6)
	}
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson, by)
		return err
	})
	apitest.AccessWrite(t, rig.Database, "make the public project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, apitest.BrokerTestProject, model.ProjectPrivate, by)
		return err
	})
	if write {
		persistence := docs.NewPgVersioned(rig.Database)
		for _, target := range []struct {
			peer     *docstest.Peer
			document string
			marker   string
		}{
			{listed, rig.Private.Document, "Typed after removal from the project list."},
			{public, rig.Public.Document, "Typed after the project became private."},
		} {
			apitest.RequireRoomOpen(t, "the socket before the due project read", target.peer)
			before, err := persistence.LoadDocument(t.Context(), target.document)
			if err != nil || before.Doc == nil {
				t.Fatalf("load the stored document before the write: %v (stamp %+v)", err, before.Stamp)
			}
			probe := &apitest.SyncedPeer{Conn: target.peer, Doc: target.peer.Doc}
			probe.Send(t, apitest.TreeChange(apitest.ParagraphAppended(t, target.marker)))
			if err := target.peer.AskForDocument(); err != nil {
				t.Fatalf("ask the open socket for its state after the update: %v", err)
			}
			select {
			case answer := <-target.peer.Answers:
				room, err := docspeer.AnswerDoc(answer)
				if err != nil {
					t.Fatalf("decode the state answer: %v", err)
				}
				t.Errorf("room answered the post-loss update instead of retiring: includes update=%t", strings.Contains(apitest.RenderDocument(t, room), target.marker))
			case <-target.peer.Ended:
				if code := target.peer.CloseFrame(); code != 4412 {
					t.Errorf("the socket closed after the refused edit with code %d, want 4412", code)
				}
				t.Logf("room retired after the post-loss update: %s", target.peer.Ending())
			case <-testwait.Context(t).Done():
				t.Fatal("the update neither reached a state answer nor ended the connection")
			}
			after, err := persistence.LoadDocument(t.Context(), target.document)
			if err != nil || after.Doc == nil {
				t.Fatalf("load the stored document after the write: %v (stamp %+v)", err, after.Stamp)
			}
			if before.Stamp.Version != after.Stamp.Version || apitest.RenderDocument(t, before.Doc) != apitest.RenderDocument(t, after.Doc) {
				t.Errorf("post-loss write changed stored version %d to %d: %q", before.Stamp.Version, after.Stamp.Version, apitest.RenderDocument(t, after.Doc))
			} else {
				t.Logf("the refused edit did not change stored version %d", after.Stamp.Version)
			}
		}
		return
	}
	for _, peer := range []*docstest.Peer{listed, public, owner} {
		apitest.RequireRoomOpen(t, "each socket, before a check read its person's changed access", peer)
	}
	release := apitest.LockArtifacts(t, rig.Database)
	checked, started, answered := api.ServerHeartbeatChecksForTest(rig.Served).Load(), api.ServerRoomReadsStartedForTest(rig.Served).Load(), api.ServerRoomReadsAnsweredForTest(rig.Served).Load()
	fake.Set(next)
	testserver.ChecksReturnAlone(t, rig.Served, "the three sockets' checks after the access writes to return, their project reads held", checked, 3)
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 3 {
		t.Fatalf("the check after the access writes started %d project reads, want one for each of the three sockets", reads)
	}
	release()
	for _, closing := range []struct {
		what string
		peer *docstest.Peer
	}{
		{"the socket of the person taken off the private project's list", listed},
		{"the unlisted person's socket of the project made private", public},
	} {
		testwait.Receive(t, closing.what+" to close after its first project read since its person stopped reading the project", closing.peer.Ended)
		dropped, err := closing.peer.DroppedWithoutCloseFrame()
		if code := closing.peer.CloseFrame(); code != 0 || !dropped {
			t.Errorf("%s closed with a close frame of %d (its last read: %v), want none, as a sign-in that no longer resolves closes it", closing.what, code, err)
		}
	}
	apitest.WaitUntil(t, "the three project reads after the access writes to answer", func() bool {
		return api.ServerRoomReadsAnsweredForTest(rig.Served).Load() >= answered+3
	})
	testserver.CheckedThrough(t, rig.Served, fake, next.Add(check), 2, check, 1)
	select {
	case <-owner.Ended:
		t.Fatal("the owner's socket closed, though the owner reads the project")
	default:
	}
}

// The socket stays open through the credential checks before roomReadInterval. At that interval
// the project read sees the revoked access and drops the socket without a close frame.
func TestADocumentSocketReadsItsProjectOncePerRoomReadInterval(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: check})
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	room := rig.Private.Document
	peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?schema_version="+version,
		http.Header{"X-Dispatch-User": {apitest.ListedPerson}}, room, crdt.New())
	if _, err := peer.AwaitAuthentication(t, version); err != nil {
		t.Fatalf("authenticate the listed person's socket: %v", err)
	}
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson, by)
		return err
	})

	between := int((requestkit.RoomReadIntervalForTest - 1) / check)
	started := api.ServerRoomReadsStartedForTest(rig.Served).Load()
	reaching := opened.Add(check)
	apitest.AwaitArmedCountAt(t, fake, "the socket's first check", reaching, 1)
	for range between {
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		fake.Set(reaching)
		apitest.WaitUntil(t, "the socket's check at "+reaching.Format(time.RFC3339Nano)+" to return", func() bool {
			return api.ServerHeartbeatChecksForTest(rig.Served).Load() > checked
		})
		if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 0 {
			t.Fatalf("the %d checks before %s had passed since the upgrade started %d project reads, want none: a socket reads its project once each roomReadInterval", between, requestkit.RoomReadIntervalForTest, reads)
		}
		reaching = reaching.Add(check)
		apitest.AwaitArmedCountAt(t, fake, "the socket's next check", reaching, 1)
	}
	select {
	case <-peer.Ended:
		t.Fatalf("the socket closed before %s had passed since its upgrade", requestkit.RoomReadIntervalForTest)
	default:
	}

	fake.Set(reaching)
	testwait.Receive(t, "the socket to close at the first project read after its person lost access", peer.Ended)
	dropped, err := peer.DroppedWithoutCloseFrame()
	if code := peer.CloseFrame(); code != 0 || !dropped {
		t.Errorf("the socket closed with a close frame of %d (its last read: %v), want none, as a sign-in that no longer resolves closes it", code, err)
	}
}

// A document socket runs one project read at a time: a read held past roomReadInterval starts no
// second read while it waits, and the read that fell due meanwhile starts once the held one has
// answered, so the socket's loop never drops the held read's answer for a read started over it.
// The listed person's socket checks three times each roomReadInterval, and the server's bound on a read
// (socketCheckBound) is an hour. The artifacts table, which the read reads, is locked
// (lockArtifacts) before the read due a roomReadInterval after the upgrade, which then waits on the
// lock (lockWaiters). The row moves the server's clock on a check at a time, through the moment the
// next read is due and one check past it, each check returning: a read due at a check's moment
// starts before that check returns (WhileCallerResolves), and none has. Once the lock goes, the
// held read answers and the read due meanwhile starts with the clock unmoved, and answers too; the
// socket stays open, since its person still reads the project.
//
// Control: the loop taking the read's timer while a read is in flight (WhileCallerResolves without
// its roomRead == nil guard) starts a second read at the next read's moment, and the row fails at
// its count of reads started while the first was held.
func TestADocumentSocketRunsOneProjectReadAtATime(t *testing.T) {
	t.Parallel()
	const check = requestkit.RoomReadIntervalForTest / 3
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: check})
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	peer := apitest.OpenRigRoom(t, server, rig.Private.Document, http.Header{"X-Dispatch-User": {apitest.ListedPerson}}, apitest.ListedPerson)
	read := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), int(requestkit.RoomReadIntervalForTest/check)-1, check, 1)

	release := apitest.LockArtifacts(t, rig.Database)
	started, answered := api.ServerRoomReadsStartedForTest(rig.Served).Load(), api.ServerRoomReadsAnsweredForTest(rig.Served).Load()
	checkAt := func(at time.Time) time.Time {
		t.Helper()
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		next := apitest.DriveHeartbeats(t, fake, at, 1, check, 1)
		testserver.ChecksReturnAlone(t, rig.Served, fmt.Sprintf("the socket's check %s after the upgrade to return", at.Sub(opened)), checked, 1)
		return next
	}
	next := checkAt(read)
	apitest.WaitUntil(t, "the project read due a roomReadInterval after the upgrade to wait on the lock of the artifacts", func() bool {
		return api.ServerRoomReadsStartedForTest(rig.Served).Load() > started && apitest.LockWaiters(t, rig.Database) > 0
	})
	for !next.After(read.Add(requestkit.RoomReadIntervalForTest + check)) {
		next = checkAt(next)
	}
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 1 {
		t.Fatalf("with the project read started %s after the upgrade held, the socket's checks to %s after it started %d project reads, want that one alone: a second read started over the held one",
			read.Sub(opened), next.Add(-check).Sub(opened), reads)
	}
	if reads := api.ServerRoomReadsAnsweredForTest(rig.Served).Load() - answered; reads != 0 {
		t.Fatalf("%d project reads answered while the artifacts were locked, want none: the lock did not hold the read", reads)
	}

	release()
	apitest.WaitUntil(t, "the held project read to answer, and the read due while it was held to start, the server's clock unmoved", func() bool {
		return api.ServerRoomReadsAnsweredForTest(rig.Served).Load()-answered >= 1 && api.ServerRoomReadsStartedForTest(rig.Served).Load()-started >= 2
	})
	apitest.WaitUntil(t, "the read started once the held one answered to answer", func() bool {
		return api.ServerRoomReadsAnsweredForTest(rig.Served).Load()-answered >= 2
	})
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 2 {
		t.Fatalf("once the held project read answered the socket had started %d project reads since it was held, want 2: the held one and the one due while it waited", reads)
	}
	apitest.RequireRoomOpen(t, "the listed person's socket, whose person still reads the project", peer)
}

func TestAnOpenDocumentSocketFollowsTheKindOfItsMember(t *testing.T) {
	t.Parallel()
	const check = requestkit.RoomReadIntervalForTest
	fake := clocktest.New(time.Now())
	next := fake.Now().Add(check)
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: check})
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedReader, "restricted", apitest.BrokerTestProject)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	owner := openDocumentPage(t, server, apitest.BrokerTestPerson, rig.Private.Document)
	unlisted := openDocumentPage(t, server, apitest.UnlistedPerson, rig.Public.Document)
	freed := openDocumentPage(t, server, limitedReader, rig.Public.Document)
	apitest.AwaitArmedCountAt(t, fake, "the three sockets' project reads and checks", next, 6)
	for login, kind := range map[string]string{apitest.BrokerTestPerson: "restricted", apitest.UnlistedPerson: "restricted", limitedReader: "full"} {
		testserver.SeedMember(t, rig.Database, rig.Deps, login, kind, "")
	}
	for _, peer := range []*docstest.Peer{owner, unlisted, freed} {
		apitest.RequireRoomOpen(t, "each socket, before a project read after its member's change", peer)
	}

	fake.Set(next)
	testwait.Receive(t, "the socket of a member who became limited, and is not on the project's list, to close at its next project read", unlisted.Ended)
	dropped, err := unlisted.DroppedWithoutCloseFrame()
	if code := unlisted.CloseFrame(); code != 0 || !dropped {
		t.Errorf("the socket closed with a close frame of %d (its last read: %v), want none", code, err)
	}
	next = next.Add(check)
	apitest.AwaitArmedCountAt(t, fake, "the project reads and checks of the two sockets that stay", next, 4)
	testserver.CheckedThrough(t, rig.Served, fake, next, 2, check, 2)
	apitest.RequireRoomOpen(t, "the socket of a project's owner who became a limited member", owner)
	apitest.RequireRoomOpen(t, "the socket of a limited member who became a full one", freed)
}

func TestALimitedMemberEditsADocumentOfTheirProject(t *testing.T) {
	t.Parallel()
	const typed = "Typed by a limited member."
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedReader, "restricted", apitest.BrokerTestProject)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	peer := openDocumentPage(t, server, limitedReader, rig.Public.Document)
	(&apitest.SyncedPeer{Conn: peer, Doc: peer.Doc}).Send(t, apitest.TreeChange(apitest.ParagraphAppended(t, typed)))
	persistence := docs.NewPgVersioned(rig.Database)
	apitest.WaitUntil(t, "the limited member's edit to be stored", func() bool {
		apitest.RequireRoomOpen(t, "the limited member's socket after their edit", peer)
		stored, err := persistence.LoadDocument(t.Context(), rig.Public.Document)
		if err != nil || stored.Doc == nil {
			t.Fatalf("load the stored document: %v (stamp %+v)", err, stored.Stamp)
		}
		return strings.Contains(apitest.RenderDocument(t, stored.Doc), typed)
	})
}

// TestTheDocumentSocketOpensOnlyForAPersonWhoReadsTheProject: the document socket of the private
// project's document answers the unlisted person exactly as it answers a room no document has, and
// opens for the owner, for the listed person and, on the public project's document, for the
// unlisted person. A document of an agent of the private project answers each of them as its GET
// does. A personal token is held to what the API lets it read: the owner's, which lists no project,
// opens the public project's document and is answered on the private one as on a room no document has.
func TestTheDocumentSocketOpensOnlyForAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	open := func(t *testing.T, room string, header http.Header) (int, string, string) {
		t.Helper()
		return apitest.DocumentSocketAnswer(t, socket+room, header)
	}
	as := func(login string) http.Header { return http.Header{"X-Dispatch-User": {login}} }

	hiddenStatus, hidden, _ := open(t, rig.Private.Document, as(apitest.UnlistedPerson))
	missingStatus, missing, _ := open(t, apitest.MissingDocument, as(apitest.UnlistedPerson))
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing {
		t.Errorf("the private project's document socket answers the unlisted person %d %s, and a room no document has %d %s, want one 404",
			hiddenStatus, hidden, missingStatus, missing)
	}
	for _, reader := range []struct {
		who, room, login string
	}{
		{"the private project's owner", rig.Private.Document, apitest.BrokerTestPerson},
		{"the person its access list names", rig.Private.Document, apitest.ListedPerson},
		{"the unlisted person, on the public project's document,", rig.Public.Document, apitest.UnlistedPerson},
	} {
		if status, body, _ := open(t, reader.room, as(reader.login)); status != http.StatusSwitchingProtocols {
			t.Errorf("%s opens the document socket %d %s, want 101", reader.who, status, body)
		}
	}
	ofHiddenAgent := documentOfHiddenAgent(t, rig)
	for login, opens := range map[string]bool{apitest.UnlistedPerson: false, apitest.ListedPerson: true} {
		read := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/artifacts/"+ofHiddenAgent, nil)
		read.Header = as(login)
		got := httptest.NewRecorder()
		rig.Handler.ServeHTTP(got, read)
		status, body, _ := open(t, ofHiddenAgent, as(login))
		if opens && (got.Code != http.StatusOK || status != http.StatusSwitchingProtocols) {
			t.Errorf("a document of an agent of the private project answers %s %d and its socket %d %s, want 200 and 101", login, got.Code, status, body)
		}
		if !opens && (got.Code != http.StatusNotFound || status != missingStatus || body != missing) {
			t.Errorf("a document of an agent of the private project answers %s %d and its socket %d %s, want 404 and %d %s", login, got.Code, status, body, missingStatus, missing)
		}
	}
	token := http.Header{"Authorization": {"Bearer " + apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "socket", nil).Token}}
	tokenHidden, hiddenByToken, _ := open(t, rig.Private.Document, token)
	tokenMissing, missingByToken, _ := open(t, apitest.MissingDocument, token)
	if tokenHidden != http.StatusNotFound || tokenHidden != tokenMissing || hiddenByToken != missingByToken {
		t.Errorf("the owner's personal token opens the socket of the private project's document %d %s, and of a room no document has %d %s, want one 404",
			tokenHidden, hiddenByToken, tokenMissing, missingByToken)
	}
	if status, body, _ := open(t, rig.Public.Document, token); status != http.StatusSwitchingProtocols {
		t.Errorf("the owner's personal token opens the socket of the public project's document %d %q, want 101", status, body)
	}
	noPerson := http.Header{"Authorization": {"Bearer " + apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "socket without person", []string{model.ScopeIssueCreate}).Token}}
	if status, body, _ := open(t, rig.Public.Document, noPerson); status != http.StatusUnauthorized {
		t.Errorf("a bearer without person opened the public document socket: %d %s, want 401", status, body)
	}
}

func TestTheDocumentSocketRefusesALimitedMemberADocumentAsAMissingOne(t *testing.T) {
	t.Parallel()
	const public = "FAR"
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	apitest.RequireTaken(t, "create another public project", rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": public, "name": public}), http.StatusCreated)
	testserver.SeedMember(t, rig.Database, rig.Deps, limitedReader, "restricted", apitest.BrokerTestProject)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	open := func(room string) (int, string) {
		t.Helper()
		status, heard, _ := apitest.DocumentSocketAnswer(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room, http.Header{"X-Dispatch-User": {limitedReader}})
		return status, heard
	}
	if status, heard := open(rig.Public.Document); status != http.StatusSwitchingProtocols {
		t.Errorf("the limited member opens the socket of their project's document %d %s, want 101", status, heard)
	}
	missingStatus, missing := open(apitest.MissingDocument)
	for what, room := range map[string]string{
		"a document of a public project that the limited member is not on the list of": rig.Place(t, public).Document,
		"a document of a private project":                                              rig.Private.Document,
		"a document of another person's agent in the limited member's project":         documentOfAgent(t, rig, "an-agent-of-alice", apitest.BrokerTestPerson),
	} {
		if status, heard := open(room); status != http.StatusNotFound || status != missingStatus || heard != missing {
			t.Errorf("the socket of %s answers %d %s, and of a document that does not exist %d %s, want one 404", what, status, heard, missingStatus, missing)
		}
	}
}

// TestTheDocumentSocketRefusesASignInItsCheckCouldNotRead: where the API's read of the sign-in fails
// - here the first read of an Identity that fails once with 503 SIGNIN_UNAVAILABLE, as a read that
// met a database restart does, while the document service's own read of the same request would
// succeed - the socket of the private project's document is refused as the API refuses a caller
// whose sign-in it could not read, with the failure's own status and code, 503 SIGNIN_UNAVAILABLE
// (refuseDocumentSocketCredential, writeAuthenticationError), and opens nothing: the socket never
// opens for a person the check could not name, neither as nobody nor as the document's owner
// (seenDocumentSocket). The same request sent again, the Identity reading it now, is the 404 of a
// room no document has.
func TestTheDocumentSocketRefusesASignInItsCheckCouldNotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	flaky := &testserver.FlakyIdentity{Inner: api.ServerDepsForTest(rig.Served).Identity}
	flaky.Failures.Store(1)
	api.ServerDepsForTest(rig.Served).Identity = flaky
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	room := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/" + rig.Private.Document
	header := http.Header{"X-Dispatch-User": {apitest.UnlistedPerson}}
	for _, want := range []struct {
		status int
		code   string
	}{
		{http.StatusServiceUnavailable, "SIGNIN_UNAVAILABLE"},
		{http.StatusNotFound, ""},
	} {
		if status, heard, code := apitest.DocumentSocketAnswer(t, room, header); status != want.status || (want.code != "" && code != want.code) {
			t.Errorf("the unlisted person's socket of the private project's document answers %d %s, want %d %s", status, heard, want.status, want.code)
		}
	}
}

// TestAHiddenRoomsRefusalNamesItsCallerAsAMissingRoomsDoes: the access-log line of the document
// socket's refusal of a private project's room names the unlisted person who asked, as the line of
// its refusal of a room no document has does, so the log tells neither refusal from the other by
// its caller (decideDocumentSocketCaller). The owner's socket of the same room, which opens, names the owner.
func TestAHiddenRoomsRefusalNamesItsCallerAsAMissingRoomsDoes(t *testing.T) {
	t.Parallel()
	logged, logger := apitest.ServerLog()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Logger: logger})
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	callerOf := func(room, login string) string {
		t.Helper()
		before := len(apitest.AccessLines(t, logged))
		connection, response, err := apitest.DialLive(t, gws.DefaultDialer, socket+room, http.Header{"X-Dispatch-User": {login}})
		switch {
		case connection != nil:
			_ = connection.Close()
		case response == nil:
			t.Fatalf("open the socket of %s as %s: %v", room, login, err)
		default:
			_ = response.Body.Close()
		}
		return testwait.Until(t, "the access-log line of "+login+"'s socket of "+room, func() (string, bool) {
			for _, line := range apitest.AccessLines(t, logged)[before:] {
				if accesslogtest.Field(line, "path") != "/ws/doc/"+room {
					continue
				}
				var fields []string
				for _, member := range accesslogtest.Members(line) {
					if member[0] == "caller_kind" || member[0] == "caller" {
						fields = append(fields, member[0]+"="+member[1])
					}
				}
				return strings.Join(fields, " "), true
			}
			return "", false
		})
	}
	hidden, missing := callerOf(rig.Private.Document, apitest.UnlistedPerson), callerOf(apitest.MissingDocument, apitest.UnlistedPerson)
	if want := "caller_kind=user caller=" + apitest.UnlistedPerson; hidden != want || missing != want {
		t.Errorf("the refusal of the private project's room logs %q and of a room no document has %q, want both %q", hidden, missing, want)
	}
	if owner := callerOf(rig.Private.Document, apitest.BrokerTestPerson); owner != "caller_kind=user caller="+apitest.BrokerTestPerson {
		t.Errorf("the owner's socket of the private project's room logs %q, want the owner", owner)
	}
}

// TestADocumentSocketBehindIAPOpensOnlyForAPersonWhoReadsTheProject: behind IAP, where the
// assertion IAP signed names the person, the document socket of a project's document opens for
// that person while they read the project - while it is public, and once it is private and its
// access list names them - and the document service is handed each of those sockets (the rig
// counts them, servedDocuments). Once the project is private and its list does not name them, the
// room is refused as a room no document has - the same status, process header, content type and
// body - and the service is not handed it; a room no document has is the service's to refuse.
func TestADocumentSocketBehindIAPOpensOnlyForAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := newIAPDocumentRig(t, time.Second, clocktest.New(time.Now()), clocktest.New(time.Now()))
	socket := "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/"
	open := func(t *testing.T, room string) (int, string, int) {
		t.Helper()
		before := rig.documents.handed()
		header := rig.iap.Assertion(t, rig.iap.Clock.Now().Add(9*time.Minute))
		connection, response, err := apitest.DialLive(t, gws.DefaultDialer, socket+room, header)
		if connection != nil {
			_ = connection.Close()
			return response.StatusCode, "", rig.documents.handed() - before
		}
		if response == nil {
			t.Fatalf("open the socket of %s: %v", room, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
			response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body), rig.documents.handed() - before
	}
	if status, body, handed := open(t, rig.artifactID); status != http.StatusSwitchingProtocols || handed != 1 {
		t.Fatalf("the person IAP names opens the public project's document socket %d %q, the service handed %d sockets, want 101 and one", status, body, handed)
	}
	apitest.SeedExec(t, rig.database, "make TEST private, owned by another person, its list naming nobody",
		`with owner as (insert into people (email, member_kind) values ('owner@example.com', 'full') returning email)
		update projects set owner = (select email from owner), visibility = 'private' where key = 'TEST'`)
	hiddenStatus, hidden, handed := open(t, rig.artifactID)
	missingStatus, missing, _ := open(t, apitest.MissingDocument)
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing || handed != 0 {
		t.Errorf("the private project's document socket answers the person IAP names %d %s, handing the service %d sockets, and a room no document has %d %s, want one 404 and none handed",
			hiddenStatus, hidden, handed, missingStatus, missing)
	}
	apitest.SeedExec(t, rig.database, "list the person IAP names on TEST",
		`insert into project_access (project_key, principal_kind, principal, added_by)
		values ('TEST', 'person', 'a.person@example.com', '{"kind":"user","id":"owner@example.com"}')`)
	if status, body, handed := open(t, rig.artifactID); status != http.StatusSwitchingProtocols || handed != 1 {
		t.Errorf("the person IAP names, on the private project's list, opens its document socket %d %q, the service handed %d sockets, want 101 and one", status, body, handed)
	}
}
