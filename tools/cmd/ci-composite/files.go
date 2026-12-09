package main

import (
	"fmt"
	"os"
	"strings"
	"time"
)

var runnerFiles = [...]string{"GITHUB_ENV", "GITHUB_PATH", "GITHUB_OUTPUT"}

type pair struct{ name, value string }

// Text-mode reads in the source runner accepted LF, CRLF and bare CR.
var runnerNewlines = strings.NewReplacer("\r\n", "\n", "\r", "\n")

func normalizeNewlines(body string) string { return runnerNewlines.Replace(body) }

func readPairs(path string) ([]pair, error) {
	body, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	lines := strings.Split(normalizeNewlines(string(body)), "\n")
	var pairs []pair
	for index := 0; index < len(lines); {
		line := lines[index]
		index++
		if line == "" {
			continue
		}
		heredoc, equals := strings.Index(line, "<<"), strings.IndexByte(line, '=')
		if heredoc >= 0 && (equals < 0 || heredoc < equals) {
			name, delimiter := line[:heredoc], line[heredoc+2:]
			start := index
			for index < len(lines) && lines[index] != delimiter {
				index++
			}
			if index == len(lines) {
				return nil, refuse("%s: the value of %s opened with <<%s never ends", path, name, delimiter)
			}
			pairs = append(pairs, pair{name, strings.Join(lines[start:index], "\n")})
			index++
		} else if equals >= 0 {
			pairs = append(pairs, pair{line[:equals], line[equals+1:]})
		} else {
			return nil, refuse("%s: the line %q is neither NAME=value nor NAME<<DELIMITER", path, line)
		}
	}
	return pairs, nil
}

func writePairs(path string, pairs []pair) error {
	if path == "" || len(pairs) == 0 {
		return nil
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	for index, pair := range pairs {
		delimiter := fmt.Sprintf("ghadelimiter_%d_%d_%d", os.Getpid(), time.Now().UnixNano(), index)
		if _, err := fmt.Fprintf(file, "%s<<%s\n%s\n%s\n", pair.name, delimiter, pair.value, delimiter); err != nil {
			_ = file.Close()
			return err
		}
	}
	return file.Close()
}

func appendFile(path, body string) error {
	if path == "" || body == "" {
		return nil
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := file.WriteString(body); err != nil {
		_ = file.Close()
		return err
	}
	return file.Close()
}
