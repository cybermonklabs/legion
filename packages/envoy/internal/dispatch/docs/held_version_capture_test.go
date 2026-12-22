package docs

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A version write of a room (a snapshot, a named version) whose spelling is slowed past H, and
// whose hold path finds no rendering the reader takes - a plan task of size zero beside a link
// whose title's second line opens a heading, which the release before's bytes read back
// otherwise - versions what the release before versioned for the room: its bytes with no
// read-back (pmdoc.BaseBytes), as a settlement does, and is refused nothing. It reads nothing
// beyond the hold path's readings, not even the losses of those bytes, so it logs no loss, and it
// logs its stop at the hold bound once, naming every top-level block, and counts it once.
//
//nolint:paralleltest // it slows every spelling the package makes within a place (pmdoc.SlowSpellingsForTest).
func TestAVersionOfARoomTheHoldPathCannotReadStoresTheReleaseBeforesBytes(t *testing.T) {
	const hold, slowed = 50 * time.Millisecond, 200 * time.Millisecond
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, version := range []struct {
		path  string
		write func(ctx context.Context, service *Service, artifactID string) error
	}{
		{pathSnapshot, func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}},
		{pathNamedVersion, func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named.", alice)
			return err
		}},
	} {
		t.Run(version.path, func(t *testing.T) {
			service, artifactID, logs := roundTripService(t)
			registry := metrics.New()
			service.RegisterSpellingEvents(registry)
			service.SetSpellPlacesForTest(2, hold)
			doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "see "},
				{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some("a\n# b")}}}}},
			}}}}
			pmdoc.EnsureBlockIDs(doc)
			seedRoom(t, service, artifactID, "Start.\n", doc)
			if err := service.srv.Apply(context.Background(), artifactID, func(live *crdt.Doc, transact func(func(*crdt.Transaction))) {
				fragment := live.GetXmlFragment(fragmentName)
				transact(func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), "zero-sized", 0) })
			}); err != nil {
				t.Fatalf("plant the zero-sized task: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			written := liveTree(t, service, artifactID)
			if _, err := pmdoc.BaseOutcome(written); err == nil {
				t.Fatal("control: the release before reads its bytes of the room back as the room's tree, so nothing here misreads")
			}
			base, err := pmdoc.BaseBytes(written)
			if err != nil {
				t.Fatal(err)
			}
			number := latestVersionNumber(t, service, artifactID)
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
			testcleanup.Add(t, restore)
			readings, pastHold := pmdoc.ReadingsForTest(), pmdoc.ReadingsPastDeadlineForTest()

			err = joinedWrite(service, func(ctx context.Context) error { return version.write(ctx, service, artifactID) })
			readings, pastHold = pmdoc.ReadingsForTest()-readings, pmdoc.ReadingsPastDeadlineForTest()-pastHold
			restore()

			if err != nil {
				t.Fatalf("the %s is refused: %v", version.path, err)
			}
			if after := latestVersionNumber(t, service, artifactID); after <= number {
				t.Fatalf("the %s left version %d as the latest, want a version of the room", version.path, after)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
				t.Fatalf("the %s versioned %q, want the release before's bytes %q", version.path, stored, base)
			}
			if counts := spellingEventCounts(t, registry); counts[spellingEventHoldBound] != 1 {
				t.Fatalf("the series counts %v, want 1 stop at the hold bound", counts)
			}
			line := linesHolding(logs.String(), holdBoundStopMessage)
			if strings.Count(line, "\n") != 1 || !strings.Contains(line, " cause=hold-bound") || !strings.Contains(line, " path="+version.path) {
				t.Fatalf("the hold-bound lines are %q, want one, naming the %s", line, version.path)
			}
			if blocks := strings.Split(strings.Trim(lossField(line, "blocks"), `"`), ","); len(blocks) != len(written.Children) {
				t.Fatalf("the hold-bound line names blocks %v, want every top-level block, %d", blocks, len(written.Children))
			}
			if readings != pastHold {
				t.Errorf("the %s made %d readings, %d of them the hold path's, want the hold path's alone", version.path, readings, pastHold)
			}
			if lost := linesHolding(logs.String(), roundTripLossLine) + linesHolding(logs.String(), "its writer did not spell"); lost != "" {
				t.Errorf("the %s logged losses no stop counted:\n%s", version.path, lost)
			}
		})
	}
}
