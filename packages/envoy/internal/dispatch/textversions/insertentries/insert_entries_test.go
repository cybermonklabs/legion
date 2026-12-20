// Package insertentries holds the keyword fill (textversions) to its bound on the work of one
// insert from outside the package: through the fill a tool or a test runs, at the production
// bounds, and through the rows the database holds, with no count the fill makes of its own.
package insertentries

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// entryBound is the most entries of the keyword table's GIN index that one insert of the fill
// writes when it writes more than one row: textversions' batchEntries, which this package cannot
// read.
const entryBound = 50_000

// documentWords is the words, no two alike, of each comment the test writes, in the order it
// writes them. The sizes run from one word to twice entryBound: comments that fit beside each
// other under the bound, two whose sum is the bound exactly, one at the bound, one just over it
// and one far over it. Together they are about 2.3 MB of text, so a fill bounded by bytes alone
// writes the first nine, about 212,000 entries, in one insert.
var documentWords = []int{
	1, 300, entryBound / 4, entryBound / 2, entryBound/2 - 300, entryBound - 1, 1,
	entryBound, entryBound + 1, 2*entryBound + 7, 300, entryBound / 4,
}

// TestEachKeywordInsertWritesAtMostTheEntryBoundOrOneRow writes the comments of documentWords
// and runs the fill to the horizon at the production bounds (FillToHorizonUnpaced). Each row's
// vector holds one lexeme for each word of its comment, and the insert writes each lexeme of
// each row as one entry of the table's GIN index (search_text_versions_search), so a row's
// entries are its vector's length. The fill writes each batch's rows in one insert, in a
// transaction of its own, so the rows that share the transaction that wrote them (xmin) are one
// insert's; a grouping coarser than the inserts could only add up more entries than one wrote.
// Every insert of more than one row writes at most entryBound entries. A comment whose own
// entries pass the bound is an insert alone, since the bound cannot split one row's vector.
func TestEachKeywordInsertWritesAtMostTheEntryBoundOrOneRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	want := make([]textversionstest.Written, 0, len(documentWords))
	words := make(map[int64]int, len(documentWords))
	for index, n := range documentWords {
		event := writeComment(t, database, broker, distinctWords(string(rune('a'+index)), n))
		want = append(want, textversionstest.Written{ID: event, Versions: 1})
		words[event] = n
	}

	if err := textversions.FillToHorizonUnpaced(t.Context(), database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("the keyword fill: %v", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, want)
	inserts := readInserts(t, database)
	t.Logf("the fill wrote the %d comments in the inserts %+v", len(want), inserts)
	var near bool
	for _, insert := range inserts {
		for _, event := range insert.events {
			if got := insert.lexemes[event]; got != int64(words[event]) {
				t.Fatalf("the row of event %d holds %d lexemes; its comment holds %d words, no two alike, each one lexeme", event, got, words[event])
			}
		}
		if len(insert.events) < 2 {
			continue
		}
		if insert.entries > entryBound {
			t.Errorf("one insert wrote the rows of the %d comments of events %v, %d entries of the index; want at most %d",
				len(insert.events), insert.events, insert.entries, entryBound)
		}
		near = near || insert.entries > entryBound/2
	}
	if !near {
		t.Errorf("no insert of more than one row wrote more than half of the bound of %d entries, so none tested the bound near itself: %+v", entryBound, inserts)
	}
}

// writeComment writes a comment of body on textversionstest.Issue with its comment.created event,
// whose body the event carries as model.EventBody cuts it, in one transaction, as the create route
// does, and answers the event's id. The comment's row keeps the whole body, which the fill reads
// where the event cut it.
func writeComment(t *testing.T, database *store.Store, broker *events.Broker, body string) int64 {
	t.Helper()
	var event int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		var id string
		var createdAt time.Time
		if err := tx.QueryRow(t.Context(), `
			insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2)
			returning id::text, created_at
		`, textversionstest.Issue, body).Scan(&id, &createdAt); err != nil {
			t.Fatalf("insert the comment: %v", err)
		}
		actor := model.Actor{Kind: "user", ID: "alice"}
		payload := model.CommentEventPayload{Comment: model.Comment{
			ID: id, IssueKey: new(textversionstest.Issue), Author: actor, CreatedAt: createdAt,
			Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
		}}
		payload.Body, payload.BodyTruncated = model.EventBody(body)
		appended, err := broker.Append(t.Context(), tx, model.Event{
			IssueKey: new(textversionstest.Issue), Type: "comment.created", Actor: actor, Payload: payload,
		})
		if err != nil {
			t.Fatalf("append the comment.created event: %v", err)
		}
		event = appended.ID
	})
	return event
}

// distinctWords is n words no two alike, prefix and a number each. Postgres reads each as one
// word of letters and digits (numword), which it neither stems nor drops, so their vector holds n
// lexemes. A blank line follows each 2,500 words, so each paragraph, about 20 KB at the most, is
// a block under contracts.DispatchBlockUnits, as the create route requires of a comment.
func distinctWords(prefix string, n int) string {
	var b strings.Builder
	for index := range n {
		switch {
		case index == 0:
		case index%2500 == 0:
			b.WriteString("\n\n")
		default:
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%s%d", prefix, index)
	}
	return b.String()
}

// insert is the rows of the keyword table that one transaction wrote: their events, in order,
// the lexemes of each row's vector, and their sum, the entries the insert wrote into the index.
type insert struct {
	events  []int64
	lexemes map[int64]int64
	entries int64
}

// readInserts reads the rows of the keyword table by the transaction that wrote them (xmin, read
// as text, since xid has no ordering to group by), in the order of their first events.
func readInserts(t *testing.T, database *store.Store) []insert {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select array_agg(event_id order by event_id), array_agg(length(search)::bigint order by event_id)
		  from search_text_versions
		 group by xmin::text
		 order by min(event_id)`)
	if err != nil {
		t.Fatalf("read the keyword table's rows by the transaction that wrote them: %v", err)
	}
	inserts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (insert, error) {
		var events, lexemes []int64
		if err := row.Scan(&events, &lexemes); err != nil {
			return insert{}, err
		}
		read := insert{events: events, lexemes: make(map[int64]int64, len(events))}
		for index, event := range events {
			read.lexemes[event] = lexemes[index]
			read.entries += lexemes[index]
		}
		return read, nil
	})
	if err != nil {
		t.Fatalf("read the keyword table's rows by the transaction that wrote them: %v", err)
	}
	return inserts
}
