//go:build editorengine

package editorengine

import (
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/editorengine/bundle"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestV8AnswersTheFixturesAsBunDoes(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	file, err := os.ReadFile("answers/answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var exchanges []exchange
	if err := json.Unmarshal(file, &exchanges); err != nil {
		t.Fatal(err)
	}
	if len(exchanges) < 480*3 {
		t.Fatalf("Bun answered %d requests, fewer than three for each of the 480 texts", len(exchanges))
	}
	engine, err := newEngine(Config{Instances: 4}, bundle.Code, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	next := make(chan exchange)
	var workers sync.WaitGroup
	for range engine.config.Instances {
		workers.Go(func() {
			for given := range next {
				answer, err := engine.Call(t.Context(), []byte(given.Request))
				if err != nil || withoutStack(t, answer) != given.Answer {
					t.Errorf("the request %.300s\nV8 answers %.600s, %v\nBun answers %.600s", given.Request, answer, err, given.Answer)
				}
			}
		})
	}
	for _, given := range exchanges {
		next <- given
	}
	close(next)
	workers.Wait()
}

func withoutStack(t *testing.T, answer string) string {
	if !strings.HasPrefix(answer, `{"error"`) {
		return answer
	}
	var failed struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(answer), &failed); err != nil {
		t.Error(err)
	}
	var kept strings.Builder
	encoder := json.NewEncoder(&kept)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(failed); err != nil {
		t.Error(err)
	}
	return strings.TrimSpace(kept.String())
}

func TestTheEngineStartsAndAnswersItsFixedTextAsBunDoes(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine, err := New(Config{Instances: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err != nil {
		t.Fatal(err)
	}
	if err := engine.Warm(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestAnEngineWhoseFixedTextHasAnotherAnswerDoesNotStart(t *testing.T) {
	// Not parallel: the engines of one process share the room of heaps.
	engine, err := newEngine(Config{Instances: 1}, bundle.Code, []exchange{{Request: plainRead, Answer: "{}"}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(engine.Close)
	if err := engine.Install(pmdoc.SchemaJSON()); err == nil || !strings.Contains(err.Error(), "fixed text") {
		t.Errorf("Install answers %v", err)
	}
}
