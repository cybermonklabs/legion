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
)

var _ = Register("ceramic", newCeramicSearch)

const (
	// ceramicEndpoint is the service's own base URL, which the operator may replace.
	ceramicEndpoint = "https://api.ceramic.ai"
	// ceramicAnswer bounds the answer the provider reads.
	ceramicAnswer = 4 << 20
)

type ceramicSearch struct {
	endpoint string
	key      func(context.Context) (string, error)
	client   *http.Client
}

func newCeramicSearch(cfg Config) (Provider, error) {
	if cfg.Key == nil {
		return nil, errors.New("websearch: the ceramic provider reads no key")
	}
	endpoint := strings.TrimSuffix(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		endpoint = ceramicEndpoint
	}
	return ceramicSearch{endpoint: endpoint, key: cfg.Key, client: cfg.HTTP}, nil
}

// Search asks the service for the pages holding the question's keywords. The service matches the
// words it is given and nothing else - no synonym, no intent, no spelling correction - so the
// search sends the question's keywords and never the sentence the person wrote.
func (c ceramicSearch) Search(ctx context.Context, query string) ([]Result, error) {
	keywords := Keywords(query, 1)
	body, err := json.Marshal(struct {
		Query string `json:"query"`
	}{Query: strings.Join(keywords, " ")})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+"/search", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	key, err := c.key(ctx)
	if err != nil {
		return nil, fmt.Errorf("the search provider's key: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+key)
	response, err := c.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("the search: %w", err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, ceramicAnswer))
	if err != nil {
		return nil, fmt.Errorf("the search's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the search answered %d", response.StatusCode)
	}
	var answer ceramicAnswerBody
	if err := json.Unmarshal(read, &answer); err != nil {
		return nil, fmt.Errorf("the search's answer: %w", err)
	}
	found := answer.Results
	if len(found) == 0 && answer.Result != nil {
		found = answer.Result.Results
	}
	results := make([]Result, 0, len(found))
	for _, page := range found {
		results = append(results, Result{Title: page.Title, URL: page.URL, Text: strings.TrimSpace(page.Description)})
	}
	return results, nil
}

// ceramicAnswerBody is the service's answer, whose pages it carries either as its own results or
// under a result of the request.
type ceramicAnswerBody struct {
	Results []ceramicPage `json:"results"`
	Result  *struct {
		Results []ceramicPage `json:"results"`
	} `json:"result"`
}

type ceramicPage struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Description string `json:"description"`
}
