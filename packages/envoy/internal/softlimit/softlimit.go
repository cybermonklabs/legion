// Package softlimit is the admission of a writer of a stream whose bytes above a soft limit S, up
// to the stream's hard limit, are a reserve kept for settling writes: every ordinary write stops at
// S, and a settling write is stored from the reserve. It is the one implementation of that
// admission, which fan-out's partition owners and the role service both call.
//
// # Ordinary admission
//
// A Writer is one declared writer of one stream: each replica or partition owner that writes the
// stream is one, and makes its own. It reads the stream's stored bytes from the stream's leader at
// least once a second (Run, Read). It admits an ordinary write only while its newest reading, plus
// its own unreflected bytes, plus the write's stored size with NATS's stored-byte overhead
// (StoredSize), stays at or below S. A missing reading refuses the write, and so does a reading
// older than τ, the reading age, and a write that would carry the writer's unreflected bytes past
// B_w, the most it may hold.
//
// A reading's age is measured on the writer's own monotonic clock from the instant the writer sent
// its request, never from the answer's arrival, and divided by 1-ρ, where ρ is the declared rate
// error of that clock: a clock that runs slow by ρ measures at least 1-ρ of the true time, so the age
// the writer weighs is never younger than the true one. Go's time.Now carries the monotonic reading
// and time.Since subtracts by it, so a step of the wall clock moves no age.
//
// A write is unreflected from its admission until a reading that started after its
// acknowledgement (Write.Stored). A publication whose answer never came stays counted until it is
// resolved: by its retry, a later admission under the same id, which takes its place in the count
// once admitted, since the stream's duplicate window keeps two publications of one id to one stored
// message; or by its writer, which reports what a read-back or a verified duplicate answer showed
// (Write.Stored, Write.NotStored). A write the stream refused leaves the count at once
// (Write.NotStored).
//
// # Settling writes
//
// A settling write is admitted at once, with no reading, and counts in no writer's unreflected
// bytes: the stream's reserve above S holds it, up to the hard limit, which the stream enforces
// itself, refusing a message past it.
//
// # Refusals
//
// A refused admission is a *Refusal, which errors.Is matches to ErrRefused and to its cause. Its
// caller publishes nothing, keeps the write's source unsettled, and admits the same write again
// later, once a reading shows room.
package softlimit

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// ReadEvery is how often Run reads the stream's bytes from its leader: at least once a second.
const ReadEvery = time.Second

// Class is how a write is admitted.
type Class string

const (
	// Ordinary is a write that stops at the stream's soft limit and never uses its reserve.
	Ordinary Class = "ordinary"
	// Settling is a write stored from the stream's reserve, past the soft limit and up to the hard
	// limit.
	Settling Class = "settling"
)

// Settings are a writer's bounds, each required.
type Settings struct {
	// SoftLimit is S, the stream's soft limit in bytes.
	SoftLimit uint64
	// ReadingAge is τ, the oldest reading a write may be admitted under.
	ReadingAge time.Duration
	// ClockRateError is ρ, the declared rate error of the writer's monotonic clock: at least 0 and
	// below 1.
	ClockRateError float64
	// WriterBytes is B_w, the most unreflected bytes the writer holds.
	WriterBytes uint64
}

// Check refuses settings with a bound missing or out of its range, naming it.
func (s Settings) Check() error {
	switch {
	case s.SoftLimit == 0:
		return errors.New("softlimit: no soft limit S")
	case s.ReadingAge <= 0:
		return fmt.Errorf("softlimit: the reading age τ is %s, not above 0", s.ReadingAge)
	case !(s.ClockRateError >= 0 && s.ClockRateError < 1):
		return fmt.Errorf("softlimit: the clock rate error ρ is %v, not at least 0 and below 1", s.ClockRateError)
	case s.WriterBytes == 0:
		return errors.New("softlimit: no writer bytes B_w")
	}
	return nil
}

// Reader reads a stream's stored bytes from its leader.
type Reader func(ctx context.Context) (uint64, error)

