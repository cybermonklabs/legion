//go:build testhooks

package docs

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/heavybodies"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/holdmeasure"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const measuredPlanBytes = 283_000

var noticeSections = []holdmeasure.Starter{
	{Name: "read the notice", Contains: "select from_version, to_version, editors"},
	{Name: "read the two versions", Contains: "from artifact_versions v"},
	{Name: "write the event", Contains: "delete from document_edit_notices"},
	{Name: "commit", Contains: "=commit"},
}

func measuredWords(random *rand.Rand, count int) string {
	words := make([]string, count)
	for index := range words {
		words[index] = []string{"server", "lock", "issue", "writer", "waits", "for", "the", "commit", "of", "each", "step", "and", "reads", "its", "rows", "again", "before", "it", "stores", "a", "version"}[random.IntN(21)]
	}
	return strings.Join(words, " ")
}

func planOf(size int) string {
	random := rand.New(rand.NewPCG(1, 2))
	var plan strings.Builder
	for section := 1; plan.Len() < size; section++ {
		fmt.Fprintf(&plan, "## Section %d\n\n%s **%s** and `%s%d`.\n\n", section, measuredWords(random, 60), measuredWords(random, 2), "file_", section)
		for item := range 6 {
			fmt.Fprintf(&plan, "- Step %d.%d: %s, see [the code](https://example.com/%d/%d)\n", section, item, measuredWords(random, 18), section, item)
		}
		fmt.Fprintf(&plan, "\n| File | Change |\n| --- | --- |\n")
		for row := range 4 {
			fmt.Fprintf(&plan, "| `a%d_%d.go` | %s |\n", section, row, measuredWords(random, 8))
		}
		fmt.Fprintf(&plan, "\n```go\n")
		for line := range 10 {
			fmt.Fprintf(&plan, "value%d_%d := read(%d) // %s\n", section, line, random.IntN(1000), measuredWords(random, 4))
		}
		plan.WriteString("```\n\n")
	}
	if made := rendered(plan.String()); made != "" {
		return made
	}
	return plan.String()
}

func recordTable(rows int) string {
	random := rand.New(rand.NewPCG(5, 6))
	var body strings.Builder
	body.WriteString("# Plan\n\n| Row | What | Owner | State | Evidence | Next |\n| --- | --- | --- | --- | --- | --- |\n")
	for row := range rows {
		fmt.Fprintf(&body, "| %d | %s | `owner%d` | %s | ", row, measuredWords(random, 50), row, measuredWords(random, 8))
		for link := range 4 {
			fmt.Fprintf(&body, "[#%d](https://github.com/acme/widgets/pull/%d) %s ", link, row*10+link, measuredWords(random, 6))
		}
		fmt.Fprintf(&body, "| %s |\n", measuredWords(random, 20))
	}
	return canonical(body.String())
}

func canonical(markdown string) string {
	if len(markdown) > pmdoc.MaxDocumentBytes+pmdoc.MaxDocumentBytes/10 {
		return ""
	}
	return rendered(markdown)
}

func rendered(markdown string) string {
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return ""
	}
	stored, err := pmdoc.Render(pmdoc.StripAnchorMarks(tree))
	if err != nil {
		return ""
	}
	return stored
}

func storable(markdown string) bool {
	return markdown != "" && len(markdown) <= pmdoc.MaxDocumentBytes && !pmdoc.MeasureDocument(markdown).TooHeavy()
}

func fitted(shape func(n int) string) (string, int) {
	best, at := "", 0
	low, high := 1, 2
	began := time.Now()
	for time.Since(began) < time.Minute {
		made := canonical(shape(high))
		if !storable(made) {
			break
		}
		best, at, low, high = made, high, high, high*2
	}
	for high-low > max(1, low/25) && time.Since(began) < 2*time.Minute {
		middle := (low + high) / 2
		if made := canonical(shape(middle)); storable(made) {
			best, at, low = made, middle, middle
		} else {
			high = middle
		}
	}
	return best, at
}

type documentShape struct {
	name string
	body func(n int) string
}

func repeated(part string) func(n int) string {
	return func(n int) string { return strings.Repeat(part, n) + "\n" }
}

func numbered(format string) func(n int) string {
	return func(n int) string {
		var body strings.Builder
		for index := range n {
			fmt.Fprintf(&body, format, index)
		}
		return body.String() + "\n"
	}
}

