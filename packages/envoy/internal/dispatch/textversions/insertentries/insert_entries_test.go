// Package insertentries holds the keyword fill (textversions) to its bound on the work of one
// insert from outside the package: through the fill a tool or a test runs, at the production
// bounds, and through the rows the database holds, with no count the fill makes of its own.
package insertentries

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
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
// writes the first nine, about 212,000 entries, in one insert. The path-shaped comments
// (pathBody) and then the densest comment the create route takes (densestBody) come after them.
var documentWords = []int{
	1, 300, entryBound / 4, entryBound / 2, entryBound/2 - 300, entryBound - 1, 1,
	entryBound, entryBound + 1, 2*entryBound + 7, 300, entryBound / 4,
}

// pathComments is how many path-shaped comments the test writes after documentWords' comments,
// and pathGroups the groups of five paths each holds (pathBody): pathLexemes lexemes each, about
// 190 KB. A count that took each group's five paths for the one word they share would count a
// fifth of that, and put all three in one insert beside the last two comments of documentWords,
// about 72,800 entries; counted at their lexemes, no two of them fit beside the 12,800 entries of
// those two comments.
const (
	pathComments = 3
	pathGroups   = 4000
	pathLexemes  = 5 * pathGroups
)

// TestEachKeywordInsertWritesAtMostTheEntryBoundOrOneRow writes the comments of documentWords, the
// path-shaped comments (pathBody) and then the densest comment the create route takes
// (densestBody), and runs the fill to the horizon at the production bounds (FillToHorizonUnpaced).
// The insert writes each lexeme of each row as one entry of the table's GIN index
// (search_text_versions_search), so a row's entries are its vector's length: for documentWords'
// comments, one lexeme for each word; for the path-shaped ones, one for each path; for the
// densest, the lexemes of the vector its comment's own trigger made of the same body
// (search_vector, which past Postgres's limit on one tsvector keeps the body's first half), more
// than entryBound. The fill writes each batch's rows in one insert, in a transaction of its own,
// so the rows that share the transaction that wrote them (xmin) are one insert's; a grouping
// coarser than the inserts could only add up more entries than one wrote. Every insert of more
// than one row writes at most entryBound entries. A comment whose own entries pass the bound is an
// insert alone, since the bound cannot split one row's vector, and the largest such row is one the
// product accepts.
func TestEachKeywordInsertWritesAtMostTheEntryBoundOrOneRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	want := make([]textversionstest.Written, 0, len(documentWords)+pathComments+1)
	lexemes := make(map[int64]int64, len(documentWords)+pathComments+1)
	for index, n := range documentWords {
		_, event := writeComment(t, database, broker, distinctWords(string(rune('a'+index)), n))
		want = append(want, textversionstest.Written{ID: event, Versions: 1})
		lexemes[event] = int64(n)
	}
	for index := range pathComments {
		_, event := writeComment(t, database, broker, pathBody(string(rune('p'+index)), pathGroups))
		want = append(want, textversionstest.Written{ID: event, Versions: 1})
		lexemes[event] = pathLexemes
	}
	densest, event := writeDensestComment(t, database, broker)
	want = append(want, textversionstest.Written{ID: event, Versions: 1})
	lexemes[event] = densest

	if err := textversions.FillToHorizonUnpaced(t.Context(), database, events.NewHorizon(database.Pool)); err != nil {
		t.Fatalf("the keyword fill: %v", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, want)
	inserts := readInserts(t, database)
	t.Logf("the fill wrote the %d comments in the inserts %+v", len(want), inserts)
	var near bool
	for _, insert := range inserts {
		for _, event := range insert.events {
			if got := insert.lexemes[event]; got != lexemes[event] {
				t.Fatalf("the row of event %d holds %d lexemes, want %d, the lexemes of its comment's words or paths or of its comment's own vector", event, got, lexemes[event])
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

// writeDensestComment writes the densest comment the create route takes (densestBody), after
// holding it to that route's bounds and to one lexeme for each of its words, and answers the
// lexemes of its comment's own vector, which its keyword row holds too, and its event's id.
func writeDensestComment(t *testing.T, database *store.Store, broker *events.Broker) (int64, int64) {
	t.Helper()
	body, words := densestBody()
	request, err := json.Marshal(struct {
		Body string `json:"body"`
	}{body})
	if err != nil {
		t.Fatalf("encode the densest comment's create request: %v", err)
	}
	if len(body) > contracts.MarkdownDocumentMaxBytes || len(request) > contracts.JSONRequestMaxBytes {
		t.Fatalf("the densest comment holds %d bytes and its create request %d, over the server's %d and %d", len(body), len(request),
			contracts.MarkdownDocumentMaxBytes, contracts.JSONRequestMaxBytes)
	}
	var perWord int64
	if err := database.Pool.QueryRow(t.Context(), `select sum(length(search_vector('', search_text(p))))::bigint from unnest($1::text[]) p`,
		strings.Split(body, "\n\n")).Scan(&perWord); err != nil {
		t.Fatalf("read the lexemes of the densest comment's paragraphs: %v", err)
	}
	if perWord != int64(words) {
		t.Fatalf("the densest comment's paragraphs make %d lexemes of its %d words; each word, no two alike, must be one lexeme", perWord, words)
	}
	id, event := writeComment(t, database, broker, body)
	var own int64
	if err := database.Pool.QueryRow(t.Context(), `select length(search) from comments where id = $1::uuid`, id).Scan(&own); err != nil {
		t.Fatalf("read the densest comment's own vector: %v", err)
	}
	if own <= entryBound {
		t.Fatalf("the densest comment's own vector holds %d lexemes, not over the bound of %d", own, entryBound)
	}
	t.Logf("the densest comment: %d bytes, its create request %d, %d words, its vector %d lexemes", len(body), len(request), words, own)
	return own, event
}

// writeComment writes a comment of body on textversionstest.Issue with its comment.created event,
// whose body the event carries as model.EventBody cuts it, in one transaction, as the create route
// does, and answers the comment's id and the event's. The comment's row keeps the whole body,
// which the fill reads where the event cut it.
func writeComment(t *testing.T, database *store.Store, broker *events.Broker, body string) (string, int64) {
	t.Helper()
	var id string
	var event int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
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
	return id, event
}

// densestBody is the comment body of the most distinct words the create route takes, and the
// count of its words. Each word is of the digits and the lowercase letters with a digit in it, so
// Postgres reads it as one number or one word of letters and digits (uint, numword), which it
// neither stems nor drops; a word that opens with a number in exponent form followed by more, such
// as 1e5a, is left out, since the parser reads it as two. The words come shortest first, a space
// between two and a blank line where a paragraph would pass contracts.DispatchBlockUnits, up to
// where the create request {"body": …} would pass contracts.JSONRequestMaxBytes, which the server
// refuses past it.
func densestBody() (string, int) {
	const alphabet = "0123456789abcdefghijklmnopqrstuvwxyz"
	var b strings.Builder
	request := len(`{"body":""}`)
	words, paragraph := 0, 0
	for length := 1; ; length++ {
		word := make([]byte, length)
		for n := range pow(len(alphabet), length) {
			for i, rest := length-1, n; i >= 0; i, rest = i-1, rest/len(alphabet) {
				word[i] = alphabet[rest%len(alphabet)]
			}
			if !oneLexeme(word) {
				continue
			}
			separator, escaped := "", 0
			switch {
			case words == 0:
			case paragraph+1+length > contracts.DispatchBlockUnits:
				separator, escaped = "\n\n", len(`\n\n`)
			default:
				separator, escaped = " ", 1
			}
			if request+escaped+length > contracts.JSONRequestMaxBytes {
				return b.String(), words
			}
			if separator == "\n\n" {
				paragraph = 0
			} else if separator != "" {
				paragraph++
			}
			b.WriteString(separator)
			b.Write(word)
			request += escaped + length
			paragraph += length
			words++
		}
	}
}

// oneLexeme is whether Postgres reads word, of the digits and the lowercase letters, as one
// lexeme it neither stems nor drops (densestBody).
func oneLexeme(word []byte) bool {
	digits := 0
	for digits < len(word) && '0' <= word[digits] && word[digits] <= '9' {
		digits++
	}
	if digits == 0 && strings.IndexAny(string(word), "0123456789") < 0 {
		return false
	}
	return !(digits > 0 && digits+1 < len(word) && word[digits] == 'e' && '0' <= word[digits+1] && word[digits+1] <= '9')
}

func pow(base, exponent int) int {
	result := 1
	for range exponent {
		result *= base
	}
	return result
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

// pathBody is groups groups of five paths, a space between two: /x, /./x, /../x, /_/x and /~/x for
// a word x no two groups share, prefix, a number and a z. Postgres reads each path as one lexeme
// (file), its leading characters and all, so the body's vector holds five lexemes for each group.
// A blank line follows each 500 groups, so each paragraph, about 25 KB, is a block under
// contracts.DispatchBlockUnits, as the create route requires of a comment.
func pathBody(prefix string, groups int) string {
	var b strings.Builder
	for index := range groups {
		switch {
		case index == 0:
		case index%500 == 0:
			b.WriteString("\n\n")
		default:
			b.WriteByte(' ')
		}
		word := fmt.Sprintf("%s%dz", prefix, index)
		fmt.Fprintf(&b, "/%s /./%s /../%s /_/%s /~/%s", word, word, word, word, word)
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
