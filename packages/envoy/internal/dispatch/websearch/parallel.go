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

var _ = Register("parallel", newParallelSearch)

const (
	// parallelEndpoint is the service's own base URL, which the operator may replace.
	parallelEndpoint = "https://api.parallel.ai"
	// parallelMode is the search mode every call names: the quality the service serves within a
	// second, which every one of its addresses holds.
	parallelMode = "fast"
	// parallelQueries is how many keyword queries one search carries, which the service asks for
	// beside the objective.
	parallelQueries = 3
	// parallelChars bounds the excerpts of one search together.
	parallelChars = 20000
	// parallelAnswer bounds the answer the provider reads.
	parallelAnswer = 4 << 20
)

type parallelSearch struct {
	endpoint string
	key      func(context.Context) (string, error)
	client   *http.Client
}

func newParallelSearch(cfg Config) (Provider, error) {
	if cfg.Key == nil {
		return nil, errors.New("websearch: the parallel provider reads no key")
	}
	endpoint := strings.TrimSuffix(strings.TrimSpace(cfg.Endpoint), "/")
	if endpoint == "" {
		endpoint = parallelEndpoint
	}
	return parallelSearch{endpoint: endpoint, key: cfg.Key, client: cfg.HTTP}, nil
}

// Search asks the service for the pages that serve the question: the question itself as the
// objective, and the keyword queries it holds beside it, which the service asks for as its own
// short queries rather than the sentence.
func (p parallelSearch) Search(ctx context.Context, query string) ([]Result, error) {
	body, err := json.Marshal(struct {
		Objective     string   `json:"objective"`
		SearchQueries []string `json:"search_queries"`
		Mode          string   `json:"mode"`
		MaxChars      int      `json:"max_chars_total"`
	}{Objective: query, SearchQueries: Keywords(query, parallelQueries), Mode: parallelMode, MaxChars: parallelChars})
	if err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint+"/v1/search", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	key, err := p.key(ctx)
	if err != nil {
		return nil, fmt.Errorf("the search provider's key: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("x-api-key", key)
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("the search: %w", err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, parallelAnswer))
	if err != nil {
		return nil, fmt.Errorf("the search's answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the search answered %d", response.StatusCode)
	}
	var answer struct {
		Results []struct {
			URL      string   `json:"url"`
			Title    string   `json:"title"`
			Excerpts []string `json:"excerpts"`
		} `json:"results"`
	}
	if err := json.Unmarshal(read, &answer); err != nil {
		return nil, fmt.Errorf("the search's answer: %w", err)
	}
	results := make([]Result, 0, len(answer.Results))
	for _, found := range answer.Results {
		results = append(results, Result{Title: found.Title, URL: found.URL,
			Text: strings.TrimSpace(strings.Join(found.Excerpts, "\n\n"))})
	}
	return results, nil
}
