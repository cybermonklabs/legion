// Package embed holds the embedder clients of Dispatch's meaning search. BedrockClient calls
// Cohere Embed v4 on AWS Bedrock. AzureClient calls the model that a deployment of Azure AI
// Foundry serves, which is Cohere Embed v4 under the deployment the settings name by default. The
// settings of a Dispatch deployment choose a current embedder and, beside it, an optional next
// embedder (cmd/dispatch's resolveEmbedder), and each is a client of this package that asks for
// vectors of the size of the vector set it fills (vectorsets). A client embeds one vector per
// window of an item's neighbouring blocks (itemblocks.Windows), after commit through embedqueue's
// durable retry queue, and one query vector per search request that asks for it. A local harness
// embeds at neither place: DevClient hashes words into a vector and calls nothing.
package embed

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	// DefaultDimension is the size an embedder asks its model service for, and its vectors are
	// stored at, when it is configured with none (DISPATCH_EMBED_SIZE, DISPATCH_NEXT_EMBED_SIZE
	// unset, or a client built with a size of 0): Cohere Embed v4's 1,536, the width of the
	// embeddings table's vector(1536) column and of its HNSW index (0072_embeddings_core.up.sql).
	// Each client asks for the size it is built with, the size of the vector set it fills, so a
	// vector from any of them fits its set (vectorsets.Key.Dimension).
	DefaultDimension = 1536
	// MaxInputRunes bounds one text's length before it is sent, by either client. The model's
	// context is generous (128k tokens) but an unbounded document would pay to embed far more
	// than a search result ever shows; this is a generous multiple of the 4,000-character snippet
	// window search.go already uses, not a tight limit. It bounds one text in runes
	// (text.HeadRunes), and the windows a searchable item is embedded in are built so that none
	// of them passes it.
	MaxInputRunes = 32000
)

// EstimateTokens estimates how many tokens texts will cost one call to the model service, at the
// same truncation this package applies before sending (MaxInputRunes, by rune count exactly as
// text.HeadRunes truncates) and the same rough characters-per-token ratio the original "Bedrock
// capacity" measurement used (4 characters/token, a standard order-of-magnitude estimate for
// English prose - not Cohere's own tokenizer, which only the model service itself has). Good
// enough to pace a shared token-rate budget (embedqueue's reserveTokens); never exact. Dense text
// costs more tokens a character than English prose: by Azure's count, hex about 0.88 tokens a
// character and dense CJK bodies about 0.82 a rune, about 3.5x this estimate, and random CJK
// about 1.6 a rune, more still.
func EstimateTokens(texts []string) int {
	const charsPerToken = 4
	total := 0
	for _, t := range texts {
		total += min(utf8.RuneCountInString(t), MaxInputRunes)
	}
	return total / charsPerToken
}

// BoundedBytes is the UTF-8 byte length of t at the truncation this package applies before sending
// (MaxInputRunes runes, the cut text.HeadRunes makes), counted without copying t. A Cohere token
// is at least one byte, so this bounds the tokens t costs from above, which EstimateTokens does
// not.
func BoundedBytes(t string) int {
	if len(t) <= MaxInputRunes {
		return len(t) // no more runes than bytes, so nothing is cut
	}
	runes := 0
	for i := range t {
		if runes == MaxInputRunes {
			return i
		}
		runes++
	}
	return len(t)
}

// boundBatch checks one Embed call's texts against a place's batch limit and returns them each
// truncated to MaxInputRunes runes (text.HeadRunes), the form both clients send. No texts comes
// back as nil, nil: a caller answers that call with no vectors and no error, before any other
// check.
func boundBatch(texts []string, limit int) ([]string, error) {
	if len(texts) == 0 {
		return nil, nil
	}
	if len(texts) > limit {
		return nil, fmt.Errorf("embed: %d texts exceeds the %d-text batch limit", len(texts), limit)
	}
	bounded := make([]string, len(texts))
	for i, t := range texts {
		bounded[i] = text.HeadRunes(t, MaxInputRunes)
	}
	return bounded, nil
}

// InputType is Cohere's asymmetric embedding mode: a stored document is embedded differently
// from the query that will later search for it. Its values are Bedrock's names for the two
// modes; AzureClient maps them to Azure's own.
type InputType string

const (
	InputDocument InputType = "search_document"
	InputQuery    InputType = "search_query"
)

// Limits are one place's numbers: its batch limit, the bytes one background call carries and its
// quota's background share.
type Limits struct {
	// MaxBatchTexts is the most texts one Embed call accepts.
	MaxBatchTexts int
	// MaxBatchBytes is the most UTF-8 bytes of text (BoundedBytes, summed over the call's texts)
	// one background Embed call carries, so the call finishes inside the time the embedding queue
	// gives it (embedqueue's callBound); 0 means no budget, and only MaxBatchTexts and the queue's
	// token ceiling bound a call. The client does not enforce it: embedqueue's chunkForBudget sizes
	// every call it makes to fit.
	MaxBatchBytes int
	// BackgroundTokensPerMinute is the most estimated tokens (EstimateTokens) a minute
	// background work may spend, leaving the rest of the place's quota to live search queries.
	BackgroundTokensPerMinute int
}