func documentShapes() []documentShape {
	shapes := []documentShape{
		{"plan-like text", func(n int) string { return planOf(n * 1000) }},
		{"table like INFRA-4518's plan", recordTable},
		{"paragraphs of one word", numbered("w%d\n\n")},
		{"lines of one paragraph", numbered("w%d\n")},
		{"flat list", numbered("- x%d\n")},
		{"task list", numbered("- [ ] x%d\n")},
		{"list nested 40 deep", func(n int) string {
			var body strings.Builder
			for range n {
				for level := range 40 {
					body.WriteString(strings.Repeat("  ", level) + "- a\n")
				}
				body.WriteString("\n<!-- -->\n\n")
			}
			return body.String()
		}},
		{"quote nested 40 deep", func(n int) string { return strings.Repeat(strings.Repeat("> ", 40)+"a\n\n", n) }},
		{"table of 20 columns", func(n int) string {
			return "|" + strings.Repeat(" a |", 20) + "\n|" + strings.Repeat(" --- |", 20) + "\n" + strings.Repeat("|"+strings.Repeat(" b |", 20)+"\n", n)
		}},
		{"many small tables", repeated("| a |\n| --- |\n| b |\n\nx\n\n")},
		{"strong words", repeated("**a** b ")},
		{"marks inside marks", repeated("***a** `b`* ")},
		{"links", numbered("[a](https://example.com/%d) ")},
		{"reference links", func(n int) string {
			return numbered("[a%d] ")(n) + "\n" + numbered("[a%d]: https://example.com/\n")(n)
		}},
		{"brackets", func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) + "\n" }},
		{"open emphasis", repeated("*a _b ")},
		{"open strong", repeated("a**b")},
		{"asterisks run", func(n int) string { return strings.Repeat("*", n) + "a" + strings.Repeat("*", n) + "\n" }},
		{"backtick runs", func(n int) string {
			var body strings.Builder
			for length := 1; length <= n; length++ {
				body.WriteString(strings.Repeat("`", length) + "a ")
			}
			return body.String() + "\n"
		}},
		{"angle brackets", repeated("<a ")},
		{"autolinks", repeated("https://example.com/a ")},
		{"email-like words", repeated("a@b.c ")},
		{"open links", repeated("[a](b ")},
		{"escapes", repeated(`\*`)},
		{"entities", repeated("&amp;")},
		{"hard breaks", repeated("a\\\n")},
		{"images", repeated("![a](https://example.com/b.png) ")},
		{"comments of HTML", repeated("<!-- a -->\n\n")},
		{"code of short equal lines", func(n int) string { return "```\n" + strings.Repeat("a\n", n) + "```\n" }},
		{"code of short unlike lines", func(n int) string { return "```\n" + numbered("%x\n")(n) + "```\n" }},
		{"many code blocks", repeated("```\na\n```\n\n")},
		{"checks", func(n int) string {
			var body strings.Builder
			for index := range n {
				fmt.Fprintf(&body, ":::check{#c%d when=\"before_merge\"}\nThe server keeps rule %d.\n:::\n\n", index, index)
			}
			return body.String()
		}},
		{"callouts", repeated(":::callout{kind=\"note\"}\na\n:::\n\n")},
		{"headings", repeated("# a\n\n")},
		{"footnotes", func(n int) string {
			return numbered("[^a%d] ")(n) + "\n\n" + numbered("[^a%d]: x\n\n")(n)
		}},
	}
	for name, part := range map[string]string{
		"comments without an end": "a <!-- ", "instructions without an end": "a <?b ", "declarations without an end": "a <!B ",
		"CDATA without an end": "a <![CDATA[ ", "attributes without an end": `<a b="`, "link titles without an end": `[a](b "c `,
		"link targets without an end": "[a](<b ", "links without an end": "[a](", "delimiters of each kind": "*a **b ***c _d __e ~~f ",
		"closers without openers": "a* b** ", "delimiters inside words": "a*a**a_a", "addresses with underscores": "https://e.com/_a_ ",
		"parentheses after an address": "https://e.com/a(b", "dots": "a.", "at signs": "a@", "www words": "www.a_b ", "one long word": "x", "escaped pipes": `\|`,
	} {
		shapes = append(shapes, documentShape{name, repeated(part)})
	}
	for _, nested := range heavybodies.NestedDirectives() {
		shapes = append(shapes, documentShape{"nested: " + nested.ID, nested.Body})
	}
	shapes = append(shapes,
		documentShape{"code spans of 50 lengths", func(n int) string {
			var body strings.Builder
			for index := range n {
				body.WriteString(strings.Repeat("`", index%50+1) + "a ")
			}
			return body.String() + "\n"
		}},
		documentShape{"code inside 30 quotes", func(n int) string {
			quote := strings.Repeat("> ", 30)
			return quote + "```\n" + strings.Repeat(quote+"a\n", n) + quote + "```\n"
		}},
		documentShape{"code inside 30 items", func(n int) string {
			var body strings.Builder
			for level := range 30 {
				body.WriteString(strings.Repeat("  ", level) + "- a\n")
			}
			indent := strings.Repeat("  ", 30)
			return body.String() + "\n" + indent + "```\n" + strings.Repeat(indent+"a\n", n) + indent + "```\n"
		}},
		documentShape{"table of escaped pipes", func(n int) string { return "| a |\n| --- |\n| " + strings.Repeat(`\|`, n) + " |\n" }},
	)
	for _, heavy := range heavybodies.Shapes() {
		shapes = append(shapes, documentShape{"heavy: " + heavy.ID, func(n int) string { return heavy.Body(n * 64) }})
	}
	return shapes
}

