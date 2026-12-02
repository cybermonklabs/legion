package main

import (
	"bufio"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// serverLogLineBytes bounds one line of Dispatch's log as search-lag and create-steps read it: far
// past the longest line Dispatch writes, an error that quotes a statement.
const serverLogLineBytes = 16 << 20

// readServerLog calls each with the fields of every line of the log files at paths that carries
// marker, in file order and line order within a file: Dispatch's log as cmd/dispatch's slog text
// handler writes it (serverLogFields). marker is a cheap test before a line is split, such as its
// msg field as written (`msg="dispatch: request"`); a line without it is passed over, and so is a
// line that begins with #, a fixture's header.
func readServerLog(paths []string, marker string, each func(fields map[string]string) error) error {
	for _, path := range paths {
		if err := readServerLogFile(path, marker, each); err != nil {
			return err
		}
	}
	return nil
}

func readServerLogFile(path, marker string, each func(fields map[string]string) error) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64<<10), serverLogLineBytes)
	for number := 1; lines.Scan(); number++ {
		line := lines.Text()
		if !strings.Contains(line, marker) || strings.HasPrefix(line, "#") {
			continue
		}
		if err := each(serverLogFields(line)); err != nil {
			return fmt.Errorf("%s:%d: %w", path, number, err)
		}
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	return nil
}

// serverLogFields is each key=value field of one line of slog's text handler. A value slog quoted
// (one holding a space, a quote, an = or a byte it escapes) is read whole and unquoted; any other
// value runs from the = to the next space or the line's end.
func serverLogFields(line string) map[string]string {
	fields := map[string]string{}
	for rest := strings.TrimSpace(line); rest != ""; {
		key, after, found := strings.Cut(rest, "=")
		if !found {
			break
		}
		var value string
		value, rest, _ = strings.Cut(after, " ")
		if strings.HasPrefix(after, `"`) {
			if literal, err := strconv.QuotedPrefix(after); err == nil {
				if unquoted, err := strconv.Unquote(literal); err == nil {
					value, rest = unquoted, strings.TrimPrefix(after[len(literal):], " ")
				}
			}
		}
		fields[key] = value
	}
	return fields
}

// percentileMS is the p-th percentile, in milliseconds, of sorted, in milliseconds (pct, the lower
// nearest rank), as one decimal for a table; "-" for no value at all.
func percentileMS(sorted []float64, p float64) string {
	if len(sorted) == 0 {
		return "-"
	}
	return strconv.FormatFloat(pct(sorted, p), 'f', 1, 64)
}
