package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMarkQuoteWritesMarkAndReturnsCoveredText(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	spec := MarkSpec{Kind: MarkAsk, ID: "ask-1", By: model.Actor{Kind: "session", ID: "s1"}}

	anchored, err := joinedMarkQuote(service, artifactID, spec, "brown", nil)
	if err != nil || anchored.Quote != "brown" {
		t.Fatalf("MarkQuote = %q, %v", anchored.Quote, err)
	}

	tree := liveTree(t, service, artifactID)
	r, got, ok := pmdoc.FindMark(tree, "dispatchAsk", "ask-1")
	if !ok || got != "brown" || r != (pmdoc.Range{From: 11, To: 16}) {
		t.Fatalf("FindMark = %v %q %v", r, got, ok)
	}
	attrs, _ := pmdoc.FindMarkAttrs(tree, "dispatchAsk", "ask-1")
	if by := attrs.By().Value(); by != "unknown" {
		t.Fatalf("by = %q, want no agent named", by)
	}
	if text, _ := service.Text(context.Background(), artifactID); text != "The quick brown fox\n" {
		t.Fatalf("marks must not render: %q", text)
	}

	var ambiguous *pmdoc.ErrTargetAmbiguous
	if _, err := joinedMarkQuote(service, artifactID, spec, "o", nil); !errors.As(err, &ambiguous) {
		t.Fatalf("ambiguous quote err = %v", err)
	}
	if _, err := joinedMarkQuote(service, artifactID, spec, "purple", nil); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("missing quote err = %v", err)
	}
}

func TestMarkQuoteRefusesAQuoteWhereItsMarkCannotStand(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "---\ntitle: Rollout plan\n---\n\nIntro.\n\n```\nrun the tests\n```\n")
	before, updates := liveTree(t, service, artifactID), storedUpdateCount(t, service.store, artifactID)
	for _, test := range []struct {
		kind        MarkKind
		quote, want string
	}{
		{MarkAsk, "run the tests", "A question cannot stand on text in a code block. Quote a paragraph or a heading beside it."},
		{MarkAsk, "Rollout plan", "A question cannot stand on text in the front matter. Quote a paragraph or a heading beside it."},
		{MarkComment, "Rollout plan", "A comment cannot stand on text in the front matter. Quote a paragraph or a heading beside it."},
		{MarkSuggestion, "Rollout plan", "A suggestion cannot stand on text in the front matter. Quote a paragraph or a heading beside it."},
	} {
		spec := MarkSpec{Kind: test.kind, ID: "refused", By: model.Actor{Kind: "user", ID: "alice"}}
		if _, err := joinedMarkQuote(service, artifactID, spec, test.quote, nil); err == nil || errors.Is(err, ErrDocSchema) || err.Error() != test.want {
			t.Errorf("%s on %q = %v, want %q and no ErrDocSchema", test.kind, test.quote, err, test.want)
		}
	}
	if after := liveTree(t, service, artifactID); !after.EqualWithBlockIDs(before) {
		t.Errorf("the document after the refusals =\n%s\nwant\n%s", treeMarkdown(after), treeMarkdown(before))
	}
	if after := storedUpdateCount(t, service.store, artifactID); after != updates {
		t.Errorf("the refusals stored %d updates, want none", after-updates)
	}

	unknown := MarkSpec{Kind: "proofUnknown", ID: "unknown", By: model.Actor{Kind: "user", ID: "alice"}}
	if _, err := joinedMarkQuote(service, artifactID, unknown, "Intro.", nil); !errors.Is(err, ErrDocSchema) || errors.Is(err, ErrDocOutsideSchema) {
		t.Errorf("a mark the schema does not hold = %v, want ErrDocSchema as the write's own fault", err)
	}
}

func TestAMarkNamesAPersonAndNoAgent(t *testing.T) {
	t.Parallel()
	for writer, want := range map[model.Actor]string{
		{Kind: "user", ID: "alice"}: "user:alice",
		{Kind: "session", ID: "s1"}: "unknown",
	} {
		for _, kind := range []MarkKind{MarkAsk, MarkComment, MarkSuggestion} {
			mark := MarkSpec{Kind: kind, ID: "m1", By: writer}.pmMark()
			if by := mark.Attrs.By().Value(); by != want {
				t.Errorf("the %s of %s %s is by %q, want %q", kind, writer.Kind, writer.ID, by, want)
			}
		}
	}
}

func TestMarkQuoteJoinsTheCallerTransaction(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")

	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	joined, ledger := service.Join(context.Background(), tx)
	if _, err := service.MarkQuote(joined, artifactID, MarkSpec{
		Kind: MarkComment,
		ID:   "c1",
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, "quick", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "c1"); ok {
		t.Fatal("the room holds a mark whose transaction has not committed")
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	ledger.Discard()
	if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "c1"); ok {
		t.Fatal("rolled-back mark reached the room")
	}
}

type armedMarkWait struct {
	d    time.Duration
	fire chan time.Time
}

type verifiedMark struct {
	anchored Anchored
	err      error
}

func holdMarkWaits(service *Service) (arms <-chan armedMarkWait, misses <-chan struct{}) {
	armed := make(chan armedMarkWait, 1)
	service.markTimer = func(d time.Duration) (<-chan time.Time, func() bool) {
		fire := make(chan time.Time)
		armed <- armedMarkWait{d: d, fire: fire}
		return fire, func() bool { return true }
	}
	missed := make(chan struct{}, 1)
	service.afterMarkMiss = func(string) { signal(missed) }
	return armed, missed
}

func startVerifyMark(service *Service, artifactID, id string) <-chan verifiedMark {
	found := make(chan verifiedMark, 1)
	go func() {
		anchored, err := service.VerifyMark(context.Background(), artifactID, MarkComment, id)
		found <- verifiedMark{anchored, err}
	}()
	return found
}

func TestVerifyMarkWaitsForTheBrowserUpdate(t *testing.T) {
	t.Parallel()
	waits := testwait.Context(t)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := New(Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Settle:   time.Hour,
		MarkWait: 300 * time.Millisecond,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, artifactID, "The quick brown fox")

	arms, misses := holdMarkWaits(service)
	var armed []armedMarkWait
	testcleanup.Add(t, func() {
		for _, wait := range armed {
			close(wait.fire)
		}
	})
	awaitArm := func(call string) armedMarkWait {
		t.Helper()
		arm := testwait.Receive(t, "VerifyMark of "+call+" to arm its wait", arms)
		armed = append(armed, arm)
		if arm.d != 300*time.Millisecond {
			t.Errorf("VerifyMark of %s armed its wait for %v, want MarkWait, 300ms", call, arm.d)
		}
		return arm
	}

	found := startVerifyMark(service, artifactID, "b1")
	awaitArm("the mark the browser writes")
	select {
	case <-misses:
	case got := <-found:
		t.Fatalf("VerifyMark of the mark the browser writes answered %q, %v before it had looked and missed it", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark of the mark the browser writes never looked and missed it")
	}
	browserMark(t, service, artifactID, "proofComment", "b1", "brown")
	got := testwait.Receive(t, "VerifyMark to answer the mark the browser wrote while it waited", found)
	if got.err != nil || got.anchored.Quote != "brown" {
		t.Fatalf("VerifyMark = %q, %v", got.anchored.Quote, got.err)
	}

	missing := make(chan error, 1)
	go func() {
		_, err := service.VerifyMark(context.Background(), artifactID, MarkComment, "never")
		missing <- err
	}()
	wait := awaitArm("a mark the document never takes")
	select {
	case wait.fire <- time.Now():
	case err := <-missing:
		t.Fatalf("VerifyMark of a mark the document never takes answered %v before its wait fired", err)
	case <-waits.Done():
		t.Fatal("VerifyMark of a mark the document never takes neither waited on its wait nor answered")
	}
	err := testwait.Receive(t, "VerifyMark to answer once its wait fired", missing)
	if !errors.Is(err, ErrAnchorMissing) {
		t.Fatalf("VerifyMark of a mark the document never takes = %v, want ErrAnchorMissing once its wait fired", err)
	}
}

func TestVerifyMarkReadsTheDocumentAgainWhenItsWaitEnds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := New(Deps{
		Store:    database,
		Events:   events.NewBroker(),
		Settle:   time.Hour,
		MarkWait: 300 * time.Millisecond,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, artifactID, "The quick brown fox")

	arms, misses := holdMarkWaits(service)
	var arm armedMarkWait
	testcleanup.Add(t, func() {
		if arm.fire != nil {
			close(arm.fire)
		}
	})
	var replaced atomic.Int32
	service.afterReadWarm = func(room string) {
		if room != artifactID || !replaced.CompareAndSwap(0, 1) {
			return
		}
		if err := service.Evict(context.Background(), room); err != nil {
			t.Errorf("evict the warm room: %v", err)
		}
	}

	found := startVerifyMark(service, artifactID, "b1")
	waits := testwait.Context(t)
	select {
	case arm = <-arms:
		if arm.d != 300*time.Millisecond {
			t.Errorf("VerifyMark armed its wait for %v, want MarkWait, 300ms", arm.d)
		}
	case got := <-found:
		t.Fatalf("VerifyMark answered %q, %v before it armed its wait", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark armed no wait")
	}
	select {
	case <-misses:
	case got := <-found:
		t.Fatalf("VerifyMark answered %q, %v before it had looked and missed the mark", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark never looked and missed the mark")
	}
	browserMark(t, service, artifactID, "proofComment", "b1", "brown")
	select {
	case arm.fire <- time.Now():
	case got := <-found:
		t.Fatalf("VerifyMark answered %q, %v before its wait fired: the mark reached the instance it subscribed to, so this run proves nothing", got.anchored.Quote, got.err)
	case <-waits.Done():
		t.Fatal("VerifyMark neither waited on its wait nor answered")
	}
	got := testwait.Receive(t, "VerifyMark to answer once its wait fired", found)
	if got.err != nil || got.anchored.Quote != "brown" {
		t.Fatalf("VerifyMark of a mark written into the room that replaced the subscribed one = %q, %v, want brown", got.anchored.Quote, got.err)
	}
}

func TestVerifyMarkFindsEachOfTwoCommentsOverOneWord(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick brown", testRecordMarkAttrs("c1", "user:bob"))
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "brown", testRecordMarkAttrs("c2", "user:alice"))
	for id, want := range map[string]string{"c1": "quick brown", "c2": "brown"} {
		anchored, err := service.VerifyMark(context.Background(), artifactID, MarkComment, id)
		if err != nil || anchored.Quote != want {
			t.Fatalf("VerifyMark(%s) = %q, %v; want %q", id, anchored.Quote, err, want)
		}
	}
}

func TestMarkQuoteKeepsAnotherRecordOfTheKindOnTheSameText(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	for _, step := range []struct{ id, quote string }{{"c1", "quick brown"}, {"c2", "brown"}} {
		anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{
			Kind: MarkComment, ID: step.id, By: model.Actor{Kind: "session", ID: "s1"},
		}, step.quote, nil)
		if err != nil || anchored.Quote != step.quote {
			t.Fatalf("MarkQuote(%s) = %q, %v", step.id, anchored.Quote, err)
		}
	}
	tree := liveTree(t, service, artifactID)
	for id, want := range map[string]string{"c1": "quick brown", "c2": "brown"} {
		if _, quote, ok := pmdoc.FindMark(tree, "proofComment", id); !ok || quote != want {
			t.Fatalf("FindMark(%s) = %q %t, want %q", id, quote, ok, want)
		}
	}
}

func TestSuggestionKindReadsBrowserMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "quick", testInsertMarkAttrs("insert-1", "user:alice"))
	kind, err := service.SuggestionKind(context.Background(), artifactID, "insert-1")
	if err != nil || kind != "insert" {
		t.Fatalf("SuggestionKind = %q, %v, want insert", kind, err)
	}
}

