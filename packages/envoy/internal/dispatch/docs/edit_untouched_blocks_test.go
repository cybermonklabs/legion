//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func sayingParagraphs(count int, words string) []string {
	paragraphs := make([]string, count)
	for index := range paragraphs {
		paragraphs[index] = fmt.Sprintf("Paragraph %d says %s.", index, words)
	}
	return paragraphs
}

func textOfParagraphs(paragraphs []string) string { return strings.Join(paragraphs, "\n\n") + "\n" }

func TestALetterTypedBetweenTwoPlacesOfAnEditStaysInItsParagraph(t *testing.T) {
	t.Parallel()
	const count, typedIn = 40, 20
	paragraphs := sayingParagraphs(count, "something")
	for _, edit := range []struct {
		name string
		ops  func(ids []string) []model.EditOp
		want func(paragraphs []string) []string
	}{
		{
			name: "a move from the start to the end",
			ops: func(ids []string) []model.EditOp {
				return []model.EditOp{{Op: "move", Block: ids[0], After: paragraphs[count-1]}}
			},
			want: func(paragraphs []string) []string { return append(paragraphs[1:], paragraphs[0]) },
		},
		{
			name: "one deleted above and one changed below",
			ops: func(ids []string) []model.EditOp {
				return []model.EditOp{{Op: "delete", Block: ids[2]}, {Op: "replace", Find: paragraphs[count-2], With: "The agent wrote this."}}
			},
			want: func(paragraphs []string) []string {
				paragraphs[count-2] = "The agent wrote this."
				return append(paragraphs[:2], paragraphs[3:]...)
			},
		},
	} {
		for _, moment := range []struct {
			name string
			at   func(service *Service, artifactID string, types func())
		}{
			{"before the last check", func(service *Service, artifactID string, types func()) {
				service.afterForkRead = func(room string) {
					if room == artifactID {
						types()
					}
				}
			}},
			{"between the last check and the publish", func(service *Service, _ string, types func()) {
				service.beforePublish = func(*liveWrite) { types() }
			}},
		} {
			for _, processes := range []int{1, 2} {
				t.Run(fmt.Sprintf("%s, typed %s, on %d", edit.name, moment.name, processes), func(t *testing.T) {
					t.Parallel()
					var agents, pages *Service
					var artifactID string
					if processes == 1 {
						agents, artifactID = newResidentReadService(t, textOfParagraphs(paragraphs))
						pages = agents
					} else {
						pair := newSeededProcessPair(t, textOfParagraphs(paragraphs))
						agents, pages, artifactID = pair.taskA, pair.taskB, pair.artifactID
						holdRoomsResident(t, pages)
						pair.runRoomSync(t)
					}
					page := newRoomPeer(t, pages, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
					letters := 0
					moment.at(agents, artifactID, func() {
						if letters > 0 {
							return
						}
						letters++
						text := page.text(paragraphs[typedIn])
						page.send(func(txn *crdt.Transaction) { text.Insert(txn, len("Paragraph"), "W", nil) })
					})
					var ids []string
					for _, block := range liveTree(t, pages, artifactID).Children {
						ids = append(ids, block.ID())
					}
					if _, err := joinedApplyOps(agents, artifactID, edit.ops(ids), editingSession, nil); err != nil {
						t.Fatalf("edit the document: %v", err)
					}
					if letters != 1 {
						t.Fatalf("the page typed %d letters during the edit, want 1", letters)
					}
					typed := append([]string(nil), paragraphs...)
					typed[typedIn] = strings.Replace(typed[typedIn], "Paragraph", "ParagraphW", 1)
					want := textOfParagraphs(edit.want(typed))
					waitForLandedAppends(t, pages, artifactID)
					waitForPersistedProofText(t, agents.store, artifactID, want)
					testwait.Until(t, fmt.Sprintf("the page to read %q", want), func() (string, bool) {
						got := roomMarkdown(t, pages, artifactID)
						return got, got == want
					})
				})
			}
		}
	}
}

//nolint:paralleltest // it counts the block work of the whole process (pmdoc.CountBlockWorkForTest).
func TestAnEditThatShiftsBlocksReadsAndStoresOnlyItsOwn(t *testing.T) {
	const words, most = 32, 4 << 10
	passage := strings.TrimSpace(strings.Repeat("these few words ", words))
	for _, size := range []struct {
		name  string
		bytes int
	}{{"100 KiB", 100 << 10}, {"1 MiB", 1 << 20}} {
		paragraphs := sayingParagraphs(size.bytes/(len(passage)+len("Paragraph 0000 says .\n\n")), passage)
		for _, edit := range []struct {
			name    string
			ops     func(ids []string) []model.EditOp
			touched int
		}{
			{"a move past a hundred others", func(ids []string) []model.EditOp {
				return []model.EditOp{{Op: "move", Block: ids[10], After: "Paragraph 110 says"}}
			}, 10},
			{"the first deleted and one added at the end", func(ids []string) []model.EditOp {
				return []model.EditOp{{Op: "delete", Block: ids[0]}, {Op: "insert", After: fmt.Sprintf("Paragraph %d says", len(ids)-1), Markdown: "Added."}}
			}, 0},
		} {
			for _, open := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s of %s, open %t", edit.name, size.name, open), func(t *testing.T) {
					service, artifactID := newResidentReadService(t, textOfParagraphs(paragraphs))
					for _, first := range []string{"Paragraph 5 says", "Paragraph 5 notes"} {
						next := strings.NewReplacer("says", "notes", "notes", "says").Replace(first)
						if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: first, With: next}}, editingSession, nil); err != nil {
							t.Fatal(err)
						}
					}
					tree := liveTree(t, service, artifactID)
					ids := make([]string, len(tree.Children))
					for index, block := range tree.Children {
						ids[index] = block.ID()
					}
					if !open {
						if err := service.Evict(context.Background(), artifactID); err != nil {
							t.Fatal(err)
						}
					}
					before := len(storedUpdatesInOrder(t, service.store, artifactID))
					whole, parts := 0, 0
					testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { whole += bytes }))
					testcleanup.Add(t, pmdoc.CountBlockWorkForTest(func(bytes int) { parts += bytes }))
					testcleanup.Add(t, pmdoc.CountPartReadsForTest(func(bytes int) { parts += bytes }))
					if outcome, err := joinedApplyOps(service, artifactID, edit.ops(ids), editingSession, nil); err != nil || !outcome.Changed {
						t.Fatalf("the edit answered %+v, %v", outcome, err)
					}
					if whole != 0 || parts > most {
						t.Errorf("the edit read back %d bytes of whole texts and rendered or read %d bytes of parts, want none and at most %d", whole, parts, most)
					}
					stored := bytes.Join(storedUpdatesInOrder(t, service.store, artifactID)[before:], nil)
					if len(stored) == 0 || len(stored) > most {
						t.Errorf("the edit stored a change of %d bytes, want at most %d", len(stored), most)
					}
					for index, id := range ids {
						if index != edit.touched && bytes.Contains(stored, []byte(id)) {
							t.Fatalf("the stored change holds paragraph %d of %d, which the edit leaves alone", index, len(ids))
						}
					}
				})
			}
		}
	}
}
