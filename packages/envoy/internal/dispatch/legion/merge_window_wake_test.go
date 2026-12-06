package legion

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// quietMark is the payload a test notifies on mergewindow.MergeWindowChannel itself, after a write
// that must notify nothing there (mergeWindowQuiet).
const quietMark = "after a write that notifies nothing"

// mergeWindowQuiet notifies quietMark on mergewindow.MergeWindowChannel and waits for it through
// woke (announcements on that channel). Postgres delivers the notifications of transactions in the
// order they committed, so where the write that committed before it had notified, woke would meet
// that notification first, and fail naming it.
func mergeWindowQuiet(t *testing.T, database *store.Store, woke func(what, payload string), what string) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `select pg_notify($1, $2)`, mergewindow.MergeWindowChannel, quietMark); err != nil {
		t.Fatalf("%s: notify %q: %v", what, quietMark, err)
	}
	woke(what, quietMark)
}

// TestAPhaseObservationWakesTheMergeWindow: a record of a daemon's state that changes an issue's
// `phase` row of legion_current notifies mergewindow.MergeWindowChannel at its commit, naming the
// project, whether a whole read or a batch of state events wrote it: the merge window reads a
// predecessor's completion from that row (delivery.LoadMergeOrderInputs), so its evaluator judges
// the order the move releases at once. A phase observed first, a phase that moves and a phase an
// issue's leaving the daemon's state writes `null` each notify; a record that moves a role's claim
// alone, and a read that failed, change no phase row and notify nothing there.
func TestAPhaseObservationWakesTheMergeWindow(t *testing.T) {
	daemon := newFakeDaemon(t, stateOf("planning", "planner"))
	database, setting := configured(t, daemon.URL)
	woke := announcements(t, database, mergewindow.MergeWindowChannel)

	readDaemon(t, database, setting)
	woke("a whole read that observes INFRA-1's first phase", "INFRA")
	daemon.serves(stateOf("planning", "implementer"))
	readDaemon(t, database, setting)
	mergeWindowQuiet(t, database, woke, "a whole read that moves a claim alone")
	daemon.refuses(http.StatusServiceUnavailable)
	readDaemon(t, database, setting)
	mergeWindowQuiet(t, database, woke, "a whole read that failed")
	daemon.serves(stateOf("implementing", "implementer"))
	readDaemon(t, database, setting)
	woke("a whole read that moves INFRA-1's phase", "INFRA")
	daemon.serves(`{"daemon":{"project":"INFRA","stateSeq":2,"stateId":"` + rigStateID + `"},
		"settings":{"dispatch_url":"http://dispatch.internal.example"},"issues":{}}`)
	readDaemon(t, database, setting)
	woke("a whole read that no longer carries INFRA-1", "INFRA")

	rig := newIntakeRig(t)
	events := newFakeDaemon(t, daemonState("INFRA", 10, planning("INFRA")))
	seedLegionProject(t, rig.database, "INFRA", events.URL)
	batches := announcements(t, rig.database, mergewindow.MergeWindowChannel)
	rig.start()
	batches("the intake's starting read", "INFRA")
	rig.awaitStartingRead("INFRA")
	rig.publish("INFRA", change(11, "INFRA-1", claimMoved("planner", "idle")))
	rig.settled()
	mergeWindowQuiet(t, rig.database, batches, "a batch that moves a claim alone")
	rig.publish("INFRA", change(12, "INFRA-1", moved("phase", "implementing")))
	batches("a batch that moves INFRA-1's phase", "INFRA")
}

// TestALegionSettingAddedOrRemovedWakesTheMergeWindow: a write that adds a project's
// legion_settings row, and one that removes it, notify mergewindow.MergeWindowChannel at the
// commit, naming the project: the merge window reads a predecessor's phase only where its project
// names a daemon (delivery.LoadMergeOrderInputs). A write that names another daemon, and a delete
// of a setting the project does not have, add and remove no row and notify nothing there.
func TestALegionSettingAddedOrRemovedWakesTheMergeWindow(t *testing.T) {
	database := storetest.Open(t)
	seedProject(t, database, "INFRA")
	woke := announcements(t, database, mergewindow.MergeWindowChannel)
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}

	if _, err := PutSettings(t.Context(), database.Pool, "INFRA", "http://legion-a.internal.example", actor); err != nil {
		t.Fatalf("add the Legion setting: %v", err)
	}
	woke("a setting added", "INFRA")
	if _, err := PutSettings(t.Context(), database.Pool, "INFRA", "http://legion-b.internal.example", actor); err != nil {
		t.Fatalf("name another daemon: %v", err)
	}
	mergeWindowQuiet(t, database, woke, "a setting that names another daemon")
	if deleted, err := DeleteSettings(t.Context(), database.Pool, "INFRA"); err != nil || !deleted {
		t.Fatalf("remove the Legion setting: deleted %t, %v", deleted, err)
	}
	woke("a setting removed", "INFRA")
	if deleted, err := DeleteSettings(t.Context(), database.Pool, "INFRA"); err != nil || deleted {
		t.Fatalf("remove a setting the project does not have: deleted %t, %v", deleted, err)
	}
	mergeWindowQuiet(t, database, woke, "a delete of no setting")
}
