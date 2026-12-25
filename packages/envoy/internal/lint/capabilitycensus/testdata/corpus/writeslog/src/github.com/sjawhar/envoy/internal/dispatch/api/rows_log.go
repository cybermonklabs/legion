package api

import (
	"context"
	"log/slog"
)

// judgeLog judges a step of POST /api/v2/writes/log: it logs that the step was judged.
func (s *server) judgeLog(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	logStepJudged(step)
	return nil, nil
}

// stepLogHandler is the log handler a judge's logger hands each record.
type stepLogHandler struct{ key string }

func (handler *stepLogHandler) Enabled(context.Context, slog.Level) bool { return true }

// A write on the pool in the Handle of a module log handler that a judge's slog.Logger runs.
// corpus: writes/slog-handler-module-writer
func (handler *stepLogHandler) Handle(ctx context.Context, record slog.Record) error {
	_, err := sharedPool.Exec(ctx, `insert into step_logs (key, message) values ($1, $2)`, handler.key, record.Message)
	return err
}

func (handler *stepLogHandler) WithAttrs([]slog.Attr) slog.Handler { return handler }

func (handler *stepLogHandler) WithGroup(string) slog.Handler { return handler }

// logStepJudged logs through a logger over a stepLogHandler, whose Handle slog runs.
// corpus+: writes/slog-handler-module-writer
func logStepJudged(step ruleStep) {
	slog.New(&stepLogHandler{key: step.key}).Info("step judged")
}
