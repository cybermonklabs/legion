package pgmigrate

import (
	"strings"
	"testing"
)

// A refusing holder's query text keeps the statement's shape and names and loses every value a
// row could have put there: literals of every quoting, numbers whole as scan.l reads them, and
// comments. A parameter's number stays, and a text cut off inside a literal loses the rest.
// The holder session owns standard_conforming_strings and its query text does not carry it, so
// each row names the setting it answers for. A text whose literals hold no backslash reads the
// same under both, and redactedQuery answers it with the shape intact. A backslash before a
// closing quote is read as that quote's escape with the setting off and as a plain byte with it
// on, which moves where every later literal starts - and, with them, where a comment opened in
// the bytes between them starts - so the two readings disagree over which bytes are a value:
// the answer covers the literals and the comments of both, which can swallow the shape between
// them - a comma, or a whole literal - and leaves no part of any value behind under either. A
// comment both readings read as a comment is the one space it has always been. Only a plain
// literal and the '…' an N precedes take the setting: E'…' escapes under both, U&'…' is
// refused outright with the setting off, and B'…' and X'…' hold no escape at all, so the two
// readings end those in the same place and a value next to one of them is covered rather than
// widened over.
//
// Where scan.l refuses the text - trailing junk after a number, U&'…' with the setting off, an
// unterminated literal - Postgres read no further, so from that byte on the row's answer is one
// ? rather than the shape: a session refused inside a transaction keeps every lock it took,
// sits idle in transaction (aborted), and pg_stat_activity holds the refused text, which is the
// session a migration queues behind. A refusal the parser raises and the lexer does not, as
// 1..10 outside a PL/pgSQL for loop is, moves nothing: where the literals of a text are is the
// lexer's and does not depend on the parser reaching them.
func TestRedactedQueryKeepsTheShapeAndDropsEveryValue(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setting, in, want string
	}{
		"a parameter's number stays":                            {"on and off", "select id from asks where id = $1 for no key update", "select id from asks where id = $1 for no key update"},
		"a literal and a number go":                             {"on and off", "update asks set body = 'ghp_SECRET' where id = 42", "update asks set body = ? where id = ?"},
		"every other quoting goes":                              {"on and off", "select E'it\\'s', $tag$ x $tag$, U&'d\\0061t', \"Quoted Name\" from t", "select ?, ?, ?"},
		"numbers and comments go":                               {"on and off", "select 1.5e3, 0x1F, -7 -- ghp_COMMENT\n/* ghp_BLOCK */ from t", "select ?, ?, -? from t"},
		"a text cut off inside a literal":                       {"on and off", "insert into asks (body) values ('cut off by track_activity_quer", "insert into asks (body) values (?"},
		"a run of space becomes one":                            {"on and off", "  select\n\t  1  ", "select ?"},
		"two backslashes escape each other":                     {"on and off", `update asks set body = 'a\\', note = 'ghp_SECOND' where id = 7`, "update asks set body = ?, note = ? where id = ?"},
		"a backslash away from the closing quote":               {"on and off", `select 'C:\path' , 'ghp_SECRET'`, "select ? , ?"},
		"off: a literal carried on to the next quote":           {"off", `update asks set body = 'a\' , ghp_SECRET , '  where id = 1`, "update asks set body = ?"},
		"off: a national-character literal carried on":          {"off", `select n'a\' , ghp_NCHAR , ' from t`, "select n?"},
		"on: a path before another literal":                     {"on", `select 'C:\' , 'ghp_SECRET' , 'b'`, "select ??"},
		"on: a path in an insert's values":                      {"on", `insert into t values ('C:\', 'ghp_SECRET')`, "insert into t values (??"},
		"on: a path in a set, with a where after it":            {"on", `update t set a = 'x\', b = 'ghp_SECRET' where c = 'y'`, "update t set a = ??"},
		"off: a block comment the carried literal opens":        {"off", `select 'O\'Brien' /*user='alice'*/`, "select ??"},
		"off: a line comment the carried literal opens":         {"off", `select 'x\', '-- ', ghp_TOKEN`, "select ??"},
		"off: a line comment to the end of the text":            {"off", `select 'a\' -- ghp_LINE`, "select ?"},
		"off: a block comment over the rest of a set":           {"off", `update t set a = 'b\' /* ghp_BLOCK */ where c = 1`, "update t set a = ?"},
		"off: a line comment opened between two literals":       {"off", `select 'a\' , '-- x' , ghp_S`, "select ? ?"},
		"a hex string and the literal after it":                 {"on and off", `select x'ff' , 'ghp_PLAIN'`, "select ? , ?"},
		"a continuation carries a hex string on":                {"on and off", "select X'41'\n'42' , 'ghp_PLAIN'", "select ? , ?"},
		"a doubled quote ends a bit string":                     {"on and off", `select B'1''1' , 'ghp_PLAIN'`, "select ?? , ?"},
		"a backslash is a byte in a bit string":                 {"on and off", `select b'0\' /* ghp_BLOCK */ , 'x'`, "select ? , ?"},
		"a name after a bit or hex string is a name":            {"on and off", `select X'\' , ghp_SECRET , '`, "select ? , ghp_SECRET , ?"},
		"a name after a bit string is a name":                   {"on and off", `select B'\' , ghp_SECRET , '`, "select ? , ghp_SECRET , ?"},
		"a Unicode-escaped string covers what follows it":       {"on and off", `select U&'a\' , ghp_SECRET , 'x'`, "select ?"},
		"off: a hex string before a literal carried on":         {"off", "select X'\\''--\\'\n ghp_SECRET \\'' ;", "select ?? ;"},
		"off: a hex string before a literal carried to the end": {"off", "select X'\\''--\\'\n ghp_SECRET '' ;", "select ??"},
		"a number before two dots and an E literal":             {"on and off", `select 1..e'\'' 'a\' , ' ghp_SECRET '`, "select ?..? ?"},
		"a number before a dot and an E literal":                {"on and off", `select 1.5.e'\'' 'a\' , ' ghp_SECRET '`, "select ?.? ?"},
		"a number before two dots and a literal":                {"on and off", `select 1..'a\' , ' ghp_SECRET '`, "select ?..?"},
		"a real before a literal carried on":                    {"on and off", `select 1.5e3, 'a\' , ' ghp_SECRET '`, "select ?, ?"},
		"a hexadecimal before a literal carried on":             {"on and off", `select 0x1F 'a\' , ' ghp_SECRET '`, "select ? ?"},
		"trailing junk after a number covers the rest":          {"on and off", `select 1abc , ghp_SECRET , 'x'`, "select ?"},
		"the junk of a number before an underscore":             {"on and off", "select 1_0$$ x $$ ghp_SECRET", "select ?"},
		"an underscore inside a number is no refusal":           {"on and off", "select 1_0 ghp_SECRET", "select ? ghp_SECRET"},
		"a parameter number no int32 holds":                     {"on and off", "select $999999999999 ghp_SECRET", "select ?"},
		"an escape that makes a zero byte":                      {"on and off", `select e'\400' ghp_SECRET`, "select ?"},
		"an escape that makes a high byte":                      {"on and off", `select e'\xff' , ghp_SECRET`, "select ?"},
		"escapes that make a character it holds":                {"on and off", `select e'\xc3\xa9' , ghp_SECRET`, "select ? , ghp_SECRET"},
		"a codepoint no escape value holds":                     {"on and off", `select e'\U0011FFFF' , ghp_SECRET`, "select ?"},
		"the codepoint zero":                                    {"on and off", `select e'\u0000' , ghp_SECRET`, "select ?"},
		"a surrogate pair that spells a character":              {"on and off", `select e'\ud83d\ude00' , ghp_SECRET`, "select ? , ghp_SECRET"},
		"a letter where a second half was wanted":               {"on and off", `select e'\ud83dX' , ghp_SECRET`, "select ?"},
		"a letter, and then the literal recovers":               {"on and off", `select e'\ud83dX\udc00' , ghp_SECRET`, "select ?"},
		"a carriage return where a second half was wanted":      {"on and off", "select e'\\ud83d\r' , ghp_SECRET", "select ?"},
		"a carriage return, and then the literal recovers":      {"on and off", "select e'\\ud83d\r\\udc00' , ghp_SECRET", "select ?"},
		"a carriage return inside a literal that is no refusal": {"on and off", "select e'a\rb' , ghp_SECRET", "select ? , ghp_SECRET"},
		"an operator of NAMEDATALEN bytes":                      {"on and off", "select 1 " + strings.Repeat("@", 64) + " ghp_SECRET", "select ? ?"},
		"an operator one byte shorter":                          {"on and off", "select 1 " + strings.Repeat("@", 63) + " ghp_SECRET", "select ? " + strings.Repeat("@", 63) + " ghp_SECRET"},
		"a carriage return before a number":                     {"on and off", "select \r 1 ghp_SECRET", "select ? ghp_SECRET"},
		"a carriage return after a number":                      {"on and off", "select 1 \r ghp_SECRET", "select ? ghp_SECRET"},
		"two dots after a number are the parser's":              {"on and off", "select 1.. ghp_SECRET", "select ?.. ghp_SECRET"},
		"a dollar that opens no tag is the parser's":            {"on and off", "select $notatag ghp_SECRET", "select $notatag ghp_SECRET"},
		"a U& that opens no literal is a name":                  {"on and off", "select u&x ghp_SECRET", "select u&x ghp_SECRET"},
	} {
		if got := redactedQuery(tc.in); got != tc.want {
			t.Errorf("%s (standard_conforming_strings %s): redactedQuery(%q) = %q, want %q", name, tc.setting, tc.in, got, tc.want)
		}
	}
}
