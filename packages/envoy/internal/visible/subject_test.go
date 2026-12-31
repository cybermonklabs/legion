package visible

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestJudgeSubject(t *testing.T) {
	t.Parallel()
	listed := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	issue := func(project string) string {
		return contracts.DispatchIssueSubject(project, project+"-1", "issue.updated")
	}
	instruction, err := native.AgentInputSubject("infra", replaced, native.AgentInputInstruction)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		reader  Reader
		list    PrivateList
		subject string
		want    Answer
	}{
		{"an own project", limited("INFRA"), listed, issue("INFRA"), Whole},
		{"another project for a limited member", limited("INFRA"), listed, issue("PUB"), Withheld},
		{"a public project for a full member", full("INFRA"), listed, issue("PUB"), Whole},
		{"a private project outside the rights", full("INFRA"), listed, issue("PRIV"), Withheld},
		{"a project while the list is unread", full("INFRA"), PrivateList{}, issue("PUB"), NotNow},
		{"a project while the rights are unread", rightsUnread(), listed, issue("PRIV"), NotNow},
		{"an event of GitHub for a limited member", limited("INFRA"), listed, githubLane, Withheld},
		{"an event of GitHub for a full member", full("INFRA"), listed, githubLane, Whole},
		{"a team, whose projects the subject does not show", limited("INFRA"), listed, teamLane, Whole},
		{"the own subject under another project", limited("INFRA"), listed, contracts.AgentSubject("PUB", reads), Whole},
		{"an instruction to a replaced session", successor("INFRA"), listed, instruction, AnotherSession},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := JudgeSubject(row.reader, row.list, row.subject); got != row.want {
				t.Errorf("answer %d, want %d", got, row.want)
			}
		})
	}
}
