package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func newSchemaRepairService(database *store.Store) *Service {
	return New(Deps{
		Store:   database,
		Events:  events.NewBroker(),
		Origins: testOrigins,
		Settle:  20 * time.Millisecond,
	})
}

<<<<<<< ours
// A stored attribute's refusal still quotes its value to the reader, while the loading room
// logs only the refusal class.
||||||| base
func writeSchemaInvalidElement(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.InjectSchemaInvalidForTest(context.Background(), artifactID); err != nil {
		t.Fatalf("write crafted element: %v", err)
	}
}

// A crafted client can persist a tree outside the Proof schema. After a restart, replacing that
// document from markdown repairs it instead of leaving every replacement permanently refused.
func TestStoredTreeOutsideSchemaIsRepairedByReplacementAfterRestart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First\n")
	first := newSchemaRepairService(database)
	seedServiceText(t, first, artifactID, "before\n")
	writeSchemaInvalidElement(t, first, artifactID)
	if _, err := first.Text(context.Background(), artifactID); !errors.Is(err, ErrDocSchema) {
		t.Fatalf("read crafted tree: %v, want ErrDocSchema", err)
	}
	if err := docstest.Shutdown(t, context.Background(), first); err != nil {
		t.Fatalf("shutdown first service: %v", err)
	}

	second := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), second); err != nil {
			t.Errorf("shutdown second service: %v", err)
		}
	})
	if _, err := second.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("read crafted tree after restart: %v, want ErrDocOutsideSchema", err)
	}
	if _, err := joinedReplaceText(second, artifactID, "repaired\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replace unreadable document after restart: %v", err)
	}
	if text, err := second.Text(context.Background(), artifactID); err != nil || text != "repaired\n" {
		t.Fatalf("read repaired document: %q (%v), want repaired markdown", text, err)
	}
	if err := docstest.Shutdown(t, context.Background(), second); err != nil {
		t.Fatalf("shutdown repaired service: %v", err)
	}

	third := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), third); err != nil {
			t.Errorf("shutdown third service: %v", err)
		}
	})
	if text, err := third.Text(context.Background(), artifactID); err != nil || text != "repaired\n" {
		t.Fatalf("read repaired document after second restart: %q (%v), want repaired markdown", text, err)
	}
}

// A repair names no token: the live tree is outside the Proof schema, so it renders no markdown
// and has no token for any caller to name. One that names a token has named a token the
// document has never had, which is refused rather than taken with the guard dropped, and the
// unreadable document is left as it was; the repair that names none, the only way to fix such a
// document, is taken after it.
func TestSchemaRepairRefusesAReplacementThatNamesAToken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First\n")
	first := newSchemaRepairService(database)
	seedServiceText(t, first, artifactID, "before\n")
	writeSchemaInvalidElement(t, first, artifactID)
	if err := docstest.Shutdown(t, context.Background(), first); err != nil {
		t.Fatalf("shutdown first service: %v", err)
	}

	second := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), second); err != nil {
			t.Errorf("shutdown second service: %v", err)
		}
	})
	alice := model.Actor{Kind: "user", ID: "alice"}
	named := &model.EditPrecondition{Document: "sha256:" + strings.Repeat("a", 64)}
	if _, err := joinedReplaceTextNaming(second, artifactID, "repaired\n", alice, named); !errors.Is(err, ErrPreconditionUnavailable) {
		t.Fatalf("a repair naming a token = %v, want ErrPreconditionUnavailable", err)
	}
	if _, err := second.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("read after the refused repair: %v, want the document outside the schema, as it stood", err)
	}
	if _, err := joinedReplaceText(second, artifactID, "repaired\n", alice); err != nil {
		t.Fatalf("the repair naming no token: %v", err)
	}
	if text, err := second.Text(context.Background(), artifactID); err != nil || text != "repaired\n" {
		t.Fatalf("read the repaired document: %q (%v), want repaired markdown", text, err)
	}
}

