package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	journalAcknowledgedFile   = "acknowledged.jsonl"
	journalUnacknowledgedFile = "unacknowledged.jsonl"
	journalQueue              = 1 << 14
)

type journalWrite struct {
	Seq      int64             `json:"seq"`
	Sent     time.Time         `json:"sent"`
	Answered time.Time         `json:"answered"`
	Method   string            `json:"method"`
	Route    string            `json:"route"`
	Path     string            `json:"path"`
	Body     string            `json:"body_sha256"`
	Key      string            `json:"idempotency_key"`
	Person   string            `json:"person,omitempty"`
	Marker   string            `json:"marker,omitempty"`
	Status   int               `json:"status,omitempty"`
	Error    string            `json:"error,omitempty"`
	Named    map[string]string `json:"named,omitempty"`
	Events   []int64           `json:"events,omitempty"`
}

func (w journalWrite) name() string { return w.Method + " " + w.Route }

func (w journalWrite) acknowledged() bool { return w.Status/100 == 2 }

func (w journalWrite) maybe() bool {
	return w.Status == 0 || w.Status == http.StatusConflict || w.Status >= http.StatusInternalServerError
}

func (w journalWrite) repeats(o journalWrite) bool {
	return w.Key != "" && w.Key == o.Key && w.Method == o.Method && w.Path == o.Path && w.Body == o.Body
}

func (w journalWrite) file() string {
	if w.acknowledged() {
		return journalAcknowledgedFile
	}
	return journalUnacknowledgedFile
}

type writeJournal struct {
	files map[string]*os.File
	lines chan journalWrite
	done  chan struct{}
	close sync.Once

	seq, acknowledged, unacknowledged atomic.Int64
	firstAcknowledged                 chan struct{}
	err                               error
}

func openWriteJournal(dir string) (*writeJournal, error) {
	j := &writeJournal{files: map[string]*os.File{}, lines: make(chan journalWrite, journalQueue),
		done: make(chan struct{}), firstAcknowledged: make(chan struct{})}
	for _, name := range []string{journalAcknowledgedFile, journalUnacknowledgedFile} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			for _, open := range j.files {
				_ = open.Close()
			}
			return nil, fmt.Errorf("open the journal: %w", err)
		}
		j.files[name] = f
	}
	go j.keep()
	return j, nil
}

func (j *writeJournal) record(method, path, person, key string, payload []byte, res callResult) {
	path, _, _ = strings.Cut(path, "?")
	w := journalWrite{Seq: j.seq.Add(1), Sent: time.Unix(0, res.start).UTC(), Answered: time.Unix(0, res.end).UTC(),
		Method: method, Path: path, Body: fmt.Sprintf("%x", sha256.Sum256(payload)), Key: key, Person: person, Status: res.status}
	if res.err != nil {
		w.Error = res.err.Error()
	}
	w.describe(payload, res.body)
	j.lines <- w
}

func (j *writeJournal) keep() {
	defer close(j.done)
	for first := range j.lines {
		batch := []journalWrite{first}
		for len(j.lines) > 0 {
			batch = append(batch, <-j.lines)
		}
		if j.err == nil {
			j.err = j.append(batch)
		}
	}
}

func (j *writeJournal) append(batch []journalWrite) error {
	texts := map[string]*bytes.Buffer{}
	var acknowledged, unacknowledged int64
	for _, w := range batch {
		text := texts[w.file()]
		if text == nil {
			text = &bytes.Buffer{}
			texts[w.file()] = text
		}
		if err := json.NewEncoder(text).Encode(w); err != nil {
			return fmt.Errorf("journal %s %s: %w", w.Method, w.Path, err)
		}
		if w.acknowledged() {
			acknowledged++
		} else {
			unacknowledged++
		}
	}
	for name, text := range texts {
		if _, err := j.files[name].Write(text.Bytes()); err != nil {
			return fmt.Errorf("write the journal: %w", err)
		}
		if err := j.files[name].Sync(); err != nil {
			return fmt.Errorf("keep the journal: %w", err)
		}
	}
	j.unacknowledged.Add(unacknowledged)
	if acknowledged > 0 && j.acknowledged.Add(acknowledged) == acknowledged {
		close(j.firstAcknowledged)
	}
	return nil
}

func (j *writeJournal) finish() error {
	j.close.Do(func() { close(j.lines) })
	<-j.done
	err := j.err
	for _, f := range j.files {
		err = errors.Join(err, f.Close())
	}
	if lost := j.seq.Load() - j.acknowledged.Load() - j.unacknowledged.Load(); err == nil && lost != 0 {
		err = fmt.Errorf("the journal took %d writes and kept %d fewer", j.seq.Load(), lost)
	}
	return err
}

