package telemetrytest

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

// githubUseFixture is a fixture of github_rate messages declared as streams (c-github-use's,
// testdata/github-use/fixture.json): each stream is one process's messages for one scope, one a
// minute from First for Minutes minutes, numbered from 1, each listing every caller of Callers
// with the calls of its Calls rows that cover the minute, the windows and holds declared at the
// minute, and none of the minutes Removed, whose seq is then missing; a minute of Retired, one of
// Removed, goes on its scope's retired CI-lane subject in place of the stream's.
type githubUseFixture struct {
	Installation struct {
		ID      uint64 `json:"id"`
		Account string `json:"account"`
	} `json:"installation"`
	App     uint64            `json:"app"`
	Streams []githubUseStream `json:"streams"`
}

// githubUseStream is one process's messages for one scope (githubUseFixture).
type githubUseStream struct {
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
		Caller string `json:"caller"`
		From   int    `json:"from"`
		To     int    `json:"to"`
		Every  int    `json:"every"`
		githubRateCalls
	} `json:"calls"`
	Windows []struct {
		Minute int `json:"minute"`
		githubRateWindow
	} `json:"windows"`
	Holds []struct {
		Minute int `json:"minute"`
		githubRateHold
	} `json:"holds"`
	Removed []int `json:"removed"`
	Retired []int `json:"retired"`
}

// LoadGithubUseFixture reads the fixture at path and answers its messages as github-rate
// publishes, stream by stream, each in minute order, the removed minutes left out but for the
// retired ones, each on its scope's retired subject, notifications.ci.<scope>.<id>.github_rate.
func LoadGithubUseFixture(path string) ([]Publish, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fixture githubUseFixture
	if err := json.Unmarshal(data, &fixture); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var publishes []Publish
	for _, stream := range fixture.Streams {
		first, err := time.Parse(time.RFC3339Nano, stream.First)
		if err != nil {
			return nil, fmt.Errorf("%s: first: %w", stream.Name, err)
		}
		for _, minute := range stream.Retired {
			if !slices.Contains(stream.Removed, minute) {
				return nil, fmt.Errorf("%s: retired minute %d is not removed from the stream", stream.Name, minute)
			}
		}
		for minute := range stream.Minutes {
			retired := slices.Contains(stream.Retired, minute)
			if slices.Contains(stream.Removed, minute) && !retired {
				continue
			}
			message := stream.message(fixture, first, minute)
			payload, err := json.Marshal(message)
			if err != nil {
				return nil, err
			}
			publish := Publish{Route: "github-rate", Payload: payload, Path: fmt.Sprintf("%s, minute %d", stream.Name, minute)}
			if retired {
				publish.Subject = message.retiredSubject()
				publish.Path += ", on the retired subject"
			}
			publishes = append(publishes, publish)
		}
	}
	return publishes, nil
}

// retiredSubject is the subject of the message's scope on the retired CI lane,
// notifications.ci.<scope>.<id>.github_rate, which the event store does not read.
func (message githubRatePayload) retiredSubject() string {
	switch message.ScopeKind {
	case "installation":
		return contracts.GithubCISubject(message.Account, "_", "github_rate")
	case "app":
		return contracts.GithubCISubject("_app", message.ScopeID, "github_rate")
	}
	return contracts.GithubCISubject("_none", message.Program, "github_rate")
}

// githubRateTime is t as a github_rate message writes a time: RFC 3339 in UTC with Z, as Go's
// time.Time marshals after UTC.
func githubRateTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

// message is the stream's message at minute.
func (s githubUseStream) message(fixture githubUseFixture, first time.Time, minute int) githubRatePayload {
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
				listed.Calls = append(listed.Calls, calls.githubRateCalls)
			}
		}
		message.Callers = append(message.Callers, listed)
	}
	for _, window := range s.Windows {
		if window.Minute == minute {
			message.Windows = append(message.Windows, window.githubRateWindow)
		}
	}
	for _, hold := range s.Holds {
		if hold.Minute == minute {
			message.HoldsSet = append(message.HoldsSet, hold.githubRateHold)
		}
	}
	return message
}

// githubRatePayload is a github_rate message's payload: an id the message does not name is null,
// a first message's previous_read_at is null, and leaving is always present.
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
