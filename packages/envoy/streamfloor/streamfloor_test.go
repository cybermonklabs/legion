package streamfloor

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAFloorAdmitsAStartAtOrAboveTheFloorAlone(t *testing.T) {
	t.Parallel()
	floor := Floor{First: 100, Seq: 500}
	for _, row := range []struct {
		start uint64
		want  bool
	}{
		{start: 1, want: false},
		{start: 100, want: false},
		{start: 101, want: false},
		{start: 499, want: false},
		{start: 500, want: true},
		{start: 900, want: true},
	} {
		if got := floor.Admits(row.start); got != row.want {
			t.Errorf("a floor at 500 over a stream whose first sequence is 100 admits a start at %d: %t, want %t", row.start, got, row.want)
		}
	}
	if whole := (Floor{First: 100, Seq: 100}); !whole.Admits(1) || !whole.Admits(100) {
		t.Errorf("a floor at the stream's first sequence 100, a stream within the bounds, refuses a start at 1 or 100, want it to admit every start")
	}
	if (Floor{}).Admits(1) {
		t.Errorf("a floor no read found admits a start at 1, want it to admit nothing")
	}
}

// The stream holds 1,000 messages, 1 through 1,000, of 2,000 bytes each: 2,000,000 bytes.
var thousand = State{Stream: "s", First: 1, Last: 1000, LastTime: time.Unix(10_000, 0), Messages: 1000, Bytes: 2_000_000}

func TestTheByteBoundLeavesTheNewestBytesAfterItByTheMeanMessageSize(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		maxBytes uint64
		want     uint64
		ok       bool
	}{
		{name: "half the bytes: the newest 500 messages", maxBytes: 1_000_000, want: 501, ok: true},
		{name: "one message's bytes", maxBytes: 2_000, want: 1000, ok: true},
		{name: "less than a message's bytes: the next message stored", maxBytes: 1, want: 1001, ok: true},
		{name: "every byte: no bound", maxBytes: 2_000_000},
		{name: "more than every byte: no bound", maxBytes: 3_000_000},
	} {
		got, ok := ByteBound(thousand, row.maxBytes)
		if got != row.want || ok != row.ok {
			t.Errorf("%s: ByteBound is %d, %t; want %d, %t", row.name, got, ok, row.want, row.ok)
		}
	}
}

type fakeStream struct {
	state State
	times map[uint64]time.Time
	reads []string
}

func (f *fakeStream) State(context.Context) (State, error) {
	f.reads = append(f.reads, "state")
	return f.state, nil
}

func (f *fakeStream) SequenceAt(_ context.Context, t time.Time) (uint64, time.Time, bool, error) {
	f.reads = append(f.reads, "start_time")
	for seq := f.state.First; seq <= f.state.Last; seq++ {
		if at, ok := f.times[seq]; ok && !at.Before(t) {
			return seq, at, true, nil
		}
	}
	return 0, time.Time{}, false, nil
}

func (f *fakeStream) TimeAt(_ context.Context, seq uint64) (time.Time, bool, error) {
	f.reads = append(f.reads, "seq")
	at, ok := f.times[seq]
	return at, ok, nil
}

// thousandStream stores message n of thousand at 9,000 s + n s, so a window of 100 s back from
// the newest (10,000 s) starts at message 900.
func thousandStream() *fakeStream {
	times := map[uint64]time.Time{}
	for seq := uint64(1); seq <= 1000; seq++ {
		times[seq] = time.Unix(9_000+int64(seq), 0)
	}
	return &fakeStream{state: thousand, times: times}
}

func TestTheFloorIsTheLaterOfTheWindowAndTheByteBound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		bounds Bounds
		want   Floor
	}{
		{name: "the window is later", bounds: Bounds{Window: 100 * time.Second, Bytes: 1_000_000},
			want: Floor{Stream: "s", First: 1, Seq: 900, At: time.Unix(9_900, 0), Hop: 1}},
		{name: "the byte bound is later", bounds: Bounds{Window: 900 * time.Second, Bytes: 200_000},
			want: Floor{Stream: "s", First: 1, Seq: 901, At: time.Unix(9_901, 0), Hop: 1}},
		{name: "the whole stream fits the bytes", bounds: Bounds{Window: 900 * time.Second, Bytes: 5_000_000},
			want: Floor{Stream: "s", First: 1, Seq: 100, At: time.Unix(9_100, 0), Hop: 8}},
		{name: "a hop is 6,000,000 bytes over 300 reads, of 2,000-byte messages", bounds: Bounds{Window: 900 * time.Second, Bytes: 6_000_000},
			want: Floor{Stream: "s", First: 1, Seq: 100, At: time.Unix(9_100, 0), Hop: 10}},
	} {
		got, err := Read(t.Context(), thousandStream(), row.bounds)
		if err != nil || got != row.want {
			t.Errorf("%s: the floor is %+v (%v), want %+v", row.name, got, err, row.want)
		}
	}
}