// LeaderBytes is the Reader of stream through js: the stream's information request, which the
// stream's leader answers, read for the stream's stored bytes. ctx bounds it; one with no deadline
// is bounded by js's DefaultTimeout, as nats.go bounds every request of js.
func LeaderBytes(js jetstream.JetStream, stream string) Reader {
	return func(ctx context.Context) (uint64, error) {
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, js.Options().DefaultTimeout)
			defer cancel()
		}
		s, err := js.Stream(ctx, stream)
		if err != nil {
			return 0, err
		}
		return s.CachedInfo().State.Bytes, nil
	}
}

// StoredSize is the bytes a stream takes for a message of subject, header and data, the size a
// write is admitted by. nats-server's file store keeps each message as one record: its length,
// sequence, time and subject length, the subject, the header's length where it has a header, the
// header, the data and a hash, 30 bytes beside subject and data, 34 with a header (fileStoreMsgSize,
// nats-server v2.15.1), and a stream's stored bytes are the sum of its records. The header counts as
// nats.go sends it: NATS/1.0 and CRLF, a line "<key>: <value>" and CRLF for each value, and a CRLF;
// nats.go trims each value's surrounding space, so the size never counts fewer bytes than are
// sent. A memory store takes fewer bytes for the same message, so the size bounds both.
func StoredSize(subject string, header nats.Header, data []byte) uint64 {
	size := uint64(30 + len(subject) + len(data))
	if len(header) == 0 {
		return size
	}
	size += 4 + uint64(len("NATS/1.0\r\n")+len("\r\n"))
	for key, values := range header {
		for _, value := range values {
			size += uint64(len(key) + len(": ") + len(value) + len("\r\n"))
		}
	}
	return size
}

// The causes of a refusal, each matched by errors.Is beside ErrRefused.
var (
	// ErrRefused is matched by every refused admission.
	ErrRefused = errors.New("softlimit: the write is refused")
	// ErrNoReading is a refusal with no reading of the stream's bytes yet.
	ErrNoReading = errors.New("softlimit: no reading of the stream's bytes")
	// ErrStaleReading is a refusal under a newest reading older than τ.
	ErrStaleReading = errors.New("softlimit: the newest reading is older than the reading age")
	// ErrWriterBytes is a refusal of a write that would carry the writer's unreflected bytes past
	// B_w.
	ErrWriterBytes = errors.New("softlimit: the write would carry the writer's unreflected bytes past its writer bytes")
	// ErrSoftLimit is a refusal of a write that would carry the newest reading, the writer's
	// unreflected bytes and its own stored size past S.
	ErrSoftLimit = errors.New("softlimit: the write would pass the stream's soft limit")
)

// Refusal is an ordinary write the writer refused: its cause, and what the writer weighed.
type Refusal struct {
	Stream string
	// Cause is ErrNoReading, ErrStaleReading, ErrWriterBytes or ErrSoftLimit.
	Cause error
	// Reading is the newest reading's bytes, and Age its age as the writer weighs it; both 0 with
	// no reading. ReadErr is the error of the writer's last read, where it failed.
	Reading uint64
	Age     time.Duration
	ReadErr error
	// Unreflected is the writer's unreflected bytes the write is weighed beside, and Size the
	// write's stored size.
	Unreflected, Size uint64
	Settings          Settings
}

func (r *Refusal) Error() string {
	text := fmt.Sprintf("softlimit: %s refused a write of %d bytes beside %d unreflected (B_w %d) under a reading of %d bytes %s old (S %d, τ %s): %v",
		r.Stream, r.Size, r.Unreflected, r.Settings.WriterBytes, r.Reading, r.Age, r.Settings.SoftLimit, r.Settings.ReadingAge, r.Cause)
	if r.ReadErr != nil {
		text += fmt.Sprintf("; its last read failed: %v", r.ReadErr)
	}
	return text
}

// Unwrap is ErrRefused and the refusal's Cause.
func (r *Refusal) Unwrap() []error { return []error{ErrRefused, r.Cause} }

// Fill is a writer's newest reading of its stream, which the stream's fill series reads: it
// reaches the alert at S.
type Fill struct {
	Stream    string
	SoftLimit uint64
	// Read is whether the writer holds a reading; Bytes is its stored bytes, and Age its age as
	// the writer weighs it.
	Read  bool
	Bytes uint64
	Age   time.Duration
}

