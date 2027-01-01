package lanerepair

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type members map[string]members

var (
	whole = members(nil)
	app   = members{"id": whole, "slug": whole}

	readMembers = map[string]members{
		contracts.GithubCheckRun: {
			"id": whole, "head_sha": whole, "name": whole, "status": whole, "conclusion": whole,
			"started_at": whole, "completed_at": whole, "html_url": whole, "app": app,
			"check_suite": {"id": whole, "created_at": whole},
			"output":      {"title": whole, "summary": whole},
		},
		contracts.GithubCheckSuite: {
			"id": whole, "head_sha": whole, "head_branch": whole, "status": whole, "conclusion": whole,
			"created_at": whole, "updated_at": whole, "latest_check_runs_count": whole, "app": app,
			"pull_requests": {}, "repository": {"id": whole},
		},
		contracts.GithubWorkflowRun: {
			"id": whole, "name": whole, "run_attempt": whole, "check_suite_id": whole, "head_sha": whole, "head_branch": whole,
			"path": whole, "event": whole, "status": whole, "conclusion": whole,
			"run_started_at": whole, "updated_at": whole, "repository": {"full_name": whole, "default_branch": whole},
		},
		contracts.GithubWorkflowJob: {
			"id": whole, "run_id": whole, "run_attempt": whole, "head_sha": whole, "status": whole, "conclusion": whole,
			"started_at": whole, "completed_at": whole,
		},
		contracts.GithubStatusKind: {
			"statuses": {
				"id": whole, "context": whole, "state": whole, "created_at": whole, "target_url": whole, "description": whole,
			},
		},
	}
)

func shortBody(kind string, body json.RawMessage) (json.RawMessage, error) {
	read, known := readMembers[kind]
	if !known || len(body) == 0 {
		return body, nil
	}
	if kind != contracts.GithubCheckRun {
		return only(body, read)
	}
	run, err := objectMembers(body)
	if err != nil {
		return nil, err
	}
	if output := run["output"]; output != nil && string(output) != "null" {
		if run["output"], err = cutOutput(output); err != nil {
			return nil, err
		}
	}
	if body, err = json.Marshal(run); err != nil {
		return nil, err
	}
	return only(body, read)
}

func only(value json.RawMessage, read members) (json.RawMessage, error) {
	value = bytes.TrimSpace(value)
	switch {
	case read == nil || string(value) == "null":
		return value, nil
	case bytes.HasPrefix(value, []byte("[")):
		var each []json.RawMessage
		if err := json.Unmarshal(value, &each); err != nil {
			return nil, fmt.Errorf("read the answer: %w", err)
		}
		for i := range each {
			short, err := only(each[i], read)
			if err != nil {
				return nil, err
			}
			each[i] = short
		}
		return json.Marshal(each)
	}
	object, err := objectMembers(value)
	if err != nil {
		return nil, err
	}
	for name, member := range object {
		of, taken := read[name]
		if !taken {
			delete(object, name)
			continue
		}
		short, err := only(member, of)
		if err != nil {
			return nil, err
		}
		object[name] = short
	}
	return json.Marshal(object)
}

func objectMembers(value json.RawMessage) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(value, &object); err != nil || object == nil {
		return nil, fmt.Errorf("the answer is no JSON object (%v)", err)
	}
	return object, nil
}

func cutOutput(value json.RawMessage) (json.RawMessage, error) {
	output, err := objectMembers(value)
	if err != nil {
		return nil, err
	}
	var text struct{ Title, Summary string }
	if err := json.Unmarshal(value, &text); err != nil {
		return nil, fmt.Errorf("read the check run's output: %w", err)
	}
	cut := cievidence.CutOutput(strings.ReplaceAll(text.Title, "\x00", ""), strings.ReplaceAll(text.Summary, "\x00", ""))
	for name, value := range map[string]string{"title": cut.Title, "summary": cut.Summary} {
		if held, ok := output[name]; ok && string(held) != "null" {
			if output[name], err = json.Marshal(value); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(output)
}