func treeTime(t *testing.T, markdown string) time.Duration {
	t.Helper()
	best := time.Duration(0)
	for range 2 {
		began := time.Now()
		if _, err := (versions.Stored{Text: markdown}).Tree(); err != nil {
			t.Logf("MEASURE note | the stored text does not parse: %.120v", err)
		}
		if took := time.Since(began); best == 0 || took < best {
			best = took
		}
	}
	return best
}

func TestMeasureTheParseOfTheHeaviestDocuments(t *testing.T) {
	for _, shape := range documentShapes() {
		t.Logf("MEASURE begin | %s", shape.name)
		made, n := fitted(shape.body)
		if made == "" {
			t.Logf("MEASURE parse | %s | refused at each size", shape.name)
			continue
		}
		size := pmdoc.MeasureDocument(made)
		t.Logf("MEASURE parse | %s | n %d | bytes %d | elements %d | lines %d | one Tree() ms %s", shape.name, n, size.Bytes, size.Elements, strings.Count(made, "\n"), holdmeasure.Millis(treeTime(t, made)))
	}
}

func everyLine(markdown string) string {
	lines := strings.Split(markdown, "\n")
	for index, line := range lines {
		if at := strings.LastIndexAny(line, "abcdefghijklmnopqrstuvwxyz"); at >= 0 && !strings.Contains(line, "---") && !strings.HasPrefix(line, "```") {
			lines[index] = line[:at] + "z" + line[at:]
		}
	}
	return strings.Join(lines, "\n")
}

func eachSecondLine(markdown string) string {
	lines := strings.Split(markdown, "\n")
	changed := strings.Split(everyLine(markdown), "\n")
	for index := range lines {
		if index%2 == 1 {
			lines[index] = changed[index]
		}
	}
	return strings.Join(lines, "\n")
}

func smallEdit(markdown string) string {
	lines := strings.Split(markdown, "\n")
	changed := strings.Split(everyLine(markdown), "\n")
	for index := len(lines) / 2; index < len(lines); index++ {
		if changed[index] != lines[index] {
			lines[index] = changed[index]
			break
		}
	}
	return strings.Join(lines, "\n")
}

type linePair struct{ name, before, after string }

func joinedLines(lines []string) string { return strings.Join(lines, "\n") + "\n" }

