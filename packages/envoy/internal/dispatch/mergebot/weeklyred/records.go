package weeklyred

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

type Key struct {
	Target, Configuration string
	Shard                 int
	Classname, Name       string
}

type Red struct {
	Key   Key
	RunID string
}

// Record holds observations from one immutable weekly object.
type Record struct {
	ID       string
	Created  time.Time
	Complete bool
	Reds     []Key
}

type caseCounts struct {
	Executed *int `json:"executed"`
	Skipped  *int `json:"skipped"`
	Passed   *int `json:"passed"`
}

type attempt struct {
	Configuration string            `json:"configuration"`
	Run           *int              `json:"run"`
	Shard         *int              `json:"shard"`
	Number        *int              `json:"attempt"`
	Status        string            `json:"status"`
	Counts        *caseCounts       `json:"case_counts"`
	Failures      []json.RawMessage `json:"failed_cases"`
}

type receipt struct {
	Uncached     bool                       `json:"uncached"`
	LocalCached  *int                       `json:"local_cached_test_attempts"`
	RemoteCached *int                       `json:"remote_cached_test_attempts"`
	Tests        map[string]json.RawMessage `json:"tests"`
	Completeness struct {
		Complete bool      `json:"complete"`
		ByHand   *[]string `json:"by_hand"`
	} `json:"completeness"`
}

// ReadRecord decodes a receipt. The object store supplies its identity and creation time.
func ReadRecord(id string, created time.Time, r io.Reader) (Record, error) {
	var raw receipt
	if err := decode(r, &raw); err != nil {
		return Record{}, fmt.Errorf("weekly receipt %s: %w", id, err)
	}
	if id == "" || created.IsZero() || raw.Tests == nil ||
		!raw.Uncached || !zeroCount(raw.LocalCached) || !zeroCount(raw.RemoteCached) {
		return Record{}, fmt.Errorf("weekly receipt %s does not establish its identity, inventory and zero cached attempts", id)
	}
	result := Record{ID: id, Created: created, Complete: raw.Completeness.Complete && raw.Completeness.ByHand != nil}
	var problems []error
	executed := 0
	byHand := make(map[string]bool)
	if raw.Completeness.ByHand != nil {
		for _, label := range *raw.Completeness.ByHand {
			byHand[label] = true
		}
	}
	for label, encoded := range raw.Tests {
		var test struct {
			Attempts []json.RawMessage `json:"attempts"`
		}
		if !validLabel(label) || json.Unmarshal(encoded, &test) != nil || test.Attempts == nil {
			problems = append(problems, fmt.Errorf("weekly receipt %s: invalid target %q or missing attempts", id, label))
			continue
		}
		if len(test.Attempts) == 0 && !byHand[label] {
			result.Complete = false
		}
		executed += len(test.Attempts)
		seen := make(map[attemptIdentity]bool)
		for _, encoded := range test.Attempts {
			var attempt attempt
			if err := json.Unmarshal(encoded, &attempt); err != nil {
				problems = append(problems, fmt.Errorf("weekly receipt %s target %s: %w", id, label, err))
				continue
			}
			reds, err := attempt.reds(label, seen)
			result.Reds = append(result.Reds, reds...)
			if err != nil {
				problems = append(problems, fmt.Errorf("weekly receipt %s target %s: %w", id, label, err))
				continue
			}
			switch attempt.Status {
			case "INCOMPLETE", "REMOTE_FAILURE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING", "NO_STATUS":
				result.Complete = false
			}
			if attempt.Counts != nil && (len(reds) < *attempt.Counts.Executed-*attempt.Counts.Passed ||
				len(attempt.Failures) == 0 && *attempt.Counts.Executed != *attempt.Counts.Passed) {
				result.Complete = false
			}
		}
	}
	result.Complete = result.Complete && executed > 0 && len(problems) == 0
	return result, errors.Join(problems...)
}

func zeroCount(count *int) bool { return count != nil && *count == 0 }

func validLabel(label string) bool {
	return (strings.HasPrefix(label, "//") || strings.HasPrefix(label, "@") && strings.Contains(label, "//")) &&
		!strings.ContainsAny(label, " \t\r\n")
}

type attemptIdentity struct {
	configuration       string
	run, shard, attempt int
}

func (a attempt) reds(label string, seen map[attemptIdentity]bool) ([]Key, error) {
	if a.Configuration == "" || a.Run == nil || *a.Run < 0 || a.Shard == nil || *a.Shard < 0 ||
		a.Number == nil || *a.Number < 0 || a.Counts != nil && !a.Counts.valid() {
		return nil, errors.New("attempt identity or case counts are invalid")
	}
	id := attemptIdentity{a.Configuration, *a.Run, *a.Shard, *a.Number}
	if seen[id] {
		return nil, errors.New("receipt repeats an attempt")
	}
	seen[id] = true
	key := Key{Target: label, Configuration: a.Configuration, Shard: *a.Shard}
	switch a.Status {
	case "PASSED":
		if len(a.Failures) != 0 || a.Counts != nil && *a.Counts.Passed != *a.Counts.Executed {
			return nil, errors.New("passing attempt includes a failed case")
		}
		return nil, nil
	case "INCOMPLETE", "REMOTE_FAILURE", "FAILED_TO_BUILD", "TOOL_HALTED_BEFORE_TESTING", "NO_STATUS":
		if len(a.Failures) == 0 {
			return nil, nil
		}
		return a.caseReds(key)
	case "FAILED", "FLAKY", "TIMEOUT":
		if len(a.Failures) == 0 {
			return []Key{key}, nil
		}
		return a.caseReds(key)
	default:
		return nil, fmt.Errorf("unknown attempt status %q", a.Status)
	}
}

func (a attempt) caseReds(key Key) ([]Key, error) {
	reds := make([]Key, 0, len(a.Failures))
	var malformed bool
	seen := make(map[Key]bool, len(a.Failures))
	for _, encoded := range a.Failures {
		var failure []*string
		if json.Unmarshal(encoded, &failure) != nil || len(failure) != 3 ||
			failure[0] == nil || failure[1] == nil || failure[2] == nil || *failure[1] == "" || !validDigest(*failure[2]) {
			malformed = true
			continue
		}
		key.Classname, key.Name = *failure[0], *failure[1]
		if seen[key] {
			continue
		}
		seen[key] = true
		reds = append(reds, key)
	}
	if malformed {
		return reds, errors.New("invalid failed case tuple")
	}
	return reds, nil
}

func (c caseCounts) valid() bool {
	return c.Executed != nil && c.Passed != nil && c.Skipped != nil &&
		*c.Passed >= 0 && *c.Skipped >= 0 && *c.Executed >= *c.Passed
}

func validDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}

func decode(r io.Reader, value any) error {
	d := json.NewDecoder(r)
	if err := d.Decode(value); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return errors.New("expected exactly one JSON document")
	}
	return nil
}
