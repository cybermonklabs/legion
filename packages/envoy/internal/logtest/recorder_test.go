package logtest_test

import (
	"log/slog"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// kept is an attribute as a record keeps it, read by walking the record rather than a rendering:
// its key, and its value, or for a group the attributes the group holds.
type kept struct {
	Key   string
	Value any
	Group []kept
}

// keptAttrs is each attribute record keeps, in its order, each group walked through Value.Group.
func keptAttrs(record slog.Record) []kept {
	var attrs []kept
	record.Attrs(func(attr slog.Attr) bool {
		attrs = append(attrs, keptAttr(attr))
		return true
	})
	return attrs
}

func keptAttr(attr slog.Attr) kept {
	if attr.Value.Kind() != slog.KindGroup {
		return kept{Key: attr.Key, Value: attr.Value.Any()}
	}
	group := []kept{}
	for _, member := range attr.Value.Group() {
		group = append(group, keptAttr(member))
	}
	return kept{Key: attr.Key, Group: group}
}

// value is an attribute holding v, as Value.Any answers it: an int logged is an int64.
func value(key string, v any) kept { return kept{Key: key, Value: v} }

func group(key string, members ...kept) kept { return kept{Key: key, Group: members} }

// requireRecords fails t unless records are, in order, records with the messages, levels and
// attributes want names.
func requireRecords(t *testing.T, records []slog.Record, want ...wantRecord) {
	t.Helper()
	if len(records) != len(want) {
		t.Fatalf("the recorder kept %d records, %v; want %d, %v", len(records), messages(records), len(want), want)
	}
	for i, record := range records {
		if got := (wantRecord{record.Message, record.Level, keptAttrs(record)}); !reflect.DeepEqual(got, want[i]) {
			t.Errorf("record %d is %v; want %v", i, got, want[i])
		}
	}
}

type wantRecord struct {
	Message string
	Level   slog.Level
	Attrs   []kept
}

func messages(records []slog.Record) []string {
	var names []string
	for _, record := range records {
		names = append(names, record.Message)
	}
	return names
}

func TestARecordLoggedThroughWithKeepsWithsAttributesBeforeItsOwn(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	slog.New(&rec).With("a", 1).Info("m", "b", 2)
	requireRecords(t, rec.Records(), wantRecord{"m", slog.LevelInfo, []kept{value("a", int64(1)), value("b", int64(2))}})
}

func TestARecordLoggedThroughWithKeepsItsLevel(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	slog.New(&rec).With("a", 1).Warn("w")
	requireRecords(t, rec.Records(), wantRecord{"w", slog.LevelWarn, []kept{value("a", int64(1))}})
}

// A record handed to a derived handler keeps the time and the caller it was made with, as the
// recorder keeps them for a record handed to it directly.
func TestADerivedHandlersRecordKeepsItsTimeAndCaller(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	at := time.Date(2026, time.January, 2, 3, 4, 5, 6, time.UTC)
	const caller uintptr = 42
	handler := rec.WithAttrs([]slog.Attr{slog.Int("a", 1)}).WithGroup("g")
	if err := handler.Handle(t.Context(), slog.NewRecord(at, slog.LevelInfo, "m", caller)); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	records := rec.Records()
	if len(records) != 1 {
		t.Fatalf("the recorder kept %d records; want 1", len(records))
	}
	if got := records[0]; !got.Time.Equal(at) || got.PC != caller {
		t.Errorf("the record's time and caller are %v and %d; want %v and %d", got.Time, got.PC, at, caller)
	}
}

// A derived logger keeps a record of every level, below Info too, as the recorder itself does.
func TestADerivedLoggerKeepsARecordOfEveryLevel(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	logger := slog.New(&rec).WithGroup("g").With("a", 1)
	logger.Debug("debug")
	logger.Log(t.Context(), slog.LevelDebug-4, "below debug")
	requireRecords(t, rec.Records(),
		wantRecord{"debug", slog.LevelDebug, []kept{group("g", value("a", int64(1)))}},
		wantRecord{"below debug", slog.LevelDebug - 4, []kept{group("g", value("a", int64(1)))}},
	)
}

func TestAGroupHoldsTheAttributesOfLaterWithCallsAndTheRecordsOwn(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	slog.New(&rec).With("a", 1).WithGroup("g").With("c", 3).Info("n", "d", 4)
	requireRecords(t, rec.Records(), wantRecord{"n", slog.LevelInfo, []kept{
		value("a", int64(1)),
		group("g", value("c", int64(3)), value("d", int64(4))),
	}})
}

// slog's handler guide: a group that holds no attribute is left out, and a WithGroup of no name
// or a WithAttrs of no attribute is the handler it was called on.
func TestAGroupThatHoldsNoAttributeIsLeftOut(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	slog.New(&rec).WithGroup("g").Info("bare")
	slog.New(&rec).With("a", 1).WithGroup("g").WithGroup("h").Info("nested")
	slog.New(&rec).WithGroup("g").With("c", 3).Info("held by a With")
	requireRecords(t, rec.Records(),
		wantRecord{"bare", slog.LevelInfo, nil},
		wantRecord{"nested", slog.LevelInfo, []kept{value("a", int64(1))}},
		wantRecord{"held by a With", slog.LevelInfo, []kept{group("g", value("c", int64(3)))}},
	)
	if got := rec.WithGroup(""); got != &rec {
		t.Errorf("WithGroup(\"\") is %#v; want the recorder itself", got)
	}
	if got := rec.WithAttrs(nil); got != &rec {
		t.Errorf("WithAttrs(nil) is %#v; want the recorder itself", got)
	}
}

// The recorder keeps the records of the loggers derived from it beside its own, in the order they
// were written, and two loggers derived from one each keep their own attributes.
func TestTheRecorderKeepsEveryDerivedLoggersRecordsInWriteOrder(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	plain := slog.New(&rec)
	with := plain.With("a", 1)
	grouped := with.WithGroup("g")
	plain.Info("first")
	with.Info("second")
	grouped.Info("third", "d", 4)
	plain.Info("fourth", "b", 2)
	grouped.With("c", 3).Info("fifth")
	grouped.With("e", 5).Info("sixth")
	with.Info("seventh")
	requireRecords(t, rec.Records(),
		wantRecord{"first", slog.LevelInfo, nil},
		wantRecord{"second", slog.LevelInfo, []kept{value("a", int64(1))}},
		wantRecord{"third", slog.LevelInfo, []kept{value("a", int64(1)), group("g", value("d", int64(4)))}},
		wantRecord{"fourth", slog.LevelInfo, []kept{value("b", int64(2))}},
		wantRecord{"fifth", slog.LevelInfo, []kept{value("a", int64(1)), group("g", value("c", int64(3)))}},
		wantRecord{"sixth", slog.LevelInfo, []kept{value("a", int64(1)), group("g", value("e", int64(5)))}},
		wantRecord{"seventh", slog.LevelInfo, []kept{value("a", int64(1))}},
	)
}

// Two loggers derived from one parent keep their own attributes and neither the other's. After
// three With calls the parent's steps leave room in their slice, so a child that wrote its step
// into the parent's slice rather than a slice of its own would show in its sibling's records.
func TestSiblingLoggersOfOneParentKeepOnlyTheirOwnAttributes(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	parent := slog.New(&rec).With("a", 1).With("b", 2).With("c", 3)
	x := parent.With("x", 1)
	y := parent.With("y", 2)
	x.Info("x")
	y.Info("y")
	requireRecords(t, rec.Records(),
		wantRecord{"x", slog.LevelInfo, []kept{value("a", int64(1)), value("b", int64(2)), value("c", int64(3)), value("x", int64(1))}},
		wantRecord{"y", slog.LevelInfo, []kept{value("a", int64(1)), value("b", int64(2)), value("c", int64(3)), value("y", int64(2))}},
	)
}

// A With of three pairs leaves room in its slice, where a With of one pair leaves none, so a record
// whose attribute was written into that room would show the next record's attribute in its group.
func TestEachRecordOfALoggerWithAGroupKeepsItsOwnAttributes(t *testing.T) {
	t.Parallel()
	var rec logtest.Recorder
	logger := slog.New(&rec).WithGroup("g").With("c1", 1, "c2", 2, "c3", 3)
	logger.Info("one", "d", 1)
	logger.Info("two", "d", 2)
	requireRecords(t, rec.Records(),
		wantRecord{"one", slog.LevelInfo, []kept{
			group("g", value("c1", int64(1)), value("c2", int64(2)), value("c3", int64(3)), value("d", int64(1))),
		}},
		wantRecord{"two", slog.LevelInfo, []kept{
			group("g", value("c1", int64(1)), value("c2", int64(2)), value("c3", int64(3)), value("d", int64(2))),
		}},
	)
}

// Goroutines logging through one derived logger at once lose no record and mix no attribute of
// one record into another's; each goroutine's records are kept in the order it wrote them.
func TestGoroutinesLoggingThroughOneDerivedLoggerKeepEveryRecord(t *testing.T) {
	t.Parallel()
	const goroutines, each = 16, 64
	var rec logtest.Recorder
	logger := slog.New(&rec).With("a", 1).WithGroup("g")
	var wg sync.WaitGroup
	for goroutine := range goroutines {
		wg.Go(func() {
			for index := range each {
				logger.Info("concurrent", "goroutine", goroutine, "index", index)
			}
		})
	}
	testwait.Returns(t, "every goroutine's last record", wg.Wait)

	records := rec.Records()
	if len(records) != goroutines*each {
		t.Fatalf("the recorder kept %d records; want %d", len(records), goroutines*each)
	}
	next := make([]int64, goroutines)
	for i, record := range records {
		attrs := keptAttrs(record)
		if len(attrs) != 2 || len(attrs[1].Group) != 2 {
			t.Fatalf("record %d holds %v; want a and the group g holding goroutine and index", i, attrs)
		}
		goroutine, ok := attrs[1].Group[0].Value.(int64)
		if !ok || goroutine < 0 || goroutine >= goroutines {
			t.Fatalf("record %d holds %v; want its group's first attribute a goroutine below %d", i, attrs, goroutines)
		}
		want := []kept{value("a", int64(1)), group("g", value("goroutine", goroutine), value("index", next[goroutine]))}
		if !reflect.DeepEqual(attrs, want) {
			t.Fatalf("record %d holds %v; want %v", i, attrs, want)
		}
		next[goroutine]++
	}
}
