package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const pgLogFileName = "postgres.log"

const slowStatementFloor = time.Second

const (
	pgLogStamp          = "2006-01-02 15:04:05.000"
	pgLogDurationMarker = "LOG:  duration: "
	pgLogLineMax        = 64 << 20
	pgLogVerbText       = 4 << 10
)

const (
	slowVerbCommit = "commit"
	slowVerbOther  = "other"
)

var slowWriteVerbs = []string{"insert", "update", "delete", "select", slowVerbOther}

type pgSlowCount struct {
	Count   int         `json:"count"`
	MaxMs   float64     `json:"max_ms"`
	Minutes []time.Time `json:"minutes"`
}

type pgSlowStatements struct {
	Commits pgSlowCount             `json:"commits"`
	Verbs   map[string]*pgSlowCount `json:"verbs"`
	Reason  string                  `json:"reason,omitempty"`
}

type pgLogDuration struct {
	at   time.Time
	ms   float64
	text strings.Builder
}

var pgLogStages = []string{"seed", "copy"}

const pgWindowStage = "window"

type pgStageSpan struct {
	Stage  string    `json:"stage"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Log    string    `json:"log,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

type stageSlowStatements struct {
	Stage string           `json:"stage"`
	From  time.Time        `json:"from"`
	To    time.Time        `json:"to"`
	Slow  pgSlowStatements `json:"slow"`
}

func pgStageSpanFile(stage string) string { return "postgres-" + stage + ".json" }

func readStepSlowStatements(step string, ws, we time.Time) pgSlowStatements {
	missing := "the step holds no " + pgLogFileName + ", the Postgres pod's log that replay-mix saves into it (a database outside the pod has none)"
	span, found, err := readStepFile[pgStageSpan](filepath.Join(step, pgStageSpanFile(pgWindowStage)), pgWindowStage+" log span", "a window log span", true)
	switch {
	case err != nil:
		missing = err.Error()
	case found && span.Reason != "":
		missing = span.Reason
	}
	return readSlowStatementsFile(filepath.Join(step, pgLogFileName), ws, we, missing)
}

func readStepStageSlowStatements(step, stage string) stageSlowStatements {
	name := pgStageSpanFile(stage)
	span, found, err := readStepFile[pgStageSpan](filepath.Join(step, name), stage+" log span", "a stage log span", true)
	s := stageSlowStatements{Stage: stage, From: span.From, To: span.To}
	switch {
	case err != nil:
		s.Slow.Reason = err.Error()
	case !found:
		s.Slow.Reason = fmt.Sprintf("the step holds no %s: the run's %s stage did not run on the copy's Postgres pod under a cluster.sh that saves its log", name, stage)
	case span.Reason != "":
		s.Slow.Reason = span.Reason
	default:
		s.Slow = readSlowStatementsFile(filepath.Join(step, filepath.Base(span.Log)), span.From, span.To, "the step holds no "+span.Log+", the log "+name+" names")
	}
	return s
}

func readSlowStatementsFile(path string, from, to time.Time, missing string) pgSlowStatements {
	f, err := openStepLog(path)
	if errors.Is(err, fs.ErrNotExist) {
		return pgSlowStatements{Reason: missing}
	}
	if err != nil {
		return pgSlowStatements{Reason: err.Error()}
	}
	defer func() { _ = f.Close() }()
	s, err := readPGSlowStatements(f, from, to)
	if err != nil {
		return pgSlowStatements{Reason: fmt.Sprintf("%s was not read: %v", filepath.Base(path), err)}
	}
	return s
}

func readPGSlowStatements(r io.Reader, ws, we time.Time) (pgSlowStatements, error) {
	s := pgSlowStatements{Commits: pgSlowCount{Minutes: []time.Time{}}, Verbs: map[string]*pgSlowCount{}}
	for _, verb := range slowWriteVerbs {
		s.Verbs[verb] = &pgSlowCount{Minutes: []time.Time{}}
	}
	var open *pgLogDuration
	flush := func() {
		d := open
		open = nil
		if d == nil || d.ms < float64(slowStatementFloor.Milliseconds()) || d.at.Before(ws) || !d.at.Before(we) {
			return
		}
		count := &s.Commits
		if verb := pgStatementVerb(d.text.String()); verb != slowVerbCommit {
			count = s.Verbs[verb]
		}
		count.Count++
		count.MaxMs = max(count.MaxMs, d.ms)
		count.Minutes = append(count.Minutes, ws.Add(d.at.Sub(ws).Truncate(time.Minute)))
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), pgLogLineMax)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if cont, ok := strings.CutPrefix(line, "\t"); ok {
			if open != nil && open.text.Len() < pgLogVerbText {
				open.text.WriteByte('\n')
				open.text.WriteString(cont)
			}
			continue
		}
		at, rest, ok, err := pgLogLinePrefix(line)
		if err != nil {
			return s, fmt.Errorf("line %d: %w", n, err)
		}
		if !ok {
			continue
		}
		flush()
		if open, err = pgLogDurationOf(at, rest); err != nil {
			return s, fmt.Errorf("line %d: %w", n, err)
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return s, errors.New("a Postgres log line exceeds the size limit")
		}
		return s, errors.New("the Postgres log could not be read completely")
	}
	flush()
	s.Commits.sortMinutes()
	for _, c := range s.Verbs {
		c.sortMinutes()
	}
	return s, nil
}

