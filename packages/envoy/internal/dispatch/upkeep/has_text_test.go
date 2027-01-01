package upkeep_test

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/upkeep"
)

// HasText answers for a whole text as the plain pattern does, though it reads the first 64
// characters alone where they decide.
func TestTheStartOfATextDecidesAsTheWholeTextDoes(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	for _, row := range []struct {
		name, text string
		want       bool
	}{
		{"empty", "", false},
		{"blanks", " \n\t ", false},
		{"more blanks than the start holds", strings.Repeat(" ", 5000), false},
		{"64 blanks, then a letter", strings.Repeat(" ", 64) + "x", true},
		{"63 blanks, then a letter of two bytes", strings.Repeat(" ", 63) + "é", true},
		{"64 blanks of three bytes, then a letter of three", strings.Repeat("\u3000", 64) + "字", true},
		{"a letter first", "x" + strings.Repeat(" ", 200), true},
		{"a long text", strings.Repeat("A window's words. ", 2000), true},
		{"3,000 blanks, then a long text", strings.Repeat(" ", 3000) + strings.Repeat("A window's words. ", 2000), true},
	} {
		exec(t, f.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', $1, $2, 'h')`, row.name, row.text)
		var got, whole bool
		must(t, f.Pool.QueryRow(t.Context(), `select `+upkeep.HasText+`, text_snapshot ~ '[^[:space:]]'
			from embeddings where kind = 'comment_block' and id = $1`, row.name).Scan(&got, &whole))
		if got != row.want || whole != row.want {
			t.Errorf("%s: the start decides %t and the whole text %t, want %t", row.name, got, whole, row.want)
		}
	}
}

// The first counts test each text of the search. A test that reads whole texts would read gigabytes of a large database.
func TestTheTestOfATextReadsItsStartAlone(t *testing.T) {
	t.Parallel()
	f := openFixture(t, false)
	exec(t, f.Pool, `alter table embeddings alter column text_snapshot set storage external`)
	exec(t, f.Pool, `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'long', repeat('A word. ', 500000), 'h')`)
	read := func(test string) (blocks int) {
		t.Helper()
		var plan []struct {
			Plan struct {
				Hit  int `json:"Shared Hit Blocks"`
				Read int `json:"Shared Read Blocks"`
			}
		}
		must(t, f.Pool.QueryRow(t.Context(), `explain (analyze, buffers, format json) select from embeddings
			where kind = 'comment_block' and id = 'long' and `+test).Scan(&plan))
		return plan[0].Plan.Hit + plan[0].Plan.Read
	}
	whole, start := read(`text_snapshot ~ '[^[:space:]]'`), read(upkeep.HasText)
	if whole < 400 || start > 40 {
		t.Fatalf("the test of a text of 4 MB read %d blocks, and one of the whole text %d; want at most 40, and at least 400", start, whole)
	}
}
