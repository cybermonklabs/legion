package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var recordAskedText = flag.Bool("record-asked-text", false,
	"write the answers TestAskedTextOfAResidentRoomMatchesTheBase reads to testdata/asked_text instead of comparing them")

var askedTextDir = filepath.Join("testdata", "asked_text")

const askedTextFixture = "# Decisions\n\n" +
	"Intro paragraph holds words.\n\n" +
	":::ask{#ask-transport urgency=\"high\" multiple=\"false\"}\n" +
	"Which transport should we expose for the first release?\n\n" +
	"* REST: Matches the existing platform\n" +
	"* gRPC: Adds streaming\n" +
	":::\n\n" +
	":::ask{#ask-region urgency=\"med\" multiple=\"true\"}\n" +
	"Which regions should host the service?\n\n" +
	"* East: Close to most users\n" +
	"* West: Close to the team\n" +
	":::\n\n" +
	"Closing paragraph holds words.\n"

const (
	askedTextIntroFind    = "Intro paragraph holds words."
	askedTextIntroWith    = "Intro paragraph holds edited words."
	askedTextQuestionFind = "should host the service"
	askedTextQuestionWith = "should run the service"
)

const askedTextAnsweredBlock = "ask-transport"

func askedTextAnswer() model.AskAnswer {
	return model.AskAnswer{
		User:     "alice",
		Selected: []string{"REST"},
		Text:     new("Ship REST first; streaming can wait."),
		At:       time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	}
}

type askedTextCall struct {
	name             string
	kept, withBlocks bool
}

var askedTextCalls = []askedTextCall{
	{name: "text-with-asks"},
	{name: "text-with-asks-blocks", withBlocks: true},
	{name: "kept-text", kept: true},
	{name: "kept-text-blocks", kept: true, withBlocks: true},
}

func (call askedTextCall) read(ctx context.Context, service *Service, artifactID string) (AskedText, error) {
	if call.kept {
		return service.KeptText(ctx, artifactID, call.withBlocks)
	}
	return service.TextWithAsks(ctx, artifactID, call.withBlocks)
}

func askedTextFile(row string, call askedTextCall) string {
	return filepath.Join(askedTextDir, row+"-"+call.name+".json")
}

func askedTextJSON(t *testing.T, answer AskedText) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(answer, "", "\t")
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return append(encoded, '\n')
}

func compareAskedText(t *testing.T, row string, call askedTextCall, answer AskedText, record bool) {
	t.Helper()
	path := askedTextFile(row, call)
	got := askedTextJSON(t, answer)
	if record && *recordAskedText {
		if err := os.MkdirAll(askedTextDir, 0o755); err != nil {
			t.Fatalf("make %s: %v", askedTextDir, err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatalf("record %s: %v", path, err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("%s: read the base's answer: %v (record it on the base with -args -record-asked-text)", call.name, err)
		return
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s answers, as JSON:\n%s\nwant the base's answer, %s:\n%s", call.name, got, path, want)
	}
}

func answerAskOfBlock(t *testing.T, service *Service, artifactID, blockID string, answer model.AskAnswer) {
	t.Helper()
	var askID string
	if err := service.store.Pool.QueryRow(context.Background(), `select id::text from asks where block_artifact_id = $1 and block_id = $2`, artifactID, blockID).Scan(&askID); err != nil {
		t.Fatalf("read the ask of block %s: %v", blockID, err)
	}
	answerAskOnItsNode(t, service, askID, answer)
}

func askedTextAgentEdit(t *testing.T, service *Service, artifactID, find, with string) {
	t.Helper()
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}},
		model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("the agent's edit of %q: %v", find, err)
	}
	waitForLandedAppends(t, service, artifactID)
}

func askOpenersHolding(markdown, name string) []string {
	var ids []string
	for line := range strings.Lines(markdown) {
		kind, attrs, opens := pmdoc.ParseTypedDirectiveOpen(strings.TrimLeft(strings.TrimSuffix(line, "\n"), " \t>"))
		if !opens || kind != "ask" {
			continue
		}
		if _, held := attrs[name]; held {
			id, _ := attrs[pmdoc.BlockIDAttr].(string)
			ids = append(ids, id)
		}
	}
	return ids
}

func residentEntryHoldsTree(service *Service, artifactID string) (holdsTree, holdsAsk bool, err error) {
	method, err := headMethod(service, "ResidentEntryHoldsTreeForTest")
	if err != nil {
		return false, false, err
	}
	if want := reflect.TypeOf(func(string) (bool, bool) { return false, false }); method.Type() != want {
		return false, false, fmt.Errorf("ResidentEntryHoldsTreeForTest is %s, want %s", method.Type(), want)
	}
	out := method.Call([]reflect.Value{reflect.ValueOf(artifactID)})
	return out[0].Bool(), out[1].Bool(), nil
}

func blockIDs(answer AskedText) []string {
	ids := make([]string, len(answer.Blocks))
	for index, block := range answer.Blocks {
		ids[index] = block.ID
	}
	return ids
}

type askedTextRoom struct {
	name      string
	twoBuilds bool
}

var askedTextRooms = []askedTextRoom{
	{name: "no-server-owned-attribute"},
	{name: "server-owned-attributes", twoBuilds: true},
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
// If this test fails because it is brittle, delete it.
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
