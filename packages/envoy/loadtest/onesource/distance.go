package onesource

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
)

// Asking is one piece of measuring.
type Asking struct {
	Do       Deed   `json:"do"`
	Database string `json:"database,omitempty"`
	Build    Build  `json:"build,omitempty"`
	Name     string `json:"name,omitempty"`
	Server   string `json:"server,omitempty"`
	Window   string `json:"window,omitempty"`
	Runs     int    `json:"runs,omitempty"`
}

// Deed is what an asking wants.
type Deed string

// The pieces of measuring. DoClone names the clone for all that follow, and picks its items anew.
// DoLearn finds what a build sends, for which it starts a server of its own, so that an hour need not.
const (
	DoClone  Deed = "clone"
	DoAlone  Deed = "alone"
	DoLearn  Deed = "learn"
	DoHour   Deed = "hour"
	DoBeside Deed = "beside"
)

// Answered is what the measuring gives back. Its lines are those of the log and Failed is the word of an
// error, so both hold only what a run may print.
type Answered struct {
	Items  []Item `json:"items,omitempty"`
	Hour   *Hour  `json:"hour,omitempty"`
	Waits  *Waits `json:"waits,omitempty"`
	Lines  string `json:"lines,omitempty"`
	Failed string `json:"failed,omitempty"`
}

const (
	asked    = "asked"
	over     = "over"
	answered = "answered"
	awaited  = 250 * time.Millisecond
)

func numbered(n int, what string) string { return fmt.Sprintf("%d.%s", n, what) }

// Attendant measures what another process asks for.
type Attendant struct {
	*Station
	Files   Files
	Pacing  Pacing
	Writing time.Duration
	Ready   time.Duration
}

// Attend answers each asking in its turn, until its context ends.
func (a *Attendant) Attend(ctx context.Context) error {
	for n := 1; ; n++ {
		raw, err := await(ctx, a.Files, numbered(n, asked))
		if err != nil {
			return err
		}
		var asking Asking
		var answer Answered
		var lines bytes.Buffer
		if err := json.Unmarshal(raw, &asking); err != nil {
			answer.Failed = said(Fail("the asking", err))
		} else {
			log := a.Log
			a.Log = NewLog(&lines, a.Now)
			waiting, stop := context.WithCancel(ctx)
			answer = a.answer(ctx, asking, a.over(waiting, n))
			stop()
			a.Log = log
		}
		answer.Lines = lines.String()
		if raw, err = json.Marshal(answer); err != nil {
			return Fail("the answer", err)
		}
		if err := a.Files.Put(ctx, numbered(n, answered), raw); err != nil {
			return err
		}
	}
}

func (a *Attendant) over(ctx context.Context, n int) <-chan struct{} {
	ended := make(chan struct{})
	go func() {
		if _, err := await(ctx, a.Files, numbered(n, over)); err == nil {
			close(ended)
		}
	}()
	return ended
}

func (a *Attendant) answer(ctx context.Context, asking Asking, ended <-chan struct{}) (answer Answered) {
	var err error
	switch asking.Do {
	case DoClone:
		a.chosen, a.known = nil, nil
		if a.Database, err = pgx.ParseConfig(asking.Database); err != nil {
			err = Refuse("the clone has no address")
		}
	case DoAlone:
		if asking.Runs != a.Runs {
			err = Refuse("the measuring runs each item another number of times than the program that asks for it")
			break
		}
		answer.Items, err = a.Alone(ctx, asking.Build)
	case DoLearn:
		_, err = a.learn(ctx, asking.Build)
	case DoHour:
		var hour Hour
		load := &elsewhere{path: asking.Window, ready: a.Ready, ended: ended, now: a.Now}
		var journal *os.File
		if journal, err = a.journal(asking.Name); err != nil {
			break
		}
		hour, err = a.Station.Hour(ctx, asking.Build, asking.Name, asking.Server, load, a.Pacing, journal)
		err = errors.Join(err, journal.Close())
		answer.Hour = &hour
	case DoBeside:
		var waits Waits
		waits, err = a.writeBeside(ctx, NewClient(asking.Server, a.Agent, a.people()), a.Writing, func() error {
			select {
			case <-ended:
				return nil
			case <-ctx.Done():
				return Fail("the writes beside a migration", ctx.Err())
			}
		})
		answer.Waits = &waits
	default:
		err = Refuse("nobody knows what was asked for")
	}
	if err != nil {
		answer.Failed = said(err)
	}
	return answer
}

