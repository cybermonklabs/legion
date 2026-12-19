package telemetrytest

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"
)

// GithubUseFixture is a fixture of github_rate messages declared as streams (c-github-use's,
// testdata/github-use/fixture.json): each stream is one process's messages for one scope, one a
// minute from First for Minutes minutes, numbered from 1, each listing every caller of Callers
// with the calls of its Calls rows that cover the minute, the windows and holds declared at the
// minute, and none of the minutes Removed, whose seq is then missing.
type GithubUseFixture struct {
	Installation struct {
		ID      uint64 `json:"id"`
		Account string `json:"account"`
	} `json:"installation"`
	App     uint64            `json:"app"`
	Streams []GithubUseStream `json:"streams"`
}

// GithubUseStream is one process's messages for one scope (GithubUseFixture).
type GithubUseStream struct {
	Name       string `json:"name"`
	Program    string `json:"program"`
	Deployment string `json:"deployment"`
	Project    string `json:"project"`
	Process    string `json:"process"`
	Started    string `json:"started"`
	// Scope is installation, app or none.
	Scope   string   `json:"scope"`
	First   string   `json:"first"`
	Minutes int      `json:"minutes"`
	Callers []string `json:"callers"`
	Calls   []struct {
		Caller      string `json:"caller"`
		From        int    `json:"from"`
		To          int    `json:"to"`
		Every       int    `json:"every"`
		Resource    string `json:"resource"`
		StatusClass string `json:"status_class"`
		Count       uint64 `json:"count"`
	} `json:"calls"`
	Windows []struct {
		Minute    int    `json:"minute"`
		Resource  string `json:"resource"`
		Limit     uint64 `json:"limit"`
		Remaining uint64 `json:"remaining"`
		Used      uint64 `json:"used"`
		Reset     string `json:"reset"`
	} `json:"windows"`
	Holds []struct {
		Minute    int    `json:"minute"`
		HoldID    string `json:"hold_id"`
		ScopeKind string `json:"scope_kind"`
		ScopeID   string `json:"scope_id"`
		Stops     string `json:"stops"`
		StopsName string `json:"stops_name"`
		StartedAt string `json:"started_at"`
		Until     string `json:"until"`
		Cause     string `json:"cause"`
		Detail    string `json:"detail"`
	} `json:"holds"`
	Removed []int `json:"removed"`
}

// LoadGithubUseFixture reads the fixture at path and answers its messages as github-rate
// publishes, stream by stream, each in minute order, the removed minutes left out.
func LoadGithubUseFixture(path string) ([]Publish, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fixture GithubUseFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var publishes []Publish
	for _, stream := range fixture.Streams {
		first, err := time.Parse(time.RFC3339Nano, stream.First)
		if err != nil {
			return nil, fmt.Errorf("%s: first: %w", stream.Name, err)
		}
		for minute := range stream.Minutes {
			if slices.Contains(stream.Removed, minute) {
				continue
			}
			payload, err := json.Marshal(stream.message(fixture, first, minute))
			if err != nil {
				return nil, err
			}
			publishes = append(publishes, Publish{Route: "github-rate", Payload: payload, Path: fmt.Sprintf("%s, minute %d", stream.Name, minute)})
		}
	}
	return publishes, nil
}

