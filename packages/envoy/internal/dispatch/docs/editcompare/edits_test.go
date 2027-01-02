//go:build testhooks

// Package editcompare answers agents' edits two times and judges whether the two answers are one.
//
// A line of testdata/answers.jsonl, and of the files below, is one edit: its document as JSON, its
// changes, its guard, and the answer to it. An edit that decides on a suggestion has a decision in place
// of changes, and `asked` is what the server asks the editor's code for it. The last block of the document stands `times` times, and
// `many` stands for each @MANY@ of the changes. `refused` is the refusal as the editor's code gives it.
// Where EDITS_RECORD is 1, TestTheRecordedEdits writes that file again, and takes a line that gives
// `markdown` in place of a document.
// `asText` names the changes whose new words the editor's code takes as text of their paragraph where
// the server's rules in Go open a block with them: words on one line for a part of a paragraph, a
// heading or a cell. The answer is then Go's answer to the same words with a backslash before their sign.
//
// TestEachEditGetsOneAnswer answers each edit by the server's rules in Go and by the editor's code, and
// leaves out the operations that testdata/ruled.json does not name, since the editor's code has no rule
// for them yet. It reads EDITS_COUNT and EDITS_SEED; EDITS_KINDS, a list of operations and of shapes
// such as insert:block; EDITS_WRITE, a file for its edits and their answers; EDITS_AGAINST, such a file,
// whose edits it then answers again in place of new ones; and EDITS_WITH, which says who answers as the
// second side: bun, v8, or go for every operation.
package editcompare

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/editgen"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type edit struct {
	Name     string                 `json:"name,omitempty"`
	Markdown string                 `json:"markdown,omitempty"`
	Document json.RawMessage        `json:"document,omitempty"`
	Times    int                    `json:"times,omitempty"`
	Ops      []model.EditOp         `json:"ops,omitempty"`
	Decision *editgen.Decision      `json:"decision,omitempty"`
	Asked    json.RawMessage        `json:"asked,omitempty"`
	AsText   []int                  `json:"asText,omitempty"`
	Many     many                   `json:"many,omitzero"`
	Guard    guard                  `json:"guard,omitzero"`
	Shapes   []string               `json:"shapes,omitempty"`
	Answer   docs.EditAnswerForTest `json:"answer,omitzero"`
	Refused  *refusedJSON           `json:"refused,omitempty"`
}

type many struct {
	Text  string `json:"text"`
	Times int    `json:"times"`
}

type guard struct {
	Document    string                        `json:"document,omitempty"`
	Blocks      []model.EditBlockPrecondition `json:"blocks,omitempty"`
	DeleteCount *int64                        `json:"deleteCount,omitempty"`
	Removal     model.RemovalRule             `json:"removal,omitempty"`
}

func unguarded() guard { return guard{DeleteCount: new(int64)} }

func (e edit) tree() (*pmdoc.Node, error) {
	tree, err := pmdoc.NodeFromJSONForTest(e.Document)
	if err != nil {
		return nil, err
	}
	if e.Times > 0 && len(tree.Children) == 0 {
		return nil, fmt.Errorf("the edit %q repeats a block of an empty document", e.Name)
	}
	for count := 2; count <= e.Times; count++ {
		again := tree.Children[len(tree.Children)-1].Clone()
		again.SetID(fmt.Sprintf("again%d", count))
		tree.Children = append(tree.Children, again)
	}
	return tree, nil
}

func (e edit) changes() []model.EditOp {
	if e.Decision != nil {
		return []model.EditOp{{Op: e.Decision.Op, With: e.Decision.With}}
	}
	if e.Many.Times == 0 {
		return e.Ops
	}
	full := strings.NewReplacer("@MANY@", strings.Repeat(e.Many.Text, e.Many.Times))
	return mapped(e.Ops, func(op model.EditOp) model.EditOp {
		op.Markdown, op.With = full.Replace(op.Markdown), full.Replace(op.With)
		return op
	})
}

func (e edit) answeredBy(ctx context.Context, codec doctext.Codec) (answer docs.EditAnswerForTest, err error) {
	defer func() {
		if crashed := recover(); crashed != nil {
			err = fmt.Errorf("the edit crashed: %v", crashed)
		}
	}()
	tree, err := e.tree()
	if err != nil {
		return docs.EditAnswerForTest{}, err
	}
	if decided := e.Decision; decided != nil {
		return docs.AnswerSuggestionForTest(ctx, codec, tree, decided.Mark, decided.With, decided.Op == "accept")
	}
	return docs.AnswerEditForTest(ctx, codec, tree, e.changes(), model.EditPrecondition(e.Guard))
}