func linePairs(width int) []linePair {
	random := rand.New(rand.NewPCG(3, 4))
	pad := func(word string) string { return strings.Repeat("p", max(0, width-len(word))) + word }
	var pairs []linePair
	each := func(count int) (before, after []string) {
		for index := range count {
			before = append(before, pad(fmt.Sprintf("line%d", index)))
			if index%2 == 0 {
				after = append(after, pad(fmt.Sprintf("line%d", index)))
			} else {
				after = append(after, pad(fmt.Sprintf("other%d", index)))
			}
		}
		return before, after
	}
	before, after := each(1000)
	pairs = append(pairs, linePair{"1,000 unlike lines, each second changed", joinedLines(before), joinedLines(after)})
	for _, copies := range []int{2, 5, 11} {
		var lines []string
		for index := range 1000 {
			lines = append(lines, pad(fmt.Sprintf("line%d", index%(1000/copies))))
		}
		lines = lines[:1000/copies*copies]
		shuffled := slices.Clone(lines)
		random.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		again := slices.Clone(lines)
		random.Shuffle(len(again), func(i, j int) { again[i], again[j] = again[j], again[i] })
		reversed := slices.Clone(lines)
		slices.Reverse(reversed)
		mixed := slices.Clone(shuffled)
		for index := range mixed {
			if index%2 == 1 {
				mixed[index] = pad(fmt.Sprintf("other%d", index))
			}
		}
		pairs = append(pairs,
			linePair{fmt.Sprintf("1,000 lines, %d copies of each, two shuffles", copies), joinedLines(shuffled), joinedLines(again)},
			linePair{fmt.Sprintf("1,000 lines, %d copies of each, in order and reversed", copies), joinedLines(lines), joinedLines(reversed)},
			linePair{fmt.Sprintf("1,000 lines, %d copies of each, each second changed", copies), joinedLines(shuffled), joinedLines(mixed)})
	}
	var ordered, inOrder, oneWord []string
	for index := range 1000 {
		ordered = append(ordered, pad(fmt.Sprintf("line%d", index/2%50)))
		inOrder = append(inOrder, ordered[index])
		oneWord = append(oneWord, ordered[index])
		if index%2 == 1 {
			ordered[index], inOrder[index] = pad(fmt.Sprintf("old%d", index)), pad(fmt.Sprintf("new%d", index))
			oneWord[index] = pad(fmt.Sprintf("line%d", (index/2+25)%50))
		}
	}
	pairs = append(pairs,
		linePair{"1,000 lines in order, 10 copies of each second line, the others changed", joinedLines(ordered), joinedLines(inOrder)},
		linePair{"1,000 lines in order, 10 copies of each second line, the others an earlier word", joinedLines(oneWord), joinedLines(inOrder)},
		linePair{"1,000 lines in order, the others an earlier word, the other way", joinedLines(inOrder), joinedLines(oneWord)})
	var ones, twos []string
	for index := range 199 {
		ones = append(ones, pad([]string{"a", "b"}[index%2]))
		twos = append(twos, pad([]string{"b", "a", "c"}[index%3]))
	}
	pairs = append(pairs, linePair{"199 lines of two words against three", joinedLines(ones), joinedLines(twos)})
	return pairs
}

func codeOf(lines string) string { return "```\n" + lines + "```\n" }

func longPairs() []linePair {
	numbers := func(count int, word func(index int) string) string {
		var body strings.Builder
		for index := range count {
			body.WriteString(word(index) + "\n")
		}
		return body.String()
	}
	const unlike = 120_000
	return []linePair{
		{"500,000 equal lines of one letter, all changed", codeOf(strings.Repeat("a\n", 500_000)), codeOf(strings.Repeat("b\n", 500_000))},
		{"120,000 unlike short lines, each second changed", codeOf(numbers(unlike, func(i int) string { return fmt.Sprintf("%x", i) })),
			codeOf(numbers(unlike, func(i int) string {
				if i%2 == 0 {
					return fmt.Sprintf("%x", i)
				}
				return fmt.Sprintf("x%x", i)
			}))},
		{"120,000 unlike short lines, reversed", codeOf(numbers(unlike, func(i int) string { return fmt.Sprintf("%x", i) })),
			codeOf(numbers(unlike, func(i int) string { return fmt.Sprintf("%x", unlike-1-i) }))},
		{"250,000 lines, equal lines between unlike ones", codeOf(numbers(120_000, func(i int) string { return fmt.Sprintf("%x\na", i) })),
			codeOf(numbers(120_000, func(i int) string { return fmt.Sprintf("a\n%x", i) }))},
	}
}

func diffTime(before, after string) time.Duration {
	began := time.Now()
	text.UnifiedDiffCut(before, after, editNoticeDiffBytes)
	return time.Since(began)
}

func TestMeasureTheWorstDiffs(t *testing.T) {
	for _, width := range []int{10, 1000} {
		for _, pair := range linePairs(width) {
			t.Logf("MEASURE diff | %s, %d B a line | bytes %d | ms %s", pair.name, width, len(pair.before), holdmeasure.Millis(diffTime(pair.before, pair.after)))
		}
	}
	for _, pair := range longPairs() {
		t.Logf("MEASURE diff | %s | bytes %d, %d | lines %d | ms %s", pair.name, len(pair.before), len(pair.after), strings.Count(pair.before, "\n"), holdmeasure.Millis(diffTime(pair.before, pair.after)))
	}
}

type noticeRig struct {
	service  *Service
	database *store.Store
	tracer   *holdmeasure.Tracer
	issue    int
}

