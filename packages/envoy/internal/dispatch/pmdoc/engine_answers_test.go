package pmdoc

// testdata/engine-answers.json holds the browser editor's answers to questions the server's
// adapter cannot answer for that caller: the actual live and headless browser writings, an Update
// result's y-prosemirror decoding, one browser edit, and entity names. Markdown readings use the
// adapter (engineReadings). gen.ts writes the fixture, and its --check fails when an answer is stale.
// No Go test runs Bun.
// gen/engine-answers.sh sets PMDOC_ENGINE_QUESTIONS to record the questions for regeneration.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sync"
	"testing"
)

const engineAnswersPath = "testdata/engine-answers.json"

type engineQuestion struct {
	Kind  string `json:"kind"`
	Input string `json:"input"`
}

var engineAnswers = sync.OnceValues(func() (map[engineQuestion]json.RawMessage, error) {
	raw, err := os.ReadFile(engineAnswersPath)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		engineQuestion
		Answer json.RawMessage `json:"answer"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	answers := make(map[engineQuestion]json.RawMessage, len(rows))
	for _, row := range rows {
		answers[row.engineQuestion] = row.Answer
	}
	return answers, nil
})

var engineQuestionsMu sync.Mutex

func recordEngineQuestions(t *testing.T, path, kind string, inputs []string) {
	t.Helper()
	engineQuestionsMu.Lock()
	defer engineQuestionsMu.Unlock()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("recording engine questions: %v", err)
	}
	enc := json.NewEncoder(file)
	for _, input := range inputs {
		if err := enc.Encode(struct {
			engineQuestion
			Test string `json:"test"`
		}{engineQuestion{Kind: kind, Input: input}, t.Name()}); err != nil {
			_ = file.Close()
			t.Fatalf("recording engine questions: %v", err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatalf("recording engine questions: %v", err)
	}
}

func answerEngineQuestions(t *testing.T, kind string, inputs ...string) []json.RawMessage {
	t.Helper()
	if len(inputs) == 0 {
		return nil
	}
	path := os.Getenv("PMDOC_ENGINE_QUESTIONS")
	if path != "" {
		// Record the whole batch before a missing answer can skip the test.
		recordEngineQuestions(t, path, kind, inputs)
	}
	answers, err := engineAnswers()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loading %s: %v", engineAnswersPath, err)
	}
	batch := make([]json.RawMessage, len(inputs))
	for i, input := range inputs {
		answer := answers[engineQuestion{Kind: kind, Input: input}]
		if answer == nil {
			if path != "" {
				t.Skipf("no engine %s answer for %.80q; question recorded", kind, input)
			}
			t.Fatalf("no engine %s answer for %.80q in %s; run `bash gen/engine-answers.sh` (needs go and Bun)", kind, input, engineAnswersPath)
		}
		batch[i] = answer
	}
	return batch
}

// engineReadings reads each Markdown through the server's adapter of the editor's engine, with
// the stored-rendering policy, including the short-table-row padding the server keeps on its tree,
// or nil where the engine refuses it.
func engineReadings(t *testing.T, markdowns []string) []*Node {
	t.Helper()
	readings := make([]*Node, len(markdowns))
	for index, markdown := range markdowns {
		tree, err := ParseRendering(markdown)
		if err != nil {
			if errors.Is(err, ErrSchema) {
				continue
			}
			t.Fatalf("engine read of %.80q: %v", markdown, err)
		}
		readings[index] = tree
	}
	return readings
}

// Browser writes cannot use the server adapter: their directive-colon byte targets differ.
func engineWritings(t *testing.T, kind string, docs []string) []string {
	t.Helper()
	questions := make([]string, len(docs))
	for index, doc := range docs {
		question, err := withOrdinalBrowserQuestionIDs(doc)
		if err != nil {
			t.Fatalf("browser engine %s document %.80q: %v", kind, doc, err)
		}
		questions[index] = question
	}
	answers := answerEngineQuestions(t, kind, questions...)
	written := make([]string, len(answers))
	for index, answer := range answers {
		if err := json.Unmarshal(answer, &written[index]); err != nil {
			t.Fatalf("browser engine %s answer for %.80q is not Markdown: %s (%v)", kind, docs[index], answer, err)
		}
	}
	return written
}

// Non-typed block ids never reach Markdown, but fresh reader-minted ids would make the fixture
// ask a new question on every run. Typed ids can be written and must keep their literal values.
func withOrdinalBrowserQuestionIDs(doc string) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(doc)))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return "", err
	}
	ordinals := map[string]string{}
	var walk func(node any)
	walk = func(node any) {
		object, ok := node.(map[string]any)
		if !ok {
			return
		}
		typeName, _ := object["type"].(string)
		if attrs, ok := object["attrs"].(map[string]any); ok && typeName != "doc" && !isInlineNodeType(typeName) && !IsTypedBlock(typeName) {
			if id, ok := attrs[BlockIDAttr].(string); ok && id != "" {
				ordinal, seen := ordinals[id]
				if !seen {
					ordinal = fmt.Sprintf("minted-%06d", len(ordinals)+1)
					ordinals[id] = ordinal
				}
				attrs[BlockIDAttr] = ordinal
			}
		}
		if children, ok := object["content"].([]any); ok {
			for _, child := range children {
				walk(child)
			}
		}
	}
	walk(tree)
	if len(ordinals) == 0 {
		return doc, nil
	}
	var written bytes.Buffer
	encoder := json.NewEncoder(&written)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(tree); err != nil {
		return "", err
	}
	return string(bytes.TrimSuffix(written.Bytes(), []byte("\n"))), nil
}

func TestBrowserQuestionsNormalizeOnlyNonTypedBlockIDs(t *testing.T) {
	t.Parallel()
	const template = `{"type":"doc","content":[{"type":"paragraph","attrs":{"blockId":"%s","other":9007199254740993},"content":[{"type":"text","text":"literal <tag>","marks":[{"type":"link","attrs":{"href":"#untouched","title":"T"}}]}]},{"type":"callout","attrs":{"blockId":"%s","kind":"note","title":"T"},"content":[{"type":"paragraph","content":[{"type":"text","text":"body"}]}]}]}`
	const typedID = "ee918e04-907e-4ea7-a7c3-279526b92667"
	first, err := withOrdinalBrowserQuestionIDs(fmt.Sprintf(template, "first-reader-id", typedID))
	if err != nil {
		t.Fatal(err)
	}
	second, err := withOrdinalBrowserQuestionIDs(fmt.Sprintf(template, "second-reader-id", typedID))
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("one document's non-typed ids make different questions:\n%s\n%s", first, second)
	}
	decode := func(raw string) any {
		t.Helper()
		var value any
		decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	want := fmt.Sprintf(template, "minted-000001", typedID)
	if !reflect.DeepEqual(decode(first), decode(want)) {
		t.Fatalf("normalization changed more than the non-typed block id:\n%s\nwant %s", first, want)
	}
	changedTyped, err := withOrdinalBrowserQuestionIDs(fmt.Sprintf(template, "first-reader-id", "another-typed-id"))
	if err != nil {
		t.Fatal(err)
	}
	if changedTyped == first {
		t.Fatal("a typed id change was hidden by question normalization")
	}
	if _, err := withOrdinalBrowserQuestionIDs("{"); err == nil {
		t.Fatal("an invalid JSON question was accepted")
	}
}

// liveProofWritings returns the markdown the live Proof editor writes for each document's JSON:
// the engine's `serialize` answer.
func liveProofWritings(t *testing.T, docs []string) []string {
	t.Helper()
	return engineWritings(t, "serialize", docs)
}

// headlessProofWritings returns the markdown the Proof editor's headless engine
// (`createHeadlessProof`, the writer of the fixtures' rendered_by_milkdown) writes for each
// document's JSON: the engine's `serialize-headless` answer.
func headlessProofWritings(t *testing.T, docs []string) []string {
	t.Helper()
	return engineWritings(t, "serialize-headless", docs)
}

// decodeWithYProsemirror returns the editor's reading of a Yjs update.
func decodeWithYProsemirror(t *testing.T, update []byte) *Node {
	t.Helper()
	const kind = "decode"
	input := base64.StdEncoding.EncodeToString(update)
	answer := answerEngineQuestions(t, kind, input)[0]
	decoded, err := FromJSON(answer)
	if err != nil {
		t.Fatalf("engine %s answer: %v\n%s", kind, err, answer)
	}
	return decoded
}

// editWithYProsemirror returns the Yjs update after the editor changes the table, code and image.
func editWithYProsemirror(t *testing.T, update []byte) []byte {
	t.Helper()
	const kind = "edit"
	input := base64.StdEncoding.EncodeToString(update)
	var edited []byte // encoding/json reads a base64 string as []byte.
	if err := json.Unmarshal(answerEngineQuestions(t, kind, input)[0], &edited); err != nil {
		t.Fatalf("engine %s answer: %v", kind, err)
	}
	return edited
}

// engineEntityNames returns the character reference names the editor decodes.
func engineEntityNames(t *testing.T) []string {
	t.Helper()
	const kind = "entity-names"
	var names []string
	if err := json.Unmarshal(answerEngineQuestions(t, kind, "")[0], &names); err != nil {
		t.Fatalf("engine %s answer: %v", kind, err)
	}
	return names
}