func (e edit) asksFor(ctx context.Context) (json.RawMessage, error) {
	var sent struct {
		Changes json.RawMessage `json:"changes"`
	}
	if e.Decision == nil {
		return nil, nil
	}
	var broken error
	_, err := e.answeredBy(ctx, writtenEditor{Codec: doctext.Go(), answer: func(request []byte) string {
		broken = json.Unmarshal(request, &sent)
		return "{}"
	}})
	if errors.Is(err, doctext.ErrNoAnswer) {
		err = nil
	}
	return sent.Changes, errors.Join(err, broken)
}

var blockSign = regexp.MustCompile("^([ \t]*(?:[0-9]{1,9})?)([!-/:-@\\[-`{-~])")

func (e edit) answeredInGo(ctx context.Context) (docs.EditAnswerForTest, error) {
	sent := map[string]string{}
	asText := func(words string) string {
		text := blockSign.ReplaceAllString(words, `${1}\${2}`)
		sent[quotedInJSON(text)] = quotedInJSON(words)
		return text
	}
	if decided := e.Decision; decided != nil && len(e.AsText) > 0 {
		e.Decision = &editgen.Decision{Op: decided.Op, Mark: decided.Mark, With: asText(decided.With)}
	} else {
		e.Ops = slices.Clone(e.Ops)
		for _, index := range e.AsText {
			e.Ops[index].With = asText(e.Ops[index].With)
		}
	}
	answer, err := e.answeredBy(ctx, doctext.Go())
	for text, words := range sent {
		answer.Refusal = strings.ReplaceAll(answer.Refusal, text, words)
	}
	return answer, err
}

func quotedInJSON(words string) string {
	encoded, err := json.Marshal(fmt.Sprintf("%q", words))
	if err != nil {
		return words
	}
	return string(encoded[1 : len(encoded)-1])
}

func (e edit) opensBlocks() []int {
	var opens []int
	for index, op := range e.changes() {
		if op.Op != "replace" && op.Op != "accept" || strings.ContainsAny(op.With, "\r\n") || !blockSign.MatchString(op.With) {
			continue
		}
		if tree, err := pmdoc.Parse(op.With); err != nil || len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" {
			opens = append(opens, index)
		}
	}
	return opens
}

func (e edit) line() string {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(e); err != nil {
		return "no JSON: " + err.Error()
	}
	return out.String()
}

func documentOf(blocks []json.RawMessage) (*pmdoc.Node, error) {
	tree := &pmdoc.Node{Type: "doc"}
	for _, encoded := range blocks {
		block, err := pmdoc.NodeFromJSONForTest(encoded)
		if err != nil {
			return nil, err
		}
		tree.Children = append(tree.Children, block)
	}
	return tree, nil
}

func readEdits(t *testing.T, path string) []edit {
	t.Helper()
	encoded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var edits []edit
	for lines := json.NewDecoder(bytes.NewReader(encoded)); ; {
		var next edit
		if err := lines.Decode(&next); errors.Is(err, io.EOF) {
			return edits
		} else if err != nil {
			t.Fatalf("edit %d of %s: %v", len(edits)+1, path, err)
		}
		edits = append(edits, next)
	}
}

const recordedEdits = "testdata/answers.jsonl"

var operations = []string{"replace", "insert", "delete", "move", "retype", "delete_row", "delete_column", "accept", "reject"}

func isDecision(shape string) bool {
	return slices.Contains([]string{"accept", "reject"}, operationOf(shape))
}

