package main

import (
	"fmt"
	"strconv"
	"time"
)

// stubRequestTime is one of Dispatch's request lines a stand-in's sample holds, read for the time
// the request spent outside Dispatch's own waits: elapsed_ms less db_ms, db_wait_ms and
// roster_wait_ms (accesslog), the time its call to the service the stand-in stands for took, and
// the server's own work around it. That makes each time an upper bound of the service's answer,
// never less than it.
type stubRequestTime struct {
	line    requestLine
	outside time.Duration
}

// stubRequestLineFields are the fields of Dispatch's request line a stand-in reads: what names the
// line and its route, its status, and its times. A sample's request line holds these alone, so it
// names no caller, address, peer, user agent, host or path of production's.
var stubRequestLineFields = []string{"time", "msg", "method", "route", "status", "elapsed_ms", "db_ms", "db_wait_ms", "roster_wait_ms"}

// stubRequestLines reads sample's lines as Dispatch's request lines (each the textPayload of a
// `msg="dispatch: request"` line), of the sample's day, each with its time outside Dispatch's waits.
// Each line holds only stubRequestLineFields and the fields of also, which the stand-in reads too.
// A line that is not a request line, holds another field, or is of another day, is refused by its
// number.
func stubRequestLines(sample stubSample, also ...string) ([]stubRequestTime, error) {
	read := append(append([]string{}, stubRequestLineFields...), also...)
	out := make([]stubRequestTime, 0, len(sample.Lines))
	for i := range sample.Lines {
		fields, err := sample.textLine(i, "Dispatch's log", read)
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
