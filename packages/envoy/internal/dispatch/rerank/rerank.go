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
	// Rerank returns a permutation of 0..len(inputs)-1: the reranker's order, then every index it
	// left out, in input order. A failure is an error and no order, never part of one.
	Rerank(ctx context.Context, query string, inputs []Input) ([]int, error)
	// Identity names the model and the place that serve it.
	Identity() string
}

// document is the text a reranker reads for in: its head, a line feed, then its text. The chosen
// reranker was measured on this form, so its measured gain holds for this form alone.
func document(in Input) string {
	return documentHead(in) + "\n" + in.Text
}

// documentHead joins with " · " the parts of in that are not empty: its kind; its owner's key and
// title, when it has an owner key; and its document's name, whenever it has one. This is the head
// the 2026-12-19 measurement built for every hit (dispatch://INFRA-5540/artifact/rerank-design-md),
// so an ask on an issue's spec reads "ask · INFRA-435: <title> · spec.md", and a document of a
// project reads "document · INFRA: <name> · <name>".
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