func (c *pgSlowCount) sortMinutes() {
	slices.SortFunc(c.Minutes, time.Time.Compare)
	c.Minutes = slices.CompactFunc(c.Minutes, time.Time.Equal)
}

func pgLogLinePrefix(line string) (time.Time, string, bool, error) {
	if len(line) <= len(pgLogStamp) || line[len(pgLogStamp)] != ' ' {
		return time.Time{}, "", false, nil
	}
	at, err := time.Parse(pgLogStamp, line[:len(pgLogStamp)])
	if err != nil {
		return time.Time{}, "", false, nil
	}
	zone, rest, ok := strings.Cut(line[len(pgLogStamp)+1:], " [")
	if !ok {
		return time.Time{}, "", false, nil
	}
	pid, rest, ok := strings.Cut(rest, "] ")
	if !ok || pid == "" || strings.Trim(pid, "0123456789") != "" {
		return time.Time{}, "", false, nil
	}
	if zone != "UTC" && zone != "GMT" {
		return time.Time{}, "", false, errors.New("its time is not stamped in UTC or GMT")
	}
	return at, rest, true, nil
}

func pgLogDurationOf(at time.Time, rest string) (*pgLogDuration, error) {
	i := strings.Index(rest, pgLogDurationMarker)
	if i < 0 {
		return nil, nil
	}
	msText, body, ok := strings.Cut(rest[i+len(pgLogDurationMarker):], " ms  ")
	if !ok {
		return nil, nil
	}
	ms, err := strconv.ParseFloat(msText, 64)
	if err != nil || math.IsNaN(ms) || math.IsInf(ms, 0) || ms < 0 {
		return nil, errors.New("its duration is not a finite nonnegative number of milliseconds")
	}
	text, ok := strings.CutPrefix(body, "statement: ")
	if !ok {
		if !strings.HasPrefix(body, "execute ") {
			return nil, nil
		}
		if _, text, ok = strings.Cut(body, ": "); !ok {
			return nil, nil
		}
	}
	d := &pgLogDuration{at: at, ms: ms}
	d.text.WriteString(text[:min(len(text), pgLogVerbText)])
	return d, nil
}

func pgStatementVerb(text string) string {
	for {
		text = strings.TrimLeft(text, " \t\r\n(;")
		switch {
		case strings.HasPrefix(text, "--"):
			_, text, _ = strings.Cut(text, "\n")
		case strings.HasPrefix(text, "/*"):
			_, text, _ = strings.Cut(text, "*/")
		default:
			end := strings.IndexFunc(text, func(r rune) bool { return !unicode.IsLetter(r) })
			if end < 0 {
				end = len(text)
			}
			switch word := strings.ToLower(text[:end]); word {
			case slowVerbCommit, "end":
				return slowVerbCommit
			case "insert", "update", "delete", "select":
				return word
			}
			return slowVerbOther
		}
	}
}