func TestAcceptSuggestionReplacesMarkedTextAndRemovesTheMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "brown", nil); err != nil {
		t.Fatal(err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "*red*", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	waitForDocumentText(t, service, artifactID, "The quick *red* fox\n")
	if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), "proofSuggestion", "s1"); ok {
		t.Fatal("mark survived accept")
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "x", model.Actor{Kind: "user", ID: "alice"}); !errors.Is(err, ErrAnchorOrphaned) {
		t.Fatalf("second accept err = %v", err)
	}
}

func TestEditsBesideAPlainWebAddressInTheirParagraphAreAccepted(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Placeholder.\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "The quick fox x;https://x.test jumps over the lazy dog"}}
		return tree
	})
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "quick", With: "slow"}}, alice, nil); err != nil {
		t.Fatalf("replace beside the address: %v", err)
	}
	spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "lazy", nil); err != nil {
		t.Fatalf("suggest beside the address: %v", err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "sleepy", alice); err != nil {
		t.Fatalf("accept beside the address: %v", err)
	}
	const want = "The slow fox x;https://x.test jumps over the sleepy dog"
	if got := pmdoc.TextContent(liveTree(t, service, artifactID).Children[0]); got != want {
		t.Fatalf("the paragraph holds %q, want %q", got, want)
	}
}

func TestRejectSuggestionInCodeGivesBackTheCode(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::callout{#c1 kind=\"note\" title=\"T\"}\n```\nabc added\n```\n:::\n")
	browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", " added", testInsertMarkAttrs("ins", "user:bob"))
	if err := joinedRejectSuggestion(service, artifactID, "ins", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("reject: %v", err)
	}
	waitForDocumentText(t, service, artifactID, ":::callout{#c1 kind=\"note\" title=\"T\"}\n```\nabc\n```\n:::\n")
}

func TestRejectSuggestionDeletesTheInsertsText(t *testing.T) {
	t.Parallel()
	const (
		table    = "\n\n| ZZNext | b |\n| --- | --- |\n| c | d |\n"
		narrowed = "\n\n|  | b |\n| --- | --- |\n| c | d |\n"
	)
	for _, test := range []struct {
		name, spec string
		runs       []string
		want       string
	}{
		{"code into a table cell", "Intro.\n\n```\nabcQQ\n```" + table, []string{"QQ", "ZZ"}, "Intro.\n\n```\nabcNext\n```" + narrowed},
		{"code in a callout into a table cell", ":::callout{#c1 kind=\"note\" title=\"T\"}\n```\nabcQQ\n```\n:::" + table, []string{"QQ", "ZZ"}, ":::callout{#c1 kind=\"note\" title=\"T\"}\n```\nabcNext\n```\n:::" + narrowed},
		{"code into a whole table cell", "Intro.\n\n```\nabcQQ\n```\n\n| ZZ | b |\n| --- | --- |\n| c | d |\n", []string{"QQ", "ZZ"}, "Intro.\n\n```\nabc\n```" + narrowed},
		{"a paragraph into a table cell", "Intro QQ" + table, []string{"QQ", "ZZ"}, "Intro Next" + narrowed},
		{"a paragraph split by the insert", "HelloQQ\n\nZZ world.\n", []string{"QQ", "ZZ"}, "Hello world.\n"},
		{"a list item split by the insert", "- HelloQQ\n- ZZ world.\n", []string{"QQ", "ZZ"}, "- Hello world.\n"},
		{"a heading split by the insert", "# HelloQQ\n\n# ZZ world.\n", []string{"QQ", "ZZ"}, "# Hello world.\n"},
		{"a heading into a paragraph", "# HelloQQ\n\nZZ world.\n", []string{"QQ", "ZZ"}, "# Hello world.\n"},
		{"two runs in one paragraph, text between them", "keep QQ this ZZ drop\n", []string{"QQ", "ZZ"}, "keep  this  drop\n"},
		{"a paragraph into a one-column table's header cell", "Intro QQ\n\n| ZZNext |\n| --- |\n| c |\n", []string{"QQ", "ZZ"}, "Intro Next\n\n|  |\n| --- |\n| c |\n"},
		{"a paragraph into an aligned table's first header cell", "abcQQ\n\n| ZZa | b | e |\n| :---: | :--- | ---: |\n| c | d | f |\n", []string{"QQ", "ZZ"}, "abca\n\n|  | b | e |\n| :---: | :--- | ---: |\n| c | d | f |\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.spec)
			for _, run := range test.runs {
				browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, testInsertMarkAttrs("ins", "user:bob"))
			}
			if err := joinedRejectSuggestion(service, artifactID, "ins", model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("reject: %v", err)
			}
			waitForDocumentText(t, service, artifactID, test.want)
			live := liveTree(t, service, artifactID)
			for _, block := range live.Children {
				if err := pmdoc.ReadBackBlock(block).Shape; err != nil {
					t.Errorf("after the reject a %s reads back otherwise: %v", block.Type, err)
				}
			}
			if len(pmdoc.ListMarks(live)) != 0 {
				t.Fatal("the insert's mark survived the reject")
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRejectSuggestionRefusesARemovalTheDocumentCannotHold(t *testing.T) {
	t.Parallel()
	const callout = ":::callout{#c1 kind=\"note\" title=\"T\"}\nZZ world.\n:::\n"
	for _, test := range []struct{ name, spec, says string }{
		{"a paragraph into a callout", "HelloQQ\n\n" + callout, "runs into an ask or callout"},
		{"a list item into a callout in it", "- HelloQQ\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  ZZ world.\n  :::\n", "runs into an ask or callout"},
		{"a paragraph into an ask", "HelloQQ\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nZZ Which?\n:::\n", "runs into an ask or callout"},
		{"a callout into a callout", ":::callout{#c0 kind=\"note\" title=\"U\"}\nHelloQQ\n:::\n\n" + callout, "runs into an ask or callout"},
		{"code into a callout", "```\nabcQQ\n```\n\n" + callout, "runs into an ask or callout"},
		{"one table into the next", "| a |\n| --- |\n| bQQ |\n\n| ZZc |\n| --- |\n| d |\n", "from one table into the next"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.spec)
			for _, run := range []string{"QQ", "ZZ"} {
				browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", run, testInsertMarkAttrs("ins", "user:bob"))
			}
			before, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			err = joinedRejectSuggestion(service, artifactID, "ins", model.Actor{Kind: "user", ID: "alice"})
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "anchor" || !strings.Contains(invalid.Reason, test.says) || !strings.Contains(invalid.Reason, "accept the suggestion") {
				t.Fatalf("reject: %v, want an invalid anchor saying %q and offering to accept the suggestion", err, test.says)
			}
			if after, err := service.Text(context.Background(), artifactID); err != nil || after != before {
				t.Fatalf("after the refused reject = %q (%v), want unchanged %q", after, err, before)
			}
		})
	}
}

func TestRejectSuggestionEmptyingATaskAboveABlockStoresThePlainItem(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, spec, want string }{
		{"before a nested list", "- [ ] QQ\n  - child\n", "- - child\n"},
		{"before a second paragraph", "- [ ] QQ\n\n  more\n", "- more\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.spec)
			browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "QQ", testInsertMarkAttrs("ins", "user:bob"))
			if err := joinedRejectSuggestion(service, artifactID, "ins", model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("reject: %v", err)
			}
			waitForDocumentText(t, service, artifactID, test.want)
		})
	}
}

func TestRejectSuggestionIsKindAware(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "keep this and drop that")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkSuggestion,
		ID:   "rep",
		By:   model.Actor{Kind: "session", ID: "s1"},
	}, "this", nil); err != nil {
		t.Fatal(err)
	}
	browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "that", testInsertMarkAttrs("ins", "user:bob"))
	if err := joinedRejectSuggestion(service, artifactID, "rep", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := joinedRejectSuggestion(service, artifactID, "ins", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	waitForDocumentText(t, service, artifactID, "keep this and drop&#32;\n")
	if len(pmdoc.ListMarks(liveTree(t, service, artifactID))) != 0 {
		t.Fatal("marks survived reject")
	}
}

func TestProjectMarkWritesProofStoredMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	record := MarkRecord{
		Kind:      "comment",
		By:        "user:alice",
		CreatedAt: "2026-09-10T00:00:00Z",
		Text:      "why?",
		Replies: []MarkReply{{
			By:   "session:s1",
			Text: "because",
			At:   "2026-09-10T00:01:00Z",
		}},
	}
	if err := joinedProjectMark(service, artifactID, "c1", record, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	if err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
		value, _ := doc.GetMap(marksMapName).Get("c1")
		got, _ = value.(map[string]any)
	}); err != nil && !errors.Is(err, ygws.ErrNoChanges) {
		t.Fatal(err)
	}
	if got["kind"] != "comment" || got["text"] != "why?" || got["resolved"] != false || len(got["replies"].([]any)) != 1 {
		t.Fatalf("projection = %#v", got)
	}
}

func browserMark(t *testing.T, service *Service, artifactID, markType, id, quote string) {
	t.Helper()
	browserMarkWithAttrs(t, service, artifactID, markType, quote, testRecordMarkAttrs(id, "user:bob"))
}

func testRecordMarkAttrs(id, by string) pmdoc.MarkAttrs {
	return pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some(id), By: pmdoc.Some(by)}}
}

func testInsertMarkAttrs(id, by string) pmdoc.MarkAttrs {
	return pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{ID: pmdoc.Some(id), By: pmdoc.Some(by), Kind: pmdoc.Some("insert")}}
}

func readYjsMark(markType string, attributes map[string]any) (pmdoc.Mark, error) {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	paragraph := crdt.NewYXmlElement("paragraph")
	text := crdt.NewYXmlText()
	text.Insert(nil, 0, "Text", crdt.Attributes{markType: attributes})
	paragraph.InsertText(nil, 0, text)
	doc.Transact(func(txn *crdt.Transaction) {
		fragment.InsertElement(txn, 0, paragraph)
	})
	tree, err := pmdoc.Read(fragment)
	if err != nil {
		return pmdoc.Mark{}, err
	}
	return tree.Children[0].Children[0].Marks[0], nil
}

func TestSuggestionKindRefusesNonStringBrowserValues(t *testing.T) {
	t.Parallel()
	for _, value := range []any{nil, true} {
		mark, err := readYjsMark("proofSuggestion", map[string]any{"id": "s1", "kind": value})
		if err != nil {
			t.Fatal(err)
		}
		kind, err := suggestionKind(mark.Attrs, "s1")
		want := fmt.Sprintf("%v: suggestion mark %q kind is %T", ErrDocSchema, "s1", value)
		if kind != "" || !errors.Is(err, ErrDocSchema) || err.Error() != want {
			t.Errorf("suggestion kind for %v: %q, %v; want empty kind and %q", value, kind, err, want)
		}
	}
}

func browserMarkWithAttrs(t *testing.T, service *Service, artifactID, markType, quote string, attrs pmdoc.MarkAttrs) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := treeOf(doc)
		if err != nil {
			t.Errorf("read browser tree: %v", err)
			return
		}
		range_, err := pmdoc.FindQuote(tree, quote, nil, nil)
		if err != nil {
			t.Errorf("find browser quote: %v", err)
			return
		}
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.MarkRange(txn, fragment, range_, pmdoc.Mark{Type: markType, Attrs: attrs}); err != nil {
				t.Errorf("mark browser quote: %v", err)
			}
		})
	})
	if err != nil {
		t.Errorf("apply browser mark: %v", err)
	}
}

func TestVersionWriteRefreshesAnchorsByMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	askID := insertAnchoredAsk(t, service, artifactID, "brown")
	outerID := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000003", "quick brown")
	innerID := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000004", "brown")

	editLiveTree(t, service, artifactID, replaceRun("brown", "browner"))
	settleCurrentGeneration(t, service, artifactID)
	testwait.Until(t, `the settlement to refresh the ask and comment anchors over "browner"`, func() (string, bool) {
		ask, inner := loadAskAnchor(t, service, askID), loadCommentAnchor(t, service, innerID)
		return fmt.Sprintf("ask %#v, inner comment %#v", ask, inner),
			ask.Quote == "browner" && !ask.Orphaned && inner.Quote == "browner" && !inner.Orphaned
	})
	for id, want := range map[string]string{outerID: "quick browner", innerID: "browner"} {
		if anchor := loadCommentAnchor(t, service, id); anchor.Quote != want || anchor.Orphaned {
			t.Fatalf("comment %s anchor = %#v, want %q and not orphaned", id, anchor, want)
		}
	}

	editLiveTree(t, service, artifactID, deleteRun("browner"))
	settleCurrentGeneration(t, service, artifactID)
	testwait.Until(t, "the settlement to orphan the ask's anchor at version 1 once its quote was deleted", func() (string, bool) {
		anchor := loadAskAnchor(t, service, askID)
		return fmt.Sprintf("%#v", anchor), anchor.Orphaned && anchor.Version == 1
	})
}

const markSweepTTL = time.Minute

func newUnrecordedMarkService(t *testing.T) (*Service, string, func(age time.Duration)) {
	t.Helper()
	return newUnrecordedMarkServiceAs(t, "")
}

func newUnrecordedMarkServiceAs(t *testing.T, id string) (*Service, string, func(age time.Duration)) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createIssueDocumentAs(t, database, 1, id, "")
	service := New(Deps{
		Store:             database,
		Events:            events.NewBroker(),
		Settle:            time.Hour,
		UnrecordedMarkTTL: markSweepTTL,
	})
	started := time.Now()
	var aged atomic.Int64
	service.now = func() time.Time { return started.Add(time.Duration(aged.Load())) }
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service, artifactID, func(age time.Duration) { aged.Store(int64(age)) }
}

func markIsInTheDocument(t *testing.T, service *Service, artifactID, id string) bool {
	t.Helper()
	_, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", id)
	return found
}

func TestSettleSweepsUnrecordedMarksAfterTTL(t *testing.T) {
	t.Parallel()
	service, artifactID, age := newUnrecordedMarkService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMark(t, service, artifactID, "proofComment", "dangling", "quick")
	browserMarkWithAttrs(t, service, artifactID, "proofAuthored", "fox", testRecordMarkAttrs("auth", "user:bob"))
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "carol"})
	resolvedCommentID := insertAnchoredComment(t, service, artifactID, "brown")
	if _, err := service.store.Pool.Exec(context.Background(), `update comments set resolved = true where id = $1`, resolvedCommentID); err != nil {
		t.Fatalf("resolve recorded comment: %v", err)
	}

	settleCurrentGeneration(t, service, artifactID)
	age(markSweepTTL / 2)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "dangling") {
		t.Fatal("unrecorded mark swept before its TTL")
	}
	age(markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	if markIsInTheDocument(t, service, artifactID, "dangling") {
		t.Fatal("unrecorded mark not swept once its TTL passed")
	}
	if _, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofAuthored", "auth"); !found {
		t.Fatal("proof-authored mark was swept")
	}
	if _, _, found := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", resolvedCommentID); !found {
		t.Fatal("recorded resolved comment mark was swept")
	}
}

func TestAnUnrecordedMarkOfAConnectedAuthorIsKept(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, by string }{
		{"the bare login a browser writes", "bob"},
		{"the actor reference a server write carries", "user:bob"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID, age := newUnrecordedMarkService(t)
			seedServiceText(t, service, artifactID, "The quick brown fox")
			browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", testRecordMarkAttrs("composing", test.by))
			service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})

			settleCurrentGeneration(t, service, artifactID)
			for _, elapsed := range []time.Duration{markSweepTTL, 2 * markSweepTTL, 3 * markSweepTTL} {
				age(elapsed)
				settleCurrentGeneration(t, service, artifactID)
				if !markIsInTheDocument(t, service, artifactID, "composing") {
					t.Fatalf("the open composer's mark was swept %v after it was written, with its author connected", elapsed)
				}
			}
		})
	}
}

func TestAnUnrecordedMarkIsSweptOneTTLAfterItsAuthorDisconnects(t *testing.T) {
	t.Parallel()
	service, artifactID, age := newUnrecordedMarkService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", testRecordMarkAttrs("abandoned", "bob"))
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	settleCurrentGeneration(t, service, artifactID)
	age(2 * markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	service.removeConnection(artifactID, 1)

	age(2*markSweepTTL + markSweepTTL/2)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "abandoned") {
		t.Fatal("the mark was swept half a TTL after its author's browser went")
	}
	age(3 * markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	if markIsInTheDocument(t, service, artifactID, "abandoned") {
		t.Fatal("the mark outlived a TTL of its author's absence")
	}
}

func TestAnUnrecordedMarkOutlivesASweepRunJustAfterItsAuthorDropped(t *testing.T) {
	t.Parallel()
	service, artifactID, age := newUnrecordedMarkService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", testRecordMarkAttrs("composing", "bob"))
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	age(markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)

	age(2*markSweepTTL - time.Second)
	service.removeConnection(artifactID, 1)
	age(2 * markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark went a second after its author's browser dropped, a TTL after the sweep that last saw him")
	}
	age(3*markSweepTTL - 2*time.Second)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark went a second short of a TTL after its author's browser dropped")
	}
	age(3*markSweepTTL - time.Second)
	settleCurrentGeneration(t, service, artifactID)
	if markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark outlived a TTL of its author's absence")
	}
}

func TestAnUnrecordedMarkOutlivesItsDropDeadlineWhenItsAuthorComesBack(t *testing.T) {
	t.Parallel()
	service, artifactID, age := newUnrecordedMarkService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", testRecordMarkAttrs("composing", "bob"))
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	settleCurrentGeneration(t, service, artifactID)

	age(markSweepTTL / 2)
	service.removeConnection(artifactID, 1)
	age(markSweepTTL)
	service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "bob"})
	for _, elapsed := range []time.Duration{2 * markSweepTTL, 3 * markSweepTTL} {
		age(elapsed)
		settleCurrentGeneration(t, service, artifactID)
		if !markIsInTheDocument(t, service, artifactID, "composing") {
			t.Fatalf("the mark was swept %v after it was written, its author back since half a TTL in", elapsed)
		}
	}
}

func TestAnUnrecordedMarkAgesFromItsAuthorsLastBrowserNotTheFirstToClose(t *testing.T) {
	t.Parallel()
	service, artifactID, age := newUnrecordedMarkService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", testRecordMarkAttrs("composing", "bob"))
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})
	service.addConnection(artifactID, 2, model.Actor{Kind: "user", ID: "bob"})
	settleCurrentGeneration(t, service, artifactID)

	age(markSweepTTL / 2)
	service.removeConnection(artifactID, 1)
	age(2 * markSweepTTL)
	service.removeConnection(artifactID, 2)

	age(2*markSweepTTL + markSweepTTL/2)
	settleCurrentGeneration(t, service, artifactID)
	if !markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark's minute ran from the first of its author's two tabs to close")
	}
	age(3 * markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	if markIsInTheDocument(t, service, artifactID, "composing") {
		t.Fatal("the mark outlived a TTL of its author's absence")
	}
}

func TestAnUnrecordedMarkWithNoAuthorIsSweptAtItsTTL(t *testing.T) {
	t.Parallel()
	service, artifactID, age := newUnrecordedMarkService(t)
	seedServiceText(t, service, artifactID, "The quick brown fox")
	browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("anonymous")}})
	service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "bob"})

	settleCurrentGeneration(t, service, artifactID)
	age(markSweepTTL)
	settleCurrentGeneration(t, service, artifactID)
	if markIsInTheDocument(t, service, artifactID, "anonymous") {
		t.Fatal("a mark naming no author outlived its TTL")
	}
}

func (d *onePlaceDocument) decide(t *testing.T, accepted bool) {
	t.Helper()
	bob, decide := model.Actor{Kind: "user", ID: "bob"}, d.reject
	if accepted {
		decide = d.accept
	}
	if err := decide(bob); err != nil {
		t.Fatalf("decide %s, accepted %t: %v", d.anchors[0].name, accepted, err)
	}
	if _, err := d.service.store.Pool.Exec(context.Background(), `
		update comments set resolved = true, resolved_by = '{"kind":"user","id":"bob"}', resolved_at = now(),
			suggestion = suggestion || jsonb_build_object('accepted', $2::boolean)
		where id = $1
	`, d.anchors[0].id, accepted); err != nil {
		t.Fatalf("store the decision on %s: %v", d.anchors[0].name, err)
	}
}

func (d *onePlaceDocument) wholeRow(t *testing.T, id string) string {
	t.Helper()
	var row string
	if err := d.service.store.Pool.QueryRow(context.Background(), `select to_jsonb(comments)::text from comments where id = $1`, id).Scan(&row); err != nil {
		t.Fatalf("read the row of %s: %v", id, err)
	}
	return row
}

func TestTheSweepTakesTheMarkOfADecidedSuggestionOffTheWordsItComesBackOn(t *testing.T) {
	t.Parallel()
	const text = "Intro.\n\nA blue sky.\n\nTail.\n"
	type others struct {
		kind  onePlaceKind
		quote string
	}
	for _, test := range []struct {
		name, quote   string
		beside        []others
		before, after func(held *[]pmdoc.Mark) onePlaceEdit
		accepted      bool
		back, swept   string
		besideDrawn   string
	}{
		{name: "pasted after an accept", quote: "blue", accepted: true,
			after: func(held *[]pmdoc.Mark) onePlaceEdit { return typeMarked(2, "Tail.", "blue", held) },
			back:  "Intro. | A green sky. | Tail.[blue]", swept: "Intro. | A green sky. | Tail.blue"},
		{name: "pasted after a reject", quote: "blue",
			after: func(held *[]pmdoc.Mark) onePlaceEdit { return typeMarked(2, "Tail.", "blue", held) },
			back:  "Intro. | A blue sky. | Tail.[blue]", swept: "Intro. | A blue sky. | Tail.blue"},
		{name: "a deletion undone after an accept", quote: "blue sky", accepted: true,
			before: func(*[]pmdoc.Mark) onePlaceEdit { return deleteWords(1, " sky") },
			after:  func(held *[]pmdoc.Mark) onePlaceEdit { return typeMarked(1, "A green", " sky", held) },
			back:   "Intro. | A green[ sky]. | Tail.", swept: "Intro. | A green sky. | Tail."},
		{name: "pasted beside an open suggestion", quote: "blue", accepted: true, beside: []others{{onePlaceReplace, "sky"}},
			after: func(held *[]pmdoc.Mark) onePlaceEdit { return typeMarked(1, "A ", "blue", held) },
			back:  "Intro. | A [blue]green sky. | Tail.", swept: "Intro. | A bluegreen sky. | Tail.",
			besideDrawn: "Intro. | A bluegreen [sky]. | Tail."},
		{name: "on the words of an open comment", quote: "blue", beside: []others{{onePlaceOpenComment, "blue"}},
			after: func(held *[]pmdoc.Mark) onePlaceEdit { return putMark(1, "blue", held) },
			back:  "Intro. | A [blue] sky. | Tail.", swept: "Intro. | A blue sky. | Tail.",
			besideDrawn: "Intro. | A [blue] sky. | Tail."},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service := newOnePlaceService(t)
			service.unrecordedMarkTTL = markSweepTTL
			started, aged := time.Now(), new(atomic.Int64)
			service.now = func() time.Time { return started.Add(time.Duration(aged.Load())) }
			d := newOnePlaceDocument(t, service, text, test.quote, onePlaceReplace)
			for _, other := range test.beside {
				d.anchorOn(t, other.quote, other.kind)
			}
			drawn := func(anchor onePlaceAnchor) string {
				return drawPlaces(liveTree(t, service, d.artifactID), anchor.mark, anchor.id)
			}
			decided := d.anchors[0]
			var held []pmdoc.Mark
			d.peerEdits(t, keepMarksOf(1, test.quote, &held))
			if test.before != nil {
				d.peerEdits(t, test.before(&held))
			}
			d.decide(t, test.accepted)
			settleCurrentGeneration(t, service, d.artifactID)
			row := d.wholeRow(t, decided.id)
			d.peerEdits(t, test.after(&held))
			settleCurrentGeneration(t, service, d.artifactID)
			if got := drawn(decided); got != test.back {
				t.Fatalf("the mark came back on\n\t%s\nwant\n\t%s", got, test.back)
			}
			aged.Store(int64(markSweepTTL))
			settleCurrentGeneration(t, service, d.artifactID)
			if got := drawn(decided); got != test.swept {
				t.Errorf("a sweep after its usual time leaves\n\t%s\nwant\n\t%s", got, test.swept)
			}
			d.settle(t)
			if after := d.wholeRow(t, decided.id); after != row {
				t.Errorf("the row of the decided suggestion reads\n\t%s\nwant it as the decision left it\n\t%s", after, row)
			}
			for _, other := range d.anchors[1:] {
				if got := drawn(other); got != test.besideDrawn {
					t.Errorf("%s stands on\n\t%s\nwant\n\t%s", other.name, got, test.besideDrawn)
				}
				if d.row(t, other).orphaned {
					t.Errorf("%s is an orphan after the sweep", other.name)
				}
			}
		})
	}
}