// Embedder embeds text for meaning search. A nil Embedder (no place configured, or the configured
// one could not be built at boot) means meaning search is off everywhere: search.go answers
// keyword-only and says so, and embedqueue.Run never starts.
type Embedder interface {
	// Embed returns one vector per text, in the same order, embedded as inputType. It returns one
	// error for the whole batch: the model service either embeds every text in a call or answers
	// an error, so there is no partial result to salvage from a failed call.
	Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error)
	// Identity names the model and the place that embedded a vector: the value embeddings.model
	// records, and the one search compares a stored vector against, so a vector from another
	// model or place is never ranked against this embedder's query vector.
	Identity() string
	// Limits reports this embedder's own batch limits and background token budget.
	Limits() Limits
}

// The places meaning search embeds at, as an embedder identity names them (IdentityPlace) and as
// the settings select them. DISPATCH_EMBEDDER selects the current embedder's place: AWS Bedrock,
// which serves Cohere Embed v4, or Azure AI Foundry, which serves the model of the deployment it
// is given. DISPATCH_NEXT_EMBEDDER selects Azure AI Foundry for a next embedder. The third place
// is the local harness's own embedder (DevClient), which DISPATCH_DEV_EMBEDDER builds and no
// deployment runs.
const (
	PlaceBedrock = "bedrock"
	PlaceAzure   = "azure"
	PlaceDev     = "dev"
)

// azureIdentityPrefix begins every AzureClient identity, "azure:<endpoint host>/<deployment>".
const azureIdentityPrefix = PlaceAzure + ":"

// devIdentityPrefix begins DevClient's identity, "dev:<recipe>".
const devIdentityPrefix = PlaceDev + ":"

// IdentityPlace names the place and the model an embedder identity records: AzureClient's is
// "azure:<endpoint host>/<deployment>", whose model is the deployment; DevClient's is
// "dev:<recipe>", whose model is the recipe; any other is a BedrockClient's, whose identity is
// the Bedrock model id itself.
func IdentityPlace(identity string) (place, model string) {
	if rest, ok := strings.CutPrefix(identity, azureIdentityPrefix); ok {
		return PlaceAzure, rest[strings.LastIndex(rest, "/")+1:]
	}
	if rest, ok := strings.CutPrefix(identity, devIdentityPrefix); ok {
		return PlaceDev, rest
	}
	return PlaceBedrock, identity
}

// IsThrottled reports whether err is the model service signaling "too many requests, back off"
// (or a closely related capacity condition), rather than something wrong with the specific text
// that was being embedded. It reads only the marker each client puts on its own throttles - an
// error in err's chain with a Throttled() bool method answering true - because only the client
// knows what its place's throttles look like (bedrockThrottled, azureThrottled).
//
// embedqueue relies on this to decide what a failure means: a throttled batch is retried
// indefinitely (the provider will recover; the content was never the problem), while a non-
// throttled failure from this call is still infrastructure, not evidence about the row - only
// commitEmbedding's own failure (today, a non-finite vector) is specific enough to a row's
// content to ever count toward embedqueue's dead-letter threshold.
func IsThrottled(err error) bool {
	var marked interface{ Throttled() bool }
	return errors.As(err, &marked) && marked.Throttled()
}

// IsOutage reports whether err is the model service failing to answer now in a way that is no
// throttle (azureStatusError: a 408, or a 5xx but the 503 that is Azure's capacity throttle;
// Bedrock's bedrockOutageErrorCodes; a call of either client that ran out of time, timedOut; and
// a call Bounded ended at its bound).
// Such an answer is either the service failing or one text it fails on every time (one too slow
// to embed in the call's time among them), and only embedqueue can tell them apart: it still
// bisects the batch and confirms a row's own failure with its canary, which fails too while the
// whole service does. Only then does it back RateLimitedEmbedder off (BackOff): a failing half of
// a bisection moves the pace not at all. It reads only the marker a client puts on its own
// outages, and Bounded on a call it ended - an error in err's chain with an Outage() bool method
// answering true.
func IsOutage(err error) bool {
	var marked interface{ Outage() bool }
	return errors.As(err, &marked) && marked.Outage()
}

// throttleError marks a client's own throttle for IsThrottled, keeping the cause's text and
// letting errors.Is/As reach the cause.
type throttleError struct{ err error }

func (e *throttleError) Error() string   { return e.err.Error() }
func (e *throttleError) Unwrap() error   { return e.err }
func (e *throttleError) Throttled() bool { return true }

// outageError marks a client's own outage for IsOutage, as throttleError marks a throttle.
type outageError struct{ err error }

func (e *outageError) Error() string { return e.err.Error() }
func (e *outageError) Unwrap() error { return e.err }
func (e *outageError) Outage() bool  { return true }

// timedOut reports whether err ended a call that ran out of time - a deadline that ended it
// (context.DeadlineExceeded, such as AzureClient's azureRequestTimeout) or a network timeout (a
// net.Error whose Timeout is true, such as an HTTP client's own Timeout) - while ctx, the
// caller's own context, is still live. A call whose caller's context ended says nothing about the
// service, so it is no outage. Each client marks such a failure for IsOutage, so a call that ran
// out of time does not speed RateLimitedEmbedder up as an untroubled call does, and a canary that
// ran out of time backs it off.
func timedOut(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	var timeout net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout()
}

// Literal renders a vector as pgvector's text input form ("[0.1,0.2,...]"), the form a query
// parameter cast with ::vector accepts. Dispatch never scans a vector value back out of
// Postgres (search ranks by distance, never returns the vector itself), so this package carries
// no inverse of Literal.
func Literal(v []float32) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, f := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(f), 'f', 8, 32))
	}
	b.WriteByte(']')
	return b.String()
}
