package logging

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
)

// TestEventlinesHandlerWritesARecordAsTheCloudHandlerDoes: eventline imports no package of this
// module, so it writes its lines through a handler of its own, and Cloud Logging must read them as
// it reads NewCloudHandler's. Given one record, stamped outside UTC with nanoseconds and carrying a
// string, an unsigned and a signed number as a line does, the two write the same bytes: time,
// severity, message and keys.
func TestEventlinesHandlerWritesARecordAsTheCloudHandlerDoes(t *testing.T) {
	t.Parallel()
	stamped := time.Date(2026, 12, 22, 9, 30, 15, 123456789, time.FixedZone("UTC+2", 2*60*60))
	record := slog.NewRecord(stamped, slog.LevelInfo, "envoy.delivery", 0)
	record.AddAttrs(
		slog.String("event", "envoy.delivery"),
		slog.String("lifetime_id", "0123456789abcdef0123456789abcdef"),
		slog.Uint64("line", 7),
		slog.Int("body_bytes", 812),
		slog.String("recipient", "ses_a"),
	)
	var cloud, line byteLog
	if err := NewCloudHandler(&cloud).Handle(context.Background(), record); err != nil {
		t.Fatalf("NewCloudHandler's Handle: %v", err)
	}
	if err := eventline.NewHandler(&line).Handle(context.Background(), record); err != nil {
		t.Fatalf("eventline.NewHandler's Handle: %v", err)
	}
	if got, want := string(line.Bytes()), string(cloud.Bytes()); got != want {
		t.Fatalf("eventline's handler wrote\n%s\nNewCloudHandler wrote\n%s", got, want)
	}
}