func TestTheRowOfADecidedSuggestionLosesTheIDOfABlockThatIsGone(t *testing.T) {
	t.Parallel()
	for _, accepted := range []bool{true, false} {
		for _, test := range []struct {
			name   string
			remove func(t *testing.T, d *onePlaceDocument, id string)
		}{
			{"a page", func(t *testing.T, d *onePlaceDocument, _ string) {
				var held *pmdoc.Node
				d.peerEdits(t, cutBlock(1, &held))
			}},
			{"an agent's edit", func(t *testing.T, d *onePlaceDocument, id string) {
				if _, err := joinedApplyOps(d.service, d.artifactID, []model.EditOp{{Op: "delete", Block: id}}, editingSession, nil); err != nil {
					t.Fatalf("delete the block: %v", err)
				}
			}},
			{"an upload", func(t *testing.T, d *onePlaceDocument, _ string) {
				words := map[bool]string{true: "A green sky.", false: "A blue sky."}[accepted]
				d.upload(t, words+"\n\n", "")
			}},
		} {
			t.Run(fmt.Sprintf("accepted %t, the block deleted by %s", accepted, test.name), func(t *testing.T) {
				t.Parallel()
				d := newOnePlaceDocument(t, newOnePlaceService(t), "Intro.\n\nA blue sky.\n\nTail.\n", "blue", onePlaceReplace)
				suggestion := d.anchors[0]
				d.decide(t, accepted)
				d.settle(t)
				decided := d.row(t, suggestion)
				if decided.block != suggestion.block || decided.cleared != "" {
					t.Fatalf("while its block stands, the decided row reads %s, want the block %q", decided.raw, suggestion.block)
				}
				requireCleared := func(when string) {
					t.Helper()
					row := d.row(t, suggestion)
					if row.block != "" || row.cleared != suggestion.block {
						t.Errorf("%s the row names the block %q and records the clear of %q, want no block and the clear of %q", when, row.block, row.cleared, suggestion.block)
					}
					if row.quote != decided.quote || row.orphaned != decided.orphaned {
						t.Errorf("%s the row reads %s, want the quote and the state of %s", when, row.raw, decided.raw)
					}
				}
				test.remove(t, d, suggestion.block)
				d.settle(t)
				requireCleared("after the block is gone")
				d.peerEdits(t, putBlockOf(1, ":::check{#"+suggestion.block+" run=\"Press the button.\"}\nIt works.\n:::\n"))
				d.settle(t)
				if tree := liveTree(t, d.service, d.artifactID); tree.Children[1].ID() != suggestion.block {
					t.Fatalf("the check stands under the id %q, want the old id %q", tree.Children[1].ID(), suggestion.block)
				}
				requireCleared("after a check took the old id")
			})
		}
	}
}

func TestSettleKeepsTheAnchoredMarkOfAnAskThatAlsoNamesABlock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documentA := createDocument(t, database, "")
	documentB := createDocument(t, database, "")
	const ttl = time.Minute
	service := New(Deps{
		Store:             database,
		Events:            events.NewBroker(),
		Settle:            time.Hour,
		UnrecordedMarkTTL: ttl,
	})
	started := time.Now()
	var aged atomic.Int64
	service.now = func() time.Time { return started.Add(time.Duration(aged.Load())) }
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	seedServiceText(t, service, documentA, "The quick brown fox")
	seedServiceText(t, service, documentB, "The quick brown fox")
	askID := insertAnchoredAsk(t, service, documentA, "brown")
	if _, err := database.Pool.Exec(context.Background(), `update asks set block_artifact_id = $1 where id = $2`, documentB, askID); err != nil {
		t.Fatalf("name the ask's block document: %v", err)
	}
	browserMark(t, service, documentA, "proofComment", "dangling", "quick")

	settleCurrentGeneration(t, service, documentA)
	aged.Store(int64(ttl))
	settleCurrentGeneration(t, service, documentA)
	tree := liveTree(t, service, documentA)
	if _, _, found := pmdoc.FindMark(tree, "proofComment", "dangling"); found {
		t.Fatal("unrecorded mark not swept once its TTL passed")
	}
	if _, _, found := pmdoc.FindMark(tree, "dispatchAsk", askID); !found {
		t.Fatal("anchored mark of an ask that also names a block on another document was swept")
	}
}

func TestMarkOnlyUpdateSweepsUnrecordedMarksWithoutCanonicalizingLegacyTable(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle, service.unrecordedMarkTTL = time.Hour, markSweepTTL
	started, aged := time.Now(), new(atomic.Int64)
	service.now = func() time.Time { return started.Add(time.Duration(aged.Load())) }
	seedServiceText(t, service, artifactID, "| header |\n| :--- |\n| `one\\|two` |\n")
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	alignLatestVersionWithUpdates(t, service, artifactID)
	browserMark(t, service, artifactID, "proofComment", "dangling", "one|two")
	settleCurrentGeneration(t, service, artifactID)
	aged.Store(int64(markSweepTTL))
	settleCurrentGeneration(t, service, artifactID)
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "the settlement after the mark's TTL to sweep the unrecorded mark", func() (string, bool) {
		tree, err := readLiveTree(t, reading, service, artifactID)
		if err != nil {
			return err.Error(), false
		}
		_, _, found := pmdoc.FindMark(tree, "proofComment", "dangling")
		return fmt.Sprintf("the live document holds the mark: %t", found), !found
	})
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
}

func TestCompactionRetainsContentClassificationAcrossMarkUpdates(t *testing.T) {
	t.Parallel()
	for _, keep := range []int{1, 500} {
		t.Run(fmt.Sprintf("keep_%d", keep), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			if _, err := joinedReplaceText(service, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("write content update: %v", err)
			}
			waitForPersistedProofText(t, service.store, artifactID, "after\n")
			for index := 0; index <= keep; index++ {
				browserMarkWithAttrs(t, service, artifactID, "proofAuthored", "after", testRecordMarkAttrs(fmt.Sprintf("mark-%d", index), "user:alice"))
			}
			waitForPersistedUpdates(t, service, artifactID, keep+2)
			persist := service.persistence.(*PgVersioned)
			if _, err := persist.Compact(context.Background(), artifactID, keep); err != nil {
				t.Fatalf("compact updates: %v", err)
			}
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("evict compacted document: %v", err)
			}
			if got, err := service.Text(context.Background(), artifactID); err != nil || got != "after\n" {
				t.Fatalf("reload compacted text = %q (%v), want after", got, err)
			}
			settleCurrentGeneration(t, service, artifactID)
			assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 2, 1)
		})
	}
}

func TestCompactionDoesNotCarryCoveredContentClassificationPastCursor(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "| header |\n| :--- |\n| `one\\|two` |\n")
	if _, err := service.store.Pool.Exec(context.Background(), `
		update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1
	`, artifactID, "| header |\n| :--- |\n| `one|two` |\n"); err != nil {
		t.Fatalf("seed legacy canonical markdown: %v", err)
	}
	alignLatestVersionWithUpdates(t, service, artifactID)
	for index := range 2 {
		browserMarkWithAttrs(t, service, artifactID, "proofAuthored", "one|two", testRecordMarkAttrs(fmt.Sprintf("covered-mark-%d", index), "user:alice"))
	}
	waitForPersistedUpdates(t, service, artifactID, 3)
	compactAged(t, service.persistence.(*PgVersioned), service.store, artifactID)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict compacted document: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "| header |\n| :--- |\n| `one\\|two` |\n" {
		t.Fatalf("reload compacted text = %q (%v)", got, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
}

func TestCompactionRetainsUncoveredContentBeyondVersionCursor(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	alignLatestVersionWithUpdates(t, service, artifactID)
	for index := range 2 {
		browserMarkWithAttrs(t, service, artifactID, "proofAuthored", "before", testRecordMarkAttrs(fmt.Sprintf("before-mark-%d", index), "user:alice"))
	}
	waitForPersistedUpdates(t, service, artifactID, 3)
	if _, err := joinedReplaceText(service, artifactID, "after", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write uncovered content update: %v", err)
	}
	waitForPersistedProofText(t, service.store, artifactID, "after\n")
	for index := range 2 {
		browserMarkWithAttrs(t, service, artifactID, "proofAuthored", "after", testRecordMarkAttrs(fmt.Sprintf("after-mark-%d", index), "user:alice"))
	}
	waitForPersistedUpdates(t, service, artifactID, 6)
	compactAged(t, service.persistence.(*PgVersioned), service.store, artifactID)
	if stored := storedUpdateCount(t, service.store, artifactID); stored != 1 {
		t.Fatalf("compaction left %d stored updates, want 1", stored)
	}
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict compacted document: %v", err)
	}
	if got, err := service.Text(context.Background(), artifactID); err != nil || got != "after\n" {
		t.Fatalf("reload compacted text = %q (%v), want after", got, err)
	}
	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 2, 1)
}