// githubRateTime is t as a github_rate message writes a time: RFC 3339 in UTC with Z, as Go's
// time.Time marshals after UTC.
func githubRateTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// message is the stream's message at minute, with the payload's keys of INFRA-3663's intake plan
// (section W1-I, I3) in its order.
func (s GithubUseStream) message(fixture GithubUseFixture, first time.Time, minute int) githubRatePayload {
	readAt := first.Add(time.Duration(minute) * time.Minute)
	message := githubRatePayload{
		ScopeKind: s.Scope, Deployment: s.Deployment, Project: s.Project, Program: s.Program, Process: s.Process,
		ProcessStartedAt: s.Started, Seq: uint64(minute) + 1, ReadAt: githubRateTime(readAt),
		Windows: []githubRateWindow{}, Callers: []githubRateCaller{}, HoldsSet: []githubRateHold{},
	}
	app := fixture.App
	switch s.Scope {
	case "installation":
		installation := fixture.Installation.ID
		message.ScopeID, message.AppID, message.InstallationID, message.Account = fmt.Sprint(installation), &app, &installation, fixture.Installation.Account
	case "app":
		message.ScopeID, message.AppID = fmt.Sprint(app), &app
	default:
		message.ScopeID = s.Program
	}
	if minute > 0 {
		previous := githubRateTime(readAt.Add(-time.Minute))
		message.PreviousReadAt = &previous
	}
	for _, caller := range s.Callers {
		listed := githubRateCaller{Caller: caller, Calls: []githubRateCalls{}}
		for _, calls := range s.Calls {
			if calls.Caller == caller && minute >= calls.From && minute <= calls.To && (minute-calls.From)%calls.Every == 0 {
				listed.Calls = append(listed.Calls, githubRateCalls{Resource: calls.Resource, StatusClass: calls.StatusClass, Count: calls.Count})
			}
		}
		message.Callers = append(message.Callers, listed)
	}
	for _, window := range s.Windows {
		if window.Minute == minute {
			message.Windows = append(message.Windows, githubRateWindow{Resource: window.Resource, Limit: window.Limit, Remaining: window.Remaining, Used: window.Used, Reset: window.Reset})
		}
	}
	for _, hold := range s.Holds {
		if hold.Minute == minute {
			message.HoldsSet = append(message.HoldsSet, githubRateHold{HoldID: hold.HoldID, ScopeKind: hold.ScopeKind, ScopeID: hold.ScopeID, Stops: hold.Stops,
				StopsName: hold.StopsName, StartedAt: hold.StartedAt, Until: hold.Until, Cause: hold.Cause, Detail: hold.Detail})
		}
	}
	return message
}

// githubRatePayload is a github_rate message's payload (INFRA-3663's intake plan, section W1-I,
// I3): an id the message does not name is null, a first message's previous_read_at is null, and
// leaving is always present.
type githubRatePayload struct {
	ScopeKind        string             `json:"scope_kind"`
	ScopeID          string             `json:"scope_id"`
	AppID            *uint64            `json:"app_id"`
	InstallationID   *uint64            `json:"installation_id"`
	Account          string             `json:"account"`
	Deployment       string             `json:"deployment"`
	Project          string             `json:"project"`
	Program          string             `json:"program"`
	Process          string             `json:"process"`
	ProcessStartedAt string             `json:"process_started_at"`
	Seq              uint64             `json:"seq"`
	ReadAt           string             `json:"read_at"`
	PreviousReadAt   *string            `json:"previous_read_at"`
	Leaving          bool               `json:"leaving"`
	Windows          []githubRateWindow `json:"windows"`
	Callers          []githubRateCaller `json:"callers"`
	HoldsSet         []githubRateHold   `json:"holds_set"`
}

type githubRateWindow struct {
	Resource  string `json:"resource"`
	Limit     uint64 `json:"limit"`
	Remaining uint64 `json:"remaining"`
	Used      uint64 `json:"used"`
	Reset     string `json:"reset"`
}

type githubRateCaller struct {
	Caller string            `json:"caller"`
	Calls  []githubRateCalls `json:"calls"`
}

type githubRateCalls struct {
	Resource    string `json:"resource"`
	StatusClass string `json:"status_class"`
	Count       uint64 `json:"count"`
}

type githubRateHold struct {
	HoldID    string `json:"hold_id"`
	ScopeKind string `json:"scope_kind"`
	ScopeID   string `json:"scope_id"`
	Stops     string `json:"stops"`
	StopsName string `json:"stops_name"`
	StartedAt string `json:"started_at"`
	Until     string `json:"until"`
	Cause     string `json:"cause"`
	Detail    string `json:"detail"`
}
