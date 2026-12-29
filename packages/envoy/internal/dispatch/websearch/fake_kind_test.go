package websearch

import "context"

var _ = Register("fake", newFakeSearch)

type fakeSearch struct{ endpoint string }

func newFakeSearch(cfg Config) (Provider, error) {
	return fakeSearch{endpoint: cfg.Endpoint}, nil
}

func (f fakeSearch) Search(_ context.Context, query string) ([]Result, error) {
	return []Result{{Title: "fake", URL: f.endpoint, Text: query}}, nil
}
