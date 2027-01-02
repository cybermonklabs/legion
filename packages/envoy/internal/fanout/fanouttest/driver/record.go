package driver

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/buildversion"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
)

// Build names the commit that this driver is built from, or says that it carries none.
func Build() string {
	if build := buildversion.ConnectionBuild(); build != "" {
		return "this driver is built from " + build
	}
	return "this driver carries no commit"
}

// The files of a driver's record, which its README describes. Each .tsv is a table with a line of names
// first, and each time in one is nanoseconds since 1970 by the driver's own clock.
const (
	MessagesFile = fanouttest.HostsMessages
	SignInsFile  = fanouttest.HostsSignIns
	ReturnsFile  = fanouttest.HostsReturns
	WordsFile    = "words.tsv"
	SentFile     = "sent.tsv"
	LateFile     = "late.tsv"
	ClocksFile   = "clocks.jsonl"
	MachineFile  = fanouttest.HostsMachine
	LogFile      = "library.jsonl"
	BuildFile    = "build.txt"
)

type record struct {
	dir                                                   string
	messages, signIns, returns, words, sent, late, clocks *table
}

func newRecord(dir string) (*record, error) {
	r := &record{dir: dir}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	for _, t := range []struct {
		into  **table
		name  string
		names []any
	}{
		{&r.messages, MessagesFile, []any{"session", "log_seq", "got_ns", "receipt_ns", "message_id", "mailbox_seq"}},
		{&r.signIns, SignInsFile, []any{"session", "at_ns", "rights"}},
		{&r.returns, ReturnsFile, []any{"session", "asked_ns", "all_ns", "receipt_ns"}},
		{&r.words, WordsFile, []any{"session", "at_ns", "word", "about"}},
		{&r.sent, SentFile, []any{"session", "log_seq", "answered_ns", "message_id"}},
		{&r.late, LateFile, []any{"at_ns", "late_ns"}},
		{&r.clocks, ClocksFile, nil},
	} {
		file, err := os.OpenFile(filepath.Join(dir, t.name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, errors.Join(err, r.close())
		}
		*t.into = &table{file: file, to: bufio.NewWriterSize(file, 1<<20)}
		if t.names != nil {
			(*t.into).line(t.names...)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, BuildFile), []byte(Build()+"\n"), 0o644); err != nil {
		return nil, errors.Join(err, r.close())
	}
	return r, nil
}

func (r *record) each(do func(*table) error) error {
	var errs []error
	for _, t := range []*table{r.messages, r.signIns, r.returns, r.words, r.sent, r.late, r.clocks} {
		if t != nil {
			errs = append(errs, do(t))
		}
	}
	return errors.Join(errs...)
}

func (r *record) flush() error { return r.each((*table).flush) }

func (r *record) close() error { return r.each((*table).close) }

func (r *record) whole(name string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(r.dir, name), append(raw, '\n'), 0o644)
}

type table struct {
	file *os.File

	mu     sync.Mutex
	to     *bufio.Writer
	text   []byte
	failed error
}

func (t *table) line(values ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.text = t.text[:0]
	for i, value := range values {
		if i > 0 {
			t.text = append(t.text, '\t')
		}
		switch v := value.(type) {
		case string:
			t.text = appendWord(t.text, v)
		case uint64:
			t.text = strconv.AppendUint(t.text, v, 10)
		case time.Duration:
			t.text = strconv.AppendInt(t.text, v.Nanoseconds(), 10)
		case time.Time:
			if !v.IsZero() {
				t.text = strconv.AppendInt(t.text, v.UnixNano(), 10)
			}
		}
	}
	t.writes(append(t.text, '\n'))
}

func appendWord(text []byte, word string) []byte {
	for _, b := range []byte(word) {
		if b == '\t' || b == '\n' || b == '\r' {
			b = ' '
		}
		text = append(text, b)
	}
	return text
}

func (t *table) object(value any) {
	raw, err := json.Marshal(value)
	t.mu.Lock()
	defer t.mu.Unlock()
	if err != nil {
		t.failed = errors.Join(t.failed, err)
		return
	}
	t.writes(append(raw, '\n'))
}

func (t *table) writes(text []byte) {
	if _, err := t.to.Write(text); err != nil && t.failed == nil {
		t.failed = err
	}
}

func (t *table) flush() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := t.to.Flush(); err != nil && t.failed == nil {
		t.failed = err
	}
	return t.failed
}

func (t *table) close() error { return errors.Join(t.flush(), t.file.Close()) }
