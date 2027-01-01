//go:build testhooks

package documents_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func awaitRoomDropped(t *testing.T, what string, peer *docstest.Peer) {
	t.Helper()
	testwait.Receive(t, what+" to close", peer.Ended)
	dropped, err := peer.DroppedWithoutCloseFrame()
	if code := peer.CloseFrame(); code != 0 || !dropped {
		t.Errorf("%s closed with a close frame of %d (its last read: %v), want none: the server dropping it", what, code, err)
	}
}

func TestADocumentSocketReadsWhatItsTokenSeesNotItsPersonsBrowser(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true})
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	hidden := rig.Private.Document
	listsNothing := rig.SayToken("listed-lists-nothing", apitest.ListedPerson)
	listsPrivate := rig.SayToken("listed-lists-the-private-project", apitest.ListedPerson, apitest.PrivateTestProject)
	read := func(token string) *httptest.ResponseRecorder {
		return rig.Send(t, token, http.MethodGet, "/api/v2/artifacts/"+hidden, nil)
	}

	for _, token := range []struct{ name, token string }{
		{"the listed person's token listing no project", listsNothing},
		{"the listed person's token listing the public project", rig.SayToken("listed-lists-the-public-project", apitest.ListedPerson, apitest.BrokerTestProject)},
	} {
		if answer := read(token.token); answer.Code != http.StatusNotFound {
			t.Fatalf("GET /api/v2/artifacts/%s with %s answered %d %s, want 404: the API reads the private project for the token, and the row proves nothing",
				hidden, token.name, answer.Code, apitest.CutBody(answer.Body.String()))
		}
		status, heard, _ := apitest.DocumentSocketAnswer(t, socket+hidden, testserver.PresentingAt(t, rig.Caller, hidden, token.token))
		missingStatus, missing, _ := apitest.DocumentSocketAnswer(t, socket+apitest.MissingDocument, testserver.PresentingAt(t, rig.Caller, apitest.MissingDocument, token.token))
		if status != http.StatusNotFound || status != missingStatus || heard != missing {
			t.Errorf("the private project's document socket answers %s %d %s, and a room no document has %d %s, want one 404, as the API answers the token",
				token.name, status, heard, missingStatus, missing)
		}
	}

	if answer := read(listsPrivate); answer.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/artifacts/%s with the listed person's token listing the private project answered %d %s, want 200",
			hidden, answer.Code, apitest.CutBody(answer.Body.String()))
	}
	for _, opens := range []struct {
		who, room string
		header    func() http.Header
	}{
		{"the listed person's token listing no project, on the public project's document,", rig.Public.Document, func() http.Header {
			return testserver.PresentingAt(t, rig.Caller, rig.Public.Document, listsNothing)
		}},
		{"the listed person's token listing the private project", hidden, func() http.Header {
			return testserver.PresentingAt(t, rig.Caller, hidden, listsPrivate)
		}},
		{"the listed person's sign-in", hidden, func() http.Header { return http.Header{"X-Dispatch-User": {apitest.ListedPerson}} }},
	} {
		if status, heard, _ := apitest.DocumentSocketAnswer(t, socket+opens.room, opens.header()); status != http.StatusSwitchingProtocols {
			t.Errorf("%s opens the document socket %d %s, want 101", opens.who, status, heard)
		}
	}
}

