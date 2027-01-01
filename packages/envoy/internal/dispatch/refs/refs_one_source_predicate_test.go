package refs

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text/mentions"
)

// oldOneSourceCodeMarker is the code marker the seed read before it was narrowed: a backtick, a
// tab, `~~~` or four spaces in a row, anywhere in the text, with no bare candidate asked for.
const oldOneSourceCodeMarker = "'[`\\t]|~~~| {4}'"

// oldOneSourceJSONCodeMarker is the JSON code marker before OneSourceJSONCodeMarker read an escape
// in a footnote label: the negative control of the predicates over an ask's options and answer.
const oldOneSourceJSONCodeMarker = "'`|(\"|\\\\n)\\ufeff?([ >*+.)0-9-]|\\\\t|\\[\\^[^]\"]*\\]:)*( {4}|\\\\t|~~~)'"

// everyCandidateResolver resolves every bare candidate a text writes: each key names an issue,
// each `#id` a question block of the text's document. So a text's scan holds every reference
// any resolver could make of it, which is the most the code rule can move.
type everyCandidateResolver struct{ ids map[string]text.Ref }

func (r everyCandidateResolver) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = true
	}
	return found, nil
}

func (r everyCandidateResolver) Questions() (mentions.Questions, error) {
	return mentions.NewQuestions(r.ids), nil
}

func (r everyCandidateResolver) Items([]mentions.Prefix) (map[int]string, error) { return nil, nil }

// hashIDs is every run a `#` may name in a text, and the same without the trailing `_` and `-` a
// question reference drops, each as a question block.
var hashIDs = regexp.MustCompile(`#([A-Za-z0-9_-]+)`)

// codeRuleMoves reports whether the code rule moves an edge of body: whether its scan, with every
// candidate resolved, holds a reference written bare in a code context, the one kind text.Indexed
// drops that the release before indexed.
func codeRuleMoves(t *testing.T, body string) bool {
	t.Helper()
	ids := map[string]text.Ref{}
	for _, match := range hashIDs.FindAllStringSubmatch(body, -1) {
		for _, id := range []string{match[1], strings.TrimRight(match[1], "_-")} {
			if id != "" {
				ids[id] = text.Ref{Kind: "ask", IssueKey: "CORE-1", ID: "00000000-0000-4000-8000-0000000000" + fmt.Sprintf("%02d", len(ids)%100)}
			}
		}
	}
	located, err := mentions.Mentions(body, testOrigins, everyCandidateResolver{ids: ids})
	if err != nil {
		t.Fatalf("scan %q: %v", body, err)
	}
	return len(text.Indexed(located)) != len(located)
}

// containerPrefixes is each container a line can stand in, as the first line of a block in it
// carries it and as each line after that does.
var containerPrefixes = []struct{ first, rest string }{
	{"", ""}, {"> ", "> "}, {">", ">"}, {"> > ", "> > "}, {">\t", ">\t"},
	{"- ", "  "}, {"* ", "  "}, {"+ ", "  "}, {"1. ", "   "}, {"10) ", "    "}, {"1.\t", "\t"},
	{`[^a"b]: `, "    "}, {`[^a""b]: `, "    "}, {`[^a\b]: `, "    "},
	{`[^a\"b]: `, "    "}, {`[^a\\\"b]: `, "    "}, {"[^a\b\"b]: ", "    "}, {"[^a\f\"b]: ", "    "},
	{`[^a\]b]: `, "    "}, {`[^a\]]:`, "    "},
	{"  - ", "    "}, {"[^n]: ", "    "}, {"> - ", ">   "}, {"- > ", "  > "},
}

// codeTemplates is each way a text writes %s in a code context, and a few that look like one and
// are not: a line indented under a paragraph's line (a lazy continuation), four spaces mid-line,
// and prose.
var codeTemplates = [][]string{
	{"Run `%s` now."}, {"Run ``%s`` now."}, {"`", "%s", "`"},
	{"```", "%s", "```"}, {"```go", "x := %s", "```"}, {"~~~", "%s", "~~~"}, {"~~~~ sh", "%s", "~~~~"},
	{"Prose.", "", "    %s"}, {"Prose.", "", "\t%s"}, {"Prose.", "", "  \t%s"}, {"Prose.", "", "        %s"},
	{"# Title", "    %s"}, {"***", "    %s"},
	{"    %s"}, {"\t%s"}, {"     %s"}, {"~~~", "%s"}, {"```", "%s"},
	{":::note{#n}", "    %s", ":::"}, {"<b>", "", "    %s"}, {"<div>", "```", "%s", "", "    %s"}, {"| a |", "| - |", "- 2. ~~~", "     %s"},
	{"Prose", "    %s"}, {"Prose with    %s"}, {"%s in prose"},
}

