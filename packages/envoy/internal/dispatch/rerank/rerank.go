// Package rerank reorders a search's top hits by a reranking model's reading of the query beside
// each hit's own text.
package rerank

import (
	"context"
	"strings"
)

// Input is one search hit as the search statement gives it to a reranker, in the form the
// 2026-12-19 measurement of dispatch://INFRA-5540 sent. OwnerKey and OwnerTitle are the owning
// issue's key and title, or, for a document of a project, the project's key and the document's
// name. DocumentName is the name of the document the hit is or sits on, whatever its kind: a
// comment or an ask on a document carries that document's name too. Text is already the first 600
// characters of the hit's search text with each run of white space made one space and none at
// either end, so a reranker sends it as it is.
type Input struct {
	Kind, OwnerKey, OwnerTitle, DocumentName, Text string
}

// Reranker reorders a search's hits for its query.
type Reranker interface {
	Rerank(ctx context.Context, query string, inputs []Input) ([]int, error)
	Identity() string
}

func document(in Input) string {
	return documentHead(in) + "\n" + in.Text
}

func documentHead(in Input) string {
	parts := make([]string, 0, 3)
	if in.Kind != "" {
		parts = append(parts, in.Kind)
	}
	if in.OwnerKey != "" {
		parts = append(parts, in.OwnerKey+": "+in.OwnerTitle)
	}
	if in.DocumentName != "" {
		parts = append(parts, in.DocumentName)
	}
	return strings.Join(parts, " · ")
}