func TestADocumentSocketClosesWhenAProjectGoesPrivateOutsideItsTokensList(t *testing.T) {
	t.Parallel()
	const check = requestkit.RoomReadIntervalForTest / 3
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: check},
		func(o *ciphertoken.Options) { o.Now = fake.Now })
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	document := rig.Public.Document
	listsNothing := rig.SayTokenValidFor(check, "owner-lists-nothing", apitest.BrokerTestPerson)
	listsPublic := rig.SayTokenValidFor(check, "owner-lists-the-public-project", apitest.BrokerTestPerson, apitest.BrokerTestProject)
	byToken := func(token, who string) *docstest.Peer {
		t.Helper()
		return apitest.OpenRigRoom(t, server, document, testserver.PresentingAt(t, rig.Caller, document, token), who)
	}
	type socket struct {
		what string
		peer *docstest.Peer
	}
	closing := []socket{
		{"the socket of the token listing no project", byToken(listsNothing, "the token listing no project")},
		{"the socket of the token listing the private project alone", byToken(
			rig.SayTokenValidFor(check, "owner-lists-the-private-project", apitest.BrokerTestPerson, apitest.PrivateTestProject), "the token listing the private project")},
	}
	staying := []socket{
		{"the socket of the token listing the public project", byToken(listsPublic, "the token listing the public project")},
		{"the socket of the sign-in", apitest.OpenRigRoom(t, server, document, http.Header{"X-Dispatch-User": {apitest.BrokerTestPerson}}, apitest.BrokerTestPerson)},
	}
	next := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), int(requestkit.RoomReadIntervalForTest/check)-1, check, 4)
	apitest.AwaitArmedCountAt(t, fake, "the four sockets' check", next, 4)
	for _, open := range slices.Concat(closing, staying) {
		apitest.RequireRoomOpen(t, open.what+", while the public project is public", open.peer)
	}

	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "make the public project private, its owner the rig's person", func(tx pgx.Tx) error {
		ctx := context.Background()
		if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, apitest.BrokerTestProject, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, apitest.BrokerTestProject, model.ProjectPrivate, by)
		return err
	})
	release := apitest.LockArtifacts(t, rig.Database)
	started, checked := api.ServerRoomReadsStartedForTest(rig.Served).Load(), api.ServerHeartbeatChecksForTest(rig.Served).Load()
	after := apitest.DriveHeartbeats(t, fake, next, 1, check, 4)
	testserver.ChecksReturnAlone(t, rig.Served, "the four sockets' checks at the check after the change to return, their project reads held", checked, 4)
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 4 {
		t.Fatalf("the first check from roomReadInterval on started %d project reads, want one for each of the four sockets", reads)
	}
	release()
	for _, ended := range closing {
		awaitRoomDropped(t, ended.what+" at the check after the public project went private outside its list", ended.peer)
	}
	after = testserver.CheckedThrough(t, rig.Served, fake, after, 2, check, 2)
	apitest.AwaitArmedCountAt(t, fake, "the two open sockets' check", after, 2)
	for _, open := range staying {
		apitest.RequireRoomOpen(t, open.what+", once the public project went private", open.peer)
	}

	for _, token := range []struct {
		name, token string
		want        int
	}{
		{"the token listing no project", listsNothing, http.StatusNotFound},
		{"the token listing the public project", listsPublic, http.StatusOK},
	} {
		if answer := rig.Send(t, token.token, http.MethodGet, "/api/v2/artifacts/"+document, nil); answer.Code != token.want {
			t.Errorf("GET /api/v2/artifacts/%s with %s, once the public project went private, answered %d %s, want %d: the check and the API read the token apart",
				document, token.name, answer.Code, apitest.CutBody(answer.Body.String()), token.want)
		}
	}
}