func TestProjectMarkRearmsPendingSettlement(t *testing.T) {
	t.Parallel()
	service, artifactID, fake := newFakeSettleService(t)
	seedServiceText(t, service, artifactID, "before")
	editLiveTree(t, service, artifactID, replaceRun("before", "after"))
	waitForLandedAppends(t, service, artifactID)

	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin projection transaction: %v", err)
	}
	joined, ledger := service.Join(context.Background(), tx)
	if err := service.ProjectMark(joined, artifactID, "c1", MarkRecord{
		Kind: "comment", By: "user:alice", CreatedAt: "2026-09-10T00:00:00Z", Text: "note",
	}, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("project mark: %v", err)
	}
	if err := ledger.writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit projection transaction: %v", err)
	}
	ledger.publish()
	fake.AwaitArmedAt(t, "the settlement the projection re-armed", fake.Now().Add(service.settle))
	fake.Advance(service.settle)
	testwait.Until(t, `the re-armed settlement to version the document as "after\n"`, func() (string, bool) {
		var markdown string
		var named bool
		if err := service.store.Pool.QueryRow(context.Background(), `
			select markdown, named from artifact_versions
			where artifact_id = $1
			order by number desc limit 1
		`, artifactID).Scan(&markdown, &named); err != nil {
			t.Fatalf("read settled projection version: %v", err)
		}
		return fmt.Sprintf("latest version %q, named %t", markdown, named), markdown == "after\n" && !named
	})
}

func newFakeSettleService(t *testing.T) (*Service, string, *clocktest.Fake) {
	t.Helper()
	database := storetest.Open(t)
	fake := clocktest.New(time.Now())
	deps := testServiceDeps(database)
	deps.Clock, deps.Settle = fake, time.Hour
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	return service, createDocument(t, database, "# First"), fake
}

func TestTransactionalMarkWritesSettleWithoutAVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	alignLatestVersionWithUpdates(t, service, artifactID)
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin comment transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	ctx, ledger := service.Join(context.Background(), tx)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c1", By: alice}, "quick", nil); err != nil {
		t.Fatalf("mark quote: %v", err)
	}
	if err := service.ProjectMark(ctx, artifactID, "c1", MarkRecord{
		Kind: "comment", By: "user:alice", CreatedAt: "2026-09-23T00:00:00Z", Text: "note",
	}, alice); err != nil {
		t.Fatalf("project mark: %v", err)
	}
	if err := ledger.writes.Commit(context.Background()); err != nil {
		t.Fatalf("commit comment transaction: %v", err)
	}
	ledger.publish()
	settleCurrentGeneration(t, service, artifactID)
	assertTableCellPipeVersionAndEventCounts(t, service.store, artifactID, 1, 0)
}

func TestReplaceTextReanchorsOpenRows(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	askID := insertAnchoredAsk(t, service, artifactID, "brown")
	commentID := insertAnchoredComment(t, service, artifactID, "fox")
	outerID := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000003", "quick brown")
	innerID := insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000004", "brown")
	held := markedBlockID(t, service, artifactID, string(MarkAsk), askID)
	cleared := []struct{ markType, table, id, quote string }{
		{string(MarkAsk), "asks", askID, "brown"},
		{string(MarkComment), "comments", commentID, "fox"},
		{string(MarkComment), "comments", innerID, "brown"},
	}
	for _, row := range append([]struct{ markType, table, id, quote string }{
		{string(MarkComment), "comments", outerID, "quick brown"},
	}, cleared...) {
		pinAnchorBlock(t, service, row.table, row.id, held)
		if block, _ := anchorBlockAndClear(t, service, row.table, row.id); block != held {
			t.Fatalf("the %s row %s names the block %q before the upload, want %q", row.table, row.id, block, held)
		}
	}

	if _, err := joinedReplaceText(service, artifactID, "A quick brown dog and a slow brown cat", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("replace text: %v", err)
	}
	testwait.Until(t, "the replacement to orphan the row whose quote it deleted", func() (string, bool) {
		anchor := loadCommentAnchor(t, service, commentID)
		return fmt.Sprintf("%#v", anchor), anchor.Orphaned
	})

	tree := liveTree(t, service, artifactID)
	if _, quote, found := pmdoc.FindMark(tree, string(MarkComment), outerID); !found || quote != "quick brown" {
		t.Fatalf("the comment on \"quick brown\" after the replace = %q found=%t, want it marked again on \"quick brown\"", quote, found)
	}
	if anchor := loadCommentAnchor(t, service, outerID); anchor.Orphaned || anchor.Quote != "quick brown" {
		t.Fatalf("the anchor of the comment on \"quick brown\" after the replace = %#v", anchor)
	}
	stands := markedBlockID(t, service, artifactID, string(MarkComment), outerID)
	if block, record := anchorBlockAndClear(t, service, "comments", outerID); block != stands || record != "" {
		t.Errorf("the row marked again names the block %q and records the clear %q, want %q and no clear", block, record, stands)
	}
	for _, row := range cleared {
		if _, quote, found := pmdoc.FindMark(tree, row.markType, row.id); found {
			t.Errorf("the %s row %s on %q is marked again over %q, want no mark: no occurrence stands for the marked one",
				row.table, row.id, row.quote, quote)
		}
		if anchor := loadAnchor(t, service, row.table, row.id); !anchor.Orphaned || anchor.Quote != row.quote {
			t.Errorf("the anchor of the %s row %s after the replace = %#v, want it orphaned on %q", row.table, row.id, anchor, row.quote)
		}
		if block, record := anchorBlockAndClear(t, service, row.table, row.id); block != "" || record != held {
			t.Errorf("the %s row %s names the block %q and records the clear %q, want none and %q",
				row.table, row.id, block, record, held)
		}
	}
}

func markedBlockID(t *testing.T, service *Service, artifactID, markType, id string) string {
	t.Helper()
	tree := liveTree(t, service, artifactID)
	range_, _, found := pmdoc.FindMark(tree, markType, id)
	if !found {
		t.Fatalf("the document holds no %s mark %s", markType, id)
	}
	block, err := pmdoc.BlockIDForRange(tree, range_)
	if err != nil {
		t.Fatalf("read the block of the %s mark %s: %v", markType, id, err)
	}
	return block
}

func pinAnchorBlock(t *testing.T, service *Service, table, id, block string) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(),
		"update "+table+" set anchor = jsonb_set(anchor, '{block_id}', to_jsonb($2::text)) where id = $1",
		id, block); err != nil {
		t.Fatalf("write the block %q into the %s row %s: %v", block, table, id, err)
	}
}

func TestAReplaceKeepsTheAnchorOverItsWholeCurrentExtent(t *testing.T) {
	t.Parallel()
	const text = "The quick brown fox jumps over the lazy dog"
	const quote = "quick brown fox jumps"
	for _, test := range []struct {
		name, find, with, want string
		orphaned               bool
	}{
		{name: "a word inside", find: "brown", with: "red", want: "quick red fox jumps"},
		{name: "words inside", find: "brown fox", with: "red fox", want: "quick red fox jumps"},
		{name: "the first word", find: "quick", with: "slow", want: "slow brown fox jumps"},
		{name: "the last word", find: "jumps", with: "leaps", want: "quick brown fox leaps"},
		{name: "the whole quote", find: quote, with: "sleepy cat naps", want: "sleepy cat naps"},
		{name: "a deletion inside", find: "brown ", with: "", want: "quick fox jumps"},
		{name: "an insertion inside", find: "brown", with: "very brown", want: "quick very brown fox jumps"},
		{name: "across the end", find: "jumps over", with: "leaps across", want: "quick brown fox "},
		{name: "across the start", find: "The quick", with: "A slow", want: " brown fox jumps"},
		{name: "over the whole quote and more", find: "The " + quote, with: "A cat", orphaned: true, want: quote},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, text)
			askID := insertAnchoredAsk(t, service, artifactID, quote)
			commentID := insertAnchoredComment(t, service, artifactID, quote)

			ctx := context.Background()
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin edit: %v", err)
			}
			defer tx.Rollback(ctx)
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{
				Op: "replace", Find: test.find, With: test.with,
			}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatalf("replace %q with %q: %v", test.find, test.with, err)
			}
			if err := ledger.Commit(ctx); err != nil {
				t.Fatalf("commit edit: %v", err)
			}

			for _, anchor := range []struct {
				kind   string
				stored storedAnchor
			}{
				{kind: "ask", stored: loadAskAnchor(t, service, askID)},
				{kind: "comment", stored: loadCommentAnchor(t, service, commentID)},
			} {
				if anchor.stored.Quote != test.want || anchor.stored.Orphaned != test.orphaned {
					t.Errorf("%s anchor after replacing %q with %q = quote %q orphaned %t, want quote %q orphaned %t",
						anchor.kind, test.find, test.with, anchor.stored.Quote, anchor.stored.Orphaned, test.want, test.orphaned)
				}
			}
		})
	}
}

func TestAnAcceptedSuggestionStaysInsideTheCommentAroundIt(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox jumps over the lazy dog")
	commentID := insertAnchoredComment(t, service, artifactID, "quick brown fox jumps")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"},
	}, "brown", nil); err != nil {
		t.Fatalf("mark the suggestion: %v", err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "red", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("accept the suggestion: %v", err)
	}
	tree := liveTree(t, service, artifactID)
	if _, quote, found := pmdoc.FindMark(tree, string(MarkComment), commentID); !found || quote != "quick red fox jumps" {
		t.Fatalf("comment mark after the accept = %q found=%t, want %q", quote, found, "quick red fox jumps")
	}
	if _, _, found := pmdoc.FindMark(tree, string(MarkSuggestion), "s1"); found {
		t.Fatal("the accepted suggestion's mark survived the accept")
	}
}

func TestAcceptingOneOfTwoSuggestionsOverAWordKeepsTheOther(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	for _, id := range []string{"earlier", "later"} {
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
			Kind: MarkSuggestion, ID: id, By: model.Actor{Kind: "session", ID: "s1"},
		}, "fox", nil); err != nil {
			t.Fatalf("mark suggestion %s: %v", id, err)
		}
	}
	if err := joinedAcceptSuggestion(service, artifactID, "later", "dog", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("accept the later suggestion: %v", err)
	}
	tree := liveTree(t, service, artifactID)
	if _, quote, found := pmdoc.FindMark(tree, string(MarkSuggestion), "earlier"); !found || quote != "dog" {
		t.Fatalf("earlier suggestion after the accept = %q found=%t, want %q", quote, found, "dog")
	}
	if _, _, found := pmdoc.FindMark(tree, string(MarkSuggestion), "later"); found {
		t.Fatal("the accepted suggestion's mark is still in the document")
	}
}

type storedAnchor struct {
	ArtifactID string `json:"artifact_id"`
	MarkID     string `json:"mark_id"`
	Version    int    `json:"version"`
	Quote      string `json:"quote"`
	Orphaned   bool   `json:"orphaned"`
}

func markedAnchor(t *testing.T, service *Service, artifactID string, kind MarkKind, id, quote string) []byte {
	t.Helper()
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: kind,
		ID:   id,
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, quote, nil); err != nil {
		t.Fatalf("mark %q with %s mark %s: %v", quote, kind, id, err)
	}
	anchor, err := json.Marshal(storedAnchor{ArtifactID: artifactID, MarkID: id, Version: 1, Quote: quote})
	if err != nil {
		t.Fatalf("encode the anchor of %s mark %s: %v", kind, id, err)
	}
	return anchor
}

func insertAnchoredAsk(t *testing.T, service *Service, artifactID, quote string) string {
	t.Helper()
	const id = "00000000-0000-4000-8000-000000000001"
	anchor := markedAnchor(t, service, artifactID, MarkAsk, id, quote)
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into asks (id, issue_key, author, question, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored ask', $2)
	`, id, anchor); err != nil {
		t.Fatalf("insert anchored ask: %v", err)
	}
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin opened ask event: %v", err)
	}
	if _, err := service.events.Append(context.Background(), tx, model.Event{
		IssueKey: new("DOC-1"), Type: "ask.opened", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.NewAskEventPayload(model.Ask{ID: id}, model.ReferenceChanges{}, ""),
	}); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("append opened ask event: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit opened ask event: %v", err)
	}
	return id
}

func insertAnchoredComment(t *testing.T, service *Service, artifactID, quote string) string {
	t.Helper()
	return insertAnchoredCommentWithID(t, service, artifactID, "00000000-0000-4000-8000-000000000002", quote)
}

func insertAnchoredCommentWithID(t *testing.T, service *Service, artifactID, id, quote string) string {
	t.Helper()
	anchor := markedAnchor(t, service, artifactID, MarkComment, id, quote)
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into comments (id, issue_key, author, body, anchor)
		values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2)
	`, id, anchor); err != nil {
		t.Fatalf("insert anchored comment: %v", err)
	}
	return id
}