func TestTheRecordedEdits(t *testing.T) {
	t.Parallel()
	recorded := readEdits(t, recordedEdits)
	if os.Getenv("EDITS_RECORD") == "1" {
		record(t, recorded)
		return
	}
	accepted := map[string]bool{}
	for _, asked := range recorded {
		if asked.Answer.Refusal == "" {
			accepted[asked.changes()[0].Op] = true
		}
		t.Run(asked.Name, func(t *testing.T) {
			t.Parallel()
			answer, err := asked.answeredInGo(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if differs := judge(asked, side{asked.Answer, goCopy{}}, side{answer, goCopy{}}); differs.kind != sameAnswer {
				t.Errorf("the answer differs from the recorded one in %s: %s", differs.kind, differs.detail)
			}
		})
	}
	for _, operation := range operations {
		if !accepted[operation] {
			t.Errorf("no recorded edit starts with a %s and is accepted", operation)
		}
	}
}

func record(t *testing.T, edits []edit) {
	t.Helper()
	var out bytes.Buffer
	for _, asked := range edits {
		if len(asked.Document) == 0 {
			minted := 0
			tree, err := pmdoc.ParseWithBlockIDs(asked.Markdown, func() string {
				minted++
				return fmt.Sprintf("b%d", minted)
			})
			if err != nil {
				t.Fatalf("the document of %q: %v", asked.Name, err)
			}
			if asked.Document, err = pmdoc.NodeJSONForTest(tree); err != nil {
				t.Fatal(err)
			}
			asked.Markdown = ""
		}
		answer, err := asked.answeredInGo(t.Context())
		if err != nil {
			t.Fatalf("the edit %q: %v", asked.Name, err)
		}
		asked.Answer = answer
		if asked.Asked, err = asked.asksFor(t.Context()); err != nil {
			t.Fatalf("what the server asks for %q: %v", asked.Name, err)
		}
		if asked.Refused, err = refusedOf(asked, answer.Refusal); err != nil {
			t.Fatalf("the refusal of %q: %v", asked.Name, err)
		}
		out.WriteString(asked.line())
	}
	if err := os.WriteFile(recordedEdits, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

type run struct {
	count                int
	seed                 uint64
	kinds                []string
	write, against, with string
}

func runOfEnvironment(t *testing.T) run {
	t.Helper()
	asked := run{count: 800, seed: 1, write: os.Getenv("EDITS_WRITE"), against: os.Getenv("EDITS_AGAINST"), with: cmp.Or(os.Getenv("EDITS_WITH"), "bun")}
	var err error
	if count := os.Getenv("EDITS_COUNT"); count != "" {
		if asked.count, err = strconv.Atoi(count); err != nil {
			t.Fatalf("EDITS_COUNT: %v", err)
		}
	}
	if seed := os.Getenv("EDITS_SEED"); seed != "" {
		if asked.seed, err = strconv.ParseUint(seed, 10, 64); err != nil {
			t.Fatalf("EDITS_SEED: %v", err)
		}
	}
	if kinds := os.Getenv("EDITS_KINDS"); kinds != "" {
		asked.kinds = strings.Split(kinds, ",")
	}
	return asked
}

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.DiscardHandler))
	m.Run()
}

func (r run) wants(shape string) bool {
	return slices.Contains(r.kinds, shape) || slices.Contains(r.kinds, operationOf(shape))
}

func operationOf(shape string) string {
	operation, _, _ := strings.Cut(shape, ":")
	return operation
}

func (r run) shapes() []string {
	if len(r.kinds) == 0 {
		return slices.Clone(operations)
	}
	return r.kinds
}

func (r run) operations() []string {
	named := mapped(r.shapes(), operationOf)
	slices.Sort(named)
	return slices.Compact(named)
}

func (r run) generated(ctx context.Context, texts []string, index int) (edit, error) {
	gen := editgen.New(r.seed*1_000_003+uint64(index), texts)
	name := fmt.Sprintf("seed %d, edit %d", r.seed, index)
	decides, alone := slices.ContainsFunc(r.kinds, isDecision), !slices.ContainsFunc(r.kinds, func(kind string) bool { return !isDecision(kind) })
	for range 50 {
		doc, err := gen.Document()
		if err != nil {
			return edit{}, err
		}
		if decides && (alone || gen.IntN(5) == 0) {
			made, err := r.decided(ctx, gen, doc, name)
			if err != nil || made.Decision != nil {
				return made, err
			}
			continue
		}
		encoded, err := pmdoc.NodeJSONForTest(doc)
		if err != nil {
			return edit{}, err
		}
		made, err := r.changed(ctx, gen, doc, edit{Name: name, Document: encoded, Guard: unguarded()})
		if err != nil || len(made.Ops) > 0 {
			made.Guard = guard(gen.Guard(doc))
			return made, err
		}
	}
	return edit{}, fmt.Errorf("no generated document takes a change of the kinds %q", r.kinds)
}