func TestAByteBoundTheStreamNoLongerHoldsHasNoStoreTime(t *testing.T) {
	t.Parallel()
	stream := thousandStream()
	delete(stream.times, 901)
	got, err := Read(t.Context(), stream, Bounds{Window: 900 * time.Second, Bytes: 200_000})
	if err != nil || got.Seq != 901 || !got.At.IsZero() {
		t.Fatalf("the floor is %+v (%v), want sequence 901 with no store time", got, err)
	}
}

func TestAnEmptyStreamAdmitsEveryStart(t *testing.T) {
	t.Parallel()
	stream := &fakeStream{state: State{Stream: "s", First: 51, Last: 50}}
	got, err := Read(t.Context(), stream, Default())
	if err != nil || !got.Admits(1) || !got.Admits(51) || !got.Admits(9_999) {
		t.Fatalf("the floor of an empty stream is %+v (%v), want one that admits every start", got, err)
	}
	if len(stream.reads) != 1 {
		t.Fatalf("the floor of an empty stream made the reads %v, want the state alone", stream.reads)
	}
}

func TestAWindowThatFindsNoMessageIsAnError(t *testing.T) {
	t.Parallel()
	stream := thousandStream()
	stream.times = map[uint64]time.Time{}
	if got, err := Read(t.Context(), stream, Default()); !errors.Is(err, ErrStreamMoved) {
		t.Fatalf("a window that found no message gave the floor %+v (%v), want ErrStreamMoved", got, err)
	}
}

func TestTheZeroBoundsAreTheDefault(t *testing.T) {
	t.Parallel()
	times := map[uint64]time.Time{1: time.Unix(0, 0), 2: time.Unix(10_000, 0)}
	stream := &fakeStream{state: State{First: 1, Last: 2, LastTime: time.Unix(10_000, 0), Messages: 2, Bytes: 2}, times: times}
	got, err := Read(t.Context(), stream, Bounds{})
	if err != nil || got.Seq != 1 {
		t.Fatalf("the zero bounds put the floor at %d (%v), want 1: a message 10,000 s older than the newest lies within four hours", got.Seq, err)
	}
	got, err = Read(t.Context(), stream, Bounds{Window: time.Hour, Bytes: 2})
	if err != nil || got.Seq != 2 {
		t.Fatalf("a one-hour window put the floor at %d (%v), want 2", got.Seq, err)
	}
}

func TestACacheServesAFloorForFiveMinutes(t *testing.T) {
	t.Parallel()
	stream := thousandStream()
	var cache Cache
	start := time.Unix(50_000, 0)
	bounds := Bounds{Window: 100 * time.Second, Bytes: 1_000_000}
	first, err := cache.Floor(t.Context(), stream, bounds, start)
	if err != nil || first.Seq != 900 {
		t.Fatalf("the first floor is %+v (%v), want 900", first, err)
	}
	stream.state.LastTime = time.Unix(9_950, 0)
	reads := len(stream.reads)
	if again, err := cache.Floor(t.Context(), stream, bounds, start.Add(5*time.Minute-time.Second)); err != nil || again != first || len(stream.reads) != reads {
		t.Fatalf("4 min 59 s later the cache gave %+v (%v) with %d reads, want the kept floor and no read", again, err, len(stream.reads)-reads)
	}
	if later, err := cache.Floor(t.Context(), stream, bounds, start.Add(5*time.Minute)); err != nil || later.Seq != 850 || len(stream.reads) == reads {
		t.Fatalf("5 min later the cache gave %+v (%v), want a floor read afresh at 850", later, err)
	}
	if other, err := cache.Floor(t.Context(), stream, Bounds{Window: 50 * time.Second, Bytes: 1_000_000}, start.Add(5*time.Minute)); err != nil || other.Seq != 900 {
		t.Fatalf("other bounds gave %+v (%v), want their own floor at 900", other, err)
	}
}
