package delivery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// upsertHeadRow stores a pull's head and, beside it, the base commit only where base and head are
// whole commit ids of one form: 40 lowercase hex digits in a SHA-1 repository, 64 in a SHA-256 one.
// A fake Queryer records the exact values the write sends; no database is opened.

type commitIDFormsAppliedRow struct{}

func (commitIDFormsAppliedRow) Scan(dest ...any) error {
	if len(dest) != 3 {
		return fmt.Errorf("fake row: scan into %d destinations, want 3", len(dest))
	}
	applied, ok := dest[0].(*bool)
	if !ok {
		return fmt.Errorf("fake row: destination is %T, want *bool", dest[0])
	}
	*applied = true
	return nil
}

type commitIDFormsWrite struct {
	sql  string
	args []any
}

func (w *commitIDFormsWrite) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	w.sql, w.args = sql, args
	return commitIDFormsAppliedRow{}
}

func (w *commitIDFormsWrite) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("fake queryer: upsertHeadRow reads no rows")
}

func upsertHeadQueryValues(statement string) (int, error) {
	if strings.ContainsRune(statement, 0) {
		return 0, errors.New("the statement carries a NUL, which ends it for PostgreSQL's scanner and not for this reader, so the count of its values cannot be read from it")
	}
	identifier := func(r rune) bool {
		return r == '_' || r == '$' || r >= 0x80 || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
	}
	digit := func(r rune) bool { return r >= '0' && r <= '9' }
	carried, highest, carries := map[int]bool{}, 0, false
	read := []rune(statement)
	for at := 0; at < len(read); {
		switch here := read[at]; {
		case here == ' ' || here == '\t' || here == '\n' || here == '\r' || here == '\f' || here == '\v':
			at++
			continue
		case here == '-' && at+1 < len(read) && read[at+1] == '-':
			for ; at < len(read) && read[at] != '\n' && read[at] != '\r'; at++ {
			}
			continue
		case here == '/' && at+1 < len(read) && read[at+1] == '*':
			for depth := 0; ; {
				switch {
				case at >= len(read):
					return 0, errors.New("the statement carries an unclosed block comment, so the count of its values cannot be read from it")
				case read[at] == '/' && at+1 < len(read) && read[at+1] == '*':
					depth, at = depth+1, at+2
					continue
				case read[at] == '*' && at+1 < len(read) && read[at+1] == '/':
					depth, at = depth-1, at+2
				default:
					at++
					continue
				}
				if depth == 0 {
					break
				}
			}
			continue
		}
		carries = true
		switch here := read[at]; {
		case here == '\'' || here == '"':
			for at++; at < len(read) && read[at] != here; at++ {
				if here == '\'' && read[at] == '\\' {
					return 0, errors.New(`the statement carries a backslash inside a '...', which escapes the quote in an E'...' string or where standard_conforming_strings is off, so the count of its values cannot be read from it`)
				}
			}
			if at == len(read) {
				return 0, fmt.Errorf("the statement carries an unclosed %c, so the count of its values cannot be read from it", here)
			}
			at++
		case here == '$':
			start := at
			for at++; at < len(read) && digit(read[at]); at++ {
			}
			if at == start+1 || (at < len(read) && identifier(read[at])) {
				to := at
				for ; to < len(read) && identifier(read[to]); to++ {
				}
				return 0, fmt.Errorf("the statement carries %q, which is not a place this reader can follow, so the count of its values cannot be read from it", string(read[start:to]))
			}
			place, err := strconv.Atoi(string(read[start+1 : at]))
			if err != nil || place < 1 {
				return 0, fmt.Errorf("the statement carries %q, which is the place of no value", string(read[start:at]))
			}
			carried[place] = true
			highest = max(highest, place)
		case digit(here):
			start := at
			if here == '0' && at+1 < len(read) && strings.ContainsRune("xXoObB", read[at+1]) {
				for at += 2; at < len(read) && (digit(read[at]) || read[at] == '_' || strings.ContainsRune("abcdefABCDEF", read[at])); at++ {
				}
			} else {
				for ; at < len(read) && (digit(read[at]) || read[at] == '_' || read[at] == '.'); at++ {
				}
				if at < len(read) && (read[at] == 'e' || read[at] == 'E') {
					mark := at
					at++
					if at < len(read) && (read[at] == '+' || read[at] == '-') {
						at++
					}
					if at < len(read) && digit(read[at]) {
						for ; at < len(read) && (digit(read[at]) || read[at] == '_'); at++ {
						}
					} else {
						at = mark
					}
				}
			}
			if at < len(read) && identifier(read[at]) {
				for ; at < len(read) && identifier(read[at]); at++ {
				}
				return 0, fmt.Errorf("the statement carries %q, which is trailing junk after a numeric literal, so the count of its values cannot be read from it", string(read[start:at]))
			}
		case identifier(here):
			start := at
			for ; at < len(read) && identifier(read[at]); at++ {
			}
			if word := string(read[start:at]); strings.ContainsRune(word, '$') {
				return 0, fmt.Errorf("the statement carries %q, which is not a place this reader can follow, so the count of its values cannot be read from it", word)
			}
		case strings.ContainsRune("+-*/<>=~!@#%^&|`?()[],;:.", here):
			at++
		default:
			return 0, fmt.Errorf("the statement carries %q, a token this reader does not know, so the count of its values cannot be read from it", string(here))
		}
	}
	if !carries {
		return 0, errors.New("the statement carries nothing to count: it is empty, blank, or only comments, so this reader read no count at all rather than a count of none")
	}
	for place := 1; place < highest; place++ {
		if !carried[place] {
			return 0, fmt.Errorf("the statement carries $%d and not $%d, so the count of its values cannot be read from it", highest, place)
		}
	}
	return highest, nil
}

