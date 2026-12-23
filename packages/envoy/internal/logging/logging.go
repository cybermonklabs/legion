package logging

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"time"
)

// Logger wraps slog with structured JSON output.
type Logger struct {
	// ids are the attributes every line carries ahead of its own: machine_id, then instance when
	// the logger was built with one (WithInstance).
	ids    []slog.Attr
	logger *slog.Logger
}

// Option configures a Logger New, NewWithWriter or NewWithHandler builds.
type Option func(*options)

type options struct {
	instance string
}

// WithInstance adds an instance attribute, beside machine_id, to every line the logger writes:
// which process of the machine wrote it, where several run for one machine id. An empty instance
// adds none.
func WithInstance(instance string) Option {
	return func(o *options) { o.instance = instance }
}

// New creates a new structured logger with the given machine ID.
func New(machineID string, opts ...Option) *Logger {
	return NewWithWriter(machineID, os.Stderr, opts...)
}

// NewWithWriter is New writing to w instead of stderr, so a test can read the lines back.
func NewWithWriter(machineID string, w io.Writer, opts ...Option) *Logger {
	return NewWithHandler(machineID, slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo}), opts...)
}

// NewWithHandler is New writing through handler, for a process whose every line goes through one
// handler: Dispatch builds its CI reconcile's logger over its default's (NewCloudHandler), so
// those lines carry the same keys and severity as the rest of its log, with machine_id, instance
// and ts as New's carry them.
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

// NewCloudHandler is the handler for a process whose stderr Cloud Logging reads, as the secrets
// broker's and Dispatch's are: one JSON object per line, at INFO and above, in the shape Cloud
// Logging turns into a structured entry. The level is written as severity in Cloud Logging's
// LogSeverity names, so an entry's severity is its level and not the stream's; the message is
// written as message; time is RFC 3339 with nanoseconds, in UTC; and every attribute is a field
// of its own. A time.Duration attribute is written as Go's duration string (1m30s), not as slog's
// integer nanoseconds, so a reader of the log reads the duration a person would.
func NewCloudHandler(w io.Writer) slog.Handler {
	return slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: cloudAttr})
}

// cloudAttr is NewCloudHandler's ReplaceAttr. Of the three built-in keys, level and msg are
// renamed (severity, message) and time is kept and converted to UTC, each only outside a group,
// where slog passes them, so an attribute of the same name inside a group is left alone.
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

// cloudSeverity is the LogSeverity name of a slog level: each of slog's four levels has its own,
// and a level between two of them takes the name of the one below it, as slog's own Level.String
// does (INFO+2 is INFO, not WARNING).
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

// Slog is this logger as a plain *slog.Logger carrying the machine id and instance, to hand to a
// package that takes one (store.WithLogger). Its records go through the wrapper's own handler,
// so a query keyed on the message, machine_id or instance finds them both. It carries no ts
// attribute: the JSON handler already stamps every record with time, and only the wrapper's own
// calls add the duplicate.
//
// It is not for slog.SetDefault. That would also route the stdlib log package into this handler,
// and the deployed CloudWatch metric filters for publish failures, webhook refusals and dropped
// stream subjects are space-delimited text patterns anchored on that package's date and time
// prefix. The handler for slog.SetDefault is NewCloudHandler's, which the secrets broker and
// Dispatch install, since Cloud Logging reads their stderr.
func (l *Logger) Slog() *slog.Logger {
	return slog.New(l.logger.Handler().WithAttrs(l.ids))
}

// LogEvent logs a structured event with required fields.
func (l *Logger) LogEvent(level slog.Level, msg string, attrs ...slog.Attr) {
	all := make([]slog.Attr, 0, len(l.ids)+1+len(attrs))
	all = append(all, l.ids...)
	all = append(all, slog.String("ts", time.Now().UTC().Format(time.RFC3339Nano)))
	all = append(all, attrs...)
	l.logger.LogAttrs(context.Background(), level, msg, all...)
}

// Info logs an info-level event.
func (l *Logger) Info(msg string, attrs ...slog.Attr) {
	l.LogEvent(slog.LevelInfo, msg, attrs...)
}

// Warn logs a warning-level event.
func (l *Logger) Warn(msg string, attrs ...slog.Attr) {
	l.LogEvent(slog.LevelWarn, msg, attrs...)
}

// Error logs an error-level event.
func (l *Logger) Error(msg string, attrs ...slog.Attr) {
	l.LogEvent(slog.LevelError, msg, attrs...)
}

// DeliveryLog logs a delivery event with status.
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

// RawJSON writes raw JSON to stderr (for compatibility with existing patterns).
// This is used when we need to emit JSON without slog's automatic formatting.
func RawJSON(data map[string]interface{}) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = os.Stderr.Write(append(b, '\n'))
	return err
}
