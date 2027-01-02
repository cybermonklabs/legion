package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func askPartFixture(t *testing.T) pgx.Tx {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin fixture transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	return tx
}

func insertAsk(t *testing.T, tx pgx.Tx, issueKey, question string, options ...model.AskOption) model.Ask {
	t.Helper()
	ask := model.Ask{
		IssueKey: &issueKey,
		Author:   model.Actor{Kind: "user", ID: "alice"},
		Question: question,
		Options:  options,
		State:    "open",
	}
	encoded, err := json.Marshal(ask.Options)
	if err != nil {
		t.Fatalf("encode the ask's options: %v", err)
	}
	if err := tx.QueryRow(context.Background(), `
		insert into asks (issue_key, author, question, options)
		values ($1, '{"kind":"user","id":"alice"}', $2, $3) returning id::text
	`, issueKey, question, encoded).Scan(&ask.ID); err != nil {
		t.Fatalf("insert the ask: %v", err)
	}
	return ask
}

func writeAskOptions(t *testing.T, tx pgx.Tx, ask *model.Ask, options ...model.AskOption) {
	t.Helper()
	encoded, err := json.Marshal(options)
	if err != nil {
		t.Fatalf("encode the ask's options: %v", err)
	}
	if _, err := tx.Exec(context.Background(), `update asks set options = $2 where id = $1::uuid`, ask.ID, encoded); err != nil {
		t.Fatalf("write the ask's options: %v", err)
	}
	ask.Options = options
}

func writeAskAnswer(t *testing.T, tx pgx.Tx, ask *model.Ask, user string, selected []string, body string) {
	t.Helper()
	answer := model.AskAnswer{User: user, Selected: selected, Text: &body, At: time.Now().UTC()}
	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatalf("encode the ask's answer: %v", err)
	}
	if _, err := tx.Exec(context.Background(), `
		select by_hand.settle($1::uuid, 'answered', $2)
	`, ask.ID, encoded); err != nil {
		t.Fatalf("write the ask's answer: %v", err)
	}
	ask.Answer, ask.State = &answer, "answered"
}

func indexAskPartsAt(t *testing.T, tx pgx.Tx, ask model.Ask, index int) []Target {
	t.Helper()
	return indexAskPartsAfter(t, tx, &ask, index, func() {})
}

// indexAskPartsAfter reads the index before write changes the words of the question, as a save does.
func indexAskPartsAfter(t *testing.T, tx pgx.Tx, written *model.Ask, index int, write func()) []Target {
	t.Helper()
	ctx := context.Background()
	at := time.Date(2026, 10, 30, 12, 0, index, 0, time.UTC)
	stored, err := ReadItemIndex(ctx, tx, ItemAsk, written.ID)
	if err != nil {
		t.Fatalf("read the part index of ask %s: %v", written.ID, err)
	}
	write()
	ask := *written
	var held bool
	if err := tx.QueryRow(ctx, `select `+AskBlockHeldSQL("a")+` from asks a where a.id = $1::uuid`, ask.ID).Scan(&held); err != nil {
		t.Fatalf("read whether a block holds the ask: %v", err)
	}
	indexing, err := PlanAskParts(stored, NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins), ask, AskIndexedText(ask, held), at)
	if err != nil {
		t.Fatalf("index the parts of ask %s: %v", ask.ID, err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("write the parts of ask %s: %v", ask.ID, err)
	}
	refstest.SeedEditions(t, tx)
	return indexing.Moved()
}

type askPartRow struct {
	blockID, nodeID, partType, excerpt, madeBy string
	position, revision                         int
}

func (row askPartRow) summary() string {
	summary := fmt.Sprintf("%s %s %d r%d %s", row.blockID, row.partType, row.position, row.revision, row.excerpt)
	if row.madeBy != "" {
		summary += " by " + row.madeBy
	}
	return summary
}

func readAskParts(t *testing.T, q store.Queryer, askID string) []askPartRow {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select block_id, node_id, type, excerpt, coalesce(position, -1), changed_revision,
		       coalesce(made_by->>'kind' || ':' || (made_by->>'id'), '')
		from ask_blocks where ask_id = $1::uuid
		order by position nulls last, length(block_id), block_id
	`, askID)
	if err != nil {
		t.Fatalf("read the parts of ask %s: %v", askID, err)
	}
	parts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (askPartRow, error) {
		var part askPartRow
		err := row.Scan(&part.blockID, &part.nodeID, &part.partType, &part.excerpt, &part.position, &part.revision, &part.madeBy)
		return part, err
	})
	if err != nil {
		t.Fatalf("scan the parts of ask %s: %v", askID, err)
	}
	return parts
}

func askPartSummaries(t *testing.T, q store.Queryer, askID string) []string {
	t.Helper()
	parts := readAskParts(t, q, askID)
	summaries := make([]string, len(parts))
	for i, part := range parts {
		summaries[i] = part.summary()
	}
	return summaries
}

func askPartTexts(t *testing.T, q store.Queryer, askID string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select block_id || ' r' || revision || ' ' || coalesce(text, '-')
		from ask_block_texts where ask_id = $1::uuid
		order by revision, length(block_id), block_id
	`, askID)
	if err != nil {
		t.Fatalf("read the part texts of ask %s: %v", askID, err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the part texts of ask %s: %v", askID, err)
	}
	return texts
}