func loadAskAnchor(t *testing.T, service *Service, id string) storedAnchor {
	t.Helper()
	return loadAnchor(t, service, "asks", id)
}

func loadCommentAnchor(t *testing.T, service *Service, id string) storedAnchor {
	t.Helper()
	return loadAnchor(t, service, "comments", id)
}

func loadAnchor(t *testing.T, service *Service, table, id string) storedAnchor {
	t.Helper()
	var encoded []byte
	if err := service.store.Pool.QueryRow(context.Background(), "select anchor from "+table+" where id = $1", id).Scan(&encoded); err != nil {
		t.Fatalf("load %s anchor: %v", table, err)
	}
	var anchor storedAnchor
	if err := json.Unmarshal(encoded, &anchor); err != nil {
		t.Fatalf("decode %s anchor: %v", table, err)
	}
	return anchor
}

func waitForPersistedUpdates(t *testing.T, service *Service, artifactID string, want int) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
	var count int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count persisted document updates: %v", err)
	}
	if count < want {
		t.Fatalf("persisted %d document updates, want at least %d", count, want)
	}
}

func waitFor(t *testing.T, _ time.Duration, description string, condition func() bool) {
	t.Helper()
	testwait.Until(t, description, func() (bool, bool) {
		held := condition()
		return held, held
	})
}

func askTree(t *testing.T, markdown string, ids ...string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" {
			node.Attrs.BlockID = pmdoc.Some(ids[next])
			next++
		}
		return true
	})
	if next != len(ids) {
		t.Fatalf("%d ask blocks, want %d", next, len(ids))
	}
	return tree
}

// If this test fails because it is brittle, delete it.
func TestRefuseBrokenAsksJudgesEachAskByItsID(t *testing.T) {
	t.Parallel()
	const (
		ask       = ":::ask{urgency=\"med\" multiple=\"false\"}\n%s\n:::\n\n"
		malformed = "Which one?\n\n```\ncode\n```"
	)
	askDoc := func(questions ...string) string {
		markdown := ""
		for _, question := range questions {
			markdown += fmt.Sprintf(ask, question)
		}
		return markdown
	}
	for _, test := range []struct {
		name          string
		before, after *pmdoc.Node
		want          string
	}{
		{name: "an ask broken beside a repeated id elsewhere",
			before: askTree(t, askDoc("Which one?", "Q2?", "Q3?"), "a1", "a2", "a2"),
			after:  askTree(t, askDoc(malformed, "Q2?", "Q3?"), "a1", "a2", "a2"),
			want:   `ask block "a1" has unsupported body node "code_block"`},
		{name: "a repeat removed beside an ask already malformed",
			before: askTree(t, askDoc(malformed, "Q2?", "Q3?"), "a1", "a2", "a2"),
			after:  askTree(t, askDoc(malformed, "Q2?"), "a1", "a2")},
		{name: "a repeat written under an id held malformed, ahead of it",
			before: askTree(t, askDoc(malformed), "a1"),
			after:  askTree(t, askDoc("Other?", malformed), "a1", "a1"),
			want:   `duplicate ask block id "a1"`},
		{name: "a repeat written under a readable ask's id",
			before: askTree(t, askDoc("Which one?"), "a1"),
			after:  askTree(t, askDoc("Other?", "Which one?"), "a1", "a1"),
			want:   `duplicate ask block id "a1"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := refuseBrokenAsks(test.before, test.after)
			if test.want == "" {
				if err != nil {
					t.Fatalf("refuseBrokenAsks = %v, want nil", err)
				}
				return
			}
			var invalid *ErrInvalidAskBlock
			if !errors.As(err, &invalid) || invalid.Reason.Error() != test.want {
				t.Fatalf("refuseBrokenAsks = %v, want the ask refused with %q", err, test.want)
			}
		})
	}
}

func repeatLiveBlockID(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		tree, err := treeOf(doc)
		if err != nil {
			t.Errorf("read live tree: %v", err)
			return
		}
		tree.Children[1].Attrs.BlockID = tree.Children[0].Attrs.BlockID
		transact(func(txn *crdt.Transaction) {
			if err := pmdoc.Update(txn, fragment, tree); err != nil {
				t.Errorf("repeat a live block id: %v", err)
			}
		})
	})
	if err != nil {
		t.Fatalf("apply the repeated id: %v", err)
	}
}

func TestAcceptSuggestionBesideABlockTheParserAlreadyRefuses(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Lead.\n\n  :::callout{#c1 kind=\"note\" title=\"T\"}\n  Gone.\n  :::\n\nIntro.\n\nBody.\n\nAfter.\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "callout" {
				node.Children = []*pmdoc.Node{{Type: "footnote_definition", Attrs: pmdoc.Attrs{
					BlockID: pmdoc.Some("moved"), Core: pmdoc.FootnoteAttrs{Label: pmdoc.Some("n")},
				}, Children: node.Children}}
				return false
			}
			return true
		})
		return tree
	})
	before := liveTree(t, service, artifactID)
	if _, err := pmdoc.ReadBack(before); err == nil {
		t.Fatal("the footnote definition in a callout reads back; the test needs a document the parser refuses")
	}
	spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "Body.", nil); err != nil {
		t.Fatal(err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "Changed.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("accept beside a block the parser already refuses: %v", err)
	}
	after := liveTree(t, service, artifactID)
	if len(after.Children) != 4 || pmdoc.StripAnchorMarks(after.Children[2]).Children[0].Text != "Changed." {
		t.Fatalf("after the accept the document holds %#v, want Changed. in place of Body.", after.Children)
	}
	if !after.Children[0].Equal(before.Children[0]) {
		t.Fatal("the accept changed the list holding the emptied callout")
	}
}

func TestAcceptSuggestionInAFootnoteDefinitionWhoseReferenceIsGone(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro[^1].\n\n[^1]: Body.\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		intro := tree.Children[0]
		kept := intro.Children[:0]
		for _, child := range intro.Children {
			if child.Type != "footnote_reference" {
				kept = append(kept, child)
			}
		}
		intro.Children = kept
		return tree
	})
	if back, err := pmdoc.ReadBack(liveTree(t, service, artifactID)); err != nil || len(back.Children) != 2 || back.Children[1].Type != "footnote_definition" {
		t.Fatalf("the unreferenced definition reads back as %#v (%v), want the paragraph and the definition", back, err)
	}
	spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "Body.", nil); err != nil {
		t.Fatal(err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "Changed.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("accept in a footnote definition whose reference is gone: %v", err)
	}
	definition := liveTree(t, service, artifactID).Children[1]
	if definition.Type != "footnote_definition" || pmdoc.StripAnchorMarks(definition.Children[0]).Children[0].Text != "Changed." {
		t.Fatalf("after the accept the definition is %#v, want it holding Changed.", definition)
	}
}

func TestAcceptSuggestionLeavesCodeItDoesNotWrite(t *testing.T) {
	t.Parallel()
	codeWithMarkedBreak := func(text string) func(*pmdoc.Node) *pmdoc.Node {
		return func(tree *pmdoc.Node) *pmdoc.Node {
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if node.Type == "code_block" {
					node.Children = []*pmdoc.Node{{Type: "text", Text: text}, {Type: "text", Text: "\n", Marks: []pmdoc.Mark{{
						Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{ID: pmdoc.Some("c1")}},
					}}}}
					return false
				}
				return true
			})
			return tree
		}
	}
	for _, test := range []struct{ name, spec, code, quote, with string }{
		{"text beside code in the same list", "- Body.\n- ```\n  c\n  ```\n", "c", "Body.", "Changed."},
		{"text over code whose ending breaks a mark splits", "Intro.\n\n```\nabc\n```\n", "abc\n", "abc", "xyz"},
		{"text ending in a break over code a marked break ends", "Intro.\n\n```\nabc\n```\n", "abc", "abc", "xyz\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.spec)
			editLiveTree(t, service, artifactID, codeWithMarkedBreak(test.code))
			spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
			if _, err := joinedMarkQuote(service, artifactID, spec, test.quote, nil); err != nil {
				t.Fatal(err)
			}
			if err := joinedAcceptSuggestion(service, artifactID, "s1", test.with, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("accept: %v", err)
			}
			if _, _, ok := pmdoc.FindMark(liveTree(t, service, artifactID), "proofComment", "c1"); !ok {
				t.Fatal("the comment anchored on the code's ending line break is gone after the accept")
			}
		})
	}
}

func TestAcceptSuggestionLeavesASiblingItemsSpread(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "- Body.\n- two\n")
	sibling := func(tree *pmdoc.Node) *pmdoc.Node {
		var found *pmdoc.Node
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "list_item" {
				found = node
			}
			return true
		})
		return found
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := sibling(tree)
		attrs, _ := item.Attrs.Core.(pmdoc.ListItemAttrs)
		attrs.Spread = pmdoc.Some(true)
		item.Attrs.Core = attrs
		return tree
	})
	spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
	if _, err := joinedMarkQuote(service, artifactID, spec, "Body.", nil); err != nil {
		t.Fatal(err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "s1", "Changed.", model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	attrs, _ := sibling(liveTree(t, service, artifactID)).Attrs.Core.(pmdoc.ListItemAttrs)
	if spread := attrs.Spread.Value(); !spread {
		t.Fatalf("the item beside the accepted text holds spread %v after the accept, want the true it held", spread)
	}
}

// If this test fails because it is brittle, delete it.
func TestAcceptSuggestionRefusesCodeWithAPipeAfterABackslashInATableCell(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, with   string
		browser      bool
		says, stored string
	}{
		{name: "code holding a backslash before a pipe", with: "`git log \\| wc -l`",
			says: `holds code in row 1, column 1 (under the header "Note") whose text has a | right after a backslash, "git log \| wc -l"`},
		{name: "code holding a pipe", with: "`git log | wc -l`", stored: "| run | `git log \\| wc -l` |"},
		{name: "text beside code a browser edit left", with: "y", browser: true, stored: "| `a\\`\\|`b` | y |"},
		{name: "a code pipe beside code a browser edit left", with: "`a\\|b`", browser: true,
			says: `holds code in row 1, column 1 (under the header "Note") whose text has a | right after a backslash, "a\|b"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "| Cmd | Note |\n| --- | --- |\n| run | Body. |\n")
			if test.browser {
				editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[0].Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "a\\|b", Marks: []pmdoc.Mark{{Type: "inlineCode"}}}}
					return tree
				})
			}
			spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
			if _, err := joinedMarkQuote(service, artifactID, spec, "Body.", nil); err != nil {
				t.Fatal(err)
			}
			before := liveTree(t, service, artifactID)
			err := joinedAcceptSuggestion(service, artifactID, "s1", test.with, model.Actor{Kind: "user", ID: "alice"})
			if test.says == "" {
				if err != nil {
					t.Fatalf("accept: %v", err)
				}
				text, err := service.Text(context.Background(), artifactID)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(text, test.stored+"\n") {
					t.Fatalf("after the accept the document is %q, want the row %q", text, test.stored)
				}
				return
			}
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "replace_with" {
				t.Fatalf("accept = %v, want an invalid op on replace_with", err)
			}
			for _, says := range []string{fmt.Sprintf("table %q %s", before.Children[0].ID(), test.says), "reject the suggestion, or reply asking for text the cell can hold"} {
				if !strings.Contains(invalid.Reason, says) {
					t.Errorf("accept refused with %q, want it to say %q", invalid.Reason, says)
				}
			}
			if after := liveTree(t, service, artifactID); !after.Equal(before) {
				t.Fatal("the refused accept changed the document")
			}
		})
	}
}

