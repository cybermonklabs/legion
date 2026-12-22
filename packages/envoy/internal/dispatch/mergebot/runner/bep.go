package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"unicode/utf8"
)

type bepTarget struct {
	Label         string `json:"label"`
	Aspect        string `json:"aspect"`
	Configuration struct {
		ID string `json:"id"`
	} `json:"configuration"`
}

type bepEvent struct {
	ID *struct {
		TestSummary       *bepTarget `json:"testSummary"`
		TestResult        *bepTarget `json:"testResult"`
		TargetCompleted   *bepTarget `json:"targetCompleted"`
		TargetConfigured  *bepTarget `json:"targetConfigured"`
		ConfiguredLabel   *bepTarget `json:"configuredLabel"`
		UnconfiguredLabel *bepTarget `json:"unconfiguredLabel"`
	} `json:"id"`
	TestSummary *struct {
		OverallStatus string `json:"overallStatus"`
	} `json:"testSummary"`
	Completed *struct {
		Success bool `json:"success"`
	} `json:"completed"`
	Aborted *struct {
		Reason string `json:"reason"`
	} `json:"aborted"`
	LastMessage bool `json:"lastMessage"`
}

// readBEP uses Bazel's line boundaries so a cut line cannot turn into a partial event.
// The terminal event distinguishes a complete run from a cut at a valid JSON boundary.
func readBEP(in io.Reader, visit func(bepEvent)) (bool, error) {
	reader := bufio.NewReaderSize(in, 64<<10)
	var longLine []byte
	var last, damaged bool
	for {
		line, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			longLine = append(longLine, line...)
			continue
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return false, err
		}
		if len(longLine) != 0 {
			longLine = append(longLine, line...)
			line = longLine
		}
		if line = bytes.TrimSpace(line); len(line) != 0 {
			var event bepEvent
			if last {
				damaged = true
			}
			if !utf8.Valid(line) || json.Unmarshal(line, &event) != nil || event.ID == nil {
				damaged = true
			} else {
				visit(event)
				last = event.LastMessage
			}
		}
		longLine = longLine[:0]
		if errors.Is(err, io.EOF) {
			return last && !damaged, nil
		}
	}
}

// NormalizeTestLabel removes the canonical main-repository prefix from a Bazel test label.
func NormalizeTestLabel(label string) string {
	if len(label) > 4 && label[:4] == "@@//" {
		return canonicalLabel(label)
	}
	return label
}

type outcomeRank uint8

const (
	testPass outcomeRank = iota + 1
	testNotRun
	testFail
)

func rankSummary(status string) outcomeRank {
	switch status {
	case "PASSED":
		return testPass
	case "FAILED", "TIMEOUT", "FLAKY", "FAILED_TO_BUILD":
		return testFail
	default:
		return testNotRun
	}
}

// ReadTestOutcomes reads final outcomes for a Bazel build event stream. Each configuration's
// summary outranks its build events; the worst configuration decides the test's outcome.
// If the stream is incomplete, it gives no pass. Tests absent from the map did not run.
func ReadTestOutcomes(in io.Reader) (map[string]string, bool, error) {
	type configuration struct {
		label, id string
	}
	type evidence struct {
		summary outcomeRank
		failed  bool
	}
	configs := make(map[configuration]evidence)
	complete, err := readBEP(in, func(e bepEvent) {
		id := e.ID
		var target *bepTarget
		var summary outcomeRank
		failed := false
		switch {
		case id.TestSummary != nil && e.TestSummary != nil:
			target, summary = id.TestSummary, rankSummary(e.TestSummary.OverallStatus)
		case id.TargetCompleted != nil && e.Completed != nil:
			target, failed = id.TargetCompleted, !e.Completed.Success
		case e.Aborted != nil && e.Aborted.Reason == "ANALYSIS_FAILURE":
			failed = true
			for _, candidate := range [...]*bepTarget{id.TargetCompleted, id.TargetConfigured, id.ConfiguredLabel, id.UnconfiguredLabel, id.TestSummary, id.TestResult} {
				if candidate != nil {
					target = candidate
					break
				}
			}
		case id.TestResult != nil:
			target = id.TestResult
		}
		if target == nil || target.Label == "" || target.Aspect != "" {
			return
		}
		key := configuration{NormalizeTestLabel(target.Label), target.Configuration.ID}
		result := configs[key]
		if summary != 0 {
			result.summary = max(result.summary, summary)
		} else if failed {
			result.failed = true
		}
		configs[key] = result
	})
	if err != nil {
		return nil, false, err
	}
	outcomes := make(map[string]string)
	for config, result := range configs {
		label := config.label
		if outcomes[label] == "fail" {
			continue
		}
		switch {
		case result.summary == testFail || result.summary == 0 && result.failed:
			outcomes[label] = "fail"
		case result.summary != testPass || !complete:
			outcomes[label] = "not_run"
		case outcomes[label] == "":
			outcomes[label] = "pass"
		}
	}
	return outcomes, complete, nil
}
