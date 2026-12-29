package websearch

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/agentloop"
)

var _ = Register("model", newModelSearch)

const (
	// modelSearchTool is the Messages API's own search tool, which a model endpoint runs itself.
	modelSearchTool = "web_search_20250305"
	// modelSearchUses is how many searches one call of the model may make.
	modelSearchUses = 1
	// modelSearchTokens bounds the model's reply.
	modelSearchTokens = 2048
	// modelSearchAnswer bounds the answer the provider reads.
	modelSearchAnswer = 4 << 20
)

// modelSearch searches through the command bar's own model group: the model endpoint runs the
// search itself, as the Messages API's search tool, and the provider reads the pages out of the
// blocks it answers with. An endpoint that serves the Messages API without that tool answers
// ErrUnavailable, so a server configured this way says it has no web search and keeps working.
type modelSearch struct {
	model  agentloop.Model
	client *http.Client
}

func newModelSearch(cfg Config) (Provider, error) {
	switch {
	case cfg.Model.ID == "":
		return nil, errors.New("websearch: this search is the command bar's model group's own, and no model group is configured")
	case cfg.Model.Endpoint.Token == nil:
		return nil, errors.New("websearch: the command bar's model group reads no key")
	case cfg.Model.Endpoint.BaseURL == "":
		return nil, errors.New("websearch: the command bar's model group names no endpoint")
	}
	return modelSearch{model: cfg.Model, client: cfg.HTTP}, nil
}

func (m modelSearch) Search(ctx context.Context, query string) ([]Result, error) {
	body, err := json.Marshal(map[string]any{
		"model":      m.model.ID,
		"max_tokens": modelSearchTokens,
		"tools":      []any{map[string]any{"type": modelSearchTool, "name": "web_search", "max_uses": modelSearchUses}},
		"messages": []any{map[string]any{"role": "user", "content": "Search the web for: " + query +
			"\n\nSearch once, then name each page you found."}},
	})
	if err != nil {
		return nil, err
	}
	address := strings.TrimSuffix(strings.TrimSpace(m.model.Endpoint.BaseURL), "/") + "/v1/messages"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	key, err := m.model.Endpoint.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("the model group's key: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("anthropic-version", "2023-06-01")
	request.Header.Set("x-api-key", key)
	response, err := m.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("the search: %w", err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, modelSearchAnswer))
	if err != nil {
		return nil, fmt.Errorf("the search's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		if modelRefusesTheTool(response.StatusCode, read) {
			return nil, fmt.Errorf("%w: the model endpoint answered %d to the search tool", ErrUnavailable, response.StatusCode)
		}
		return nil, fmt.Errorf("the search answered %d", response.StatusCode)
	}
	var answer modelSearchBody
	if err := json.Unmarshal(read, &answer); err != nil {
		return nil, fmt.Errorf("the search's answer: %w", err)
	}
	return answer.pages(), nil
}

// modelRefusesTheTool is an endpoint that serves the Messages API and not its search tool: it
// refuses the request, naming the tool it does not serve.
func modelRefusesTheTool(status int, body []byte) bool {
	if status < 400 || status >= 500 {
		return false
	}
	return strings.Contains(string(body), modelSearchTool)
}

// modelSearchBody is the Messages answer: the searches the model ran, as its tool results, and
// the text it wrote about them, whose citations name the page each sentence came from.
type modelSearchBody struct {
	Content []struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
		Name    string          `json:"name"`

		Citations []struct {
			Type      string `json:"type"`
			URL       string `json:"url"`
			Title     string `json:"title"`
			CitedText string `json:"cited_text"`
		} `json:"citations"`
	} `json:"content"`
}

func (b modelSearchBody) pages() []Result {
	type page struct {
		title string
		text  []string
	}
	order, pages := []string{}, map[string]*page{}
	add := func(url, title string) *page {
		if url == "" {
			return nil
		}
		held, seen := pages[url]
		if !seen {
			held = &page{title: title}
			pages[url], order = held, append(order, url)
		}
		if held.title == "" {
			held.title = title
		}
		return held
	}
	for _, block := range b.Content {
		if block.Type == "web_search_tool_result" {
			var found []struct {
				Type  string `json:"type"`
				URL   string `json:"url"`
				Title string `json:"title"`
			}
			if err := json.Unmarshal(block.Content, &found); err == nil {
				for _, result := range found {
					add(result.URL, result.Title)
				}
			}
		}
		for _, citation := range block.Citations {
			held := add(citation.URL, citation.Title)
			if held != nil && strings.TrimSpace(citation.CitedText) != "" {
				held.text = append(held.text, strings.TrimSpace(citation.CitedText))
			}
		}
	}
	results := make([]Result, 0, len(order))
	for _, url := range order {
		held := pages[url]
		results = append(results, Result{Title: held.title, URL: url, Text: strings.Join(held.text, "\n\n")})
	}
	return results
}