func (r run) decided(ctx context.Context, gen *editgen.Gen, doc *pmdoc.Node, name string) (edit, error) {
	for range 60 {
		marked, decision, shape := gen.Suggestion(doc)
		if marked == nil || !r.wants(shape) {
			continue
		}
		encoded, err := pmdoc.NodeJSONForTest(marked)
		if err != nil {
			return edit{}, err
		}
		made := edit{Name: name, Document: encoded, Decision: &decision, Shapes: []string{shape}}
		answer, err := made.answeredBy(ctx, doctext.Go())
		if err != nil {
			return made, err
		}
		if answer.Refusal == "" || gen.IntN(3) == 0 {
			made.Asked, err = made.asksFor(ctx)
			return made, err
		}
	}
	return edit{}, nil
}

func (r run) changed(ctx context.Context, gen *editgen.Gen, doc *pmdoc.Node, made edit) (edit, error) {
	most := [...]int{1, 1, 1, 1, 2, 2, 2, 3, 3, 6}[gen.IntN(10)]
	for tries := 0; tries < 60 && len(made.Ops) < most; tries++ {
		change, shape := gen.Change(doc)
		if !r.wants(shape) {
			continue
		}
		next := made
		next.Ops, next.Shapes = append(slices.Clone(made.Ops), change), append(slices.Clone(made.Shapes), shape)
		answer, err := next.answeredBy(ctx, doctext.Go())
		if err != nil {
			return next, err
		}
		if answer.Refusal != "" {
			if gen.IntN(8) == 0 {
				return next, nil
			}
			continue
		}
		made = next
		if doc, err = documentOf(answer.Blocks); err != nil {
			return next, err
		}
	}
	return made, nil
}

type judged struct {
	asked    edit
	recorded bool
	accepted bool
	differs  difference
	took     [2]time.Duration
	err      error
}

func (s secondSide) judged(ctx context.Context, asked edit, recorded bool) (made judged) {
	timed := func(at int, answered func() (docs.EditAnswerForTest, error)) (answer docs.EditAnswerForTest) {
		if made.err != nil {
			return answer
		}
		started := time.Now()
		answer, made.err = answered()
		made.took[at] = time.Since(started)
		return answer
	}
	if !recorded {
		asked.AsText = nil
		asked.Answer = timed(0, func() (docs.EditAnswerForTest, error) { return asked.answeredInGo(ctx) })
	}
	second := timed(1, func() (docs.EditAnswerForTest, error) { return asked.answeredBy(ctx, s.codec) })
	made.asked, made.recorded = asked, recorded
	if made.err != nil {
		return made
	}
	made.compare(s, second)
	if recorded || made.agrees() {
		return made
	}
	opens := asked.opensBlocks()
	for chosen := 1; chosen < 1<<len(opens); chosen++ {
		other := made
		for at, index := range opens {
			if chosen&(1<<at) != 0 {
				other.asked.AsText = append(other.asked.AsText, index)
			}
		}
		if other.asked.Answer, other.err = other.asked.answeredInGo(ctx); other.err != nil {
			return other
		}
		if other.compare(s, second); other.agrees() {
			return other
		}
	}
	return made
}

func (j *judged) compare(s secondSide, second docs.EditAnswerForTest) {
	j.differs = judge(j.asked, side{j.asked.Answer, goCopy{}}, side{second, s.text})
	j.accepted = j.asked.Answer.Refusal == "" && second.Refusal == ""
}

func (j *judged) agrees() bool {
	return j.differs.kind == sameAnswer || j.differs.kind == spellingDiffers
}

type tally struct {
	edits, accepted map[string]int
	kinds           map[string]map[kind]int
	forms           map[string]int
	shapes          map[string]int
	shortest        map[kind]judged
	asText          int
	took            [2]time.Duration
}

