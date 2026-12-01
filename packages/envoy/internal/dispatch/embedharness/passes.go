package embedharness

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

// Passage is one text an item is embedded in: a window of its blocks with the first block the
// window covers, or an issue's whole text, which covers no block.
type Passage struct {
	Text    string
	BlockID string
}

// SampleItem is one item of the sample at one text of the change: what a meaning list says of it
// (RankedItem) and the passages it is embedded in at that text.
type SampleItem struct {
	RankedItem
	Passages []Passage
}

// Pace spaces the calls one candidate's client makes so that the tokens they spend, as
// embed.EstimateTokens counts them, stay within the budget the client's limits give background
// work (embed.Limits.BackgroundTokensPerMinute, two thirds of a deployment's quota), which is the
// budget a build's embedding queue keeps. Each call waits its turn: a call of n tokens takes n
// tokens' worth of the minute, and the next call starts no sooner than that after it.
type Pace struct {
	perToken time.Duration

	mu   sync.Mutex
	next time.Time
}

// NewPace is the pace of a client whose limits are limits. A client that names no budget is not
// paced.
func NewPace(limits embed.Limits) *Pace {
	if limits.BackgroundTokensPerMinute <= 0 {
		return &Pace{}
	}
	return &Pace{perToken: time.Minute / time.Duration(limits.BackgroundTokensPerMinute)}
}

// wait holds a call of tokens tokens until its turn, or until ctx ends.
func (p *Pace) wait(ctx context.Context, tokens int) error {
	if p.perToken <= 0 {
		return ctx.Err()
	}
	p.mu.Lock()
	now := time.Now()
	start := p.next
	if start.Before(now) {
		start = now
	}
	p.next = start.Add(time.Duration(tokens) * p.perToken)
	p.mu.Unlock()
	timer := time.NewTimer(start.Sub(now))
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// batches cuts texts into the calls a client of limits takes them in: runs of neighbouring texts,
// each of at most limits.MaxBatchTexts texts and, where the client names a byte budget, at most
// limits.MaxBatchBytes bytes as embed.BoundedBytes counts them. A text past the byte budget on
// its own is a call of its own. Each batch is the half-open range of texts it holds.
func batches(texts []string, limits embed.Limits) [][2]int {
	most := max(limits.MaxBatchTexts, 1)
	var cut [][2]int
	start, bytes := 0, 0
	for index, text := range texts {
		size := embed.BoundedBytes(text)
		if index > start && (index-start == most || (limits.MaxBatchBytes > 0 && bytes+size > limits.MaxBatchBytes)) {
			cut = append(cut, [2]int{start, index})
			start, bytes = index, 0
		}
		bytes += size
	}
	if start < len(texts) {
		cut = append(cut, [2]int{start, len(texts)})
	}
	return cut
}

// embedAttempts is how many times one call is tried while the model service throttles it or fails
// to answer, each wait twice the one before (retry.Delay): the count embedqueue gives a row.
const embedAttempts = retry.DeadLetterAttempts

// EmbedTexts embeds texts through client as inputType and answers their vectors in the order of
// the texts, each of size floats. It sends them in the batches client's limits allow (batches),
// at most concurrency calls at once, each after its turn of pace. A call the service throttles
// (embed.IsThrottled) or fails to answer (embed.IsOutage) is tried again, up to embedAttempts
// times; any other failure, and an answer of another count or size of vectors, ends the run. No
// error names a text.
func EmbedTexts(ctx context.Context, client Client, size int, texts []string, inputType embed.InputType, pace *Pace, concurrency int) ([][]float32, error) {
	vectors := make([][]float32, len(texts))
	calls, ctx := errgroup.WithContext(ctx)
	calls.SetLimit(max(concurrency, 1))
	for _, batch := range batches(texts, client.Limits()) {
		calls.Go(func() error {
			part := texts[batch[0]:batch[1]]
			embedded, err := embedBatch(ctx, client, part, inputType, pace)
			if err != nil {
				return err
			}
			if len(embedded) != len(part) {
				return fmt.Errorf("embed through %s: %d vectors for %d texts", client.Identity(), len(embedded), len(part))
			}
			for index, vector := range embedded {
				if len(vector) != size {
					return fmt.Errorf("embed through %s: a vector of %d floats, where the candidate's size is %d", client.Identity(), len(vector), size)
				}
				for _, value := range vector {
					if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
						return fmt.Errorf("embed through %s: a vector holds a value that is no number", client.Identity())
					}
				}
				vectors[batch[0]+index] = vector
			}
			return nil
		})
	}
	if err := calls.Wait(); err != nil {
		return nil, err
	}
	return vectors, nil
}

// embedBatch is one call of EmbedTexts, with its retries.
func embedBatch(ctx context.Context, client Client, texts []string, inputType embed.InputType, pace *Pace) ([][]float32, error) {
	tokens := embed.EstimateTokens(texts)
	for attempt := 1; ; attempt++ {
		if err := pace.wait(ctx, tokens); err != nil {
			return nil, err
		}
		vectors, err := client.Embed(ctx, texts, inputType)
		if err == nil {
			return vectors, nil
		}
		if ctx.Err() != nil || attempt == embedAttempts || !(embed.IsThrottled(err) || embed.IsOutage(err)) {
			return nil, fmt.Errorf("embed through %s: %w", client.Identity(), err)
		}
		wait := time.NewTimer(retry.Delay(attempt))
		select {
		case <-wait.C:
		case <-ctx.Done():
			wait.Stop()
			return nil, ctx.Err()
		}
	}
}

// rankChunkTexts is about how many texts RankItems embeds before it ranks the items they belong
// to and lets their vectors go: a few dozen calls' worth, so the run holds that many vectors at a
// time and not a whole sample's.
const rankChunkTexts = 2048

// RankItems embeds the passages of items through client, as passages of size floats, and adds
// each item to ranking (Ranking.Add) once every passage of it is embedded. It works through the
// items in chunks of about rankChunkTexts texts, and calls progress, where it is given, with the
// number of items ranked so far after each chunk.
func RankItems(ctx context.Context, client Client, size int, ranking *Ranking, items []SampleItem, pace *Pace, concurrency int, progress func(ranked int)) error {
	for start := 0; start < len(items); {
		end, count := start, 0
		for end < len(items) && (end == start || count+len(items[end].Passages) <= rankChunkTexts) {
			count += len(items[end].Passages)
			end++
		}
		texts := make([]string, 0, count)
		for _, item := range items[start:end] {
			for _, passage := range item.Passages {
				texts = append(texts, passage.Text)
			}
		}
		vectors, err := EmbedTexts(ctx, client, size, texts, embed.InputDocument, pace, concurrency)
		if err != nil {
			return err
		}
		at := 0
		for _, item := range items[start:end] {
			blocks := make([]string, len(item.Passages))
			for index, passage := range item.Passages {
				blocks[index] = passage.BlockID
			}
			if err := ranking.Add(item.RankedItem, vectors[at:at+len(item.Passages)], blocks); err != nil {
				return err
			}
			at += len(item.Passages)
		}
		start = end
		if progress != nil {
			progress(start)
		}
	}
	return nil
}
