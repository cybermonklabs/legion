package modeltest_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
)

func post(t *testing.T, url string, body map[string]any) (int, string) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.Post(url, "application/json", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(read)
}

// The stand-in answers each protocol in its own shape, whole or streamed as the request asks,
// from the first rule that matches, and keeps every request with its model and its text.
func TestTheStandInAnswersBothProtocolsByItsRules(t *testing.T) {
	stand := modeltest.New(t,
		modeltest.Rule{Model: "reviewer", Contains: "This names the problem.", Reply: modeltest.Reply{Text: `{"findings":[]}`}},
		modeltest.Rule{Model: "records", Once: true, Reply: modeltest.Reply{Text: "first"}},
		modeltest.Rule{Model: "records", Once: true, Reply: modeltest.Reply{Text: "second"}},
	)
	anthropic := map[string]any{
		"model": "reviewer", "max_tokens": 100,
		"system":   []any{map[string]any{"type": "text", "text": "You review."}},
		"messages": []any{map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "This names the problem."}}}},
	}
	if status, body := post(t, stand.URL+"/v1/messages", anthropic); status != http.StatusOK || !strings.Contains(body, `"text":"{\"findings\":[]}"`) || !strings.Contains(body, `"type":"message"`) {
		t.Errorf("Anthropic, whole: %d %s", status, body)
	}
	anthropic["stream"] = true
	if status, body := post(t, stand.URL+"/v1/messages", anthropic); status != http.StatusOK || !strings.Contains(body, "event: content_block_delta") || !strings.Contains(body, "event: message_stop") {
		t.Errorf("Anthropic, streamed: %d %s", status, body)
	}
	chat := map[string]any{"model": "records", "messages": []any{map[string]any{"role": "user", "content": "Is this a question about words?"}}}
	if status, body := post(t, stand.URL+"/models/chat/completions?api-version=2024-05-01-preview", chat); status != http.StatusOK || !strings.Contains(body, `"content":"first"`) || !strings.Contains(body, `"object":"chat.completion"`) {
		t.Errorf("Chat, whole: %d %s", status, body)
	}
	chat["stream"] = true
	if status, body := post(t, stand.URL+"/chat/completions", chat); status != http.StatusOK || !strings.Contains(body, `"content":"second"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Errorf("Chat, streamed: %d %s", status, body)
	}
	// Both Once rules are used up, and no rule answers a model nobody scripted.
	if status, body := post(t, stand.URL+"/chat/completions", chat); status != http.StatusInternalServerError || !strings.Contains(body, "no reply scripted") {
		t.Errorf("Chat, unscripted: %d %s", status, body)
	}
	requests := stand.Requests()
	if len(requests) != 5 {
		t.Fatalf("%d requests kept, want 5", len(requests))
	}
	if first := requests[0]; first.Protocol != modeltest.Anthropic || first.Model != "reviewer" || first.Text != "You review.\nThis names the problem." || first.Stream {
		t.Errorf("the first request = %+v", first)
	}
	if third := requests[2]; third.Protocol != modeltest.Chat || third.Path != "/models/chat/completions" || third.Query != "api-version=2024-05-01-preview" || third.Model != "records" {
		t.Errorf("the third request = %+v", third)
	}
}

// A rule's reply may be an error status, which each protocol answers with its own error object.
func TestTheStandInAnswersAScriptedErrorInEachProtocolsShape(t *testing.T) {
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{Status: http.StatusTooManyRequests, Text: "slow down"}})
	if status, body := post(t, stand.URL+"/v1/messages", map[string]any{"model": "m", "messages": []any{}}); status != http.StatusTooManyRequests || !strings.Contains(body, `"type":"error"`) || !strings.Contains(body, "slow down") {
		t.Errorf("Anthropic: %d %s", status, body)
	}
	if status, body := post(t, stand.URL+"/chat/completions", map[string]any{"model": "m", "messages": []any{}}); status != http.StatusTooManyRequests || !strings.Contains(body, `"error":{`) || !strings.Contains(body, "slow down") {
		t.Errorf("Chat: %d %s", status, body)
	}
}

// A reply with a ChunkDelay streams its text in pieces of 20 characters, each that long after the
// one before, in each protocol, and the first piece arrives before the last is sent; with none the
// text streams in one piece. A piece can only arrive after it was sent, so a piece's arrival
// measured from the request is a bound the stand-in's pace sets, whatever the machine's load.
func TestASlowReplyStreamsItsTextInPiecesThatFarApart(t *testing.T) {
	const every = 150 * time.Millisecond
	text := strings.Repeat("a", 19) + "é" + strings.Repeat("b", 20) + "ccccc"
	stand := modeltest.New(t,
		modeltest.Rule{Model: "slow", Reply: modeltest.Reply{Text: text, ChunkDelay: every}},
		modeltest.Rule{Model: "fast", Reply: modeltest.Reply{Text: text}},
	)
	want := []string{strings.Repeat("a", 19) + "é", strings.Repeat("b", 20), "ccccc"}
	for _, protocol := range []struct{ name, path string }{{"Anthropic", "/v1/messages"}, {"Chat", "/chat/completions"}} {
		pieces, arrived := streamedPieces(t, stand.URL+protocol.path, "slow")
		if strings.Join(pieces, "|") != strings.Join(want, "|") {
			t.Errorf("%s: the pieces = %q, want %q", protocol.name, pieces, want)
			continue
		}
		for i, at := range arrived {
			if at < time.Duration(i)*every {
				t.Errorf("%s: piece %d arrived %s after the request, want at least %s", protocol.name, i+1, at, time.Duration(i)*every)
			}
		}
		if last := time.Duration(len(want)-1) * every; arrived[0] >= last {
			t.Errorf("%s: the first piece arrived %s after the request, want it before the last was sent at %s", protocol.name, arrived[0], last)
		}
		if pieces, _ := streamedPieces(t, stand.URL+protocol.path, "fast"); len(pieces) != 1 || pieces[0] != text {
			t.Errorf("%s with no ChunkDelay: the pieces = %q, want the text in one piece", protocol.name, pieces)
		}
	}
}

// streamedPieces posts a streamed request for model and answers the text of each delta of the
// reply, in either protocol, and how long after the request each one arrived.
func streamedPieces(t *testing.T, url, model string) ([]string, []time.Duration) {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"model": model, "stream": true, "max_tokens": 100,
		"messages": []any{map[string]any{"role": "user", "content": "Rewrite this."}},
	})
	if err != nil {
		t.Fatal(err)
	}
	sent := time.Now()
	response, err := http.Post(url, "application/json", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var pieces []string
	var arrived []time.Duration
	lines := bufio.NewScanner(response.Body)
	for lines.Scan() {
		data, ok := strings.CutPrefix(lines.Text(), "data: ")
		if !ok || data == "[DONE]" {
			continue
		}
		var event struct {
			Delta struct {
				Text string `json:"text"`
			} `json:"delta"`
			Choices []struct {
				Delta struct {
					Content *string `json:"content"`
				} `json:"delta"`
			} `json:"choices"`
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("a data line of the stream is no JSON: %q", data)
		}
		switch {
		case event.Type == "content_block_delta":
			pieces = append(pieces, event.Delta.Text)
		case len(event.Choices) == 1 && event.Choices[0].Delta.Content != nil:
			pieces = append(pieces, *event.Choices[0].Delta.Content)
		default:
			continue
		}
		arrived = append(arrived, time.Since(sent))
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return pieces, arrived
}