func askPartState(t *testing.T, q store.Queryer, askID string) (revision, next int) {
	t.Helper()
	if err := q.QueryRow(context.Background(), `
		select revision, next_block from ask_block_state where ask_id = $1::uuid and owed_at is null
	`, askID).Scan(&revision, &next); err != nil {
		t.Fatalf("read the part state of ask %s: %v", askID, err)
	}
	return revision, next
}

func TestAskPartsAreTheQuestionEachOptionAndTheAnswer(t *testing.T) {
	t.Parallel()
	ask := model.Ask{
		ID:       "11111111-1111-4111-8111-111111111111",
		Question: "Which transport?",
		Options: []model.AskOption{
			{Label: "REST", Description: "the simple one"},
			{Label: "gRPC"},
		},
	}
	parts := AskParts(ask)
	got := make([]string, len(parts))
	for i, part := range parts {
		got[i] = part.Type + ": " + part.Text
	}
	want := []string{"question: Which transport?", "option: REST — the simple one", "option: gRPC"}
	if !slices.Equal(got, want) {
		t.Fatalf("AskParts of an unanswered ask = %v, want %v", got, want)
	}
	for _, part := range parts {
		if part.Hash != itemblocks.Hash(part.Type+"\n"+part.Text) {
			t.Errorf("the hash of the %s part is not salted with its type", part.Type)
		}
		if part.From != 0 || part.To != 0 {
			t.Errorf("the %s part spans [%d, %d); an ask has no body to take offsets into", part.Type, part.From, part.To)
		}
	}

	text := "Ship it."
	ask.Answer = &model.AskAnswer{User: "bob", Selected: []string{"REST", "gRPC"}, Text: &text}
	if answered := AskParts(ask); len(answered) != 4 ||
		answered[3].Type != "answer" || answered[3].Text != "REST, gRPC - Ship it." {
		t.Fatalf("the answer part of AskParts = %+v, want the selected labels and the text", answered[len(answered)-1:])
	}
	only := "Ship it."
	ask.Answer = &model.AskAnswer{User: "bob", Text: &only}
	if answered := AskParts(ask); answered[3].Text != "Ship it." {
		t.Errorf("the part of an answer that selected nothing = %q, want its text alone", answered[3].Text)
	}
	ask.Answer = &model.AskAnswer{User: "bob", Selected: []string{"REST"}}
	if answered := AskParts(ask); answered[3].Text != "REST" {
		t.Errorf("the part of an answer with no text = %q, want its label alone", answered[3].Text)
	}
}

func TestIndexingAnAskWritesItsPartsAtRevisionOne(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?",
		model.AskOption{Label: "REST", Description: "the simple one"},
		model.AskOption{Label: "gRPC"})
	indexAskPartsAt(t, tx, ask, 1)

	want := []string{
		"b1 question 0 r1 Which transport?",
		"b2 option 1 r1 REST — the simple one",
		"b3 option 2 r1 gRPC",
	}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the ask = %v, want %v", got, want)
	}
	for _, part := range readAskParts(t, tx, ask.ID) {
		if node := itemBlockNodeID(ItemAsk, ask.ID, part.blockID); part.nodeID != node {
			t.Errorf("the node id of part %s = %q, want %q", part.blockID, part.nodeID, node)
		}
	}
	if revision, next := askPartState(t, tx, ask.ID); revision != 1 || next != 4 {
		t.Errorf("the ask's state = revision %d, next_block %d; want 1 and 4", revision, next)
	}
	wantTexts := []string{"b1 r1 Which transport?", "b2 r1 REST — the simple one", "b3 r1 gRPC"}
	if got := askPartTexts(t, tx, ask.ID); !slices.Equal(got, wantTexts) {
		t.Errorf("the part texts of the ask = %v, want %v", got, wantTexts)
	}
}