// A repair has no readable previous tree to compare, so it preserves every open ask by its stored
// block ID and refuses a replacement that drops one.
func TestSchemaRepairKeepsOpenAskBlocks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	first := newSchemaRepairService(database)
	const ask = ":::ask{#keep urgency=\"med\" multiple=\"false\" state=\"open\"}\nKeep this decision?\n:::\n"
	seedServiceText(t, first, artifactID, ask)
	first.settleRoom(artifactID, 0)
	var askID string
	if err := database.Pool.QueryRow(context.Background(), `
		select id::text from asks where block_artifact_id = $1 and block_id = 'keep' and state = 'open'
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("read open ask: %v", err)
	}
	writeSchemaInvalidElement(t, first, artifactID)
	if err := docstest.Shutdown(t, context.Background(), first); err != nil {
		t.Fatalf("shutdown first service: %v", err)
	}

	second := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), second); err != nil {
			t.Errorf("shutdown second service: %v", err)
		}
	})
	_, err := joinedReplaceText(second, artifactID, "replacement without the ask\n", model.Actor{Kind: "user", ID: "alice"})
	var invalid *ErrInvalidAskBlock
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "keep") {
		t.Fatalf("replacement dropping the open ask: %v, want ErrInvalidAskBlock naming keep", err)
	}
	if _, err := joinedReplaceText(second, artifactID, ask+"\nRepaired.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replacement retaining the open ask: %v", err)
	}
	var state string
	if err := database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, askID).Scan(&state); err != nil {
		t.Fatalf("read retained ask: %v", err)
	}
	if state != "open" {
		t.Fatalf("retained ask state = %q, want open", state)
	}
}

// A repair is refused to an agent only for the answered asks whose block the document held before
// it, as its block index holds them: an answered ask whose block a person removed earlier is no
// block the repair drops, so it neither refuses the repair nor is named by its refusal. The spec
// holds two answered asks; alice, a person, removes q-gone; the document then falls outside the
// Proof schema, and an agent's session repairs it. A repair dropping q-kept too is refused for
// q-kept alone, and one keeping q-kept is taken.
func TestAnAgentsRepairIsRefusedOnlyForTheAnsweredAsksTheDocumentStillHeld(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\nThe corpus is written once.\n\n"
	kept := removedRestoreAsk("q-kept", "Which build writes the corpus?")
	issue := newRestoreIssue(t, head+removedRestoreAsk("q-gone", "Which store holds the corpus?")+kept)
	issue.answer(issue.spec, "q-gone", "The database we run.")
	issue.answer(issue.spec, "q-kept", "The base release.")
	issue.replaceAsPerson(issue.spec, head+kept)
	if removals := heldRemovalsOf(t, issue, blockAskOn(t, issue.service, issue.spec, "q-gone").ID); len(removals) != 1 || removals[0].ToID != "alice" {
		t.Fatalf("alice's removal of q-gone left the removals %+v, want one to alice", removals)
	}
	writeSchemaInvalidElement(t, issue.service, issue.spec)
	agent := model.Actor{Kind: "session", ID: "ses-repairing-agent"}

	_, err := joinedReplaceText(issue.service, issue.spec, head+"Repaired without either ask.\n", agent)
	var refused *ErrAnsweredAskKept
	if !errors.As(err, &refused) || len(refused.Asks) != 1 || !strings.HasSuffix(refused.Asks[0].Block, "#b-q-kept") {
		t.Fatalf("the agent's repair dropping q-kept answered %v, want ErrAnsweredAskKept naming q-kept alone", err)
	}
	if _, err := joinedReplaceText(issue.service, issue.spec, head+kept+"Repaired.\n", agent); err != nil {
		t.Fatalf("the agent's repair keeping q-kept answered %v, want it taken: q-gone left the spec in alice's earlier write", err)
	}
	if text, err := issue.service.Text(context.Background(), issue.spec); err != nil || !strings.Contains(text, "Repaired.") {
		t.Fatalf("the repaired spec reads %q (%v), want the agent's repair", text, err)
	}
}

// A repair's markdown is a whole new document, so every ask block it holds is held to the ask
// content rule, as a replacement over a readable document holds each ask it writes: a question
// given only a list is refused, and the unreadable document stays as it was rather than taking
// an ask block the browser editor would drop.
func TestSchemaRepairRefusesAnAskBlockTheContentRuleRefuses(t *testing.T) {
	t.Parallel()
	const broken = ":::ask{#ask-broken}\n- only a list\n- no question\n:::\n"
	for _, test := range []struct {
		name       string
		unreadable bool
	}{
		{"over a readable document", false},
		{"repairing an unreadable document", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			service := newSchemaRepairService(database)
			testcleanup.Add(t, func() {
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			seedServiceText(t, service, artifactID, "before\n")
			if test.unreadable {
				writeSchemaInvalidElement(t, service, artifactID)
			}
			_, err := joinedReplaceText(service, artifactID, broken, model.Actor{Kind: "user", ID: "alice"})
			var invalid *ErrInvalidAskBlock
			if !errors.As(err, &invalid) {
				t.Fatalf("replace with an ask block holding only a list: %v, want ErrInvalidAskBlock", err)
			}
			text, err := service.Text(context.Background(), artifactID)
			if test.unreadable {
				if !errors.Is(err, ErrDocOutsideSchema) {
					t.Fatalf("read after the refused repair: %q (%v), want ErrDocOutsideSchema", text, err)
				}
			} else if err != nil || text != "before\n" {
				t.Fatalf("read after the refused replacement: %q (%v), want \"before\\n\"", text, err)
			}
		})
	}
}

// A stored attribute's refusal still quotes its value to the reader, while the loading room
// logs only the refusal class.
=======
func writeSchemaInvalidElement(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if err := service.InjectSchemaInvalidForTest(context.Background(), artifactID); err != nil {
		t.Fatalf("write crafted element: %v", err)
	}
}

func TestStoredTreeOutsideSchemaIsRepairedByReplacementAfterRestart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First\n")
	first := newSchemaRepairService(database)
	seedServiceText(t, first, artifactID, "before\n")
	writeSchemaInvalidElement(t, first, artifactID)
	if _, err := first.Text(context.Background(), artifactID); !errors.Is(err, ErrDocSchema) {
		t.Fatalf("read crafted tree: %v, want ErrDocSchema", err)
	}
	if err := docstest.Shutdown(t, context.Background(), first); err != nil {
		t.Fatalf("shutdown first service: %v", err)
	}

	second := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), second); err != nil {
			t.Errorf("shutdown second service: %v", err)
		}
	})
	if _, err := second.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("read crafted tree after restart: %v, want ErrDocOutsideSchema", err)
	}
	if _, err := joinedReplaceText(second, artifactID, "repaired\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replace unreadable document after restart: %v", err)
	}
	if text, err := second.Text(context.Background(), artifactID); err != nil || text != "repaired\n" {
		t.Fatalf("read repaired document: %q (%v), want repaired markdown", text, err)
	}
	if err := docstest.Shutdown(t, context.Background(), second); err != nil {
		t.Fatalf("shutdown repaired service: %v", err)
	}

	third := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), third); err != nil {
			t.Errorf("shutdown third service: %v", err)
		}
	})
	if text, err := third.Text(context.Background(), artifactID); err != nil || text != "repaired\n" {
		t.Fatalf("read repaired document after second restart: %q (%v), want repaired markdown", text, err)
	}
}

func TestSchemaRepairRefusesAReplacementThatNamesAToken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First\n")
	first := newSchemaRepairService(database)
	seedServiceText(t, first, artifactID, "before\n")
	writeSchemaInvalidElement(t, first, artifactID)
	if err := docstest.Shutdown(t, context.Background(), first); err != nil {
		t.Fatalf("shutdown first service: %v", err)
	}

	second := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), second); err != nil {
			t.Errorf("shutdown second service: %v", err)
		}
	})
	alice := model.Actor{Kind: "user", ID: "alice"}
	named := &model.EditPrecondition{Document: "sha256:" + strings.Repeat("a", 64)}
	if _, err := joinedReplaceTextNaming(second, artifactID, "repaired\n", alice, named); !errors.Is(err, ErrPreconditionUnavailable) {
		t.Fatalf("a repair naming a token = %v, want ErrPreconditionUnavailable", err)
	}
	if _, err := second.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("read after the refused repair: %v, want the document outside the schema, as it stood", err)
	}
	if _, err := joinedReplaceText(second, artifactID, "repaired\n", alice); err != nil {
		t.Fatalf("the repair naming no token: %v", err)
	}
	if text, err := second.Text(context.Background(), artifactID); err != nil || text != "repaired\n" {
		t.Fatalf("read the repaired document: %q (%v), want repaired markdown", text, err)
	}
}

func TestSchemaRepairKeepsOpenAskBlocks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	first := newSchemaRepairService(database)
	const ask = ":::ask{#keep urgency=\"med\" multiple=\"false\" state=\"open\"}\nKeep this decision?\n:::\n"
	seedServiceText(t, first, artifactID, ask)
	first.settleRoom(artifactID, 0)
	var askID string
	if err := database.Pool.QueryRow(context.Background(), `
		select id::text from asks where block_artifact_id = $1 and block_id = 'keep' and state = 'open'
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("read open ask: %v", err)
	}
	writeSchemaInvalidElement(t, first, artifactID)
	if err := docstest.Shutdown(t, context.Background(), first); err != nil {
		t.Fatalf("shutdown first service: %v", err)
	}

	second := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), second); err != nil {
			t.Errorf("shutdown second service: %v", err)
		}
	})
	_, err := joinedReplaceText(second, artifactID, "replacement without the ask\n", model.Actor{Kind: "user", ID: "alice"})
	var invalid *ErrInvalidAskBlock
	if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "keep") {
		t.Fatalf("replacement dropping the open ask: %v, want ErrInvalidAskBlock naming keep", err)
	}
	if _, err := joinedReplaceText(second, artifactID, ask+"\nRepaired.\n", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replacement retaining the open ask: %v", err)
	}
	var state string
	if err := database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, askID).Scan(&state); err != nil {
		t.Fatalf("read retained ask: %v", err)
	}
	if state != "open" {
		t.Fatalf("retained ask state = %q, want open", state)
	}
}