// tokens is each candidate shape and a few that look like one: an address, which the code rule
// keeps, and a key with a path after it, which is no key.
var tokens = []string{
	"CORE-1", "#q1", "AB-12", "Z9-3", "#t-draw", "(CORE-2)", "*CORE-3*", "_#q2_",
	"dispatch://CORE-1", "CORE-1/x", "UTF-8", "word",
}

// predicateCorpus is every container, template and token combined, each also behind a byte order
// mark, and fuzzed texts of markdown fragments from a fixed seed.
func predicateCorpus() []string {
	var corpus []string
	for _, container := range containerPrefixes {
		for _, template := range codeTemplates {
			for _, token := range tokens {
				lines := make([]string, len(template))
				for index, line := range template {
					prefix := container.rest
					if index == 0 {
						prefix = container.first
					}
					if line == "" {
						prefix = strings.TrimRight(prefix, " \t")
					}
					lines[index] = prefix + strings.ReplaceAll(line, "%s", token)
				}
				body := strings.Join(lines, "\n") + "\n"
				corpus = append(corpus, body, text.ByteOrderMark+body)
			}
		}
	}
	fragments := []string{
		"\n", "\n\n", "\r\n", " ", "  ", "    ", "\t", "> ", ">", "- ", "* ", "1. ", "[^a]: ",
		"`", "``", "```", "~~~", "#", "# ", "CORE-1", "#q1", "AB-9", "word", "x", "(", "*", "_", "|",
		"dispatch://CORE-2", "&#32;",
		`[^a"b]: `, `[^a""b]: `, `[^a\b]: `, `[^a\"b]: `, `[^a\\\"b]: `,
		"[^a\b\"b]: ", "[^a\f\"b]: ", `[^a\]b]: `, "\n:::note{#n}\n", "\n:::\n", "\n<b>\n", "\n<div>\n", "| a |\n| - |\n",
	}
	random := rand.New(rand.NewPCG(7366, 2))
	for range 4000 {
		var body strings.Builder
		if random.IntN(20) == 0 {
			body.WriteString(text.ByteOrderMark)
		}
		for range 3 + random.IntN(22) {
			body.WriteString(fragments[random.IntN(len(fragments))])
		}
		corpus = append(corpus, body.String())
	}
	return corpus
}