func TestAnsweringAnAskAddsAPartMadeByTheAnswerer(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?",
		model.AskOption{Label: "REST", Description: "the simple one"},
		model.AskOption{Label: "gRPC"})
	indexAskPartsAt(t, tx, ask, 1)
	indexAskPartsAfter(t, tx, &ask, 2, func() { writeAskAnswer(t, tx, &ask, "bob", []string{"gRPC"}, "Ship it.") })

	want := []string{
		"b1 question 0 r1 Which transport?",
		"b2 option 1 r1 REST — the simple one",
		"b3 option 2 r1 gRPC",
		"b4 answer 3 r2 gRPC - Ship it. by user:bob",
	}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the answered ask = %v, want %v", got, want)
	}
	if revision, next := askPartState(t, tx, ask.ID); revision != 2 || next != 5 {
		t.Errorf("the answered ask's state = revision %d, next_block %d; want 2 and 5", revision, next)
	}
	if got := askPartTexts(t, tx, ask.ID); !slices.Contains(got, "b4 r2 gRPC - Ship it.") {
		t.Errorf("the part texts of the answered ask = %v, want the answer's text at revision 2", got)
	}
}

func TestRewordingAnAskOptionKeepsItsPartID(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?",
		model.AskOption{Label: "REST", Description: "the simple one"},
		model.AskOption{Label: "gRPC"})
	indexAskPartsAt(t, tx, ask, 1)
	indexAskPartsAfter(t, tx, &ask, 2, func() {
		writeAskOptions(t, tx, &ask,
			model.AskOption{Label: "REST", Description: "the one every client speaks"},
			model.AskOption{Label: "gRPC"})
	})

	want := []string{
		"b1 question 0 r1 Which transport?",
		"b2 option 1 r2 REST — the one every client speaks",
		"b3 option 2 r1 gRPC",
	}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the reworded ask = %v, want %v", got, want)
	}
	if revision, next := askPartState(t, tx, ask.ID); revision != 2 || next != 4 {
		t.Errorf("the reworded ask's state = revision %d, next_block %d; want 2 and 4", revision, next)
	}
}

func TestDroppingAnAskOptionKeepsItsPartRemoved(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?",
		model.AskOption{Label: "REST", Description: "the simple one"},
		model.AskOption{Label: "gRPC"})
	indexAskPartsAt(t, tx, ask, 1)
	indexAskPartsAfter(t, tx, &ask, 2, func() { writeAskOptions(t, tx, &ask, model.AskOption{Label: "gRPC"}) })

	want := []string{
		"b1 question 0 r1 Which transport?",
		"b3 option 1 r1 gRPC",
		"b2 option -1 r1 REST — the simple one",
	}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the ask that dropped an option = %v, want %v", got, want)
	}
	if got := askPartTexts(t, tx, ask.ID); !slices.Contains(got, "b2 r2 -") {
		t.Errorf("the part texts of the ask that dropped an option = %v, want b2 holding no text at revision 2", got)
	}
}

func TestASecondAnswerReplacesTheAnswerPart(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?", model.AskOption{Label: "REST"})
	indexAskPartsAt(t, tx, ask, 1)
	indexAskPartsAfter(t, tx, &ask, 2, func() { writeAskAnswer(t, tx, &ask, "alice", nil, "Wait for the review.") })
	indexAskPartsAfter(t, tx, &ask, 3, func() { writeAskAnswer(t, tx, &ask, "bob", []string{"REST"}, "Ship it.") })

	want := []string{
		"b1 question 0 r1 Which transport?",
		"b2 option 1 r1 REST",
		"b4 answer 2 r3 REST - Ship it. by user:bob",
		"b3 answer -1 r2 Wait for the review. by user:alice",
	}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the twice-answered ask = %v, want %v", got, want)
	}
	if revision, next := askPartState(t, tx, ask.ID); revision != 3 || next != 5 {
		t.Errorf("the twice-answered ask's state = revision %d, next_block %d; want 3 and 5", revision, next)
	}
}

func TestASecondAnswererGetsAnAnswerPartOfTheirOwn(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?", model.AskOption{Label: "REST"})
	indexAskPartsAt(t, tx, ask, 1)
	indexAskPartsAfter(t, tx, &ask, 2, func() { writeAskAnswer(t, tx, &ask, "alice", []string{"REST"}, "Ship it.") })
	indexAskPartsAfter(t, tx, &ask, 3, func() { writeAskAnswer(t, tx, &ask, "bob", []string{"REST"}, "Ship it.") })

	want := []string{
		"b1 question 0 r1 Which transport?",
		"b2 option 1 r1 REST",
		"b4 answer 2 r3 REST - Ship it. by user:bob",
		"b3 answer -1 r2 REST - Ship it. by user:alice",
	}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the ask answered twice with one text = %v, want %v", got, want)
	}
	if revision, next := askPartState(t, tx, ask.ID); revision != 3 || next != 5 {
		t.Errorf("the ask's state = revision %d, next_block %d; want 3 and 5", revision, next)
	}
}