func TestAnAgentsRepairIsRefusedOnlyForTheAnsweredAsksTheDocumentStillHeld(t *testing.T) {
	t.Parallel()
	const head = "# Spec\n\nThe corpus is written once.\n\n"
	kept := removedRestoreAsk("q-kept", "Which build writes the corpus?")
	issue := newRestoreIssue(t, head+removedRestoreAsk("q-gone", "Which store holds the corpus?")+kept)
	issue.answer(issue.spec, "q-gone", "The database we run.")
	issue.answer(issue.spec, "q-kept", "The base release.")
	issue.replaceAsPerson(issue.spec, head+kept)
	if removals := heldRemovalsOf(t, issue, blockAskOn(t, issue.service, issue.spec, "q-gone").ID); len(removals) != 1 || removals[0].ToID != "alice" {
		t.Fatalf("alice's removal of q-gone left the removals %+v, want one to alice", removals)
	}
	writeSchemaInvalidElement(t, issue.service, issue.spec)
	agent := model.Actor{Kind: "session", ID: "ses-repairing-agent"}

	_, err := joinedReplaceText(issue.service, issue.spec, head+"Repaired without either ask.\n", agent)
	var refused *ErrAnsweredAskKept
	if !errors.As(err, &refused) || len(refused.Asks) != 1 || !strings.HasSuffix(refused.Asks[0].Block, "#b-q-kept") {
		t.Fatalf("the agent's repair dropping q-kept answered %v, want ErrAnsweredAskKept naming q-kept alone", err)
	}
	if _, err := joinedReplaceText(issue.service, issue.spec, head+kept+"Repaired.\n", agent); err != nil {
		t.Fatalf("the agent's repair keeping q-kept answered %v, want it taken: q-gone left the spec in alice's earlier write", err)
	}
	if text, err := issue.service.Text(context.Background(), issue.spec); err != nil || !strings.Contains(text, "Repaired.") {
		t.Fatalf("the repaired spec reads %q (%v), want the agent's repair", text, err)
	}
}

