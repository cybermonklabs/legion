package main

import (
	"math"
	"strings"
)

const (
	mixReplayAgent   = "loadgen-replay"
	mixCallsP95Lines = 20
)

type mixRouteCalls struct {
	Succeeded   int64      `json:"succeeded"`
	DBCalls     *mixSpread `json:"db_calls,omitempty"`
	AnswerBytes *mixSpread `json:"answer_bytes,omitempty"`
}

type mixSpread struct {
	Lines int64  `json:"lines"`
	P50   int64  `json:"p50"`
	P95   *int64 `json:"p95,omitempty"`
}

type callTally struct {
	requests, succeeded int64
	dbCalls, bytes      map[int64]int64
	dbMs                map[int64]int64
}

type callTallies map[mixKey]*callTally

func (c callTallies) add(line requestLine) {
	key := mixKey{line.Method, line.Route}
	t := c[key]
	if t == nil {
		t = &callTally{dbCalls: map[int64]int64{}, bytes: map[int64]int64{}, dbMs: map[int64]int64{}}
		c[key] = t
	}
	t.requests++
	if line.Aborted || !mixSuccess(line.Status) {
		return
	}
	t.succeeded++
	if line.HasDBCalls {
		t.dbCalls[line.DBCalls]++
	}
	if line.HasDBMs {
		t.dbMs[line.DBMs]++
	}
	if line.HasBytes {
		t.bytes[line.Bytes]++
	}
}

func (c callTallies) addReplayed(line requestLine) {
	if agent, _, _ := strings.Cut(line.UserAgent, "/"); agent == mixReplayAgent {
		c.add(line)
	}
}

func (t *callTally) calls() *mixRouteCalls {
	return &mixRouteCalls{Succeeded: t.succeeded, DBCalls: countedSpread(t.dbCalls), AnswerBytes: countedSpread(t.bytes)}
}

func countedSpread(counts map[int64]int64) *mixSpread {
	var lines int64
	for _, n := range counts {
		lines += n
	}
	if lines == 0 {
		return nil
	}
	s := &mixSpread{Lines: lines, P50: countedRank(counts, lines, 0.5)}
	if lines >= mixCallsP95Lines {
		s.P95 = new(countedRank(counts, lines, 0.95))
	}
	return s
}

func countedRank(counts map[int64]int64, lines int64, q float64) int64 {
	rank := int64(math.Ceil(q * float64(lines)))
	var value int64
	for _, value = range sortedKeys(counts) {
		if rank -= counts[value]; rank <= 0 {
			break
		}
	}
	return value
}
