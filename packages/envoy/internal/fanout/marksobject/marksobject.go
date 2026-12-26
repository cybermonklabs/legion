// Package marksobject reads the stack's marks-on object, the Cloud Storage object the turn-on step
// creates at a stack's first turn-on, which ENVOY_MARKS_ON_OBJECT names: fan-out takes
// envoy_fanout's mark-family keys as its own, and creates wake-key, only where it reads present.
package marksobject

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/storage"
	"google.golang.org/api/option"

	"github.com/sjawhar/envoy/clock"
)

// State is what a read of the marks-on object answers.
type State int

const (
	// None is the setting none: the stack has no marks-on object, which reads as one absent.
	None State = iota + 1
	// Present is the object found.
	Present
	// Absent is the object not found: Cloud Storage answered 404.
	Absent
)

func (s State) String() string {
	switch s {
	case None:
		return "none"
	case Present:
		return "present"
	case Absent:
		return "absent"
	}
	return fmt.Sprintf("State(%d)", int(s))
}

// SettingNone is the value of ENVOY_MARKS_ON_OBJECT for a stack that has no marks-on object.
const SettingNone = "none"

// AbsentEvery is the most often a Reader reads an object its last read found absent.
const AbsentEvery = time.Minute

// ReadTimeout is the longest one storage read of the object runs, in real time: the Cloud Storage
// client retries a 503 until its context ends, so a read under a caller's longer-lived context would
// otherwise wait as long as the storage fails.
const ReadTimeout = 5 * time.Second

// ErrNoSetting is a read under an empty or missing ENVOY_MARKS_ON_OBJECT, which is a failed read,
// never none, since a setting that failed to render must not read as a stack that never turned
// marks on.
var ErrNoSetting = errors.New("marksobject: ENVOY_MARKS_ON_OBJECT is empty or missing")

// Setting is ENVOY_MARKS_ON_OBJECT parsed: None, or the object's Bucket and Name.
type Setting struct {
	None         bool
	Bucket, Name string
}

// ParseSetting parses value, none or gs://<bucket>/<name>; an empty value is ErrNoSetting.
func ParseSetting(value string) (Setting, error) {
	switch {
	case value == "":
		return Setting{}, ErrNoSetting
	case value == SettingNone:
		return Setting{None: true}, nil
	}
	rest, ok := strings.CutPrefix(value, "gs://")
	bucket, name, found := strings.Cut(rest, "/")
	if !ok || !found || bucket == "" || name == "" {
		return Setting{}, fmt.Errorf("marksobject: ENVOY_MARKS_ON_OBJECT %q is neither %s nor gs://<bucket>/<name>", value, SettingNone)
	}
	return Setting{Bucket: bucket, Name: name}, nil
}

// Reader reads the marks-on object a setting names, safe from any goroutine. It reads Cloud Storage
// at most once each AbsentEvery while its last read found the object absent, and once each re-wake
// interval once found; a failed read is read again at the next call and never counts as present.
type Reader struct {
	setting Setting
	// invalid is the setting's parse error, which every read answers.
	invalid error
	handle  *storage.ObjectHandle
	closer  func() error

	mu     sync.Mutex
	clock  clock.Clock
	rewake time.Duration
	// last is the last read's state, zero before the first read and after a failed one, read at at.
	last State
	at   time.Time
}

// New is the Reader of setting, ENVOY_MARKS_ON_OBJECT's value, whose Cloud Storage client takes
// opts. A setting ParseSetting refuses gives a Reader whose every read answers that refusal, as a
// failed read; only a client that cannot be built is an error. Its clock is the real one and its
// re-wake interval 24 hours until Pace sets them.
func New(setting string, opts ...option.ClientOption) (*Reader, error) {
	r := &Reader{clock: clock.Real(), rewake: 24 * time.Hour}
	parsed, err := ParseSetting(setting)
	if err != nil {
		r.invalid = err
		return r, nil
	}
	r.setting = parsed
	if parsed.None {
		return r, nil
	}
	client, err := storage.NewClient(context.Background(), opts...)
	if err != nil {
		return nil, fmt.Errorf("marksobject: open a Cloud Storage client: %w", err)
	}
	r.handle, r.closer = client.Bucket(parsed.Bucket).Object(parsed.Name), client.Close
	return r, nil
}

// Pace sets the clock the reader's intervals run on and the re-wake interval it reads a found object
// again within; a zero rewake keeps the reader's.
func (r *Reader) Pace(c clock.Clock, rewake time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clock = c
	if rewake > 0 {
		r.rewake = rewake
	}
}

// Close closes the reader's Cloud Storage client.
func (r *Reader) Close() error {
	if r.closer == nil {
		return nil
	}
	return r.closer()
}

// Read answers None for the setting none, Present or Absent as the last read found the object while
// its interval runs, and otherwise reads the object's attributes within ReadTimeout: found is
// Present, a 404 Absent, and every other answer, a read cut at ReadTimeout among them, an error. The
// storage read holds no lock, so Series and other reads answer while it waits; where reads overlap,
// the one that ends last sets the state.
func (r *Reader) Read(ctx context.Context) (State, error) {
	switch {
	case r.invalid != nil:
		return 0, r.invalid
	case r.setting.None:
		return None, nil
	}
	r.mu.Lock()
	now := r.clock.Now()
	switch {
	case r.last == Absent && now.Before(r.at.Add(AbsentEvery)):
		r.mu.Unlock()
		return Absent, nil
	case r.last == Present && now.Before(r.at.Add(r.rewake)):
		r.mu.Unlock()
		return Present, nil
	}
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, ReadTimeout)
	defer cancel()
	_, err := r.handle.Attrs(ctx)
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err == nil:
		r.last, r.at = Present, now
	case errors.Is(err, storage.ErrObjectNotExist):
		r.last, r.at = Absent, now
	default:
		r.last = 0
		return 0, fmt.Errorf("marksobject: read gs://%s/%s: %w", r.setting.Bucket, r.setting.Name, err)
	}
	return r.last, nil
}

// None reports whether the setting is none, which reads no object.
func (r *Reader) None() bool { return r.invalid == nil && r.setting.None }

// Series is envoy_fanout_marks_on_object's value: 1 where the setting names the object and the last
// read found it, 0 for none or an object the last read found absent, and false, no series, before
// the first read, after a failed one and for a setting that does not parse, since an absent series
// is unknown, not 0.
func (r *Reader) Series() (float64, bool) {
	switch {
	case r.invalid != nil:
		return 0, false
	case r.setting.None:
		return 0, true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch r.last {
	case Present:
		return 1, true
	case Absent:
		return 0, true
	}
	return 0, false
}