func TestSchemaRepairRefusesAnAskBlockTheContentRuleRefuses(t *testing.T) {
	t.Parallel()
	const broken = ":::ask{#ask-broken}\n- only a list\n- no question\n:::\n"
	for _, test := range []struct {
		name       string
		unreadable bool
	}{
		{"over a readable document", false},
		{"repairing an unreadable document", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			service := newSchemaRepairService(database)
			testcleanup.Add(t, func() {
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			seedServiceText(t, service, artifactID, "before\n")
			if test.unreadable {
				writeSchemaInvalidElement(t, service, artifactID)
			}
			_, err := joinedReplaceText(service, artifactID, broken, model.Actor{Kind: "user", ID: "alice"})
			var invalid *ErrInvalidAskBlock
			if !errors.As(err, &invalid) {
				t.Fatalf("replace with an ask block holding only a list: %v, want ErrInvalidAskBlock", err)
			}
			text, err := service.Text(context.Background(), artifactID)
			if test.unreadable {
				if !errors.Is(err, ErrDocOutsideSchema) {
					t.Fatalf("read after the refused repair: %q (%v), want ErrDocOutsideSchema", text, err)
				}
			} else if err != nil || text != "before\n" {
				t.Fatalf("read after the refused replacement: %q (%v), want \"before\\n\"", text, err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
>>>>>>> theirs
func TestAStoredRefusalOfAnAttributesValueIsLoggedWithoutTheValue(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	logs, logger := testLogger(slog.LevelInfo)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(transaction *crdt.Transaction) {
		ask := crdt.NewYXmlElement("ask")
		fragment.InsertElement(transaction, 0, ask)
		ask.SetAttributeValue(transaction, "answered_at", address)
		paragraph := crdt.NewYXmlElement("paragraph")
		ask.InsertElement(transaction, 0, paragraph)
		question := crdt.NewYXmlText()
		paragraph.InsertText(transaction, 0, question)
		question.Insert(transaction, 0, "Which one?", nil)
	})
	stored := NewPgVersioned(database)
	stored.logger = logger
	if _, err := stored.AppendUpdate(context.Background(), artifactID, crdt.EncodeStateAsUpdateV1(doc, nil)); err != nil {
		t.Fatalf("store the ask answered at an address: %v", err)
	}
	service := newTestServiceOnTo(t, database, logger)
	service.settle = time.Hour
	if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) || !strings.Contains(err.Error(), address) {
		t.Fatalf("read the ask answered at an address: %v, want ErrDocOutsideSchema quoting the value", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the ask answered at an address: %v", err)
	}
	if lines := logs.Lines(""); strings.Contains(lines, address) {
		t.Errorf("a log line holds the document's attribute value:\n%s", lines)
	}
	if lines, want := logs.Lines("room="+artifactID), fmt.Sprintf("error=%q", ErrDocSchema.Error()); !strings.Contains(lines, want) {
		t.Errorf("the document's log has no refusal class %s:\n%s", want, lines)
	}
}

func TestARefusalOfAnAskOrACheckIsLoggedByItsClassWithoutItsText(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	question := "Should " + address + " review it?"
	broken := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type:  "ask",
		Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("a1")},
		Children: []*pmdoc.Node{
			{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: question}}},
			{Type: "code_block", Children: []*pmdoc.Node{{Type: "text", Text: "x"}}},
		},
	}}}
	reason := validateStoredAskBlocks(broken)
	if reason == nil {
		t.Fatal("an ask holding a code block after its question breaks no content rule")
	}
	check := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{
		Type:  "check",
		Attrs: pmdoc.Attrs{BlockID: pmdoc.Some("c1"), Block: pmdoc.BlockValues{"ci_check": address, "run": "go test ./..."}},
	}}}
	refusals := []struct {
		name  string
		err   error
		class string
	}{
		{"an ask block breaking its content rule", &ErrInvalidAskBlock{Reason: reason}, "the write would leave an ask block unreadable"},
		{"an ask block carrying the question otherwise", compareAskBlockText(askBlock{question: question}, AskBlockText{Question: "Should we review it?"}), "the ask block cannot carry the text unchanged"},
		{"a check block whose ci_check breaks a rule", refuseCICheckText(introducedCIChecks(checkBlockNodes(check), nil)), "the write leaves a check block whose ci_check breaks a rule"},
	}
	logs := &logtest.Recorder{}
	logger := slog.New(logs)
	want := map[string]string{}
	for _, refusal := range refusals {
		if refusal.err == nil || !strings.Contains(refusal.err.Error(), address) {
			t.Fatalf("%s: %v, want a refusal quoting the address", refusal.name, refusal.err)
		}
		for _, wrapped := range []struct {
			how string
			err error
		}{
			{"bare", refusal.err},
			{"wrapped with %w", fmt.Errorf("sweep the ask blocks of a closed issue: %w", refusal.err)},
		} {
			line := refusal.name + ", " + wrapped.how
			if got := RefusalClass(wrapped.err); got != refusal.class {
				t.Errorf("%s: RefusalClass = %q, want %q", line, got, refusal.class)
			}
			want[line] = refusal.class
			logger.Warn(line, "error", LoggedError(wrapped.err))
		}
	}
	got := map[string]string{}
	for _, record := range logs.Records() {
		record.Attrs(func(attribute slog.Attr) bool {
			if strings.Contains(attribute.Value.String(), address) {
				t.Errorf("the line %q holds refusal text in %s: %q", record.Message, attribute.Key, attribute.Value.String())
			}
			if attribute.Key == "error" {
				got[record.Message] = attribute.Value.String()
			}
			return true
		})
	}
	if !maps.Equal(got, want) {
		t.Errorf("the lines name their refusals as %v, want %v", got, want)
	}
}

