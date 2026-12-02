package pmdoc

// testdata/engine-answers.json holds the browser editor's answer to each question these tests ask:
// markdown readings, decodes, one edit and the entity names, each beside its input. gen.ts writes
// the fixture, and `bun run check` (envoy-go-build's "Check pmdoc fixtures are up to date" step)
// fails when an answer is stale. No Go test runs Bun. gen/engine-answers.sh sets PMDOC_ENGINE_ASKS
// to record the questions for regeneration.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
)

const engineAnswersPath = "testdata/engine-answers.json"

type engineAsk struct {
	Kind  string `json:"kind"`
	Input string `json:"input"`
}

var engineAnswers struct {
	once    sync.Once
	answers map[engineAsk]json.RawMessage
	err     error
}

func loadEngineAnswers() {
	raw, err := os.ReadFile(engineAnswersPath)
	if err != nil {
		engineAnswers.err = err
		return
	}
	var rows []struct {
		engineAsk
		Answer json.RawMessage `json:"answer"`
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		engineAnswers.err = err
		return
	}
	engineAnswers.answers = make(map[engineAsk]json.RawMessage, len(rows))
	for _, row := range rows {
		engineAnswers.answers[row.engineAsk] = row.Answer
	}
}

var engineAsksMu sync.Mutex

func recordEngineAsks(t *testing.T, kind string, inputs ...string) bool {
	t.Helper()
	path := os.Getenv("PMDOC_ENGINE_ASKS")
	if path == "" {
		return false
	}
	engineAsksMu.Lock()
	defer engineAsksMu.Unlock()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatalf("recording engine asks: %v", err)
	}
	enc := json.NewEncoder(file)
	for _, input := range inputs {
		if err := enc.Encode(engineAsk{Kind: kind, Input: input}); err != nil {
			_ = file.Close()
			t.Fatalf("recording engine asks: %v", err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatalf("recording engine asks: %v", err)
	}
	return true
}

func engineAnswer(t *testing.T, recorded bool, kind, input string) json.RawMessage {
	t.Helper()
	engineAnswers.once.Do(loadEngineAnswers)
	if err := engineAnswers.err; err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loading %s: %v", engineAnswersPath, err)
	}
	answer := engineAnswers.answers[engineAsk{Kind: kind, Input: input}]
	if answer == nil {
		if recorded {
			t.Skipf("no engine answer for %s %.80q; ask recorded", kind, input)
		}
		t.Fatalf("no engine answer for %s %.80q in %s; run `bash gen/engine-answers.sh` (needs go and Bun)", kind, input, engineAnswersPath)
	}
	return answer
}

// engineReadings reads the browser editor's answer for each markdown, with short table body
// rows padded as Parse pads them.
func engineReadings(t *testing.T, markdowns []string) []*Node {
	t.Helper()
	// Record the whole batch before a missing answer can skip the test.
	const kind = "markdown"
	recorded := recordEngineAsks(t, kind, markdowns...)
	readings := make([]*Node, len(markdowns))
	for i, markdown := range markdowns {
		var reading diffReading
		if err := json.Unmarshal(engineAnswer(t, recorded, kind, markdown), &reading); err != nil {
			t.Fatalf("engine reading for %.80q: %v", markdown, err)
		}
		readings[i] = diffTree(&reading)
	}
	return readings
}

// decodeWithYProsemirror returns the editor's reading of a Yjs update.
func decodeWithYProsemirror(t *testing.T, update []byte) *Node {
	t.Helper()
	const kind = "decode"
	input := base64.StdEncoding.EncodeToString(update)
	recorded := recordEngineAsks(t, kind, input)
	answer := engineAnswer(t, recorded, kind, input)
	decoded, err := FromJSON(answer)
	if err != nil {
		t.Fatalf("decode.ts answer: %v\n%s", err, answer)
	}
	return decoded
}

// editWithYProsemirror returns the Yjs update after the editor changes the table, code and image.
func editWithYProsemirror(t *testing.T, update []byte) []byte {
	t.Helper()
	const kind = "edit"
	input := base64.StdEncoding.EncodeToString(update)
	recorded := recordEngineAsks(t, kind, input)
	var edited []byte // encoding/json reads a base64 string as []byte.
	if err := json.Unmarshal(engineAnswer(t, recorded, kind, input), &edited); err != nil {
		t.Fatalf("edit-blocks.ts answer: %v", err)
	}
	return edited
}

// engineEntityNames returns the character reference names the editor decodes.
func engineEntityNames(t *testing.T) []string {
	t.Helper()
	const kind = "entity-names"
	recorded := recordEngineAsks(t, kind, "")
	var names []string
	if err := json.Unmarshal(engineAnswer(t, recorded, kind, ""), &names); err != nil {
		t.Fatalf("entity-names.ts answer: %v", err)
	}
	return names
}