func (s *Station) journal(name string) (*os.File, error) {
	file, err := os.OpenFile(filepath.Join(s.Dir, name+".jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, Fail("the file for the records of an hour", err)
	}
	return file, nil
}

type elsewhere struct {
	path  string
	ready time.Duration
	ended <-chan struct{}
	now   func() time.Time
}

func (e *elsewhere) Start(ctx context.Context, _, _ string, _, _ time.Duration) (window Window, _ <-chan error, err error) {
	waiting, stop := context.WithTimeout(ctx, e.ready)
	defer stop()
	for {
		if window, err = readWindow(e.path); err != nil {
			return Window{}, nil, err
		}
		if !window.From.IsZero() {
			break
		}
		select {
		case <-e.ended:
			return Window{}, nil, Refuse("the load ended before its hour was known")
		case <-waiting.Done():
			return Window{}, nil, Fail("the hour of the load", waiting.Err())
		case <-time.After(awaited):
		}
	}
	cut := make(chan error, 1)
	go func() {
		select {
		case <-e.ended:
			if e.now().Before(window.To) {
				cut <- Refuse("the command of the load ended")
			}
		case <-ctx.Done():
		}
	}()
	return window, cut, nil
}

func (e *elsewhere) Finish(context.Context) (Judged, error) { return Judged{}, nil }

// Files are the numbered files of one directory.
type Files interface {
	Put(ctx context.Context, name string, content []byte) error
	Get(ctx context.Context, name string) (content []byte, there bool, err error)
}

func await(ctx context.Context, files Files, name string) ([]byte, error) {
	for {
		content, there, err := files.Get(ctx, name)
		if err != nil || there {
			return content, err
		}
		if err := pause(ctx, awaited); err != nil {
			return nil, err
		}
	}
}

// Folder is a directory of this machine.
type Folder string

// Put writes a file whole or not at all.
func (f Folder) Put(_ context.Context, name string, content []byte) error {
	path := filepath.Join(string(f), name)
	if err := errors.Join(os.WriteFile(path+".next", content, 0o600), os.Rename(path+".next", path)); err != nil {
		return Fail("writing a file between the two pods", err)
	}
	return nil
}

// Get reads a file.
func (f Folder) Get(_ context.Context, name string) ([]byte, bool, error) {
	content, err := os.ReadFile(filepath.Join(string(f), name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, Fail("reading a file between the two pods", err)
	}
	return content, true, nil
}

// Distant asks an attendant.
type Distant struct {
	Files Files
	Out   io.Writer

	n int
}

// Ask asks for one piece of measuring and waits for its answer. Meanwhile runs beside it, where it is
// set, and the attendant learns of its end. An error of it comes back beside the answer.
func (d *Distant) Ask(ctx context.Context, asking Asking, meanwhile func(context.Context) error) (answer Answered, err error) {
	raw, err := json.Marshal(asking)
	if err != nil {
		return Answered{}, Fail("the asking", err)
	}
	d.n++
	n := d.n
	if err := d.Files.Put(ctx, numbered(n, asked), raw); err != nil {
		return Answered{}, err
	}
	var beside error
	if meanwhile != nil {
		beside = meanwhile(ctx)
		if err := d.Files.Put(context.WithoutCancel(ctx), numbered(n, over), nil); err != nil {
			return Answered{}, errors.Join(beside, err)
		}
	}
	if raw, err = await(ctx, d.Files, numbered(n, answered)); err != nil {
		return Answered{}, errors.Join(beside, err)
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		return Answered{}, errors.Join(beside, Fail("the answer", err))
	}
	if _, err := io.WriteString(d.Out, answer.Lines); err != nil {
		return answer, errors.Join(beside, Fail("the log", err))
	}
	if answer.Failed != "" {
		return answer, errors.Join(beside, failure{said: answer.Failed})
	}
	return answer, beside
}
