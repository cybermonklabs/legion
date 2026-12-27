// Package zzrec records each distinct SQL text that the process sends, with the module's stack frames.
package zzrec

import (
	"encoding/json"
	"fmt"
	"hash/maphash"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
)

const dir = "/work/out/join/rec"

var (
	seed  = maphash.MakeSeed()
	mu    sync.Mutex
	raw   = map[uint64]struct{}{}
	known = map[uint64]struct{}{}
	file  *os.File
	off   bool
)

type record struct {
	Kind   string   `json:"k"`
	SQL    string   `json:"q"`
	Frames []string `json:"f"`
}

func Record(kind, sql string) {
	if sql == "" {
		return
	}
	var pcs [48]uintptr
	n := runtime.Callers(2, pcs[:])
	var h maphash.Hash
	h.SetSeed(seed)
	h.WriteString(sql)
	for _, pc := range pcs[:n] {
		var b [8]byte
		for i := range b {
			b[i] = byte(pc >> (8 * i))
		}
		h.Write(b[:])
	}
	sum := h.Sum64()
	mu.Lock()
	_, seen := raw[sum]
	if !seen {
		raw[sum] = struct{}{}
	}
	stop := off
	mu.Unlock()
	if seen || stop {
		return
	}
	var frames []string
	product := 0
	key := kind + "\x00" + sql
	for it := runtime.CallersFrames(pcs[:n]); ; {
		f, more := it.Next()
		if strings.HasPrefix(f.Function, "github.com/sjawhar/envoy/") {
			name := f.File
			if i := strings.LastIndex(name, "packages/envoy/"); i >= 0 {
				name = name[i+len("packages/envoy/"):]
			}
			at := fmt.Sprintf("%s:%d", name, f.Line)
			if len(frames) < 12 {
				frames = append(frames, at+" "+f.Function[strings.LastIndex(f.Function, "/")+1:])
			}
			if !strings.HasSuffix(name, "_test.go") && product < 3 {
				product++
				key += "\x00" + at
			}
		}
		if !more {
			break
		}
	}
	if product == 0 && len(frames) > 0 {
		key += "\x00test"
	}
	k := maphash.String(seed, key)
	mu.Lock()
	defer mu.Unlock()
	if _, ok := known[k]; ok {
		return
	}
	known[k] = struct{}{}
	if file == nil {
		f, err := os.OpenFile(fmt.Sprintf("%s/%d-%d.jsonl", dir, os.Getpid(), time.Now().UnixNano()), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o666)
		if err != nil {
			off = true
			return
		}
		file = f
	}
	line, err := json.Marshal(record{kind, sql, frames})
	if err == nil {
		file.Write(append(line, '\n'))
	}
}