func TestAnOptionWhoseTextIsTheQuestionsTakesItsOwnPartID(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?", model.AskOption{Label: "Which transport?"})
	indexAskPartsAt(t, tx, ask, 1)

	want := []string{"b1 question 0 r1 Which transport?", "b2 option 1 r1 Which transport?"}
	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the ask = %v, want %v", got, want)
	}
}

func TestALinkInAnAskOptionStartsAtThatPart(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?",
		model.AskOption{Label: "REST", Description: "as dispatch://CORE-1/spec reads it"},
		model.AskOption{Label: "gRPC"})
	moved := indexAskPartsAt(t, tx, ask, 1)
	if want := []Target{{Kind: "artifact", ID: "CORE-1/spec"}}; !slices.Equal(moved, want) {
		t.Errorf("the targets the indexing moved = %v, want %v", moved, want)
	}

	rows, err := tx.Query(context.Background(), `
		select block_id || ' ' || kind || ' ' || to_kind || ':' || to_id
		from text_links where from_kind = 'ask' and from_id = $1::uuid order by block_id
	`, ask.ID)
	if err != nil {
		t.Fatalf("read the ask's part mentions: %v", err)
	}
	links, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("scan the ask's part mentions: %v", err)
	}
	want := []string{"b2 mentions artifact:CORE-1/spec"}
	if !slices.Equal(links, want) {
		t.Fatalf("the ask's part mentions = %v, want %v", links, want)
	}
}

func TestIndexingAnUnchangedAskWritesNoRevision(t *testing.T) {
	t.Parallel()
	tx := askPartFixture(t)
	ask := insertAsk(t, tx, "CORE-1", "Which transport?", model.AskOption{Label: "REST"})
	indexAskPartsAt(t, tx, ask, 1)
	before := askPartSummaries(t, tx, ask.ID)
	texts := askPartTexts(t, tx, ask.ID)
	indexAskPartsAt(t, tx, ask, 2)

	if got := askPartSummaries(t, tx, ask.ID); !slices.Equal(got, before) {
		t.Errorf("the parts after a second indexing = %v, want %v", got, before)
	}
	if got := askPartTexts(t, tx, ask.ID); !slices.Equal(got, texts) {
		t.Errorf("the part texts after a second indexing = %v, want %v", got, texts)
	}
	if revision, _ := askPartState(t, tx, ask.ID); revision != 1 {
		t.Errorf("the revision after a second indexing = %d, want 1", revision)
	}
}