func TestTheSeedsPredicatesHoldEveryTextWhoseEdgesTheCodeRuleMoves(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	corpus := predicateCorpus()
	moved := make([]bool, len(corpus))
	movedCount := 0
	for index, body := range corpus {
		if moved[index] = codeRuleMoves(t, body); moved[index] {
			movedCount++
		}
	}
	if movedCount < 1000 {
		t.Fatalf("the code rule moves the edges of %d of %d texts, too few to show the predicates hold them", movedCount, len(corpus))
	}
	previousAskOwed := "block_id is not null or ((question ~ " + OneSourceCodeMarker + " or " +
		oneSourceAskJSON + " ~ " + oldOneSourceJSONCodeMarker + ") and (question || " + oneSourceAskJSON +
		") ~ " + OneSourceJSONBareToken + ")"
	optionAsk := `(select ` + OneSourceAskOwed + ` from (
		select null::text as block_id, 'Which way?'::text as question,
		       jsonb_build_array(jsonb_build_object('label', b)) as options, null::jsonb as answer
	) standalone)`
	answerAsk := `(select ` + OneSourceAskOwed + ` from (
		select null::text as block_id, 'Which way?'::text as question, '[]'::jsonb as options,
		       jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', b, 'at', '2026-12-26T00:00:00Z') as answer
	) standalone)`
	previousOptionAsk := `(select ` + previousAskOwed + ` from (
		select null::text as block_id, 'Which way?'::text as question,
		       jsonb_build_array(jsonb_build_object('label', b)) as options, null::jsonb as answer
	) standalone)`
	previousAnswerAsk := `(select ` + previousAskOwed + ` from (
		select null::text as block_id, 'Which way?'::text as question, '[]'::jsonb as options,
		       jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', b, 'at', '2026-12-26T00:00:00Z') as answer
	) standalone)`
	rows, err := database.Pool.Query(ctx, `
		select `+OneSourceCodeOwed("b")+`,
		       b ~ `+oldOneSourceCodeMarker+`,
		       b ~ '`+"`"+`',
		       `+optionAsk+`, `+answerAsk+`, `+previousOptionAsk+`, `+previousAnswerAsk+`
		from unnest($1::text[]) with ordinality as corpus (b, n)
		order by n
	`, corpus)
	if err != nil {
		t.Fatalf("read the predicates of the corpus: %v", err)
	}
	type held struct{ owed, old, backtick, option, answer, prevOption, prevAnswer bool }
	var helds []held
	for rows.Next() {
		var h held
		if err := rows.Scan(&h.owed, &h.old, &h.backtick, &h.option, &h.answer, &h.prevOption, &h.prevAnswer); err != nil {
			t.Fatalf("scan a predicate: %v", err)
		}
		helds = append(helds, h)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(helds) != len(corpus) {
		t.Fatalf("read %d predicates of %d texts: %v", len(helds), len(corpus), err)
	}

	var misses, optionMisses, answerMisses, prevOptionMisses, prevAnswerMisses, backtickMisses []string
	owed, old := 0, 0
	for index, h := range helds {
		if h.owed {
			owed++
			if !h.old {
				t.Errorf("the narrowed predicate owes %q, which the old one did not", corpus[index])
			}
		}
		if h.old {
			old++
		}
		if !moved[index] {
			continue
		}
		if !h.owed {
			misses = append(misses, fmt.Sprintf("%q", corpus[index]))
		}
		if !h.option {
			optionMisses = append(optionMisses, fmt.Sprintf("%q", corpus[index]))
		}
		if !h.answer {
			answerMisses = append(answerMisses, fmt.Sprintf("%q", corpus[index]))
		}
		if !h.prevOption {
			prevOptionMisses = append(prevOptionMisses, fmt.Sprintf("%q", corpus[index]))
		}
		if !h.prevAnswer {
			prevAnswerMisses = append(prevAnswerMisses, fmt.Sprintf("%q", corpus[index]))
		}
		if !h.backtick {
			backtickMisses = append(backtickMisses, fmt.Sprintf("%q", corpus[index]))
		}
	}
	t.Logf("%d texts: the code rule moves the edges of %d; the narrowed predicate owes %d, the old one %d, a backtick alone misses %d",
		len(corpus), movedCount, owed, old, len(backtickMisses))
	if len(misses) > 0 {
		t.Fatalf("the narrowed predicate misses %d texts whose edges the code rule moves, among them %s", len(misses), strings.Join(misses[:min(5, len(misses))], ", "))
	}
	if len(optionMisses) > 0 {
		t.Errorf("the narrowed JSON predicate misses %d standalone option labels whose edges the code rule moves, among them %s", len(optionMisses), strings.Join(optionMisses[:min(5, len(optionMisses))], ", "))
	}
	if len(answerMisses) > 0 {
		t.Errorf("the narrowed JSON predicate misses %d standalone free-text answers whose edges the code rule moves, among them %s", len(answerMisses), strings.Join(answerMisses[:min(5, len(answerMisses))], ", "))
	}
	if owed >= old {
		t.Fatalf("the narrowed predicate owes %d texts and the old one %d, want fewer", owed, old)
	}
	if len(backtickMisses) == 0 {
		t.Fatal("a backtick alone misses no text whose edges the code rule moves: the check cannot fail")
	}
	if len(prevOptionMisses) == 0 || len(prevAnswerMisses) == 0 {
		t.Fatalf("the superseded JSON predicate missed %d option labels and %d free-text answers, want misses in both as negative control", len(prevOptionMisses), len(prevAnswerMisses))
	}
}

// The seed's parse (OneSourceCodeRuleMoves) owes a text exactly where the code rule moves an edge
// of it: over the same corpus it agrees with the test's own reading (codeRuleMoves, every
// candidate resolved from a map of its own) on every text, and it owes none of four texts the
// pre-filter holds for whose code holds no bare candidate: a key in prose beside a code span, an
// address in a code span, a key after a fence, a key glued to a word. The seed's own control, a
// planted text the pre-filter holds for that the seed does not owe, is
// TestTheBatchedSeedOwesWhatTheOneStatementSeedOwed's.
func TestTheSeedsParseOwesExactlyTheTextsWhoseEdgesTheCodeRuleMoves(t *testing.T) {
	t.Parallel()
	corpus := predicateCorpus()
	agree, moved := 0, 0
	for _, body := range corpus {
		want := codeRuleMoves(t, body)
		got, err := OneSourceCodeRuleMoves(body, testOrigins)
		if err != nil {
			t.Fatalf("parse %q: %v", body, err)
		}
		if got != want {
			t.Fatalf("the seed's parse owes %q = %t, want %t: the code rule moves an edge of it = %t", body, got, want, want)
		}
		agree++
		if want {
			moved++
		}
	}
	t.Logf("%d texts: the seed's parse agrees on each, and owes the %d whose edges the code rule moves", agree, moved)
	for _, body := range []string{
		"Run `ls` first. Blocked on CORE-1.\n",
		"Run `dispatch://CORE-1` now.\n",
		"```\nmake test\n```\nThen CORE-2.\n",
		"Run `xCORE-1` now.\n",
		"[^a\"b]:    CORE-1\n",
		"[^a\"b]: ~~~ dispatch://CORE-1\n",
	} {
		if moved, err := OneSourceCodeRuleMoves(body, testOrigins); err != nil || moved {
			t.Fatalf("the seed's parse owes %q (%v), whose code holds no bare candidate", body, err)
		}
	}
}
