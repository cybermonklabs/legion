package rerank

import (
	"context"
	"strings"
)

type Input struct {
	Kind, OwnerKey, OwnerTitle, DocumentName, Text, Passage string
}

type Reranker interface {
	Rerank(ctx context.Context, query string, inputs []Input) ([]int, error)
	Identity() string
}

// Failure is the kind of a failed rerank call: one fixed word, which a log line may hold.
type Failure string

const (
	FailureRequest   Failure = "request"
	FailureSignIn    Failure = "sign_in"
	FailureTransport Failure = "transport"
	FailureHTTP      Failure = "http"
	FailureTooLarge  Failure = "too_large"
	FailureDecode    Failure = "decode"
	FailureAnswer    Failure = "bad_answer"
)

// Error is a failed rerank call: its kind, the HTTP status where the service answered one outside
// 2xx, and its cause. The cause's text can hold words that the service or the sign-in sent, so a
// log line names the kind and the status, never the text.
type Error struct {
	Kind   Failure
	Status int
	err    error
}

func (e *Error) Error() string { return e.err.Error() }

func (e *Error) Unwrap() error { return e.err }

func failure(kind Failure, err error) error { return &Error{Kind: kind, err: err} }

func document(in Input, text string) string {
	return documentHead(in) + "\n" + text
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