// socket's project read (documentSocketStillReadsRoom) holds it to that.
func TestATokenListingAPrivateProjectKeepsItsSocketUntilItsPersonLeaves(t *testing.T) {
	t.Parallel()
	const check = requestkit.RoomReadIntervalForTest / 3
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: check},
		func(o *ciphertoken.Options) { o.Now = fake.Now })
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	document := rig.Private.Document
	listed := rig.SayTokenValidFor(check, "listed-lists-the-private-project", apitest.ListedPerson, apitest.PrivateTestProject)
	owner := rig.SayTokenValidFor(check, "owner-lists-the-private-project", apitest.BrokerTestPerson, apitest.PrivateTestProject)
	read := func() *httptest.ResponseRecorder {
		return rig.Send(t, listed, http.MethodGet, "/api/v2/artifacts/"+document, nil)
	}
	if answer := read(); answer.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/artifacts/%s with the listed person's token listing the private project answered %d %s, want 200",
			document, answer.Code, apitest.CutBody(answer.Body.String()))
	}
	byListed := apitest.OpenRigRoom(t, server, document, testserver.PresentingAt(t, rig.Caller, document, listed), "the listed person's token")
	byOwner := apitest.OpenRigRoom(t, server, document, testserver.PresentingAt(t, rig.Caller, document, owner), "the owner's token")
	next := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), 1, check, 2)
	started := api.ServerRoomReadsStartedForTest(rig.Served).Load()

	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson, by)
		return err
	})
	next = testserver.CheckedThrough(t, rig.Served, fake, next, int(requestkit.RoomReadIntervalForTest/check)-2, check, 2)
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 0 {
		t.Fatalf("the checks before %s had passed since the upgrade started %d project reads, want none: a token's socket reads its project once each roomReadInterval", requestkit.RoomReadIntervalForTest, reads)
	}
	apitest.AwaitArmedCountAt(t, fake, "both sockets' check", next, 2)
	apitest.RequireRoomOpen(t, "the listed person's token's socket, before the first project read after its person left the list", byListed)
	apitest.RequireRoomOpen(t, "the owner's token's socket, while the list names the listed person", byOwner)

	release := apitest.LockArtifacts(t, rig.Database)
	started = api.ServerRoomReadsStartedForTest(rig.Served).Load()
	checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
	next = apitest.DriveHeartbeats(t, fake, next, 1, check, 2)
	testserver.ChecksReturnAlone(t, rig.Served, "both sockets' checks at the first project read after the listed person left the list to return, their project reads held", checked, 2)
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 2 {
		t.Fatalf("the first check from roomReadInterval on started %d project reads, want one for each of the two sockets", reads)
	}
	release()
	awaitRoomDropped(t, "the listed person's token's socket at the first project read after its person left the list", byListed)
	testserver.CheckedThrough(t, rig.Served, fake, next, 2, check, 1)
	apitest.RequireRoomOpen(t, "the owner's token's socket, once the listed person left the list", byOwner)
	if answer := read(); answer.Code != http.StatusNotFound {
		t.Errorf("GET /api/v2/artifacts/%s with the listed person's token, once its person left the list, answered %d %s, want 404: the project read and the API read the token apart",
			document, answer.Code, apitest.CutBody(answer.Body.String()))
	}
}

func TestABrokerTokensDocumentSocketClosesAtItsKeptEndWhileItsProjectReadIsHeld(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	rig.CreateSpec(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-revoked-while-its-project-read-is-held"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	peer := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))

	read := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), int(requestkit.RoomReadIntervalForTest/check)-1, check, 1)
	apitest.LockArtifacts(t, rig.Database)
	checkOnce := func(at time.Time) time.Time {
		checked := api.ServerHeartbeatChecksForTest(rig.Served).Load()
		after := apitest.DriveHeartbeats(t, fake, at, 1, check, 1)
		testserver.ChecksReturnAlone(t, rig.Served, "the socket's check at "+at.Format(time.RFC3339Nano)+" to return", checked, 1)
		return after
	}
	started, answered := api.ServerRoomReadsStartedForTest(rig.Served).Load(), api.ServerRoomReadsAnsweredForTest(rig.Served).Load()
	next := checkOnce(read)
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 1 {
		t.Fatalf("the check %s after the upgrade started %d project reads, want one", read.Sub(opened), reads)
	}
	rig.Broker.Says(token, ciphertoken.Introspection{Active: false})
	holds := apitest.BrokerAnswerHolds()
	kept := opened.Add((read.Sub(opened)/holds + 1) * holds)
	for next.Before(kept) {
		next = checkOnce(next)
	}
	apitest.AwaitArmedAt(t, fake, "the check at the end of the answer the verifier kept from the reading check", next)
	fake.Set(next)
	testwait.Receive(t, "the document socket whose token the broker revoked to close at its kept answer's end while its project read is held", peer.Connection().Ended)
	if code := peer.Connection().CloseFrame(); code != 0 {
		t.Fatalf("the document socket whose token the broker revoked closed with a close frame of %d, want none: the broker's refusal, not the read's bound", code)
	}
	if reads := api.ServerRoomReadsAnsweredForTest(rig.Served).Load() - answered; reads != 0 {
		t.Fatalf("%d project reads answered before the socket closed, want none: the lock did not hold the read", reads)
	}
}