func readWriteJournal(dir string) (writes []journalWrite, cut int, err error) {
	for _, name := range []string{journalAcknowledgedFile, journalUnacknowledgedFile} {
		read, ends, err := readJournalFile(filepath.Join(dir, name))
		if err != nil {
			return nil, 0, fmt.Errorf("read the journal: %w", err)
		}
		writes, cut = append(writes, read...), cut+ends
	}
	return writes, cut, nil
}

func readJournalFile(path string) (writes []journalWrite, cut int, err error) {
	f, err := os.Open(path)
	packed := errors.Is(err, os.ErrNotExist)
	if packed {
		f, err = os.Open(path + ".gz")
	}
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = f.Close() }()
	var from io.Reader = f
	if packed {
		if from, err = gzip.NewReader(f); err != nil {
			return nil, 0, fmt.Errorf("%s.gz: %w", path, err)
		}
	}
	lines := bufio.NewReader(from)
	for n := 1; ; n++ {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			if len(line) > 0 {
				cut++
			}
			return writes, cut, nil
		}
		var w journalWrite
		if err == nil {
			err = json.Unmarshal(line, &w)
		}
		if err != nil {
			return nil, 0, fmt.Errorf("%s, line %d: %w", path, n, err)
		}
		writes = append(writes, w)
	}
}

func (w *journalWrite) describe(payload, answer []byte) {
	route, holes, rule := failoverRuleOf(w.Method, w.Path)
	if rule == nil {
		w.Route = w.Path
		return
	}
	w.Route = route
	if rule.Nothing != "" {
		return
	}
	w.Named = holes
	request := bodyFields(payload)
	for _, field := range rule.Marked {
		if text, ok := fieldText(request, field); ok && w.Marker == "" {
			w.Marker = markerPattern.FindString(text)
		}
	}
	if w.Marker == "" && rule.Unmarked != "" {
		w.Route, rule = rule.Unmarked, failoverRules[w.Method+" "+rule.Unmarked]
	}
	if rule.Asks != "" {
		w.Named[rule.Asks] = askedFields(request)
	}
	nameFields(w.Named, rule.Request, request)
	nameFields(w.Named, rule.Optional, request)
	if w.acknowledged() {
		told := bodyFields(answer)
		nameFields(w.Named, rule.Names, told)
		nameFields(w.Named, rule.Optional, told)
		w.Events = answerEvents(answer)
	}
}

func answerEvents(answer []byte) []int64 {
	var named struct {
		WriteRecipients model.WriteRecipients `json:"write_recipients"`
	}
	if json.Unmarshal(answer, &named) != nil {
		return nil
	}
	return named.WriteRecipients.EventIDs
}

func bodyFields(body []byte) any {
	if form, ok := bytes.CutPrefix(body, []byte("--")); ok {
		boundary, _, _ := bytes.Cut(form, []byte("\r\n"))
		return formFields(multipart.NewReader(bytes.NewReader(body), string(boundary)))
	}
	var document any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&document) != nil {
		return nil
	}
	return document
}

func formFields(form *multipart.Reader) map[string]any {
	fields := map[string]any{}
	for {
		part, err := form.NextPart()
		if err != nil || part.FileName() != "" {
			return fields
		}
		text, err := io.ReadAll(part)
		if err != nil {
			return fields
		}
		fields[part.FormName()] = string(text)
	}
}

func askedFields(request any) string {
	body, _ := request.(map[string]any)
	asked := slices.DeleteFunc(sortedKeys(body), func(field string) bool { return field == "actor" })
	text, _ := json.Marshal(append([]string{}, asked...))
	return string(text)
}

func nameFields(named, fields map[string]string, document any) {
	for name, path := range fields {
		if value, ok := fieldText(document, path); ok {
			named[name] = value
		}
	}
}

func fieldText(value any, path string) (string, bool) {
	for step := range strings.SplitSeq(path, ".") {
		switch at := value.(type) {
		case map[string]any:
			if step == "*" {
				if len(at) != 1 {
					return "", false
				}
				for only := range at {
					step = only
				}
			}
			value = at[step]
		case []any:
			i, err := strconv.Atoi(step)
			if err != nil || i < 0 || i >= len(at) {
				return "", false
			}
			value = at[i]
		default:
			return "", false
		}
	}
	switch value := value.(type) {
	case nil:
		return "", false
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	}
	text, err := json.Marshal(value)
	return string(text), err == nil
}
