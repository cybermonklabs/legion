package main

import (
	"fmt"
	"strconv"
	"time"
)

type stubRequestTime struct {
	line    requestLine
	outside time.Duration
}

var stubRequestLineFields = []string{"time", "msg", "method", "route", "status", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms"}

func stubRequestLines(sample stubSample, also ...string) ([]stubRequestTime, error) {
	read := append(append([]string{}, stubRequestLineFields...), also...)
	out := make([]stubRequestTime, 0, len(sample.Lines))
	for i, raw := range sample.Lines {
		var fields []lineField
		var err error
		if isJSONLine(string(raw)) {
			fields, err = sample.lineFields(i, string(raw), read)
		} else {
			fields, err = sample.textLine(i, "Dispatch's log", read)
		}
		if err != nil {
			return nil, err
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			return nil, fmt.Errorf("line %d is no request line of Dispatch's: %w", i+1, err)
		}
		if err := sample.onDay(i, line.At); err != nil {
			return nil, err
		}
		outside := time.Duration(line.ElapsedMS) * time.Millisecond
		if outside < 0 {
			return nil, fmt.Errorf("line %d: elapsed_ms %d is no time a request took", i+1, line.ElapsedMS)
		}
		for _, field := range fields {
			switch field.Key {
			case "db_ms", "db_wait_ms", "roster_wait_ms":
				ms, err := strconv.ParseInt(field.Value, 10, 64)
				if err != nil || ms < 0 {
					return nil, fmt.Errorf("line %d: %s %q is no count of milliseconds", i+1, field.Key, field.Value)
				}
				outside -= time.Duration(ms) * time.Millisecond
			}
		}
		out = append(out, stubRequestTime{line: line, outside: max(outside, 0)})
	}
	return out, nil
}