func TestTheReconciliationIndexesAnAskOwedItsParts(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('CORE', 'CORE project', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('CORE-1', 'CORE', 1, 'Reference issue', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the ask's issue: %v", err)
		}
	}
	var askID string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which transport?', '[{"label":"REST"}]')
		returning id::text
	`).Scan(&askID); err != nil {
		t.Fatalf("insert the ask: %v", err)
	}

	owed, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10)
	if err != nil {
		t.Fatalf("list the items owed an index: %v", err)
	}
	if len(owed) != 1 || owed[0].Kind != string(ItemAsk) || owed[0].ID != askID {
		t.Fatalf("the items owed an index = %v, want the ask %s", owed, askID)
	}
	indexed, err := ReindexOwed(ctx, database.Pool.Begin, owed[0], testOrigins)
	if err != nil || !indexed {
		t.Fatalf("index the owed ask = %v, %v; want it indexed", indexed, err)
	}
	want := []string{"b1 question 0 r1 Which transport?", "b2 option 1 r1 REST"}
	if got := askPartSummaries(t, database.Pool, askID); !slices.Equal(got, want) {
		t.Fatalf("the parts of the reconciled ask = %v, want %v", got, want)
	}
	if again, err := ListOwed(ctx, database.Pool, RefsFormsOwed, 10); err != nil || len(again) != 0 {
		t.Fatalf("the items owed after the index = %v, %v; want none", again, err)
	}
	if indexed, err := ReindexOwed(ctx, database.Pool.Begin, owed[0], testOrigins); err != nil || indexed {
		t.Fatalf("index the ask again = %v, %v; want nothing indexed", indexed, err)
	}
}

type countingTx struct {
	pgx.Tx
	queries []string
}

func (tx *countingTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	tx.queries = append(tx.queries, sql)
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *countingTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	tx.queries = append(tx.queries, sql)
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *countingTx) reads(marker string) int {
	count := 0
	for _, query := range tx.queries {
		if strings.Contains(query, marker) {
			count++
		}
	}
	return count
}

func TestAnAskWriteReadsItsQuestionsOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	begun, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer begun.Rollback(ctx)
	tx := &countingTx{Tx: begun}
	createReferenceProject(t, tx.Tx, "ACME")
	insertResolverIssue(t, tx.Tx, "ACME-1", 1)
	spec := insertScopeDocument(t, tx.Tx, "ACME-1", "spec", true)
	settled := insertScopeBlockAsk(t, tx.Tx, "ACME-1", spec, "q1")
	insertScopeVersion(t, tx.Tx, spec, 1, ":::ask{#q1}\nWhich transport?\n:::\n")
	options := []model.AskOption{{Label: "Yes, as #q1 says"}}
	named := []Target{{Kind: "ask", ID: settled}, {Kind: "ask", ID: settled}}
	for number := 2; number <= 6; number++ {
		key := fmt.Sprintf("ACME-%d", number)
		insertResolverIssue(t, tx.Tx, key, number)
		options = append(options, model.AskOption{Label: "As " + key + " says"})
		named = append(named, Target{Kind: "issue", ID: key})
	}
	ask := insertAsk(t, tx.Tx, "ACME-1", "Does #q1 still hold?", options...)
	insertResolverIssue(t, tx.Tx, "ACME-7", 7)
	said := "As ACME-7 says"
	ask.Answer = &model.AskAnswer{User: "bob", Text: &said, At: time.Date(2026, 10, 30, 11, 0, 0, 0, time.UTC)}
	named = append(named, Target{Kind: "issue", ID: "ACME-7"})

	tx.queries = nil
	reader := NewReader(ctx, tx, ask.Author, "ask", ask.ID, testOrigins)
	replacement, err := PlanReplace(ctx, tx, "ask", ask.ID, text.Refs(reader.Mentions(ask.Question)), nil)
	if err != nil {
		t.Fatalf("plan the ask's question: %v", err)
	}
	if _, err := CountedChanges(ctx, tx, replacement.Changed()); err != nil {
		t.Fatalf("count what the ask's question moved: %v", err)
	}
	at := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	stored, err := ReadItemIndex(ctx, tx, ItemAsk, ask.ID)
	if err != nil {
		t.Fatalf("read the part index of the ask: %v", err)
	}
	indexing, err := PlanAskParts(stored, reader, ask, AskIndexedText(ask, false), at)
	if err != nil {
		t.Fatalf("plan the ask's parts: %v", err)
	}
	if got := tx.reads("select key from issues where key = any"); got != 1 {
		t.Errorf("the plan of the ask's parts read the issues that its options and its answer name %d times; want once", got)
	}
	if _, err := CountedChanges(ctx, tx, indexing.Moved()); err != nil {
		t.Fatalf("count what the ask's parts moved: %v", err)
	}
	writeAskAnswer(t, tx.Tx, &ask, "bob", nil, said)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		replacement.Queue(b)
		indexing.SettlingForms().Queue(b)
		return nil
	}); err != nil {
		t.Fatalf("index the ask's question and its parts: %v", err)
	}

	if got := tx.reads("(select " + askScope + " as id offset 0) scope_key\n\t\t\tleft join artifacts s on s.id = scope_key.id"); got != 1 {
		t.Errorf("the write read the document its text belongs to %d times; want once", got)
	}
	if got := tx.reads(`k.block_artifact_id = d.id and k.block_id is not null`); got != 1 {
		t.Errorf("the write read the document's question blocks %d times; want once", got)
	}
	if got := storedRefs(t, tx.Tx, "ask", ask.ID); !slices.Equal(got, named[:1]) {
		t.Errorf("the ask's question stored %v; want %v", got, named[:1])
	}
	if got := askPartTargets(t, tx.Tx, ask.ID); !slices.Equal(got, named) {
		t.Errorf("the ask's parts stored %v; want %v", got, named)
	}
}

func askPartTargets(t *testing.T, q store.Queryer, askID string) []Target {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select to_kind, to_id from text_links where from_kind = 'ask' and from_id = $1::uuid and block_id <> '' order by block_id
	`, askID)
	if err != nil {
		t.Fatalf("read the part mentions of ask %s: %v", askID, err)
	}
	targets, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Target, error) {
		var target Target
		err := row.Scan(&target.Kind, &target.ID)
		return target, err
	})
	if err != nil {
		t.Fatalf("scan the part mentions of ask %s: %v", askID, err)
	}
	return targets
}