func upsertHeadRowValues(t *testing.T) int {
	t.Helper()
	values, err := upsertHeadQueryValues(upsertHeadQuery)
	if err != nil {
		t.Fatalf("upsertHeadQuery: %v", err)
	}
	if values < 24 {
		t.Fatalf("upsertHeadQuery takes %d values; this test reads $3, $15 and $24 back, so its places no longer stand", values)
	}
	return values
}

func TestUpsertHeadQueryValuesCountsThePlacesOfAStatement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, statement, wantRefusal string
		want                         int
	}{
		{name: "every place", statement: `select $1, $2, $3`, want: 3},
		{name: "a place more than once", statement: `select $1, $2, $1`, want: 2},
		{name: "a place in a line comment", statement: "select $1 -- $2\n", want: 1},
		{name: "a place in a block comment", statement: `select $1 /* $2 */`, want: 1},
		{name: "a place in a string", statement: `select '$2 -- and $3', $1`, want: 1},
		{name: "a doubled quote inside a string", statement: `select 'it''s $9', $1, $2`, want: 2},
		{name: "an apostrophe inside a comment", statement: "select $1, $2, $3 -- it's the author's note\n", want: 3},
		{name: "a statement with no place at all", statement: `select 1`, want: 0},
		{name: "nothing at all", statement: ``, wantRefusal: "nothing to count"},
		{name: "only a line comment", statement: `-- $1 and nothing else`, wantRefusal: "nothing to count"},
		{name: "only a block comment", statement: `/* $1 */`, wantRefusal: "nothing to count"},
		{name: "only blank space", statement: "  \n\t\f\v ", wantRefusal: "nothing to count"},
		{name: "a gap", statement: `select $1, $3`, wantRefusal: "carries $3 and not $2"},
		{name: "the place of no value", statement: `select $0, $1`, wantRefusal: "place of no value"},
		{name: "a place too large to be one", statement: `select $1, $99999999999999999999`, wantRefusal: "place of no value"},
		{name: "an escape string", statement: `select E'it\'s $9', $1`, wantRefusal: "backslash inside a"},
		{name: "an identifier that ends in e before a string", statement: `select base'x', $1`, want: 1},
		{name: "a backslash inside a string", statement: `select $1, 'a\' $9 \'b'`, wantRefusal: "backslash inside a"},
		{name: "a backslash that would hide a place", statement: `select $1, 'p\' /* ', $2 -- */`, wantRefusal: "backslash inside a"},
		{name: "a dollar-quoted string", statement: `select $$it's $9$$, $1`, wantRefusal: "not a place this reader can follow"},
		{name: "a dollar-quoted string with a tag", statement: `select $body$it's $9$body$, $1`, wantRefusal: "not a place this reader can follow"},
		{name: "a dollar-quoted string with a tag of no ASCII", statement: `select nullif($é$ $9 $é$, 1), $1`, wantRefusal: "not a place this reader can follow"},
		{name: "a place inside an identifier", statement: `select null::bigint as held$2, $1`, wantRefusal: "not a place this reader can follow"},
		{name: "a place after a combining mark", statement: "select null::bigint as x\u0301$2, $1", wantRefusal: "not a place this reader can follow"},
		{name: "junk after a place", statement: `select $1a, $2`, wantRefusal: "not a place this reader can follow"},
		{name: "a dollar sign alone", statement: `select $1, $`, wantRefusal: "not a place this reader can follow"},
		{name: "junk after a number", statement: `select $1, 123abc`, wantRefusal: "trailing junk after a numeric literal"},
		{name: "an exponent with no digits", statement: `select 1e, $1`, wantRefusal: "trailing junk after a numeric literal"},
		{name: "a number this reader does follow", statement: `select 1.5e-3, $1`, want: 1},
		{name: "the numbers of PostgreSQL 16 and later", statement: `select 0x1F, 0o17, 0b101, 1_000, 1_000.5, 1e1_0, 1., .5, $1`, want: 1},
		{name: "a form feed and a vertical tab", statement: "select\f$1,\v$2", want: 2},
		{name: "a backtick, which PostgreSQL lexes as an operator character", statement: "select $1 ` $2", want: 2},
		{name: "a NUL", statement: "select $1\x00, $2", wantRefusal: "carries a NUL"},
		{name: "a NUL that PostgreSQL stops at, before a place it never sees", statement: "select $1 -- \x00\n, $2", wantRefusal: "carries a NUL"},
		{name: "a token this reader does not know", statement: `select $1, {2}`, wantRefusal: "a token this reader does not know"},
		{name: "a quoted name of no length, which PostgreSQL itself rejects", statement: `select $1 as ""`, want: 1},
		{name: "a place inside a quoted name", statement: `select null::bigint as "held$9", $1`, want: 1},
		{name: "a place standing alone inside a quoted name", statement: `select null::bigint as " $9 ", $1`, want: 1},
		{name: "a place inside a nested block comment", statement: `select $1 /* outer /* inner */ $9 */`, want: 1},
		{name: "a line comment inside a nested block comment", statement: `select $1, /* outer /* inner */ -- */ $2`, want: 2},
		{name: "a newline ending a line comment", statement: "select $1 -- note\n, $2", want: 2},
		{name: "a carriage return ending a line comment", statement: "select $1 -- note\r, $2", want: 2},
		{name: "an unclosed block comment", statement: `select $1 /* $9`, wantRefusal: "unclosed block comment"},
		{name: "an unclosed string", statement: `select $1, 'oops`, wantRefusal: "unclosed '"},
		{name: "an unclosed quoted name", statement: `select $1, "oops`, wantRefusal: `unclosed "`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			values, err := upsertHeadQueryValues(tc.statement)
			switch {
			case tc.wantRefusal == "" && (err != nil || values != tc.want):
				t.Fatalf("upsertHeadQueryValues(%q) = %d, %v; want %d values", tc.statement, values, err, tc.want)
			case tc.wantRefusal != "" && (err == nil || !strings.Contains(err.Error(), tc.wantRefusal)):
				t.Fatalf("upsertHeadQueryValues(%q) = %d, %v; want a refusal naming %q", tc.statement, values, err, tc.wantRefusal)
			}
		})
	}
}

