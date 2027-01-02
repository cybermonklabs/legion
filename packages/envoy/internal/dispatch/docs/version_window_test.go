package docs

import (
	"context"
	"crypto/sha256"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func windowedDocument() string {
	return "Anfang: Grüße, 🚀.\n\n" + strings.Repeat("Ein Absatz mit Umlauten (äöü), 日本語 and plain words.\n\n", 40) + "Ende.\n"
}

func sentVersionText(t *testing.T, recorder *storetest.StatementArgsRecorder, text string) (whole bool, inserts int) {
	t.Helper()
	recorded := recorder.Matching("insert into artifact_versions")
	if len(recorded) == 0 {
		t.Fatal("no insert of a version was sent")
	}
	return slices.ContainsFunc(recorded[len(recorded)-1].Args, func(arg any) bool { return arg == any(text) }), len(recorded)
}

func replaceInOneWrite(service *Service, artifactID string, changes ...[2]string) error {
	loaded, err := loadEdit(context.Background(), service, artifactID)
	if err != nil {
		return err
	}
	return joinedWriteContext(loaded, service, func(ctx context.Context) error {
		for _, change := range changes {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: change[0], With: change[1]}}, storedOrderBob, nil); err != nil {
				return err
			}
			if _, err := service.SnapshotVersion(ctx, artifactID, storedOrderBob); err != nil {
				return err
			}
		}
		return nil
	})
}

func TestAnEditAndASettlementSendTheChangedWindowOfTheirVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	recorder := &storetest.StatementArgsRecorder{}
	service := newTestServiceOn(t, storetest.TracedStore(t, database, recorder))
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, windowedDocument())
	settleCurrentGeneration(t, service, artifactID)
	number, seeded, _ := latestDocumentVersion(t, database, artifactID)
	if whole, _ := sentVersionText(t, recorder, seeded); !whole {
		t.Fatalf("version %d, which shares less than half with the version before it, did not send its whole text", number)
	}
	if err := replaceInOneWrite(service, artifactID, [2]string{"Anfang", "Ein Anfang"}); err != nil {
		t.Fatalf("the edit that stores the document's reading: %v", err)
	}
	number++

	for _, write := range []struct {
		name     string
		versions int
		write    func() error
		want     string
		whole    bool
	}{
		{name: "an edit of a closed document", versions: 1, want: "Grüße, 🚁.", write: func() error {
			if err := service.Evict(context.Background(), artifactID); err != nil {
				return err
			}
			return replaceInOneWrite(service, artifactID, [2]string{"Grüße, 🚀", "Grüße, 🚁"})
		}},
		{name: "two edits of one transaction", versions: 2, want: "Das Ende, ö.", write: func() error {
			return replaceInOneWrite(service, artifactID, [2]string{"Ein Anfang", "Der Anfang"}, [2]string{"Ende", "Das Ende, ö"})
		}},
		{name: "a settlement", versions: 1, want: "Das späte Ende", write: func() error {
			editLiveTree(t, service, artifactID, replaceRun("Das Ende", "Das späte Ende"))
			settleCurrentGeneration(t, service, artifactID)
			return service.roomFailure(artifactID)
		}},
		{name: "an edit of an open document", versions: 1, want: "Der neue Anfang", write: func() error {
			return replaceInOneWrite(service, artifactID, [2]string{"Der Anfang", "Der neue Anfang"})
		}},
		{name: "an edit over text that no version holds yet", versions: 1, want: "Grüße, 🚀 getippt.", whole: true, write: func() error {
			editLiveTree(t, service, artifactID, replaceRun("🚁", "🚀 getippt"))
			waitForLandedAppends(t, service, artifactID)
			return replaceInOneWrite(service, artifactID, [2]string{"späte Ende", "spätere Ende"})
		}},
	} {
		_, earlier := sentVersionText(t, recorder, seeded)
		if err := write.write(); err != nil {
			t.Fatalf("%s: %v", write.name, err)
		}
		next, text, _ := latestDocumentVersion(t, database, artifactID)
		if next != number+write.versions || !strings.Contains(text, write.want) || text != storedMarkdown(t, database, artifactID) {
			t.Fatalf("%s left version %d after %d with %d bytes, want version %d with the document's text and %q in it", write.name, next, number, len(text), number+write.versions, write.want)
		}
		whole, inserts := sentVersionText(t, recorder, text)
		if whole != write.whole || inserts-earlier != write.versions {
			t.Errorf("%s sent %d inserts, the last with the whole text: %t; want %d and %t", write.name, inserts-earlier, whole, write.versions, write.whole)
		}
		number = next
	}
}

func TestTwoProcessesStoreTheVersionsOfTheirEditsInTurn(t *testing.T) {
	t.Parallel()
	pair := newSeededProcessPair(t, windowedDocument())
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	pair.runRoomSync(t)
	number, _, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
	said := "Grüße"
	for index, next := range []string{"Größe", "Güte", "G🚀te", "G🚁te", "Gäste", "Gaste"} {
		service := []*Service{pair.taskA, pair.taskB}[index%2]
		if err := replaceInOneWrite(service, pair.artifactID, [2]string{said, next}); err != nil {
			t.Fatalf("write %q over %q: %v", next, said, err)
		}
		said = next
		number++
		stored, text, _ := latestDocumentVersion(t, pair.database, pair.artifactID)
		if stored != number || !strings.HasPrefix(text, "Anfang: "+next+", ") || text != storedMarkdown(t, pair.database, pair.artifactID) {
			t.Fatalf("the edit to %q left version %d, want %d with the document's text: %.60q", next, stored, number, text)
		}
	}
}

func TestAVersionMadeFromAnotherTextThanTheStoredOneIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const stored = "# First\n\nSome words that stay.\n"
	artifactID := createDocument(t, database, stored)
	number, _, _ := latestDocumentVersion(t, database, artifactID)
	before := strings.Replace(stored, "stay", "STAY", 1)
	after := strings.Replace(before, "First", "1st", 1)
	sum := sha256.Sum256([]byte(after))
	_, insert, err := versionInsert(artifactID, storedVersionText{
		markdown: after, before: versions.TextBefore{ArtifactID: artifactID, Number: number, Text: before}, sha256: sum[:],
	}, []model.Actor{storedOrderBob}, number+1, time.Now(), false, nil, 0, RenderStamp{}, pmdoc.SchemaVersion(), nil)
	if err != nil {
		t.Fatalf("build the version's insert: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := write(ctx, tx, insert); err == nil || !strings.Contains(err.Error(), "does not hold the text") {
		t.Fatalf("the write of a version made from another text answered %v, want a refusal", err)
	}
}
