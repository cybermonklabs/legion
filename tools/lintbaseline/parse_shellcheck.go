package lintbaseline

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
)

// ShellCheck writes one json1 document per process. Decode each document on
// its own so a missing or truncated per-file report cannot become an empty result.
func shellcheckParse(r report) ([]finding, error) {
	d := json.NewDecoder(bytes.NewReader(r.body))
	var findings []finding
	var reports int
	for {
		var doc struct {
			Comments *[]struct {
				File, Level, Message string
				Line, Code           int
			}
		}
		err := d.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("ShellCheck json1: %w", err)
		}
		if doc.Comments == nil {
			return nil, fmt.Errorf("ShellCheck json1 holds no comments list")
		}
		reports++
		for _, c := range *doc.Comments {
			if c.Code < 1 || c.Line < 1 || c.File == "" || levelRank(c.Level) == 0 {
				return nil, fmt.Errorf("ShellCheck reported an incomplete finding for %q", c.File)
			}
			findings = append(findings, newFinding(c.File, "SC"+strconv.Itoa(c.Code), c.Line, c.Message, c.Level))
		}
	}
	if reports == 0 {
		return nil, fmt.Errorf("ShellCheck gave no json1 report")
	}
	if r.perFile && reports != len(r.files) {
		return nil, fmt.Errorf("ShellCheck gave %d reports for %d selected files", reports, len(r.files))
	}
	return findings, nil
}
