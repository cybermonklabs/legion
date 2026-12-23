//go:build natslive

// The agent-input vectors, packages/contracts/fixtures/envoy-native/agent-input.json, which
// src/envoy-native-subjects.test.ts runs too.

package native_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
)

type agentInputVector struct {
	Token   string `json:"token"`
	Project string `json:"project"`
	Session string `json:"session"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
}

func (v agentInputVector) input() native.AgentInput {
	return native.AgentInput{Token: v.Token, Project: v.Project, Session: v.Session, Kind: v.Kind, Version: v.Version}
}

// AgentInputSubject builds each family subject and refuses each argument its vector refuses;
// ParseAgentInputSubject tells the family, a malformed subject under its prefix (v2, an unknown
// kind, a wildcard, empty or project-less token, a token that names no project, an empty or dotted
// session and an extra token) and a subject outside it apart, reading the project through the
// notifications.legion.> row; and ReadOrigin gives each copy its origin or its refusal.
func TestAgentInputSubjectVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Build []struct {
			Token   string `json:"token"`
			Session string `json:"session"`
			Kind    string `json:"kind"`
			Want    string `json:"want"`
			Refused bool   `json:"refused"`
		} `json:"build"`
		Parse []struct {
			Subject string           `json:"subject"`
			Class   string           `json:"class"`
			Input   agentInputVector `json:"input"`
			Reason  string           `json:"reason"`
		} `json:"parse"`
		Origin []struct {
			Name       string            `json:"name"`
			Mailbox    string            `json:"mailbox"`
			Subject    string            `json:"subject"`
			Project    string            `json:"project"`
			Session    string            `json:"session"`
			AgentInput *agentInputVector `json:"agent_input"`
			Refused    string            `json:"refused"`
		} `json:"origin"`
	}
	readVectors(t, "agent-input", &vectors)
	atLeast(t, "builds", len(vectors.Build), 10)
	atLeast(t, "parses", len(vectors.Parse), 22)
	atLeast(t, "origins", len(vectors.Origin), 11)
	for _, row := range vectors.Build {
		got, err := native.AgentInputSubject(row.Token, row.Session, row.Kind)
		switch {
		case row.Refused && err == nil:
			t.Errorf("AgentInputSubject(%q, %q, %q) = %q, want a refusal", row.Token, row.Session, row.Kind, got)
		case !row.Refused && (err != nil || got != row.Want):
			t.Errorf("AgentInputSubject(%q, %q, %q) = %q, %v; want %q", row.Token, row.Session, row.Kind, got, err, row.Want)
		}
	}
	for _, row := range vectors.Parse {
		want := native.AgentInputParse{Class: row.Class, Reason: row.Reason}
		if row.Class == subjectspec.AgentInputInFamily {
			want.Input = row.Input.input()
			if project, _, _ := contracts.SubjectProject(row.Subject); project != row.Input.Project {
				t.Errorf("SubjectProject(%q) = %q, want the family's project %q from the legion row", row.Subject, project, row.Input.Project)
			}
		}
		if got := native.ParseAgentInputSubject(row.Subject); got != want {
			t.Errorf("ParseAgentInputSubject(%q) = %+v, want %+v", row.Subject, got, want)
		}
	}
	for _, row := range vectors.Origin {
		origin, err := native.ReadOrigin(row.Mailbox, row.Subject, row.Project, row.Session)
		if row.Refused != "" {
			var refusal *native.AgentInputRefusal
			if !errors.As(err, &refusal) || refusal.Case != row.Refused {
				t.Errorf("%s: ReadOrigin = %+v, %v; want the refusal %s: %s", row.Name, origin, err, subjectspec.AgentInputRefused, row.Refused)
			}
			continue
		}
		if err != nil || origin.Subject != row.Subject || origin.Project != row.Project {
			t.Errorf("%s: ReadOrigin = %+v, %v; want the origin %q of %q", row.Name, origin, err, row.Subject, row.Project)
			continue
		}
		switch {
		case row.AgentInput == nil && origin.AgentInput != nil:
			t.Errorf("%s: ReadOrigin gave an agent input %+v to a copy of another family", row.Name, *origin.AgentInput)
		case row.AgentInput != nil && (origin.AgentInput == nil || *origin.AgentInput != row.AgentInput.input()):
			t.Errorf("%s: ReadOrigin's agent input = %+v, want %+v", row.Name, origin.AgentInput, row.AgentInput.input())
		}
	}
}
