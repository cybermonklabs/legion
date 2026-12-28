package pmdoc

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
)

const engineAnswersPath = "testdata/engine-answers.json"

const generatedEngineAnswersEnv = "PMDOC_GENERATED_ENGINE_ANSWERS"

type engineQuestion struct {
	Kind  string `json:"kind"`
	Input string `json:"input"`
}

var engineAnswers = sync.OnceValues(func() (map[engineQuestion]json.RawMessage, error) {
	return readEngineAnswers(engineAnswersPath)
})

var generatedEngineAnswers = sync.OnceValues(func() (map[engineQuestion]json.RawMessage, error) {
	return readEngineAnswers(os.Getenv(generatedEngineAnswersEnv))
})

func readEngineAnswers(path string) (map[engineQuestion]json.RawMessage, error) {
	raw, err := os.ReadFile(path)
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
}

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
		if err := enc.Encode(engineQuestion{Kind: kind, Input: input}); err != nil {
			_ = file.Close()
			t.Fatalf("recording engine questions: %v", err)
		}
	}
	if err := file.Close(); err != nil {
		t.Fatalf("recording engine questions: %v", err)
	}
}

type engineAnswerSource struct {
	path       string
	load       func() (map[engineQuestion]json.RawMessage, error)
	regenerate string
}

var committedEngineAnswers = engineAnswerSource{
	path:       engineAnswersPath,
	load:       engineAnswers,
	regenerate: "bash gen/engine-answers.sh",
}

func answerEngineQuestions(t *testing.T, kind string, inputs ...string) []json.RawMessage {
	t.Helper()
	return answerEngineQuestionsFrom(t, committedEngineAnswers, kind, inputs...)
}

func answerEngineQuestionsFrom(t *testing.T, source engineAnswerSource, kind string, inputs ...string) []json.RawMessage {
	t.Helper()
	if len(inputs) == 0 {
		return nil
	}
	path := os.Getenv("PMDOC_ENGINE_QUESTIONS")
	if path != "" {
		recordEngineQuestions(t, path, kind, inputs)
	}
	answers, err := source.load()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("loading %s: %v", source.path, err)
	}
	batch := make([]json.RawMessage, len(inputs))
	for i, input := range inputs {
		answer := answers[engineQuestion{Kind: kind, Input: input}]
		if answer == nil {
			if path != "" {
				t.Skipf("no engine %s answer for %.80q; question recorded", kind, input)
			}
			t.Fatalf("no engine %s answer for %.80q in %s; run `%s` (needs go and Bun)", kind, input, source.path, source.regenerate)
		}
		batch[i] = answer
	}
	return batch
}

func engineReadings(t *testing.T, markdowns []string) []*Node {
	t.Helper()
	return engineTreeReadings(t, committedEngineAnswers, "markdown", markdowns)
}

func generatedEngineReadings(t *testing.T, markdowns []string) []*Node {
	t.Helper()
	path := os.Getenv(generatedEngineAnswersEnv)
	if path == "" {
		t.Skipf("%s is unset, and this generated set's engine pass reads its answers from the file it names: from pmdoc, run `bash gen/engine-answers.sh --generated \"${TMPDIR:-/tmp}/generated-engine-answers.json\"` (needs go and Bun), then set %s to that file",
			generatedEngineAnswersEnv, generatedEngineAnswersEnv)
	}
	source := engineAnswerSource{
		path:       path,
		load:       generatedEngineAnswers,
		regenerate: "bash gen/engine-answers.sh --generated " + path,
	}
	return engineTreeReadings(t, source, "markdown", markdowns)
}

func engineNamedReadings(t *testing.T, names, markdowns []string) []*Node {
	t.Helper()
	const kind = "named-markdown"
	if len(names) != len(markdowns) {
		t.Fatalf("engine %s questions: %d names for %d markdowns", kind, len(names), len(markdowns))
	}
	inputs := make([]string, len(markdowns))
	for index, markdown := range markdowns {
		input, err := exchangeJSON(struct {
			Name     string `json:"name"`
			Markdown string `json:"markdown"`
		}{names[index], markdown})
		if err != nil {
			t.Fatalf("engine %s question %q: %v", kind, names[index], err)
		}
		inputs[index] = string(input)
	}
	return engineTreeReadings(t, committedEngineAnswers, kind, inputs)
}

func engineTreeReadings(t *testing.T, source engineAnswerSource, kind string, inputs []string) []*Node {
	t.Helper()
	answers := answerEngineQuestionsFrom(t, source, kind, inputs...)
	readings := make([]*Node, len(inputs))
	for index, answer := range answers {
		var reading diffReading
		if err := json.Unmarshal(answer, &reading); err != nil {
			t.Fatalf("engine %s answer for %.80q: %v", kind, inputs[index], err)
		}
		readings[index] = diffTree(&reading)
	}
	return readings
}

func engineWritings(t *testing.T, kind string, docs []string) []string {
	t.Helper()
	answers := answerEngineQuestions(t, kind, docs...)
	written := make([]string, len(docs))
	for index, answer := range answers {
		if err := json.Unmarshal(answer, &written[index]); err != nil {
			t.Fatalf("engine %s answer for %.80q is no markdown: %s", kind, docs[index], answer)
		}
	}
	return written
}

func liveProofWritings(t *testing.T, docs []string) []string {
	t.Helper()
	return engineWritings(t, "serialize", docs)
}

func headlessProofWritings(t *testing.T, docs []string) []string {
	t.Helper()
	return engineWritings(t, "serialize-headless", docs)
}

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

func editWithYProsemirror(t *testing.T, update []byte) []byte {
	t.Helper()
	const kind = "edit"
	input := base64.StdEncoding.EncodeToString(update)
	var edited []byte
	if err := json.Unmarshal(answerEngineQuestions(t, kind, input)[0], &edited); err != nil {
		t.Fatalf("engine %s answer: %v", kind, err)
	}
	return edited
}

func engineEntityNames(t *testing.T) []string {
	t.Helper()
	const kind = "entity-names"
	var names []string
	if err := json.Unmarshal(answerEngineQuestions(t, kind, "")[0], &names); err != nil {
		t.Fatalf("engine %s answer: %v", kind, err)
	}
	return names
}
