// Package modelrun is what a run of a person's model aid, Rewrite, Define or the command bar's
// card, keeps beside its row: the one line each finished run logs, which the production checks
// read to say where a run's time went. A log line can reach people other than the person who
// pressed, so it holds the run's times, counts and names, and no text of any kind.
package modelrun

import (
	"context"
	"log/slog"
	"time"
)

// Record is one finished run. Aid is rewrite, define or bar-card; Run the run's id (an
// ask_rewrites run, a definition's id, a going request's id); Outcome rewritten, failed or
// not_applied for a Rewrite, defined or failed for a Define, and answered or failed for a card;
// Build the commit the server was built from. Started is when the run began, and FirstPiece,
// FirstText, Whole and Refined how long after it the model's first piece of reply came and the
// first words, the whole answer and a refine were stored for the page, zero where none was.
// FirstPiece beside FirstText says where a run's wait went: the first is the model's own, the
// rest the run's reading of the reply. Queued is how long the run's model calls waited for the
// pacer, summed. A card's run measures neither FirstPiece nor Queued, so its record leaves both
// nil and its line has neither key: a value nobody measured is absent, never a zero that reads
// as measured. The token counts are the provider's, summed over the run's model calls.
type Record struct {
	Aid, Run, Outcome, Build                                     string
	Started                                                      time.Time
	FirstText, Whole, Refined                                    time.Duration
	FirstPiece, Queued                                           *time.Duration
	InputTokens, OutputTokens, CacheWriteTokens, CacheReadTokens int
}

// Log writes r to logger as one line. Each time is in whole milliseconds and the start in RFC 3339
// UTC, so a reader of the log lines works them out without parsing a duration. A nil FirstPiece or
// Queued leaves its key out of the line.
func Log(logger *slog.Logger, r Record) {
	attrs := make([]slog.Attr, 0, 14)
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
	logger.LogAttrs(context.Background(), slog.LevelInfo, "dispatch: model aid run", attrs...)
}
