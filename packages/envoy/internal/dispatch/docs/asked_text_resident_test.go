package docs

// TestAskedTextOfAResidentRoomMatchesTheBase holds what the text routes answer for a resident room
// whose document holds ask blocks (TextWithAsks, KeptText) against the base's answers, which the
// tests-first commit of dispatch://INFRA-7452 recorded under testdata/asked_text with the flag
// -record-asked-text on a tree with no production change of that issue (its plan, section 10). The
// head reads an ask-holding document's tree under the live-document read on each call rather than
// from a tree its resident entry keeps (section 5), and must answer exactly as the base did. The
// one assertion that needs a seam only the head has finds it by reflection (headMethod), so this
// file names no identifier the base lacks.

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

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// recordAskedText makes TestAskedTextOfAResidentRoomMatchesTheBase write each answer its resident
// reads give to that answer's file under testdata/asked_text instead of comparing the answer with
// it. The files are the base's answers: they are recorded on a tree with no production change of
// dispatch://INFRA-7452 (go test -run '^TestAskedTextOfAResidentRoomMatchesTheBase$' -args
// -record-asked-text), and every later tree is compared with them.
var recordAskedText = flag.Bool("record-asked-text", false,
	"write the answers TestAskedTextOfAResidentRoomMatchesTheBase reads to testdata/asked_text instead of comparing them")

// askedTextDir is where the recorded answers of TestAskedTextOfAResidentRoomMatchesTheBase stand,
// one JSON file per row and call.
var askedTextDir = filepath.Join("testdata", "asked_text")

// askedTextFixture is the document of TestAskedTextOfAResidentRoomMatchesTheBase: two ask blocks,
// each in the shape of pmdoc's corpus ask (pmdoc/testdata/corpus/ask.md) with no server-owned
// attribute, between paragraphs. The ask blocks name their ids; every other block, the paragraphs
// and list items of each ask's question included, takes its id from the test's own counter
// (identifiedFixture), so no id of the document is random.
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

// The agent edits of TestAskedTextOfAResidentRoomMatchesTheBase, each replacing words inside an
// existing paragraph, so neither mints a block id: the edit every row's room takes before its
// first read, in a paragraph outside the asks, and the edit inside the question of an ask block
// after which each row is read again.
const (
	askedTextIntroFind    = "Intro paragraph holds words."
	askedTextIntroWith    = "Intro paragraph holds edited words."
	askedTextQuestionFind = "should host the service"
	askedTextQuestionWith = "should run the service"
)

// askedTextAnsweredBlock is the ask block whose ask TestAskedTextOfAResidentRoomMatchesTheBase
// answers (askedTextAnswer).
const askedTextAnsweredBlock = "ask-transport"

// askedTextAnswer is the one answer TestAskedTextOfAResidentRoomMatchesTheBase gives, to the ask of
// askedTextAnsweredBlock: who, when, the option chosen and the words are fixed, so the asks member
// and the attributes a settlement writes from it are the same on every run. The ask of ask-region
// stays open.
func askedTextAnswer() model.AskAnswer {
	return model.AskAnswer{
		User:     "alice",
		Selected: []string{"REST"},
		Text:     new("Ship REST first; streaming can wait."),
		At:       time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC),
	}
}

// askedTextCall is one read of TestAskedTextOfAResidentRoomMatchesTheBase: TextWithAsks, or
// KeptText where kept, with its blocks where withBlocks.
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

// read is the call on service.
func (call askedTextCall) read(ctx context.Context, service *Service, artifactID string) (AskedText, error) {
	if call.kept {
		return service.KeptText(ctx, artifactID, call.withBlocks)
	}
	return service.TextWithAsks(ctx, artifactID, call.withBlocks)
}

// askedTextFile is the file of row's answer to call.
func askedTextFile(row string, call askedTextCall) string {
	return filepath.Join(askedTextDir, row+"-"+call.name+".json")
}

// askedTextJSON is answer as its file holds it: the whole AskedText, indented, ended by a newline.
func askedTextJSON(t *testing.T, answer AskedText) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(answer, "", "\t")
	if err != nil {
		t.Fatalf("encode the answer: %v", err)
	}
	return append(encoded, '\n')
}

// compareAskedText compares answer, whole, as JSON, with the file of row and call, or writes it
// there under -record-asked-text where record.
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

// answerAskOfBlock answers the ask that indexes blockID of artifactID through the one writer of an
// ask's answer state (asks.Settle), on its node and its row and nowhere in its document, in a
// transaction of its own, as the answer route writes an answer state.
func answerAskOfBlock(t *testing.T, database *store.Store, artifactID, blockID string, answer model.AskAnswer) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer's write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var askID string
	if err := tx.QueryRow(ctx, `select id::text from asks where block_artifact_id = $1 and block_id = $2`, artifactID, blockID).Scan(&askID); err != nil {
		t.Fatalf("read the ask of block %s: %v", blockID, err)
	}
	change := asks.Answered(answer)
	change.Who, change.At = model.Actor{Kind: "user", ID: answer.User}, answer.At
	if _, err := asks.Settle(ctx, tx, askID, change); err != nil {
		t.Fatalf("answer the ask of block %s: %v", blockID, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer: %v", err)
	}
}

// askedTextAgentEdit replaces find with with in artifactID as an agent's write, and waits until
// every update the room took is durable, so the room stands at the stored head and a read of it is
// the resident room's.
func askedTextAgentEdit(t *testing.T, service *Service, artifactID, find, with string) {
	t.Helper()
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}},
		model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
		t.Fatalf("the agent's edit of %q: %v", find, err)
	}
	awaitRoomDurable(t, service, artifactID)
}

// awaitRoomDurable waits until every live update of artifactID's room has reached its persistence
// and landed.
func awaitRoomDurable(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
}

// askOpenersHolding is the ids of the ask blocks whose opening line in markdown holds the attribute
// name, in document order.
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

// residentEntryHoldsTree is what the head's ResidentEntryHoldsTreeForTest answers for artifactID's
// resident room: whether its resident entry keeps a document tree, and whether it records that the
// document holds an ask block.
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

// blockIDs is the id of each block answer lists, in order.
func blockIDs(answer AskedText) []string {
	ids := make([]string, len(answer.Blocks))
	for index, block := range answer.Blocks {
		ids[index] = block.ID
	}
	return ids
}

// askedTextRoom is one room of TestAskedTextOfAResidentRoomMatchesTheBase: its document as the
// fixture, its asks indexed by a settlement, the ask of ask-transport answered, and an agent's edit
// outside the asks, so it is an edited resident room. Where twoBuilds, another build serves while
// it settles, and settlement writes the answer into its ask block (rollWindowAskAttributes): the
// state, who answered and when, and the answer and its selection, all server-owned attributes the
// text routes take off. Each room is read as it is (the row named name) and again after an agent's
// edit inside an ask's question (name + "-after-agent-edit").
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
	answerAskOfBlock(t, database, artifactID, askedTextAnsweredBlock, askedTextAnswer())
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
			builds := residentReadBuildsMethod(t, service)
			before := builds()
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
			if built := builds() - before; built < 1 {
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

func residentReadBuildsMethod(t *testing.T, service *Service) func() int64 {
	t.Helper()
	method := reflect.ValueOf(service).MethodByName("ResidentReadBuildsForTest")
	if !method.IsValid() {
		t.Fatalf("ResidentReadBuildsForTest: no such method on *Service")
	}
	read, ok := method.Interface().(func() int64)
	if !ok {
		t.Fatalf("ResidentReadBuildsForTest has type %v, want func() int64", method.Type())
	}
	return read
}