func newNoticeRig(t *testing.T) *noticeRig {
	t.Helper()
	database := storetest.Open(t)
	tracer := &holdmeasure.Tracer{}
	return &noticeRig{service: newTestServiceOn(t, storetest.TracedStore(t, database, tracer)), database: database, tracer: tracer, issue: 100}
}

func (r *noticeRig) store(t *testing.T, document string, number int, markdown string) {
	t.Helper()
	holdmeasure.Seed(t, r.database.Pool, `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[{"kind":"user","id":"alice"}]')`, document, number, markdown)
}

func (r *noticeRig) measure(t *testing.T, label, document string, from, to int, list bool) time.Duration {
	t.Helper()
	var slowest holdmeasure.Hold
	for round := range 3 {
		holdmeasure.Seed(t, r.database.Pool, `insert into document_edit_notices (artifact_id, from_version, to_version, editors, last_editor, due_at)
			values ($1, $2, $3, '["alice"]', '{"kind":"user","id":"alice"}', now() - interval '1 second')`, document, from, to)
		r.tracer.Reset()
		sent, err := r.service.sendEditNotice(context.Background(), document)
		holds := r.tracer.Holds()
		if err != nil || len(holds) != 1 {
			t.Errorf("MEASURE failed | %s | sent %t, %d owner locks, %v", label, sent, len(holds), err)
			if len(holds) == 1 {
				holds[0].Report(t, "edit-notices, "+label, noticeSections)
			}
			holdmeasure.Seed(t, r.database.Pool, `delete from document_edit_notices where artifact_id = $1`, document)
			return 0
		}
		t.Logf("MEASURE notice | %s | round %d | ms %s | trips %d | sent %t", label, round+1, holdmeasure.Millis(holds[0].Held()), holds[0].Trips(), sent)
		if holds[0].Held() > slowest.Held() {
			slowest = holds[0]
		}
	}
	slowest.Report(t, "edit-notices, "+label, noticeSections)
	if list {
		slowest.List(t, "edit-notices", 20)
	}
	return slowest.Held()
}

func (r *noticeRig) pair(t *testing.T, label, before, after string, list bool) time.Duration {
	t.Helper()
	r.issue++
	document := createIssueDocument(t, r.database, r.issue, "First.")
	r.store(t, document, 2, before)
	r.store(t, document, 3, after)
	size := pmdoc.MeasureDocument(after)
	t.Logf("MEASURE input | %s | bytes %d, %d | elements %d | lines %d | storable %t | Tree() ms %s, %s | diff ms %s", label, len(before), len(after), size.Elements, strings.Count(after, "\n"),
		storable(before) && storable(after), holdmeasure.Millis(treeTime(t, before)), holdmeasure.Millis(treeTime(t, after)), holdmeasure.Millis(diffTime(before, after)))
	return r.measure(t, label, document, 2, 3, list)
}

func TestMeasureEditNotices(t *testing.T) {
	r := newNoticeRig(t)
	for _, size := range []struct {
		name  string
		bytes int
	}{{"283 kB", measuredPlanBytes}, {"1 MiB", pmdoc.MaxDocumentBytes - 8_000}, {"2.83 MB", 10 * measuredPlanBytes}} {
		plan := planOf(size.bytes)
		if size.name == "1 MiB" {
			plan, _ = fitted(func(n int) string { return planOf(n * 4000) })
		}
		r.pair(t, "plan of "+size.name+", small edit", plan, smallEdit(plan), size.name == "283 kB")
		r.pair(t, "plan of "+size.name+", each line edited", plan, everyLine(plan), false)
		r.pair(t, "plan of "+size.name+", each second line edited", plan, eachSecondLine(plan), false)
	}
	table, _ := fitted(recordTable)
	r.pair(t, "table of 1 MiB like INFRA-4518's plan, small edit", table, smallEdit(table), false)
	r.pair(t, "table of 1 MiB like INFRA-4518's plan, each line edited", table, everyLine(table), false)
	for _, width := range []int{280, 1000} {
		worst := linePair{}
		var longest time.Duration
		for _, pair := range linePairs(width) {
			if took := diffTime(pair.before, pair.after); took > longest {
				worst, longest = pair, took
			}
		}
		r.pair(t, fmt.Sprintf("worst diff found at or below 1,000 lines of %d B: %s", width, worst.name), worst.before, worst.after, false)
	}
	for _, pair := range longPairs() {
		r.pair(t, "above 1,000 lines: "+pair.name, pair.before, pair.after, false)
	}
}