func TestLoggedFaultKeepsOnlyFixedClassesAndDatabaseMetadata(t *testing.T) {
	t.Parallel()
	const address = "person-7@example.com"
	for _, test := range []struct {
		name   string
		err    error
		fields map[string]string
		types  []string
	}{
		{
			name:   "the most particular room sentinel",
			err:    fmt.Errorf("load %s: %w", address, ErrRoomBehindHead),
			fields: map[string]string{"sentinel": ErrRoomBehindHead.Error()},
			types:  []string{"*fmt.wrapError", "*fmt.wrapError", "*errors.errorString"},
		},
		{
			name:   "joined size sentinels with identical words",
			err:    errors.Join(ErrDocumentTooLarge, pmdoc.ErrTooManyElements),
			fields: map[string]string{"sentinel": "document too large to store"},
			types:  []string{"*errors.joinError", "*errors.errorString", "*errors.errorString"},
		},
		{
			name: "database fields without row detail",
			err: fmt.Errorf("store %s: %w", address, &pgconn.PgError{
				Code: pgerrcode.UniqueViolation, ConstraintName: "document_versions_pkey",
				Message: "cannot store " + address, Detail: "the row holds " + address,
			}),
			fields: map[string]string{"sqlstate": pgerrcode.UniqueViolation, "constraint": "document_versions_pkey"},
			types:  []string{"*fmt.wrapError", "*pgconn.PgError"},
		},
		{
			name:   "a wrapped typed ask refusal",
			err:    fmt.Errorf("settle the ask: %w", &ErrInvalidAskBlock{Reason: fmt.Errorf("the question names %s", address)}),
			fields: map[string]string{"refusal": "the write would leave an ask block unreadable"},
			types:  []string{"*fmt.wrapError", "*docs.ErrInvalidAskBlock", "*errors.errorString"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			logs := &logtest.Recorder{}
			slog.New(logs).Error("handler fault", "error", LoggedFault(test.err))
			records := logs.Records()
			if len(records) != 1 {
				t.Fatalf("logged %d records, want one", len(records))
			}
			fields := map[string]string{}
			var types []string
			records[0].Attrs(func(attribute slog.Attr) bool {
				if attribute.Key != "error" || attribute.Value.Kind() != slog.KindGroup {
					t.Errorf("fault attribute = %s, want the structured error group", attribute)
					return true
				}
				for _, field := range attribute.Value.Group() {
					if strings.Contains(field.Value.String(), address) {
						t.Errorf("fault field %s holds document text: %s", field.Key, field.Value)
					}
					if field.Key == "types" {
						types, _ = field.Value.Any().([]string)
					} else {
						fields[field.Key] = field.Value.String()
					}
				}
				return true
			})
			if !maps.Equal(fields, test.fields) {
				t.Errorf("fault fields = %v, want %v", fields, test.fields)
			}
			if !slices.Equal(types, test.types) {
				t.Errorf("fault types = %v, want %v", types, test.types)
			}
		})
	}
}
