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

// NewWithWriter is New for lines that go to w. A line holds at most the first 4 KiB of each text and
// the first 16 KiB of each list, so that whoever sent them does not choose how long the mask of the
// line holds the log's lock. A text is masked before it is cut, and what is left out is counted. A
// value whose JSON is over 32 KiB after that leaves its type and the length of its JSON alone.
func NewWithWriter(machineID string, w io.Writer, opts ...Option) *Logger {
	o := options{level: slog.LevelInfo}
	for _, opt := range opts {
		opt(&o)
	}
	logger := NewWithHandler(machineID, slog.NewJSONHandler(maskJSON(w), &slog.HandlerOptions{Level: o.level, ReplaceAttr: boundAttr}))
	if o.instance != "" {
		logger.ids = append(logger.ids, slog.String("instance", o.instance))
	}
	return logger
}

// NewWithHandler is New for a process that writes every line through one handler, which decides
// the level.
func NewWithHandler(machineID string, handler slog.Handler) *Logger {
	return &Logger{ids: []slog.Attr{slog.String("machine_id", machineID)}, logger: slog.New(handler)}
}

// NewCloudHandler writes each record from INFO up as one JSON object in the form Cloud Logging
// reads: time, severity and message, then the attributes. A top-level attribute that a caller names
// time, level, msg, severity or message is written as attr_<name>, because JSON readers disagree on
// an object that names a member twice.
//
// credentialform.Mark stands in the place of each credential of a known form in a string of the
// line, whether the message, an attribute's key or any part of its value, bytes written as base64
// included. The encoded line is what is masked, since only that holds what a value's own MarshalJSON
// or a field deep in a struct writes. Each string is read decoded, since an escape can hide a part of
// a credential, and by itself, since a PEM key whose end is cut off runs to the end of its own text.
// A string with no credential stays byte for byte as slog wrote it. A string with one is encoded
// again, so a character that was escaped without need, such as < written as \u003c, is written as
// itself.
func NewCloudHandler(w io.Writer) slog.Handler { return NewCloudHandlerReplacing(w, nil) }

// NewCloudHandlerReplacing is NewCloudHandler with each attribute of its line, the severity and the
// message included, passed through replace, as slog.HandlerOptions.ReplaceAttr is called.
func NewCloudHandlerReplacing(w io.Writer, replace func(groups []string, attr slog.Attr) slog.Attr) slog.Handler {
	attr := cloudAttr
	if replace != nil {
		attr = func(groups []string, a slog.Attr) slog.Attr { return replace(groups, cloudAttr(groups, a)) }
	}
	return cloudHandler{Handler: slog.NewJSONHandler(maskJSON(w), &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: attr})}
}

// NewCloudHandlerThrough is NewCloudHandler for a program that has a mask of its own. mask makes the
// writer that applies it, and each line passes that writer before credentials are masked in it, so
// mask reads the line as slog wrote it. In the other order a credential could take in the first
// letters of a secret directly behind it, and mask would no longer find the rest of that secret.
//
// The writer must write each line as whole JSON, as logmask.Writer does, which writes
// logmask.NotJSON for a line that is none. The mask of credentials reads each string to the quotation
// mark that closes it, and never returns from a string that has none.
func NewCloudHandlerThrough(w io.Writer, mask func(io.Writer) io.Writer) slog.Handler {
	return cloudHandler{Handler: slog.NewJSONHandler(mask(maskJSON(w)), cloudOptions)}
}

var cloudOptions = &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: cloudAttr}

type cloudHandler struct {
	slog.Handler
	grouped bool
}

func (h cloudHandler) Handle(ctx context.Context, record slog.Record) error {
	if h.grouped {
		return h.Handler.Handle(ctx, record)
	}
	attrs := make([]slog.Attr, 0, record.NumAttrs())
	record.Attrs(func(a slog.Attr) bool {
		attrs = append(attrs, a)
		return true
	})
	renamed := slog.NewRecord(record.Time, record.Level, record.Message, record.PC)
	renamed.AddAttrs(besideLineMembers(attrs)...)
	return h.Handler.Handle(ctx, renamed)
}

func (h cloudHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if !h.grouped {
		attrs = besideLineMembers(attrs)
	}
	return cloudHandler{Handler: h.Handler.WithAttrs(attrs), grouped: h.grouped}
}

func (h cloudHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	if !h.grouped {
		name = besideLineMember(name)
	}
	return cloudHandler{Handler: h.Handler.WithGroup(name), grouped: true}
}

func besideLineMembers(attrs []slog.Attr) []slog.Attr {
	renamed := make([]slog.Attr, len(attrs))
	for i, a := range attrs {
		if a.Key == "" {
			if a.Value = a.Value.Resolve(); a.Value.Kind() == slog.KindGroup {
				a.Value = slog.GroupValue(besideLineMembers(a.Value.Group())...)
			}
		}
		a.Key = besideLineMember(a.Key)
		renamed[i] = a
	}
	return renamed
}

func besideLineMember(name string) string {
	switch name {
	case slog.TimeKey, slog.LevelKey, slog.MessageKey, "severity", "message":
		return "attr_" + name
	}
	return name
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