func TestMeasureEditNoticesOfTheHeaviestDocuments(t *testing.T) {
	type heavy struct {
		name, text string
		took       time.Duration
	}
	var found []heavy
	for _, shape := range documentShapes() {
		if made, _ := fitted(shape.body); made != "" {
			found = append(found, heavy{shape.name, made, treeTime(t, made)})
		}
	}
	slices.SortFunc(found, func(a, b heavy) int { return int(b.took - a.took) })
	r := newNoticeRig(t)
	for _, shape := range found[:min(6, len(found))] {
		after := everyLine(shape.text)
		if len(after) > pmdoc.MaxDocumentBytes {
			after = smallEdit(shape.text)
		}
		r.pair(t, "heaviest to parse: "+shape.name, shape.text, after, false)
	}
}

type deltaOp any

func deltaOf(base, next []string) []byte {
	var ops []deltaOp
	offset, insert := 0, ""
	from, length := 0, 0
	flush := func() {
		if length > 0 {
			ops = append(ops, [2]int{from, length})
			length = 0
		}
	}
	for index := range base {
		if base[index] == next[index] {
			if insert != "" {
				ops = append(ops, insert)
				insert = ""
			}
			if length == 0 {
				from = offset
			}
			length += len(base[index])
		} else {
			flush()
			insert += next[index]
		}
		offset += len(base[index])
	}
	flush()
	if insert != "" {
		ops = append(ops, insert)
	}
	encoded, err := json.Marshal(ops)
	if err != nil {
		panic(err)
	}
	return encoded
}

func (r *noticeRig) packed(t *testing.T, label string, lineBytes int) {
	t.Helper()
	const chain = 15
	count := (pmdoc.MaxDocumentBytes - 20_000) / (lineBytes + 1)
	version := func(number int) []string {
		lines := make([]string, count)
		for index := range lines {
			word := fmt.Sprintf("%x", index)
			if index%2 == number%2 {
				word += "-" + string(rune('a'+number))
			}
			lines[index] = word + strings.Repeat("q", max(0, lineBytes-len(word))) + "\n"
		}
		lines[0], lines[count-1] = "```\n", "```\n"
		return lines
	}
	r.issue++
	document := createIssueDocument(t, r.database, r.issue, "First.")
	newest := 2 + chain
	for number := newest; number >= 2; number-- {
		r.store(t, document, number, strings.Join(version(number), ""))
	}
	ops := 0
	for number := newest - 1; number >= 2; number-- {
		whole := strings.Join(version(number), "")
		delta := deltaOf(version(number+1), version(number))
		ops = strings.Count(string(delta), "[") - 1
		sum := sha256.Sum256([]byte(whole))
		holdmeasure.Seed(t, r.database.Pool, versions.DemoteStatement+` `, r.versionID(t, document, number), number+1, string(delta), sum[:], len(whole))
	}
	if lineBytes >= 25 {
		began := time.Now()
		encoded := versions.Encode(strings.Join(version(3), ""), strings.Join(version(2), ""))
		t.Logf("MEASURE encoder | packed, %s | the server's own encoder made one of these deltas in ms %s | the same copies %t", label, holdmeasure.Millis(time.Since(began)),
			strings.Count(string(encoded), "[")-1 == strings.Count(string(deltaOf(version(3), version(2))), "[")-1)
	}
	t.Logf("MEASURE input | packed, %s | bytes %d | lines %d | steps %d | copies in each delta %d | diff ms %s", label, len(strings.Join(version(2), "")), count, chain, ops,
		holdmeasure.Millis(diffTime(strings.Join(version(2), ""), strings.Join(version(3), ""))))
	r.measure(t, "packed, "+label+", from 15 steps deep to the newest", document, 2, newest, false)
	r.measure(t, "packed, "+label+", from 15 steps deep to 14 steps deep", document, 2, 3, false)
}

func (r *noticeRig) versionID(t *testing.T, document string, number int) string {
	t.Helper()
	var id string
	if err := r.database.Pool.QueryRow(context.Background(), `select id::text from artifact_versions where artifact_id = $1 and number = $2`, document, number).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestMeasureEditNoticesOfPackedVersions(t *testing.T) {
	r := newNoticeRig(t)
	for _, bytes := range []int{700, 250, 65, 25, 10} {
		r.packed(t, fmt.Sprintf("each second line of %d B changed in each version", bytes), bytes)
	}
}
