// Package modelrun is what a run of a person's model aid, Rewrite, Define or the command bar's
// card, keeps beside its row: the one line each finished run logs, which the production checks
// read to say where a run's time went. A log line can reach people other than the person who
// pressed, so it holds the run's times, counts and names, and no text of any kind.
package modelrun

import (
	"context"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// Record is one finished run. Aid is rewrite, define or bar-card; Run the run's id (an
// ask_rewrites run, a definition's id, a going request's id); Outcome rewritten, failed or
// not_applied for a Rewrite, defined or failed for a Define, and answered or failed for a card;
// Build the commit the server was built from. Started is when the run began, and
// FirstText, Whole and Refined how long after it the first words, the whole answer and a refine
// were stored for the page, zero where none was. The token counts are the provider's, summed over
// the run's model calls; ThinkingTokens is the part of OutputTokens the provider counted as
// reasoning, which a model asked for no reasoning can still report, and nil where no call's
// provider reported it. Card is what only a card's run observes, nil for a Rewrite and a Define.
// A record holds no queue time: nothing measures a call's wait for the pacer, and a zero would
// read as a measured one.
type Record struct {
	Aid, Run, Outcome, Build                                     string
	Started                                                      time.Time
	FirstText, Whole, Refined                                    time.Duration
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
// UTC, so a reader of the log lines works them out without parsing a duration. A card's seed body
// sizes are one comma list. A count the provider never reported is left out, never written as 0.
func Log(logger *slog.Logger, r Record) {
	attrs := []slog.Attr{
		slog.String("aid", r.Aid), slog.String("run", r.Run), slog.String("outcome", r.Outcome), slog.String("build", r.Build),
		slog.String("started", r.Started.UTC().Format(time.RFC3339Nano)),
		slog.Int64("first_text_ms", r.FirstText.Milliseconds()), slog.Int64("whole_ms", r.Whole.Milliseconds()),
		slog.Int64("refined_ms", r.Refined.Milliseconds()),
		slog.Int("input_tokens", r.InputTokens), slog.Int("output_tokens", r.OutputTokens),
		slog.Int("cache_write_tokens", r.CacheWriteTokens), slog.Int("cache_read_tokens", r.CacheReadTokens),
	}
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
