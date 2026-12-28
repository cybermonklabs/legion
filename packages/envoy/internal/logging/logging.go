package logging

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"time"
)

type Logger struct {
	ids    []slog.Attr
	logger *slog.Logger
}

type Option func(*options)

type options struct {
	instance string
	level    slog.Level
}

func WithInstance(instance string) Option {
	return func(o *options) { o.instance = instance }
}

func WithLevel(level slog.Level) Option {
	return func(o *options) { o.level = level }
}

func New(machineID string, opts ...Option) *Logger {
	return NewWithWriter(machineID, os.Stderr, opts...)
}

func NewWithWriter(machineID string, w io.Writer, opts ...Option) *Logger {
	o := options{level: slog.LevelInfo}
	for _, opt := range opts {
		opt(&o)
	}
	return NewWithHandler(machineID, slog.NewJSONHandler(w, &slog.HandlerOptions{Level: o.level}), opts...)
}

// NewWithHandler is New writing through handler, for a process whose every line goes through one
// handler: Dispatch builds its CI reconcile's logger over its default's (NewCloudHandler), so
// those lines carry the same keys and severity as the rest of its log, with machine_id, instance
// and ts as New's carry them. The handler decides the level, so WithLevel has no effect here.
func NewWithHandler(machineID string, handler slog.Handler, opts ...Option) *Logger {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	ids := []slog.Attr{slog.String("machine_id", machineID)}
	if o.instance != "" {
		ids = append(ids, slog.String("instance", o.instance))
	}
	return &Logger{ids: ids, logger: slog.New(handler)}
}

func NewCloudHandler(w io.Writer) slog.Handler {
	return slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: cloudAttr})
}

func cloudAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 {
		switch a.Key {
		case slog.TimeKey:
			if a.Value.Kind() == slog.KindTime {
				a.Value = slog.TimeValue(a.Value.Time().UTC())
			}
			return a
		case slog.LevelKey:
			if level, ok := a.Value.Any().(slog.Level); ok {
				return slog.String("severity", cloudSeverity(level))
			}
		case slog.MessageKey:
			return slog.Attr{Key: "message", Value: a.Value}
		}
	}
	if a.Value.Kind() == slog.KindDuration {
		a.Value = slog.StringValue(a.Value.Duration().String())
	}
	return a
}

func cloudSeverity(level slog.Level) string {
	switch {
	case level < slog.LevelInfo:
		return "DEBUG"
	case level < slog.LevelWarn:
		return "INFO"
	case level < slog.LevelError:
		return "WARNING"
	default:
		return "ERROR"
	}
}

func (l *Logger) Slog() *slog.Logger {
	return slog.New(l.logger.Handler().WithAttrs(l.ids))
}

func (l *Logger) LogEvent(level slog.Level, msg string, attrs ...slog.Attr) {
	all := make([]slog.Attr, 0, len(l.ids)+1+len(attrs))
	all = append(all, l.ids...)
	all = append(all, slog.String("ts", time.Now().UTC().Format(time.RFC3339Nano)))
	all = append(all, attrs...)
	l.logger.LogAttrs(context.Background(), level, msg, all...)
}

func (l *Logger) Info(msg string, attrs ...slog.Attr) {
	l.LogEvent(slog.LevelInfo, msg, attrs...)
}

func (l *Logger) Warn(msg string, attrs ...slog.Attr) {
	l.LogEvent(slog.LevelWarn, msg, attrs...)
}

func (l *Logger) Error(msg string, attrs ...slog.Attr) {
	l.LogEvent(slog.LevelError, msg, attrs...)
}

func (l *Logger) DeliveryLog(level slog.Level, msg string, sessionID, topic, eventID, status string, attrs ...slog.Attr) {
	deliveryAttrs := []slog.Attr{
		slog.String("session_id", sessionID),
		slog.String("topic", topic),
		slog.String("event_id", eventID),
		slog.String("delivery_status", status),
	}
	deliveryAttrs = append(deliveryAttrs, attrs...)
	l.LogEvent(level, msg, deliveryAttrs...)
}

func RawJSON(data map[string]interface{}) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = os.Stderr.Write(append(b, '\n'))
	return err
}
