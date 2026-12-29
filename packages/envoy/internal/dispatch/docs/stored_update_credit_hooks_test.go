//go:build testhooks

package docs

import (
	"slices"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// An edit a browser commits after a settlement's read, before that read's drain delivers what the
// room committed (OnReadPointDrainForTest), is past the read's commit position: the version holds
// none of it and names its author neither among its authors, nor as its editor, nor on its edit
// notice, although the edit's update observer credits it before the settlement takes the authors
// it lists. The observer is held once it has credited the edit (afterCreditUpdate), so it arms no
// settlement, which would leave the running one no version to write.
func TestAnEditCommittedAfterASettlementsReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	var landing atomic.Bool
	landing.Store(true)
	var release func()
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID && landing.CompareAndSwap(true, false) {
			release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if release == nil {
		t.Fatal("the settlement's read never reached its drain")
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", latest, before+1)
	}
	requireNoneOfBob(t, service, artifactID, alice, bob, "First, alice.\n\nSecond.\n")
	if actor := versionEventActor(t, service.store, artifactID, before+1); actor != alice {
		t.Errorf("the settlement's version names %+v on its artifact.version event, want alice, whose write it holds last", actor)
	}
	release()
}

// landOnReadDrain arms service to commit edit, a browser's, into artifactID's room at the next read
// point of that room, after the read and before its drain (OnReadPointDrainForTest), and answers
// whether it has.
func landOnReadDrain(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) (landed func() bool) {
	t.Helper()
	var armed atomic.Bool
	armed.Store(true)
	service.OnReadPointDrainForTest(func(room string) {
		if room == artifactID && armed.CompareAndSwap(true, false) {
			editAsPeer(t, service, artifactID, edit)
		}
	})
	testcleanup.Add(t, func() { service.OnReadPointDrainForTest(nil) })
	return func() bool { return !armed.Load() }
}

// requireNoneOfBob requires the latest version to read want, without bob's edit, which landed past
// the read that version holds, to name bob neither among its authors nor on its edit notice, and
// to name alice, whose write it holds last, as its notice's last editor: the editor its capture
// took (authorCapture.latest). A settlement's version names that editor on its artifact.version
// event too, which its test checks; an agent's version writes none in this package (the API
// appends it), so its notice is where the editor it took shows.
func requireNoneOfBob(t *testing.T, service *Service, artifactID string, alice, bob model.Actor, want string) {
	t.Helper()
	requireLatestVersionMarkdown(t, service, artifactID, want)
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Errorf("the version lists %+v, want no bob: his edit is not in it", authors)
	}
	if notice, named := readEditNotice(t, service, artifactID); !named || notice.lastEditor != alice || slices.Contains(notice.editors, bob.ID) {
		t.Errorf("the edit notice names %v with %+v last (named %t), want alice last and no bob: his edit is not in the version", notice.editors, notice.lastEditor, named)
	}
}

// An edit a browser commits after a write's fork read, before that read's drain delivers what the
// room committed (OnReadPointDrainForTest), is past the read's commit position: the write's named
// version holds none of it and names its author neither among its authors, nor as its editor, nor
// on its edit notice, although the edit's update observer credits it before the version takes the
// authors it lists.
func TestAnEditCommittedAfterAWritesForkReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	agentWriteVersion(t, service, artifactID)
	if !landed() {
		t.Fatal("the write's fork read never reached its drain")
	}
	requireNoneOfBob(t, service, artifactID, alice, bob, "First, alice and the agent.\n\nSecond.\n")
}

// As above, for an agent's snapshot with no write of its own: an edit a browser commits after the
// snapshot's read and before that read's drain is in none of the snapshot.
func TestAnEditCommittedAfterASnapshotsReadIsInNoneOfItsVersion(t *testing.T) {
	t.Parallel()
	service, artifactID, alice, bob := aliceEditFixture(t, "First.\n\nSecond.\n")
	landed := landOnReadDrain(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	snapshot := agentSnapshot(t, service, artifactID)
	if !landed() || !snapshot.Wrote {
		t.Fatalf("the snapshot's read reached its drain = %t, snapshot = %#v, want both", landed(), snapshot)
	}
	requireNoneOfBob(t, service, artifactID, alice, bob, "First, alice.\n\nSecond.\n")
}