func TestADocumentSocketsProjectReadPastItsBoundClosesTheSocketForAReopen(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := testserver.NewDocumentSocketTokenRig(t, check, fake)
	rig.CreateSpec(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-whose-project-read-passes-its-bound"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	peer := rig.OpenDocument(t, rig.ArtifactID, false, testserver.PresentingAt(t, caller, rig.ArtifactID, token))

	read := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), int(requestkit.RoomReadIntervalForTest/check)-1, check, 1)
	apitest.LockArtifacts(t, rig.Database)
	started := api.ServerRoomReadsStartedForTest(rig.Served).Load()
	apitest.AwaitArmedAt(t, fake, "the check that reads the project again", read)
	fake.Set(read)
	testwait.Receive(t, "the document socket whose project read waits on the lock to close at the read's bound", peer.Connection().Ended)
	if reads := api.ServerRoomReadsStartedForTest(rig.Served).Load() - started; reads != 1 {
		t.Fatalf("the check %s after the upgrade started %d project reads, want one", read.Sub(opened), reads)
	}
	if code := peer.Connection().CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the document socket whose project read passed its bound closed with a close frame of %d, want %d, on which the provider reconnects",
			code, contracts.DocumentAdmissionRevokedCloseCode)
	}
}

type heldCheck struct {
	served   *api.ServerForTest
	armed    atomic.Bool
	calls    atomic.Int64
	entered  chan struct{}
	returned chan struct{}
}

func newHeldCheck(served *api.ServerForTest) *heldCheck {
	return &heldCheck{served: served, entered: make(chan struct{}, 8), returned: make(chan struct{}, 8)}
}

func (h *heldCheck) Check(r *http.Request) error {
	if !h.armed.Load() {
		return api.ServerBrokerTokenStillLiveForTest(h.served, r)
	}
	h.calls.Add(1)
	h.entered <- struct{}{}
	<-r.Context().Done()
	h.returned <- struct{}{}
	return r.Context().Err()
}

func newHeldCheckRig(t *testing.T, fake *clocktest.Fake) (*testserver.PrivateDocumentRig, *heldCheck, *docstest.Peer) {
	t.Helper()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{DocumentSocket: true, Clock: fake, CredentialCheck: time.Second},
		func(o *ciphertoken.Options) { o.Now = fake.Now })
	(*api.ServerSocketCheckBoundForTest(rig.Served)) = time.Hour
	held := newHeldCheck(rig.Served)
	(*api.ServerBrokerTokenCheckForTest(rig.Served)) = held.Check
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	document := rig.Private.Document
	listed := rig.SayToken("listed-lists-the-private-project", apitest.ListedPerson, apitest.PrivateTestProject)
	return rig, held, apitest.OpenRigRoom(t, server, document, testserver.PresentingAt(t, rig.Caller, document, listed), "the listed person's token")
}

