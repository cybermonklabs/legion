package embed

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/nettimeout"
)

const (
	Dimension     = 1536
	MaxInputRunes = 32000
)

func EstimateTokens(texts []string) int {
	const charsPerToken = 4
	total := 0
	for _, t := range texts {
		total += min(utf8.RuneCountInString(t), MaxInputRunes)
	}
	return total / charsPerToken
}

func BoundedBytes(t string) int {
	if len(t) <= MaxInputRunes {
		return len(t)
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

type InputType string

const (
	InputDocument InputType = "search_document"
	InputQuery    InputType = "search_query"
)

type Limits struct {
	MaxBatchTexts             int
	MaxBatchBytes             int
	BackgroundTokensPerMinute int
}

type Embedder interface {
	Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error)
	Identity() string
	Limits() Limits
}

const (
	PlaceBedrock = "bedrock"
	PlaceAzure   = "azure"
	PlaceDev     = "dev"
)

const azureIdentityPrefix = PlaceAzure + ":"

const devIdentityPrefix = PlaceDev + ":"

func IdentityPlace(identity string) (place, model string) {
	if rest, ok := strings.CutPrefix(identity, azureIdentityPrefix); ok {
		return PlaceAzure, rest[strings.LastIndex(rest, "/")+1:]
	}
	if rest, ok := strings.CutPrefix(identity, devIdentityPrefix); ok {
		return PlaceDev, rest
	}
	return PlaceBedrock, identity
}

func IsThrottled(err error) bool {
	var marked interface{ Throttled() bool }
	return errors.As(err, &marked) && marked.Throttled()
}

func IsOutage(err error) bool {
	var marked interface{ Outage() bool }
	return errors.As(err, &marked) && marked.Outage()
}

type throttleError struct{ err error }

func (e *throttleError) Error() string   { return e.err.Error() }
func (e *throttleError) Unwrap() error   { return e.err }
func (e *throttleError) Throttled() bool { return true }

type outageError struct{ err error }

func (e *outageError) Error() string { return e.err.Error() }
func (e *outageError) Unwrap() error { return e.err }
func (e *outageError) Outage() bool  { return true }

func timedOut(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	return nettimeout.InChain(err)
}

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
