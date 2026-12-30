// Package modelrun is what a run of a model aid, Rewrite, Define, the command bar's card or the
// comparison of a new ask, keeps beside its row: the one line each finished run logs, which the
// production checks read to say where a run's time went. A log line can reach people other than the
// person whom the run is for, so it holds the run's times, counts and names, and no text of any kind.
package modelrun

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Record is one finished run. Aid is rewrite, define, bar-card or ask-compare; Run the run's id (an
// ask_rewrites run, a definition's id, a going request's id, an ask_comparisons row's id); Outcome
// rewritten, failed or not_applied for a Rewrite, defined or failed for a Define, answered or failed
// for a card, and compared or failed for a comparison, whatever the comparison then says;
// Build the commit the server was built from. Started is when the run began. FirstPiece,
// FirstText, Whole and Refined measure the time since then to the model's first piece of reply
// and to storing the first words, whole answer and refine for the page, respectively. A zero
// means that event did not occur. Queued is the total time the run's model calls waited for the
// pacer. Card runs measure neither FirstPiece nor Queued and leave both nil.
// The token counts are the provider's, summed over the run's model calls. ThinkingTokens is
// the part of OutputTokens the provider counted as reasoning, even if the model was asked for
// none. It is nil if no call's provider reported it. Card is what only a card's run observes, and
// nil for every other run.
type Record struct {
	Aid, Run, Outcome, Build                                     string
	Started                                                      time.Time
	FirstText, Whole, Refined                                    time.Duration
	FirstPiece, Queued                                           *time.Duration
	InputTokens, OutputTokens, CacheWriteTokens, CacheReadTokens int
	ThinkingTokens                                               *int
	Card                                                         *CardRun
}

// CardRun is what a card's run observes beside its record's times and tokens: its model calls and
// searches, the provider's token counts of its first model call alone (nil where that call's
// provider reported no usage), and the characters of each seed body the first call was given, in
// the seed's rank order, each after its cut.
type CardRun struct {
	ModelCalls, Searches int
	FirstCall            *CallTokens
	SeedBodyChars        []int
}

// CallTokens is one model call's prompt tokens as its provider reported them, and the parts of
// them written to and read from the provider's cache.
type CallTokens struct {
	Input, CacheRead, CacheWrite int
}

// Log writes r to logger as one line. Each time is in whole milliseconds and the start in RFC 3339
// UTC. A nil FirstPiece or Queued leaves its key out, as does a count the provider never
// reported. A card's seed body sizes are one comma-separated list.
func Log(logger *slog.Logger, r Record) {
	attrs := make([]slog.Attr, 0, 21)
	attrs = append(attrs, slog.String("aid", r.Aid), slog.String("run", r.Run), slog.String("outcome", r.Outcome),
		slog.String("build", r.Build), slog.String("started", r.Started.UTC().Format(time.RFC3339Nano)))
	if r.FirstPiece != nil {
		attrs = append(attrs, slog.Int64("first_piece_ms", r.FirstPiece.Milliseconds()))
	}
	attrs = append(attrs, slog.Int64("first_text_ms", r.FirstText.Milliseconds()), slog.Int64("whole_ms", r.Whole.Milliseconds()),
		slog.Int64("refined_ms", r.Refined.Milliseconds()))
	if r.Queued != nil {
		attrs = append(attrs, slog.Int64("queued_ms", r.Queued.Milliseconds()))
	}
	attrs = append(attrs, slog.Int("input_tokens", r.InputTokens), slog.Int("output_tokens", r.OutputTokens),
		slog.Int("cache_write_tokens", r.CacheWriteTokens), slog.Int("cache_read_tokens", r.CacheReadTokens))
	if r.ThinkingTokens != nil {
		attrs = append(attrs, slog.Int("thinking_tokens", *r.ThinkingTokens))
	}
	if card := r.Card; card != nil {
		sizes := make([]string, len(card.SeedBodyChars))
		for i, size := range card.SeedBodyChars {
			sizes[i] = strconv.Itoa(size)
		}
		attrs = append(attrs, slog.Int("model_calls", card.ModelCalls), slog.Int("searches", card.Searches))
		if first := card.FirstCall; first != nil {
			attrs = append(attrs, slog.Int("first_call_input_tokens", first.Input),
				slog.Int("first_call_cache_read_tokens", first.CacheRead),
				slog.Int("first_call_cache_write_tokens", first.CacheWrite))
		}
		attrs = append(attrs, slog.String("seed_body_chars", strings.Join(sizes, ",")))
	}
	logger.LogAttrs(context.Background(), slog.LevelInfo, "dispatch: model aid run", attrs...)
}
