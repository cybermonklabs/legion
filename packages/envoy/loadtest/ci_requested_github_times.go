package main

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const crFileCallTimes = "github-call-times.jsonl"

const crCallTimesDrainBound = time.Second

const crSlowCallBound = 5 * time.Second

type crCallTime struct {
	T             time.Time `json:"t"`
	Method        string    `json:"method"`
	Path          string    `json:"path"`
	SHA           string    `json:"sha,omitempty"`
	AnswerWritten time.Time `json:"answer_written,omitzero"`
	ClientLeft    time.Time `json:"client_left,omitzero"`
}

type crCallTimes struct {
	rows chan crCallTime
	stop chan struct{}
	done chan struct{}
	once sync.Once
	open func() (io.WriteCloser, error)
}

func newCrCallTimes(dir string) *crCallTimes {
	return &crCallTimes{
		rows: make(chan crCallTime, 256), stop: make(chan struct{}), done: make(chan struct{}),
		open: func() (io.WriteCloser, error) {
			return os.OpenFile(filepath.Join(dir, crFileCallTimes), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		},
	}
}

func (c *crCallTimes) offer(row crCallTime) {
	select {
	case <-c.stop:
		return
	case <-c.done:
		return
	default:
	}
	select {
	case c.rows <- row:
	default:
	}
}

func (c *crCallTimes) run() {
	defer close(c.done)
	var file io.WriteCloser
	defer func() {
		if file != nil {
			_ = file.Close()
		}
	}()
	write := func(row crCallTime) bool {
		if file == nil {
			var err error
			file, err = c.open()
			if err != nil {
				return false
			}
		}
		line, err := json.Marshal(row)
		if err != nil {
			return false
		}
		line = append(line, '\n')
		n, err := file.Write(line)
		return err == nil && n == len(line)
	}
	for {
		select {
		case row := <-c.rows:
			if !write(row) {
				return
			}
		case <-c.stop:
			for remaining := len(c.rows); remaining > 0; remaining-- {
				if !write(<-c.rows) {
					return
				}
			}
			return
		}
	}
}

func (c *crCallTimes) close(ctx context.Context) {
	c.once.Do(func() { close(c.stop) })
	ctx, cancel := context.WithTimeout(ctx, crCallTimesDrainBound)
	defer cancel()
	select {
	case <-c.done:
	case <-ctx.Done():
	}
}

func crWatchClient(r *http.Request) func() time.Time {
	left := make(chan time.Time, 1)
	stop := context.AfterFunc(r.Context(), func() { left <- time.Now() })
	return func() time.Time {
		if r.Context().Err() != nil || !stop() {
			return <-left
		}
		return time.Time{}
	}
}

type crSlowCall struct {
	crGitHubRequest
	AnswerWritten time.Time `json:"answer_written,omitzero"`
	ClientLeft    time.Time `json:"client_left,omitzero"`
}

type crCallIdentity struct {
	time   time.Time
	method string
	path   string
	sha    string
}

func crCallIdentityOf(at time.Time, method, path, sha string) crCallIdentity {
	return crCallIdentity{time: at.UTC(), method: method, path: path, sha: sha}
}

func crReadSlowCalls(dir string) (slow []crSlowCall) {
	times := map[crCallIdentity]crCallTime{}
	crReadCallRows(filepath.Join(dir, crFileCalls), func(line []byte) {
		var call crGitHubRequest
		if json.Unmarshal(line, &call) == nil && !call.T.IsZero() && !call.Done.IsZero() && call.Done.Sub(call.T) >= crSlowCallBound {
			times[crCallIdentityOf(call.T, call.Method, call.Path, call.SHA)] = crCallTime{}
		}
	})
	crReadCallRows(filepath.Join(dir, crFileCallTimes), func(line []byte) {
		var row crCallTime
		if json.Unmarshal(line, &row) != nil || row.T.IsZero() || row.Method == "" || row.Path == "" {
			return
		}
		key := crCallIdentityOf(row.T, row.Method, row.Path, row.SHA)
		_, long := times[key]
		leftBeforeAnswer := !row.ClientLeft.IsZero() && (row.AnswerWritten.IsZero() || row.ClientLeft.Before(row.AnswerWritten))
		if long || row.AnswerWritten.Sub(row.T) >= crSlowCallBound || leftBeforeAnswer {
			times[key] = row
		}
	})
	crReadCallRows(filepath.Join(dir, crFileCalls), func(line []byte) {
		var call crGitHubRequest
		if json.Unmarshal(line, &call) != nil || call.T.IsZero() || call.Done.IsZero() || call.Method == "" || call.Path == "" {
			return
		}
		observed, listed := times[crCallIdentityOf(call.T, call.Method, call.Path, call.SHA)]
		if listed {
			slow = append(slow, crSlowCall{crGitHubRequest: call, AnswerWritten: observed.AnswerWritten, ClientLeft: observed.ClientLeft})
		}
	})
	return slow
}

func crReadCallRows(path string, each func([]byte)) {
	file, err := os.Open(path)
	if err != nil {
		return
	}
	defer file.Close()
	reader := bufio.NewReaderSize(file, 64<<10)
	for {
		line, err := crReadLine(reader)
		if err != nil {
			return
		}
		each(line)
	}
}
