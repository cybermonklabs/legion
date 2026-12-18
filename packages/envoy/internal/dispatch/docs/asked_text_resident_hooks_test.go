//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// read reads the room in row: each call through service's resident room, compared with (or, under
// -record-asked-text, recorded as) the row's file; the resident entry those reads left (head only);
// and each call through cold, which holds no room of the document, compared with the same file. It
// answers the resident TextWithAsks read with blocks.
func (room askedTextRoom) read(t *testing.T, service, cold *Service, artifactID, row string) AskedText {
	t.Helper()
	ctx := context.Background()
	var withBlocks AskedText
	t.Run(row, func(t *testing.T) {
		t.Run("the resident room's reads", func(t *testing.T) {
			if service.srv.GetDoc(artifactID) == nil {
				t.Fatal("the room is not resident although its service holds its rooms")
			}
			before := service.ResidentReadBuildsForTest()
			for _, call := range askedTextCalls {
				answer, err := call.read(ctx, service, artifactID)
				if err != nil {
					t.Fatalf("%s: %v", call.name, err)
				}
				if call.name == "text-with-asks-blocks" {
					withBlocks = answer
				}
				compareAskedText(t, row, call, answer, true)
			}
			// The reads are the resident room's: they built its resident entry, which the head
			// only assertion below reads.
			if built := service.ResidentReadBuildsForTest() - before; built < 1 {
				t.Errorf("the reads built %d resident entries, want the room's resident read to have built one", built)
			}
		})
		t.Run("head only: the resident entry keeps no tree and records holdsAsk", func(t *testing.T) {
			holdsTree, holdsAsk, err := residentEntryHoldsTree(service, artifactID)
			if err != nil {
				t.Error(err)
				return
			}
			if holdsTree || !holdsAsk {
				t.Errorf("after the reads the resident entry keeps a tree %t and records holdsAsk %t, want no tree and holdsAsk", holdsTree, holdsAsk)
			}
		})
		t.Run("a cold read through a second service", func(t *testing.T) {
			for _, call := range askedTextCalls {
				answer, err := call.read(ctx, cold, artifactID)
				if err != nil {
					t.Fatalf("%s: %v", call.name, err)
				}
				compareAskedText(t, row, call, answer, false)
			}
			if cold.srv.GetDoc(artifactID) != nil {
				t.Error("the second service holds a room of the document, so its reads were not cold")
			}
		})
	})
	if withBlocks.Markdown == "" {
		t.Fatalf("row %s: the resident room answered no text", row)
	}
	return withBlocks
}

// TestAskedTextOfAResidentRoomMatchesTheBase reads each row's resident room through TextWithAsks
// and KeptText, each with and without blocks, and compares each answer, whole, as JSON, with the
// base's answer recorded under testdata/asked_text for that row and call. Every value an answer
// reads is fixed: the block ids (identifiedFixture's counter), the document's one stored update,
// the ask rows, which a settlement indexes from that document, and the answer, its answerer, its
// time and its selection (askedTextAnswer). The same row read through a second service on the same
// database, which holds no room of the document (coldRead), answers the same. Head only: after the
// reads the room's resident entry keeps no tree and records that the document holds an ask block
// (ResidentEntryHoldsTreeForTest), which a base run fails naming the method.
func TestAskedTextOfAResidentRoomMatchesTheBase(t *testing.T) {
	t.Parallel()
	for _, room := range askedTextRooms {
		t.Run(room.name, func(t *testing.T) {
			t.Parallel()
			room.run(t)
		})
	}
}

func (room askedTextRoom) run(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	storeFixture(t, database, artifactID, identifiedFixture(t, askedTextFixture))
	if room.twoBuilds {
		serveTwoBuilds(t, database)
	}
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	answerAskOfBlock(t, service, artifactID, askedTextAnsweredBlock, askedTextAnswer())
	if room.twoBuilds {
		settleCurrentGeneration(t, service, artifactID)
	}
	askedTextAgentEdit(t, service, artifactID, askedTextIntroFind, askedTextIntroWith)

	// The room's own tree, rendered with every attribute it holds, read without a resident read, so
	// the row's first reads build the resident entry themselves.
	live := roomMarkdown(t, service, artifactID)
	if room.twoBuilds {
		for _, name := range []string{"answer", "selected"} {
			if held := askOpenersHolding(live, name); !slices.Equal(held, []string{askedTextAnsweredBlock}) {
				t.Fatalf("the ask blocks holding %s in the live document are %q, want the settlement's write on %s alone, so the row proves nothing:\n%s", name, held, askedTextAnsweredBlock, live)
			}
		}
	} else {
		requireNoAskServerAttributes(t, "the room's live document", live)
	}

	cold := newTestServiceOn(t, database)
	before := room.read(t, service, cold, artifactID, room.name)
	askedTextAgentEdit(t, service, artifactID, askedTextQuestionFind, askedTextQuestionWith)
	after := room.read(t, service, cold, artifactID, room.name+"-after-agent-edit")
	if !strings.Contains(after.Markdown, askedTextQuestionWith) {
		t.Errorf("the text after the agent's edit reads %q, want the edited question %q in it", after.Markdown, askedTextQuestionWith)
	}
	if got, want := blockIDs(after), blockIDs(before); !slices.Equal(got, want) {
		t.Errorf("the agent's edit inside the ask's question left the blocks %q, want the ones before it, %q: it must mint no id", got, want)
	}
}