// A document socket's project read that refuses closes the socket while a check of its credential
// is held: the loop takes the read's answer beside the held check, and the check, whose context is
// the socket's, ends with the close. The listed person's token's socket checks each second; at the
// check before the read is due, a roomReadInterval after the upgrade, the person is taken off the
// private project's list and the artifacts table, which the read reads, is locked, and the server's
// clock moves to the read, which waits on the lock (lockWaiters). The check there asks the broker
// at its kept answer's end, by a deadline a check later (brokerTokenStillLive), so the clock moves
// on only once that check has returned: a move past its deadline before the broker's answer closes
// the socket for a reopen. The check is then held, the clock moves to the next check, which enters
// it, and one check more, where none starts while one is held. The lock goes, the read refuses the
// person, and the socket drops with no close frame; the held check then returns.
//
// Controls: a check that holds the loop until it answers (the loop waiting on startBoundedCheck's
// answer before it takes any other) leaves the read's refusal untaken, and the row gives up waiting
// for the drop; a check tick taken while a check is held starts a second check, and the row counts
// two.
func TestADocumentSocketsProjectRefusalClosesItWhileItsCheckIsHeld(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig, held, byListed := newHeldCheckRig(t, fake)
	read := opened.Add(requestkit.RoomReadIntervalForTest)
	if next := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), int(requestkit.RoomReadIntervalForTest/check)-1, check, 1); !next.Equal(read) {
		t.Fatalf("the check after the ones before the project read is armed for %s, want the read's time %s", next.Format(time.RFC3339Nano), read.Format(time.RFC3339Nano))
	}
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson, by)
		return err
	})
	release := apitest.LockArtifacts(t, rig.Database)
	started, checked := api.ServerRoomReadsStartedForTest(rig.Served).Load(), api.ServerHeartbeatChecksForTest(rig.Served).Load()
	apitest.AwaitArmedAt(t, fake, "the project read and the check at its time", read)
	fake.Set(read)
	apitest.WaitUntil(t, "the check at the project read's time to return, and the project read to wait on the lock of the artifacts", func() bool {
		return api.ServerHeartbeatChecksForTest(rig.Served).Load() > checked && api.ServerRoomReadsStartedForTest(rig.Served).Load() > started && apitest.LockWaiters(t, rig.Database) > 0
	})
	held.armed.Store(true)
	apitest.AwaitArmedAt(t, fake, "the check after the project read's", read.Add(check))
	fake.Set(read.Add(check))
	testwait.Receive(t, "the check after the project read's to enter the held check", held.entered)
	fake.Set(read.Add(2 * check))
	release()
	awaitRoomDropped(t, "the listed person's token's socket once its project read refused her while its check was held", byListed)
	testwait.Receive(t, "the held check to return once the socket closed", held.returned)
	if calls := held.calls.Load(); calls != 1 {
		t.Fatalf("the held check was entered %d times, want once: no check starts while one is held", calls)
	}
}

func TestAnOpenDocumentClosesWithinARevocationsTime(t *testing.T) {
	t.Parallel()
	if latest := requestkit.RoomReadIntervalForTest + requestkit.DefaultSocketCheckBoundForTest; latest >= apitest.RevokedWithin {
		t.Errorf("an open document closes up to %s after its reader lost the project, want less than %s", latest, apitest.RevokedWithin)
	}
}

// A document socket's project read starts on time while a check of its credential is held, so a
// person who loses the project is closed within roomReadInterval and socketCheckBound whatever
// check is held. The listed person's token's socket checks each second; the check just before
// the read is due, a roomReadInterval after the upgrade, is held, and the server's clock moves to
// the read's time while it holds: the read starts (server.roomReadsStarted).
//
// Control: a read started only on a check's tick waits for the held check, and the row gives up
// waiting for the read.
func TestADocumentSocketsProjectReadStartsOnTimeWhileACheckIsHeld(t *testing.T) {
	t.Parallel()
	const check = time.Second
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig, held, byListed := newHeldCheckRig(t, fake)
	read := opened.Add(requestkit.RoomReadIntervalForTest)
	before := testserver.CheckedThrough(t, rig.Served, fake, opened.Add(check), int(requestkit.RoomReadIntervalForTest/check)-2, check, 1)
	held.armed.Store(true)
	fake.Set(before)
	testwait.Receive(t, "the check just before the project read to enter the held check", held.entered)
	started := api.ServerRoomReadsStartedForTest(rig.Served).Load()
	fake.Set(read)
	apitest.WaitUntil(t, "the project read due at its time to start while the check before it is held", func() bool {
		return api.ServerRoomReadsStartedForTest(rig.Served).Load() > started
	})
	if calls := held.calls.Load(); calls != 1 {
		t.Fatalf("the held check was entered %d times, want once: no check starts while one is held", calls)
	}
	apitest.RequireRoomOpen(t, "the listed person's token's socket, whose person still reads the project", byListed)
}
