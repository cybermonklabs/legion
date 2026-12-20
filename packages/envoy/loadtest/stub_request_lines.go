package main

import (
	"encoding/json"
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

// stubRequestLines reads sample's lines as Dispatch's request lines (each the textPayload of a
// `msg="dispatch: request"` line), of the sample's day, each with its time outside Dispatch's waits.
// A line that is not a request line, or is of another day, is refused by its number.
func stubRequestLines(sample stubSample) ([]stubRequestTime, error) {
	out := make([]stubRequestTime, 0, len(sample.Lines))
	for i, raw := range sample.Lines {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, fmt.Errorf("line %d is no text line: %w", i+1, err)
		}
		fields, err := parseLineFields(text)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+1, err)
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			return nil, fmt.Errorf("line %d is no request line of Dispatch's: %w", i+1, err)
		}
		if err := sample.onDay(i, line.At); err != nil {
			return nil, err
		}
		outside := time.Duration(line.ElapsedMS) * time.Millisecond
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