func (c *tally) add(made judged) {
	named := map[string]bool{}
	for _, op := range made.asked.changes() {
		named[op.Op] = true
	}
	for operation := range named {
		c.edits[operation]++
		if made.accepted && made.differs.kind != readerDiffers && made.differs.kind != textDiffers {
			c.accepted[operation]++
		}
		if c.kinds[operation] == nil {
			c.kinds[operation] = map[kind]int{}
		}
		c.kinds[operation][made.differs.kind]++
	}
	for _, shape := range made.asked.Shapes {
		c.shapes[shape]++
	}
	if len(made.asked.AsText) > 0 {
		c.asText++
	}
	for at, took := range made.took {
		c.took[at] += took
	}
	if made.differs.kind == sameAnswer {
		return
	}
	if made.differs.kind == spellingDiffers {
		c.forms[made.differs.form]++
	}
	if held, found := c.shortest[made.differs.kind]; !found || made.size() < held.size() {
		c.shortest[made.differs.kind] = made
	}
}

func (j judged) size() int {
	return len(j.asked.Document) + 40*len(j.asked.changes())
}

func (c *tally) table() string {
	var out strings.Builder
	table := tabwriter.NewWriter(&out, 0, 0, 2, ' ', 0)
	columns := []kind{refusalDiffers, blocksDiffer, marksDiffer, factsDiffer, readerDiffers, textDiffers, spellingDiffers}
	_, _ = fmt.Fprintf(table, "operation\tedits\taccepted\t%s\n", strings.Join(mapped(columns, func(k kind) string { return string(k) }), "\t"))
	for _, operation := range slices.Sorted(maps.Keys(c.edits)) {
		counts := mapped(columns, func(k kind) string { return strconv.Itoa(c.kinds[operation][k]) })
		_, _ = fmt.Fprintf(table, "%s\t%d\t%d\t%s\n", operation, c.edits[operation], c.accepted[operation], strings.Join(counts, "\t"))
	}
	_ = table.Flush()
	if c.asText > 0 {
		_, _ = fmt.Fprintf(&out, "edits whose new words are text where Go opens a block: %d\n", c.asText)
	}
	for _, counted := range []struct {
		title string
		by    map[string]int
	}{{"spellings", c.forms}, {"shapes", c.shapes}} {
		if len(counted.by) > 0 {
			named := mapped(slices.Sorted(maps.Keys(counted.by)), func(name string) string { return fmt.Sprintf("%s %d", name, counted.by[name]) })
			fmt.Fprintf(&out, "%s: %s\n", counted.title, strings.Join(named, ", "))
		}
	}
	return out.String()
}

func smaller(asked edit, holds func(edit) bool) edit {
	tries := 200
	shrunk := true
	try := func(change func(*edit)) {
		candidate := asked
		candidate.Shapes = nil
		change(&candidate)
		if tries > 0 && holds(candidate) {
			asked, shrunk = candidate, true
		}
		tries--
	}
	try(func(e *edit) { e.Guard = unguarded() })
	for shrunk && tries > 0 {
		shrunk = false
		for index := len(asked.Ops) - 1; index >= 0 && len(asked.Ops) > 1; index-- {
			try(func(e *edit) { e.Ops = slices.Delete(slices.Clone(e.Ops), index, index+1) })
		}
		tree, err := asked.tree()
		if err != nil {
			return asked
		}
		for index := len(tree.Children) - 1; index >= 0; index-- {
			fewer := &pmdoc.Node{Type: "doc", Children: slices.Delete(slices.Clone(tree.Children), index, index+1)}
			encoded, err := pmdoc.NodeJSONForTest(fewer)
			if err != nil {
				return asked
			}
			before := asked.Document
			if try(func(e *edit) { e.Document = encoded }); !bytes.Equal(before, asked.Document) {
				tree = fewer
			}
		}
	}
	return asked
}

func TestEachEditGetsOneAnswer(t *testing.T) {
	t.Parallel()
	compareEdits(t, runOfEnvironment(t))
}

func TestTheEditorInV8GivesOneAnswer(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]string{"EDITS_WITH": "v8", "EDITS_COUNT": "", "EDITS_SEED": ""} {
		if given := os.Getenv(name); given == "" || value != "" && given != value {
			t.Fatalf("%s is %q; the run needs EDITS_WITH=v8, and EDITS_COUNT and EDITS_SEED", name, given)
		}
	}
	compareEdits(t, runOfEnvironment(t))
}

