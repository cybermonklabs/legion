package rerank

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/azurefoundry"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

const azureRerankRoute = "/models/v1/rerank"

const azureResponseBodyLimit = 1 << 20

type AzureConfig struct {
	Endpoint   string
	Deployment string
	Tokens     azurefoundry.TokenSource
	HTTPClient *http.Client
}

type AzureClient struct {
	poster     *azurefoundry.Poster
	identity   string
	deployment string
}

func NewAzure(cfg AzureConfig) (*AzureClient, error) {
	switch {
	case cfg.Deployment == "":
		return nil, errors.New("rerank: azure needs a deployment name")
	case cfg.Tokens == nil:
		return nil, errors.New("rerank: azure needs a token source")
	}
	poster, err := azurefoundry.New(azurefoundry.Config{
		Name:        "rerank: azure rerank",
		Endpoint:    cfg.Endpoint,
		Route:       azureRerankRoute,
		Tokens:      cfg.Tokens,
		HTTPClient:  cfg.HTTPClient,
		AnswerLimit: azureResponseBodyLimit,
	})
	if err != nil {
		return nil, err
	}
	return &AzureClient{
		poster:     poster,
		identity:   embed.PlaceAzure + ":" + poster.Host() + poster.Path() + "/" + cfg.Deployment,
		deployment: cfg.Deployment,
	}, nil
}

// Identity is "azure:<endpoint host><endpoint path>/<deployment>", the path with no last slash: two
// endpoints that differ only in path can serve two models, so each gives a pipeline version of its own.
func (c *AzureClient) Identity() string { return c.identity }

type azureRerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

type azureRerankResponse struct {
	Results []struct {
		Index *int `json:"index"`
	} `json:"results"`
}

func (c *AzureClient) Rerank(ctx context.Context, query string, inputs []Input) ([]int, error) {
	if len(inputs) == 0 {
		return []int{}, nil
	}
	documents := make([]string, 0, 2*len(inputs))
	owners := make([]int, 0, 2*len(inputs))
	for i, in := range inputs {
		documents, owners = append(documents, document(in, in.Text)), append(owners, i)
		if in.Passage != "" {
			documents, owners = append(documents, document(in, in.Passage)), append(owners, i)
		}
	}
	request, err := c.poster.Request(ctx, azureRerankRequest{Model: c.deployment, Query: query, Documents: documents, TopN: len(documents)})
	if err != nil {
		return nil, err
	}
	var decoded azureRerankResponse
	if _, err := c.poster.Do(request, &decoded); err != nil {
		return nil, err
	}
	order, err := azureOrder(decoded, len(documents))
	if err != nil {
		return nil, azurefoundry.BadAnswer(err)
	}
	return ownerOrder(order, owners, len(inputs)), nil
}

func ownerOrder(order, owners []int, n int) []int {
	placed := make([]bool, n)
	ranked := make([]int, 0, n)
	for _, index := range order {
		if owner := owners[index]; !placed[owner] {
			placed[owner] = true
			ranked = append(ranked, owner)
		}
	}
	return ranked
}

func azureOrder(decoded azureRerankResponse, n int) ([]int, error) {
	if len(decoded.Results) == 0 {
		return nil, errors.New("rerank: azure answered no results")
	}
	order := make([]int, 0, n)
	placed := make([]bool, n)
	for _, result := range decoded.Results {
		if result.Index == nil {
			return nil, errors.New("rerank: azure answered a result with no index")
		}
		index := *result.Index
		if index < 0 || index >= n {
			return nil, fmt.Errorf("rerank: azure answered index %d for %d documents", index, n)
		}
		if placed[index] {
			return nil, fmt.Errorf("rerank: azure answered index %d twice", index)
		}
		placed[index] = true
		order = append(order, index)
	}
	for index, done := range placed {
		if !done {
			order = append(order, index)
		}
	}
	return order, nil
}
