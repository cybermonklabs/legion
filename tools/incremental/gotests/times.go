package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// MEASURING ONLY, never to be joined. Each step writes one line with its begin and its end.
const timesDir = "/work/tmp/times"

var graphs atomic.Int64

func timed(kind string, words ...string) func(more ...string) {
	began := time.Now()
	at, _ := os.Getwd()
	return func(more ...string) {
		line, _ := json.Marshal(map[string]any{"kind": kind, "words": append(words, more...), "from": began.UnixMicro(), "to": time.Now().UnixMicro(), "pid": os.Getpid(), "at": at + " " + os.Getenv("TMPDIR")})
		_ = os.MkdirAll(timesDir, 0o777)
		out, err := os.OpenFile(filepath.Join(timesDir, fmt.Sprintf("%d.jsonl", os.Getpid())), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
		if err != nil {
			return
		}
		defer out.Close()
		_, _ = out.Write(append(line, '\n'))
	}
}

// graph is the file for the action graph of the next go command.
func graph() string {
	_ = os.MkdirAll(timesDir, 0o777)
	return filepath.Join(timesDir, fmt.Sprintf("graph-%d-%d.json", os.Getpid(), graphs.Add(1)))
}
