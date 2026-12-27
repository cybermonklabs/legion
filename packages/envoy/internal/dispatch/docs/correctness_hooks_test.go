package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestASharedLossReadErrorIsNotAnApplyError(t *testing.T) {
	t.Parallel()
	for _, malformed := range []bool{false, true} {
		name := "a readable update"
		if malformed {
			name = "a readable update after an apply failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := newDocumentCopy()
			fragment := doc.GetXmlFragment(fragmentName)
			doc.Transact(func(txn *crdt.Transaction) {
				for range pmdoc.MaxTreeDepth + 1 {
					child := crdt.NewYXmlElement("blockquote")
					fragment.InsertElement(txn, 0, child)
					fragment = &child.YXmlFragment
				}
			})
			check := &lossCheck{client: crdt.NewClientID(), inserted: pmdoc.AuthoredText{}}
			_, want := check.lostInFragment(doc.GetXmlFragment(fragmentName))
			if want == nil {
				t.Fatal("the deep tree gave no schema refusal")
			}
			before := crdt.EncodeStateAsUpdateV1(doc, nil)
			answers := []roomAnswer{{process: "readable", updates: emptyUpdateV1}}
			if malformed {
				answers = append([]roomAnswer{{process: "malformed", updates: []byte{1, 2, 3}}}, answers...)
			}
			logs, logger := testLogger(slog.LevelWarn)
			_, err := lostWithSharedUpdates(logger, "room", check, doc, answers)
			if err == nil || err.Error() != want.Error() {
				t.Fatalf("loss check answered %v, want the reader's unchanged schema refusal %v", err, want)
			}
			if strings.Contains(logs.String(), "process=readable") {
				t.Fatalf("the reader's refusal was logged as an apply failure: %s", logs.String())
			}
			if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(after, before) {
				t.Fatal("the loss speculation changed the document")
			}
		})
	}
}

func TestAShadowBatchRebuildsItsPrefixOnce(t *testing.T) {
	t.Parallel()
	doc := newDocumentCopy()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(txn *crdt.Transaction) { insertParagraphIn(txn, fragment, 0, "first", "First.") })
	prefix := crdt.EncodeStateAsUpdateV1(doc, nil)
	update := func(change func(*crdt.Transaction)) []byte {
		before := doc.StateVector()
		doc.Transact(change)
		return crdt.EncodeStateAsUpdateV1(doc, before)
	}
	first := update(func(txn *crdt.Transaction) { insertParagraphIn(txn, fragment, 1, "second", "Second.") })
	margin := doc.GetMap("margin")
	repair := update(func(txn *crdt.Transaction) { margin.Set(txn, "repair", true) })
	second := update(func(txn *crdt.Transaction) { insertParagraphIn(txn, fragment, 2, "third", "Third.") })
	classes := []*queuedClass{
		{documentUpdateClass: documentUpdateClass{seq: 1, update: first, durable: true}},
		{documentUpdateClass: documentUpdateClass{seq: 3, update: second, durable: true}},
	}
	builds := 0
	shadow := &roomShadow{rebuild: func() (*crdt.Doc, error) {
		builds++
		return buildFork(crdt.NewClientID(), prefix)
	}}
	for range 2 {
		got := shadow.measureBatch(prefixRead{}, "room", classes, []shadowRepair{{seq: 2, update: repair}})
		if !slices.Equal(got, []bool{true, true}) {
			t.Fatalf("the batch measured %v, want both paragraph insertions to change the rendering", got)
		}
		if builds != 1 {
			t.Fatalf("the batch rebuilt its prefix %d times, want once across the first measure and its cached retry", builds)
		}
	}
}

func TestARejectedShadowDropsItsPrefix(t *testing.T) {
	t.Parallel()
	for _, state := range []*roomState{{released: true}, {failed: errors.New("failed room")}} {
		shadow := &roomShadow{prefix: 9, parked: []byte{1}, updates: [][]byte{{2}}, measured: []shadowRepair{{seq: 1, update: []byte{3}}}}
		(&Service{}).installShadowLocked("room", state, shadow)
		if !shadow.released || shadow.prefix != 0 || shadow.parked != nil || shadow.updates != nil || shadow.measured != nil {
			t.Fatalf("the rejected shadow retained its prefix: %+v", shadow)
		}
	}
}

func TestCapturingARenderingDoesNotBuildTheStoredState(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	if err := joinedWrite(service, func(ctx context.Context) error {
		if err := readPointApply(ctx, service, artifactID, readPointReplaceOp("Alpha paragraph holds", "Alpha paragraph now holds")...); err != nil {
			return err
		}
		editAsPeer(t, service, artifactID, replaceRun("Charlie paragraph holds", "Charlie paragraph still holds"))
		if _, err := service.SnapshotVersion(ctx, artifactID, readPointAgent); err != nil {
			return err
		}
		if write := joinedLiveWrite(ctx, artifactID); write.storedState != nil {
			t.Fatal("capturing the existing rendering decoded a stored state no operation needed")
		}
		return nil
	}); err != nil {
		t.Fatalf("capture the agent's rendering beside a browser commit: %v", err)
	}
}

func TestALayoutReportsItsAddedBytes(t *testing.T) {
	t.Parallel()
	service, artifactID := readPointWarmService(t, readPointProse)
	var added struct {
		Blocks int            `json:"blocks"`
		Bytes  int            `json:"bytes"`
		Parts  map[string]int `json:"parts"`
	}
	if err := json.Unmarshal(service.LayoutAddedBytesForTest(artifactID), &added); err != nil {
		t.Fatalf("decode the layout's added bytes: %v", err)
	}
	total := 0
	for _, size := range added.Parts {
		total += size
	}
	if added.Blocks == 0 || added.Bytes == 0 || total != added.Bytes {
		t.Fatalf("the layout reports %+v, want nonempty blocks and parts summing to bytes", added)
	}
	for _, part := range []string{"block records", "transaction reader", "stored readings", "stored task identities", "re-read cache"} {
		if _, held := added.Parts[part]; !held {
			t.Errorf("the layout reports no part %q", part)
		}
	}
}