//nolint:paralleltest // it sets pmdoc's block ID generator, which every parse in the process draws from (pmdoc.SetBlockIDGenerator in installCounterIDs).
func TestWritesBesideALiveRepeatedBlockIDAreTaken(t *testing.T) {
	const seed = ":::callout{#note}\nOriginal.\n:::\n\n:::callout{kind=\"warning\"}\nCopy.\n:::\n\nThe quick brown fox\n"
	alice := model.Actor{Kind: "user", ID: "alice"}
	accept := func(quote, replacement string) func(*testing.T, *Service, string) error {
		return func(t *testing.T, service *Service, artifactID string) error {
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
				Kind: MarkSuggestion, ID: "rep", By: model.Actor{Kind: "session", ID: "s1"},
			}, quote, nil); err != nil {
				return err
			}
			return joinedAcceptSuggestion(service, artifactID, "rep", replacement, alice)
		}
	}
	upload, uploaded := ownTextUpload("{#note ")
	for _, test := range []struct {
		name string
		act  func(*testing.T, *Service, string) error
		want func(before string) string
	}{
		{name: "an inline accept", act: accept("brown", "red"),
			want: func(before string) string { return strings.Replace(before, "quick brown", "quick red", 1) }},
		{name: "an accept writing a typed block with an id of its own",
			act: accept("The quick brown fox", ":::callout{#fresh}\nA note.\n:::\n"),
			want: func(before string) string {
				return strings.Replace(before, "The quick brown fox\n", ":::callout{#fresh kind=\"note\" title=\"\"}\nA note.\n:::\n", 1)
			}},
		{name: "the reject of a browser insert", act: func(t *testing.T, service *Service, artifactID string) error {
			browserMarkWithAttrs(t, service, artifactID, "proofSuggestion", "quick ", testInsertMarkAttrs("ins", "user:bob"))
			return joinedRejectSuggestion(service, artifactID, "ins", alice)
		}, want: func(before string) string { return strings.Replace(before, "quick brown", "brown", 1) }},
		{name: "an upload of the document's own text", act: upload, want: uploaded},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, seed)
			repeatLiveBlockID(t, service, artifactID)
			before, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(before, "{#note ") != 2 {
				t.Fatalf("the live document does not repeat the id: %q", before)
			}
			if err := test.act(t, service, artifactID); err != nil {
				t.Fatalf("%s beside a live repeated id: %v", test.name, err)
			}
			waitForDocumentText(t, service, artifactID, test.want(before))
		})
	}
}

func installCounterIDs(t *testing.T, prefix string) {
	t.Helper()
	n := 0
	pmdoc.SetBlockIDGenerator(func() string {
		n++
		return fmt.Sprintf("%s-%d", prefix, n)
	})
	testcleanup.Add(t, func() { pmdoc.SetBlockIDGenerator(nil) })
}

func insertAnchorRow(t *testing.T, service *Service, artifactID, kind, id, markID, quote string) {
	t.Helper()
	ctx := context.Background()
	anchor, err := json.Marshal(model.Anchor{ArtifactID: artifactID, MarkID: markID, Version: 1, Quote: quote})
	if err != nil {
		t.Fatalf("encode %s anchor: %v", kind, err)
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin %s row: %v", kind, err)
	}
	defer tx.Rollback(ctx)
	switch kind {
	case "ask":
		if _, err := tx.Exec(ctx, `
			insert into asks (id, issue_key, author, question, anchor)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored ask', $2)
		`, id, anchor); err != nil {
			t.Fatalf("insert anchored ask: %v", err)
		}
		if _, err := service.events.Append(ctx, tx, model.Event{
			IssueKey: new("DOC-1"), Type: "ask.opened", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.NewAskEventPayload(model.Ask{ID: id}, model.ReferenceChanges{}, ""),
		}); err != nil {
			t.Fatalf("append opened ask event: %v", err)
		}
	case "comment", "suggestion":
		var suggestion *string
		if kind == "suggestion" {
			suggestion = new(`{"replace_with":"red","accepted":null}`)
		}
		if _, err := tx.Exec(ctx, `
			insert into comments (id, issue_key, author, body, anchor, suggestion)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Anchored comment', $2, $3::jsonb)
		`, id, anchor, suggestion); err != nil {
			t.Fatalf("insert anchored %s: %v", kind, err)
		}
	default:
		t.Fatalf("unknown anchor row kind %q", kind)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit %s row: %v", kind, err)
	}
}

func refreshLiveAnchors(t *testing.T, service *Service, artifactID string) ([]anchoredMark, []model.Event) {
	t.Helper()
	tree := liveTree(t, service, artifactID)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin refresh: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	rows, err := service.openAnchoredMarks(joined, tx, artifactID)
	if err != nil {
		t.Fatalf("list open anchors: %v", err)
	}
	if err := service.refreshAnchors(joined, tx, artifactID, tree, model.Actor{Kind: "user", ID: "alice"}, ""); err != nil {
		t.Fatalf("refresh anchors: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit refresh: %v", err)
	}
	return rows, slices.Clone(ledger.events)
}

func refreshedAnchor(t *testing.T, event model.Event) (string, model.Anchor) {
	t.Helper()
	switch payload := event.Payload.(type) {
	case model.AskEventPayload:
		if event.Type == "ask.anchor_refreshed" && payload.Ask.Anchor != nil {
			return payload.Ask.ID, *payload.Ask.Anchor
		}
	case model.CommentEventPayload:
		if event.Type == "comment.anchor_refreshed" && payload.Comment.Anchor != nil {
			return payload.Comment.ID, *payload.Comment.Anchor
		}
	}
	t.Fatalf("event %s with payload %T is not an anchor refresh carrying an anchor", event.Type, event.Payload)
	return "", model.Anchor{}
}

func TestRefreshAnchorsRefreshesEveryRowSharingAMark(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: "shared", By: model.Actor{Kind: "user", ID: "alice"},
	}, "brown", nil); err != nil {
		t.Fatalf("mark the shared comment: %v", err)
	}
	rows := []string{"00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2"}
	for _, id := range rows {
		insertAnchorRow(t, service, artifactID, "comment", id, "shared", "stale")
	}

	_, refreshed := refreshLiveAnchors(t, service, artifactID)
	announced := map[string]model.Anchor{}
	for _, event := range refreshed {
		id, anchor := refreshedAnchor(t, event)
		announced[id] = anchor
	}
	if len(refreshed) != len(rows) || len(announced) != len(rows) {
		t.Fatalf("refresh announced %d events for rows %v, want one for each of %v", len(refreshed), slices.Collect(maps.Keys(announced)), rows)
	}
	for _, id := range rows {
		if anchor := announced[id]; anchor.Quote != "brown" || anchor.Orphaned {
			t.Errorf("row %s announced quote %q orphaned %t, want brown", id, anchor.Quote, anchor.Orphaned)
		}
		if anchor := loadCommentAnchor(t, service, id); anchor.Quote != "brown" || anchor.Orphaned {
			t.Errorf("row %s stored quote %q orphaned %t, want brown", id, anchor.Quote, anchor.Orphaned)
		}
	}
}

func TestAnAnchorOnACarriageReturnStoresItsQuoteWithALineFeed(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\nOne&#13;two.\n")
	const covered, quoted = "One\rtwo.", "One\ntwo."
	const markID, rowID = "carriage", "00000000-0000-4000-8000-0000000000c1"
	alice := model.Actor{Kind: "user", ID: "alice"}
	anchored, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: alice}, covered, nil)
	if err != nil {
		t.Fatalf("mark %q: %v", covered, err)
	}
	if anchored.Quote != quoted || anchored.BlockID == "" {
		t.Errorf("MarkQuote anchors %q in block %q, want %q in the block that holds the CR", anchored.Quote, anchored.BlockID, quoted)
	}
	insertAnchorRow(t, service, artifactID, "comment", rowID, markID, covered)
	_, refreshed := refreshLiveAnchors(t, service, artifactID)
	if len(refreshed) != 1 {
		t.Fatalf("the refresh announced %d events, want one for row %s, whose stored quote holds the raw CR", len(refreshed), rowID)
	}
	if id, anchor := refreshedAnchor(t, refreshed[0]); id != rowID || anchor.Quote != quoted || anchor.Orphaned {
		t.Errorf("the refresh announced row %s quoting %q (orphaned %t), want row %s quoting %q", id, anchor.Quote, anchor.Orphaned, rowID, quoted)
	}
	if anchor := loadCommentAnchor(t, service, rowID); anchor.Quote != quoted || anchor.Orphaned {
		t.Errorf("the refreshed row stores quote %q (orphaned %t), want %q", anchor.Quote, anchor.Orphaned, quoted)
	}

	if blockID, err := quoteBlock(context.Background(), service, artifactID, quoted); err != nil || blockID != anchored.BlockID {
		t.Errorf("the block of %q = %q, %v, want the block that holds the CR, %q", quoted, blockID, err, anchored.BlockID)
	}
	if _, err := joinedReplaceText(service, artifactID, "Intro.\n\nOne&#13;two.\n\nAfter.\n", alice); err != nil {
		t.Fatalf("upload the document again: %v", err)
	}
	if _, quote, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkComment), markID); !found || quote != covered {
		t.Errorf("after the upload the mark covers %q (found %t), want it marked again on %q", quote, found, covered)
	}
	if anchor := loadCommentAnchor(t, service, rowID); anchor.Quote != quoted || anchor.Orphaned {
		t.Errorf("after the upload the row stores quote %q (orphaned %t), want %q as it stood", anchor.Quote, anchor.Orphaned, quoted)
	}
}

func TestASuggestionWriteSkipsItsCommentsRowAndRefreshesEveryOtherRowOnItsMark(t *testing.T) {
	t.Parallel()
	const (
		suggestionID = "00000000-0000-4000-8000-0000000000b1"
		askID        = "00000000-0000-4000-8000-0000000000b2"
		controlID    = "00000000-0000-4000-8000-0000000000b3"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, write := range []struct {
		name  string
		write func(ctx context.Context, service *Service, artifactID string) error
	}{
		{name: "an accept", write: func(ctx context.Context, service *Service, artifactID string) error {
			return service.AcceptSuggestion(ctx, artifactID, suggestionID, "s1", "red", alice)
		}},
		{name: "a reject", write: func(ctx context.Context, service *Service, artifactID string) error {
			return service.RejectSuggestion(ctx, artifactID, suggestionID, "s1", alice)
		}},
		{name: "the reject of a deleted comment's suggestion", write: func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.RejectDeletedCommentSuggestion(WithCommentMarks(ctx), artifactID, suggestionID, "s1", alice)
			return err
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "The quick brown fox jumps")
			by := model.Actor{Kind: "session", ID: "s1"}
			blocks := map[string]string{}
			for _, mark := range []struct {
				spec  MarkSpec
				quote string
			}{
				{MarkSpec{Kind: MarkSuggestion, ID: "s1", By: by}, "brown"},
				{MarkSpec{Kind: MarkAsk, ID: "s1", By: by}, "quick"},
				{MarkSpec{Kind: MarkComment, ID: "control", By: by}, "fox"},
			} {
				anchored, err := joinedMarkQuote(service, artifactID, mark.spec, mark.quote, nil)
				if err != nil {
					t.Fatalf("mark %s %s: %v", mark.spec.Kind, mark.spec.ID, err)
				}
				blocks[mark.quote] = anchored.BlockID
			}
			insertAnchorRow(t, service, artifactID, "suggestion", suggestionID, "s1", "stale suggestion")
			insertAnchorRow(t, service, artifactID, "ask", askID, "s1", "stale ask")
			insertAnchorRow(t, service, artifactID, "comment", controlID, "control", "stale control")

			if err := joinedWrite(service, func(ctx context.Context) error {
				return write.write(ctx, service, artifactID)
			}); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			for _, row := range []struct {
				name  string
				table string
				id    string
				quote string
				block string
			}{
				{name: "the suggestion row its caller decides", table: "comments", id: suggestionID, quote: "stale suggestion"},
				{name: "the ask row on the suggestion's mark id", table: "asks", id: askID, quote: "quick", block: blocks["quick"]},
				{name: "the control comment on another mark", table: "comments", id: controlID, quote: "fox", block: blocks["fox"]},
			} {
				stored := loadAnchor(t, service, row.table, row.id)
				if stored.Quote != row.quote || stored.Orphaned {
					t.Errorf("%s after %s = quote %q orphaned %t, want quote %q not orphaned",
						row.name, write.name, stored.Quote, stored.Orphaned, row.quote)
				}
				if block, cleared := anchorBlockAndClear(t, service, row.table, row.id); block != row.block || cleared != "" {
					t.Errorf("%s after %s names the block %q and records the clear %q, want %q and none",
						row.name, write.name, block, cleared, row.block)
				}
			}
		})
	}
}

