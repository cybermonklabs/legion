//go:build testhooks

package delivery_test

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func heardSoFar(t *testing.T, database *store.Store, notices *apitest.NoticeHub) func() {
	t.Helper()
	const marker = "channel_readers_marker"
	heard := make(chan struct{}, 1)
	notices.Hub.Handle(marker, func(string) { apitest.SignalOnce(heard) })
	return func() {
		t.Helper()
		apitest.NotifyChannel(t, database, marker, "")
		testwait.Receive(t, "the notifications before this one", heard)
	}
}

func TestASessionsTieEndsTheSocketsAccessAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub}, nil)
	settle := heardSoFar(t, database, notices)
	notices.Run(t)
	settle()

	epoch := api.ServerSocketAccessForTest(rig.Served).Epoch()
	if _, err := access.TieSession(t.Context(), database.Pool, "ses_token", "alice", access.ProofHeld); err != nil {
		t.Fatalf("tie the session to its person: %v", err)
	}
	testwait.Receive(t, "the end of the access answers from before the session was tied to its person", epoch)
}

func TestAGoingRunsWritesWakeItsReaders(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	run := apitest.StartCommandBarRun(t, handler, "alice")
	readers := going.NewGoingRunEventSignal()
	notices := apitest.NewNoticeHub(database)
	notices.Hub.Handle(goingrun.EventsChannel, readers.Notify)
	notices.Hub.Handle(goingrun.RunsChannel, readers.NotifyRunChanged)
	settle := heardSoFar(t, database, notices)
	notices.Run(t)
	lease, err := goingrun.Claim(t.Context(), database.Pool, "worker", 1)
	if err != nil || lease == nil || lease.ID != run {
		t.Fatalf("claim the run: %+v, %v", lease, err)
	}
	const everyRun = ""
	for _, write := range []struct {
		what, reader string
		make         func() error
	}{
		{"a frame of the run", run, func() error {
			_, err := goingrun.Append(t.Context(), database.Pool, run, lease.LeaseToken, []goingrun.Frame{{Name: "text", Data: []byte(`{"text":"first"}`)}})
			return err
		}},
		{"the run's end", everyRun, func() error {
			return goingrun.Stop(t.Context(), database.Pool, run, model.BrowserActor("alice"), going.GoingStoppedByPersonForTest)
		}},
	} {
		settle()
		woken, done := readers.Wait(write.reader)
		if err := write.make(); err != nil {
			t.Fatalf("write %s: %v", write.what, err)
		}
		testwait.Receive(t, "the readers to wake after "+write.what, woken)
		done()
	}
}