func TestCommitIDFormsUpsertHeadRowBase(t *testing.T) {
	t.Parallel()
	values := upsertHeadRowValues(t)
	a40, b40, c40 := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	a64, b64, c64 := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	for _, tc := range []struct {
		name, head, base, merge, wantBase string
	}{
		{name: "sha1", head: a40, base: b40, merge: c40, wantBase: b40},
		{name: "sha256", head: a64, base: b64, merge: c64, wantBase: b64},
		{name: "base 40 with head 64", head: a64, base: b40, merge: c64},
		{name: "base 64 with head 40", head: a40, base: b64, merge: c40},
		{name: "uppercase base 64", head: a64, base: strings.Repeat("B", 64), merge: c64},
		{name: "uppercase head 64", head: strings.Repeat("A", 64), base: b64, merge: c64},
		{name: "uppercase base 40", head: a40, base: strings.Repeat("B", 40), merge: c40},
		{name: "39 digits", head: strings.Repeat("a", 39), base: strings.Repeat("b", 39), merge: strings.Repeat("c", 39)},
		{name: "63 digits", head: strings.Repeat("a", 63), base: strings.Repeat("b", 63), merge: strings.Repeat("c", 63)},
		{name: "65 digits", head: strings.Repeat("a", 65), base: strings.Repeat("b", 65), merge: strings.Repeat("c", 65)},
		{name: "zero base 64", head: a64, base: strings.Repeat("0", 64), merge: c64},
		{name: "zero head 64", head: strings.Repeat("0", 64), base: b64, merge: c64},
		{name: "zero base 40", head: a40, base: strings.Repeat("0", 40), merge: c40},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			write := &commitIDFormsWrite{}
			head := PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: tc.head, HeadRef: "feature", BaseRef: "main",
				BaseSHA: tc.base, State: "merged", MergeCommitSHA: tc.merge, PullRepositoryID: 91, PullRequestID: 92}
			applied, _, _, err := upsertHeadRow(t.Context(), write, head)
			if err != nil || !applied {
				t.Fatalf("upsertHeadRow = %t, %v; want the fake write applied", applied, err)
			}
			if write.sql != upsertHeadQuery {
				t.Fatalf("upsertHeadRow sent another statement than upsertHeadQuery:\n%s", write.sql)
			}
			if len(write.args) != values {
				t.Fatalf("upsertHeadRow sent %d values; want upsertHeadQuery's %d", len(write.args), values)
			}
			// $3 is head_sha, $15 merge_commit_sha and $24 base_sha.
			if write.args[2] != tc.head || write.args[14] != tc.merge || write.args[23] != tc.wantBase {
				t.Fatalf("upsertHeadRow(head %d, base %d digits) sent head %q, merge %q, base %q; want head %q, merge %q, base %q",
					len(tc.head), len(tc.base), write.args[2], write.args[14], write.args[23], tc.head, tc.merge, tc.wantBase)
			}
		})
	}
}