func TestAnAcceptRefreshesAnotherAnchorOnItsMarkID(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox jumps")
	by := model.Actor{Kind: "session", ID: "s1"}
	for _, mark := range []struct {
		spec  MarkSpec
		quote string
	}{
		{MarkSpec{Kind: MarkSuggestion, ID: "s1", By: by}, "quick"},
		{MarkSpec{Kind: MarkAsk, ID: "s1", By: by}, "fox"},
	} {
		if _, err := joinedMarkQuote(service, artifactID, mark.spec, mark.quote, nil); err != nil {
			t.Fatalf("mark %s %s: %v", mark.spec.Kind, mark.spec.ID, err)
		}
	}
	const (
		suggestionID = "00000000-0000-4000-8000-0000000000d1"
		askID        = "00000000-0000-4000-8000-0000000000d2"
	)
	insertAnchorRow(t, service, artifactID, "suggestion", suggestionID, "s1", "quick")
	insertAnchorRow(t, service, artifactID, "ask", askID, "s1", "fox")

	if err := joinedWrite(service, func(ctx context.Context) error {
		return service.AcceptSuggestion(ctx, artifactID, suggestionID, "s1",
			"slow\n\nA second paragraph of", model.Actor{Kind: "user", ID: "alice"})
	}); err != nil {
		t.Fatalf("accept the splitting suggestion: %v", err)
	}

	tree := liveTree(t, service, artifactID)
	marked, _, found := pmdoc.FindMark(tree, string(MarkAsk), "s1")
	if !found {
		t.Fatal("the ask's mark is not in the document after the accept")
	}
	later, err := pmdoc.BlockIDForRange(tree, marked)
	if err != nil {
		t.Fatalf("read the block of the ask's mark: %v", err)
	}
	if block, _ := anchorBlockAndClear(t, service, "asks", askID); block != later {
		t.Errorf("the ask names the block %q after the accept, want %q, the half its mark lies in", block, later)
	}
}

func TestRefreshAnchorsFollowsAMarkRemovedRestoredAndRemovedAgain(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "The quick brown fox")
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
		Kind: MarkComment, ID: "c1", By: model.Actor{Kind: "user", ID: "alice"},
	}, "brown", nil); err != nil {
		t.Fatalf("mark the comment: %v", err)
	}
	const rowID = "00000000-0000-4000-8000-0000000000c1"
	insertAnchorRow(t, service, artifactID, "comment", rowID, "c1", "brown")
	restore := func(tree *pmdoc.Node) *pmdoc.Node {
		paragraph := tree.Children[0]
		paragraph.Children = append(paragraph.Children, &pmdoc.Node{Type: "text", Text: "lazy", Marks: []pmdoc.Mark{{
			Type: string(MarkComment), Attrs: testRecordMarkAttrs("c1", "user:alice"),
		}}})
		return tree
	}
	for _, step := range []struct {
		name     string
		edit     func(*pmdoc.Node) *pmdoc.Node
		quote    string
		orphaned bool
		events   int
	}{
		{name: "the marked text deleted", edit: deleteRun("brown"), quote: "brown", orphaned: true, events: 1},
		{name: "nothing changed while orphaned", quote: "brown", orphaned: true},
		{name: "the mark written over new text", edit: restore, quote: "lazy", events: 1},
		{name: "nothing changed while found", quote: "lazy"},
		{name: "the marked text deleted again", edit: deleteRun("lazy"), quote: "lazy", orphaned: true, events: 1},
	} {
		if step.edit != nil {
			editLiveTree(t, service, artifactID, step.edit)
		}
		_, refreshed := refreshLiveAnchors(t, service, artifactID)
		if len(refreshed) != step.events {
			t.Fatalf("%s: refresh announced %d events, want %d", step.name, len(refreshed), step.events)
		}
		for _, event := range refreshed {
			if id, anchor := refreshedAnchor(t, event); id != rowID || anchor.Quote != step.quote || anchor.Orphaned != step.orphaned {
				t.Fatalf("%s: refresh announced row %s quote %q orphaned %t, want row %s quote %q orphaned %t",
					step.name, id, anchor.Quote, anchor.Orphaned, rowID, step.quote, step.orphaned)
			}
		}
		if stored := loadCommentAnchor(t, service, rowID); stored.Quote != step.quote || stored.Orphaned != step.orphaned {
			t.Fatalf("%s: stored quote %q orphaned %t, want quote %q orphaned %t",
				step.name, stored.Quote, stored.Orphaned, step.quote, step.orphaned)
		}
	}
}

func TestRefreshAnchorsAnnouncesEveryKindInRowOrder(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "alpha bravo charlie delta echo")
	rows := []struct{ kind, id, quote string }{
		{"suggestion", "00000000-0000-4000-8000-0000000000d1", "echo"},
		{"ask", "00000000-0000-4000-8000-0000000000d2", "alpha"},
		{"comment", "00000000-0000-4000-8000-0000000000d3", "charlie"},
		{"ask", "00000000-0000-4000-8000-0000000000d4", "bravo"},
		{"comment", "00000000-0000-4000-8000-0000000000d5", "delta"},
	}
	quotes := map[string]string{}
	for _, row := range rows {
		kind := map[string]MarkKind{"ask": MarkAsk, "comment": MarkComment, "suggestion": MarkSuggestion}[row.kind]
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{
			Kind: kind, ID: row.id, By: model.Actor{Kind: "user", ID: "alice"},
		}, row.quote, nil); err != nil {
			t.Fatalf("mark %s %s: %v", row.kind, row.id, err)
		}
		quotes[row.id] = row.quote
	}
	for _, row := range rows {
		insertAnchorRow(t, service, artifactID, row.kind, row.id, row.id, "stale")
	}
	created := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		id     string
		offset time.Duration
	}{
		{"00000000-0000-4000-8000-0000000000d3", time.Second},
		{"00000000-0000-4000-8000-0000000000d1", time.Second},
		{"00000000-0000-4000-8000-0000000000d5", 0},
		{"00000000-0000-4000-8000-0000000000d2", time.Second},
		{"00000000-0000-4000-8000-0000000000d4", 0},
	} {
		for _, table := range []string{"asks", "comments"} {
			if _, err := service.store.Pool.Exec(context.Background(),
				"update "+table+" set created_at = $2 where id = $1::uuid", row.id, created.Add(row.offset)); err != nil {
				t.Fatalf("set %s %s created_at: %v", table, row.id, err)
			}
		}
	}
	want := []string{
		"00000000-0000-4000-8000-0000000000d4", "00000000-0000-4000-8000-0000000000d2",
		"00000000-0000-4000-8000-0000000000d5", "00000000-0000-4000-8000-0000000000d1",
		"00000000-0000-4000-8000-0000000000d3",
	}

	ids := slices.Collect(maps.Keys(quotes))
	for round := range 4 {
		if round > 0 {
			for _, table := range []string{"asks", "comments"} {
				if _, err := service.store.Pool.Exec(context.Background(),
					"update "+table+` set anchor = jsonb_set(anchor, '{quote}', '"stale"') where id = any($1::uuid[])`, ids); err != nil {
					t.Fatalf("round %d: make the %s stale: %v", round, table, err)
				}
			}
		}
		listed, refreshed := refreshLiveAnchors(t, service, artifactID)
		if len(listed) != len(want) || len(refreshed) != len(want) {
			t.Fatalf("round %d: refresh listed %d rows and announced %d events, want %d of each", round, len(listed), len(refreshed), len(want))
		}
		for index, wantID := range want {
			wantType := "comment.anchor_refreshed"
			if strings.HasSuffix(wantID, "d2") || strings.HasSuffix(wantID, "d4") {
				wantType = "ask.anchor_refreshed"
			}
			id, anchor := refreshedAnchor(t, refreshed[index])
			if listed[index].id != wantID || id != wantID || refreshed[index].Type != wantType || anchor.Quote != quotes[wantID] || anchor.Orphaned {
				t.Fatalf("round %d: row %d listed %s, event %s for row %s quote %q orphaned %t, want %s for row %s quote %q",
					round, index, listed[index].id, refreshed[index].Type, id, anchor.Quote, anchor.Orphaned, wantType, wantID, quotes[wantID])
			}
		}
	}
}

func TestMarkQuoteReturnsTheWrittenMarksAnchor(t *testing.T) {
	t.Parallel()
	idOf := func(node *pmdoc.Node) string {
		id := node.ID()
		if id == "" {
			t.Fatalf("%s carries no block id", node.Type)
		}
		return id
	}
	for _, test := range []struct {
		name, text, quote, want string
		block                   func(tree *pmdoc.Node) string
	}{
		{
			name: "a quote across two paragraphs", text: "First paragraph ends here.\n\nSecond paragraph starts here.\n",
			quote: "ends here. Second paragraph", want: "ends here. Second paragraph",
			block: func(*pmdoc.Node) string { return "" },
		},
		{
			name: "a quote with a leading space", text: "The quick brown fox\n",
			quote: " brown", want: " brown",
			block: func(tree *pmdoc.Node) string { return idOf(tree.Children[0]) },
		},
		{
			name: "a quote in a list item", text: "Intro.\n\n- first item\n- second item text\n",
			quote: "second item", want: "second item",
			block: func(tree *pmdoc.Node) string { return idOf(tree.Children[1].Children[1].Children[0]) },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.text)
			spec := MarkSpec{Kind: MarkComment, ID: "c1", By: model.Actor{Kind: "user", ID: "alice"}}
			anchored, err := joinedMarkQuote(service, artifactID, spec, test.quote, nil)
			if err != nil {
				t.Fatalf("MarkQuote(%q): %v", test.quote, err)
			}
			tree := liveTree(t, service, artifactID)
			committed, err := readAnchored(tree, spec.Kind, spec.ID)
			if err != nil {
				t.Fatalf("read the committed mark: %v", err)
			}
			if anchored != committed {
				t.Fatalf("MarkQuote returned %#v, the committed document reads %#v", anchored, committed)
			}
			if want := (Anchored{Quote: test.want, BlockID: test.block(tree)}); anchored != want {
				t.Fatalf("MarkQuote returned %#v, want %#v", anchored, want)
			}
		})
	}
}