// Ratio is the reading's bytes over S: 1 at the soft limit.
func (f Fill) Ratio() float64 { return float64(f.Bytes) / float64(f.SoftLimit) }

// AtAlert reports whether the reading has reached S.
func (f Fill) AtAlert() bool { return f.Read && f.Bytes >= f.SoftLimit }

// Writer is one declared writer's admission of one stream. Its methods may be called from any
// goroutine.
type Writer struct {
	stream   string
	settings Settings
	read     Reader

	mu sync.Mutex
	// newest is the newest reading, nil before the first; readErr is the last read's error, nil
	// after one that succeeded.
	newest  *reading
	readErr error
	// counted are the ordinary writes whose bytes are unreflected: admitted with no answer yet, or
	// stored and awaiting a reading that started after; unreflected is the sum of their sizes.
	counted     []*Write
	unreflected uint64
	// unanswered is each counted write admitted under an id that has no answer yet, by that id.
	unanswered map[string]*Write
}

// reading is one reading of the stream's bytes and the instant its request was sent, which
// carries Go's monotonic reading.
type reading struct {
	bytes uint64
	sent  time.Time
}

// New is a writer of stream under settings that reads the stream's bytes through read.
func New(stream string, settings Settings, read Reader) (*Writer, error) {
	if stream == "" {
		return nil, errors.New("softlimit: a writer of no stream")
	}
	if read == nil {
		return nil, fmt.Errorf("softlimit: a writer of %s with no reader", stream)
	}
	if err := settings.Check(); err != nil {
		return nil, fmt.Errorf("softlimit: a writer of %s: %w", stream, err)
	}
	return &Writer{stream: stream, settings: settings, read: read, unanswered: map[string]*Write{}}, nil
}

// Stream is the stream the writer admits writes to.
func (w *Writer) Stream() string { return w.stream }

// Run reads the stream's bytes at once and each ReadEvery after, until ctx ends, and returns
// ctx's error. A read that fails leaves the newest reading as it was, to age until a read
// succeeds; the refusals it causes carry its error.
func (w *Writer) Run(ctx context.Context) error {
	ticks := time.NewTicker(ReadEvery)
	defer ticks.Stop()
	for {
		_ = w.Read(ctx)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticks.C:
		}
	}
}

// Read reads the stream's bytes once and takes the reading as the newest, unless a reading whose
// request was sent later is newer already: the instant it sends the request is the reading's, so
// its age counts the request's way to the leader and the answer's way back. A reading sent at the
// same instant as the newest replaces it, as the later answer. Every stored write acknowledged
// before that instant is reflected in the reading and leaves the count.
func (w *Writer) Read(ctx context.Context) error {
	sent := time.Now()
	bytes, err := w.read(ctx)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.readErr = fmt.Errorf("softlimit: read %s's bytes from its leader: %w", w.stream, err)
		return w.readErr
	}
	w.readErr = nil
	if w.newest != nil && sent.Before(w.newest.sent) {
		return nil
	}
	w.newest = &reading{bytes: bytes, sent: sent}
	kept := w.counted[:0]
	for _, write := range w.counted {
		if write.state == stored && write.storedAt.Before(sent) {
			w.unreflected -= write.size
			write.state = reflected
			continue
		}
		kept = append(kept, write)
	}
	clear(w.counted[len(kept):])
	w.counted = kept
	return nil
}

// Fill is the writer's newest reading.
func (w *Writer) Fill() Fill {
	w.mu.Lock()
	defer w.mu.Unlock()
	f := Fill{Stream: w.stream, SoftLimit: w.settings.SoftLimit}
	if w.newest != nil {
		f.Read, f.Bytes, f.Age = true, w.newest.bytes, w.ageLocked()
	}
	return f
}

// Unreflected is the bytes of the writer's ordinary writes that no reading reflects yet.
func (w *Writer) Unreflected() uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unreflected
}

// ageLocked is the newest reading's age as the writer weighs it: the monotonic time since its
// request was sent, divided by 1-ρ.
func (w *Writer) ageLocked() time.Duration {
	elapsed := float64(time.Since(w.newest.sent)) / (1 - w.settings.ClockRateError)
	if elapsed >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(elapsed)
}