func compareEdits(t *testing.T, asked run) {
	t.Helper()
	second := asked.secondSide(t)
	wanted := slices.DeleteFunc(asked.operations(), func(operation string) bool { return !second.rules(operation) })
	given, texts := readEdits(t, cmp.Or(asked.against, recordedEdits)), []string(nil)
	given = slices.DeleteFunc(given, func(own edit) bool {
		return slices.ContainsFunc(own.changes(), func(op model.EditOp) bool { return !slices.Contains(wanted, op.Op) })
	})
	if asked.against != "" {
		asked.count = 0
	} else {
		asked.kinds = slices.DeleteFunc(asked.shapes(), func(shape string) bool { return !second.rules(operationOf(shape)) })
		texts = editorTexts(t, asked)
	}
	all := len(given) + asked.count
	next := func(index int) (edit, error) {
		if index < len(given) {
			return given[index], nil
		}
		return asked.generated(t.Context(), texts, index-len(given))
	}
	written := io.Discard
	if asked.write != "" {
		file, err := os.Create(asked.write)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := file.Close(); err != nil {
				t.Error(err)
			}
		}()
		written = file
	}
	t.Logf("%d edits from %s, and %d of the seed %d", len(given), cmp.Or(asked.against, recordedEdits), asked.count, asked.seed)
	counted := tally{
		edits: map[string]int{}, accepted: map[string]int{}, kinds: map[string]map[kind]int{}, forms: map[string]int{}, shapes: map[string]int{}, shortest: map[kind]judged{},
	}
	answered := 0
	const part = 500
	for from := 0; from < all; from += part {
		results := make([]judged, min(part, all-from))
		inParallel(len(results), func(index int) {
			made, err := next(from + index)
			if err != nil {
				results[index] = judged{asked: made, err: err}
				return
			}
			results[index] = second.judged(t.Context(), made, from+index < len(given))
		})
		for index, made := range results {
			if made.err != nil {
				t.Errorf("%v\n%s", made.err, made.asked.line())
				continue
			}
			answered++
			counted.add(made)
			if from+index < len(given) && asked.against == "" {
				continue
			}
			if _, err := io.WriteString(written, made.asked.line()); err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%d edits answered", from+len(results))
	}
	perSecond := func(edits int, took time.Duration) float64 { return float64(edits) / max(took.Seconds(), 1e-9) }
	if asked.count > 0 {
		t.Logf("%.0f edits a second by the server's rules in Go on one core", perSecond(asked.count, counted.took[0]))
	}
	t.Logf("%.0f edits a second by %s on one core", perSecond(answered, counted.took[1]), second.name)
	t.Logf("the differences by operation:\n%s", counted.table())
	for differs, shortest := range counted.shortest {
		line := shortest.asked
		if !shortest.recorded {
			line = smaller(line, func(candidate edit) bool {
				made := second.judged(t.Context(), candidate, false)
				return made.err == nil && made.differs.kind == differs
			})
		}
		report := t.Errorf
		if slices.Contains([]kind{readerDiffers, textDiffers, spellingDiffers}, differs) {
			report = t.Logf
		}
		report("%s: %s\n%s", differs, shortest.differs.detail, line.line())
	}
	if answered == 0 {
		t.Errorf("%s answered no edit", second.name)
	}
	if asked.count >= 50*len(wanted) {
		for _, operation := range wanted {
			if accepted := counted.accepted[operation]; accepted < 20 {
				t.Errorf("%d edits with a %s were accepted, want at least 20", accepted, operation)
			}
		}
	}
	left := slices.DeleteFunc(slices.Clone(operations), func(operation string) bool { return slices.Contains(wanted, operation) })
	t.Logf("%s answered %d edits, %d of them with the seed %d, and left out %s", second.name, answered, asked.count, asked.seed, cmp.Or(strings.Join(left, ", "), "no operation"))
}

func inParallel(count int, do func(index int)) {
	var working sync.WaitGroup
	indexes := make(chan int)
	for range runtime.GOMAXPROCS(0) {
		working.Go(func() {
			for index := range indexes {
				do(index)
			}
		})
	}
	for index := range count {
		indexes <- index
	}
	close(indexes)
	working.Wait()
}

func editorTexts(t *testing.T, asked run) []string {
	t.Helper()
	request := fmt.Sprintf(`{"texts":{"from":%d,"count":%d}}`, 1+asked.seed%1_000_000, asked.count/4+cmp.Compare(asked.count%4, 0))
	answer, err := doctexttest.StartPeer(t).Call(t.Context(), []byte(request))
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	if err := json.Unmarshal([]byte(answer), &texts); err != nil {
		t.Fatal(err)
	}
	return texts
}