// Admit admits a write of class whose stored size is size, and answers its Write, through which
// its caller reports the publication's answer; an ordinary write it refuses answers a *Refusal.
// id is the write's Nats-Msg-Id, "" for a write with none: an ordinary write admitted under the id
// of a counted write with no answer yet is that write's retry, weighed with the earlier one's bytes
// set aside, and once admitted it takes the earlier one's place in the count. A refused retry leaves
// the earlier write counted.
func (w *Writer) Admit(class Class, id string, size uint64) (*Write, error) {
	switch class {
	case Settling:
		return &Write{class: Settling}, nil
	case Ordinary:
	default:
		return nil, fmt.Errorf("softlimit: %s takes no write of class %q", w.stream, class)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	earlier := w.unanswered[id]
	beside := w.unreflected
	if earlier != nil {
		beside -= earlier.size
	}
	if err := w.refusalLocked(beside, size); err != nil {
		return nil, err
	}
	if earlier != nil {
		w.dropLocked(earlier)
	}
	write := &Write{w: w, class: Ordinary, id: id, size: size}
	w.counted = append(w.counted, write)
	w.unreflected += size
	if id != "" {
		w.unanswered[id] = write
	}
	return write, nil
}

// refusalLocked is the refusal of an ordinary write of size beside unreflected bytes, or nil where
// the writer admits it.
func (w *Writer) refusalLocked(beside, size uint64) error {
	r := &Refusal{Stream: w.stream, Unreflected: beside, Size: size, Settings: w.settings, ReadErr: w.readErr}
	if w.newest == nil {
		r.Cause = ErrNoReading
		return r
	}
	r.Reading, r.Age = w.newest.bytes, w.ageLocked()
	switch {
	case r.Age > w.settings.ReadingAge:
		r.Cause = ErrStaleReading
	case sum(beside, size) > w.settings.WriterBytes:
		r.Cause = ErrWriterBytes
	case sum(sum(r.Reading, beside), size) > w.settings.SoftLimit:
		r.Cause = ErrSoftLimit
	default:
		return nil
	}
	return r
}

// sum is a+b, or the largest uint64 where it would overflow.
func sum(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// dropLocked takes write out of the count.
func (w *Writer) dropLocked(write *Write) {
	for i, counted := range w.counted {
		if counted == write {
			w.counted = append(w.counted[:i], w.counted[i+1:]...)
			w.unreflected -= write.size
			break
		}
	}
	if w.unanswered[write.id] == write {
		delete(w.unanswered, write.id)
	}
	write.state = released
}

// writeState is where an ordinary write is in its count.
type writeState int

const (
	// unanswered is admitted, with no answer yet: counted until resolved.
	unanswered writeState = iota
	// stored is acknowledged: counted until a reading that started after storedAt.
	stored
	// reflected is stored and reflected in a reading; released is not stored, or replaced by its
	// retry. Neither is counted.
	reflected
	released
)

// Write is one admitted write, through which its caller reports the publication's answer. A
// settling write is counted nowhere, so its reports change nothing.
type Write struct {
	w     *Writer
	class Class
	id    string
	size  uint64
	// state and storedAt are guarded by w's lock.
	state    writeState
	storedAt time.Time
}

// Stored reports the write stored: the stream acknowledged it, or a duplicate answer was verified
// to be this write's own message, or a read-back found it. It stays counted until a reading that
// started after this call.
func (wr *Write) Stored() {
	if wr.class != Ordinary {
		return
	}
	wr.w.mu.Lock()
	defer wr.w.mu.Unlock()
	if wr.state != unanswered {
		return
	}
	wr.state, wr.storedAt = stored, time.Now()
	if wr.w.unanswered[wr.id] == wr {
		delete(wr.w.unanswered, wr.id)
	}
}

// NotStored reports the write not stored: the stream refused it, or answered it as a duplicate
// of a message that is not its own, or a read-back found it absent. It leaves the count at once.
func (wr *Write) NotStored() {
	if wr.class != Ordinary {
		return
	}
	wr.w.mu.Lock()
	defer wr.w.mu.Unlock()
	if wr.state != unanswered {
		return
	}
	wr.w.dropLocked(wr)
}
