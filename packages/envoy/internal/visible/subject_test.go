package visible

import (
	"testing"

	"github.com/cybermonklabs/legion/internal/contracts"
)

func TestJudgeSubject(t *testing.T) {
	t.Parallel()
	listed := PrivateList{State: ListWhole, Projects: []string{"PRIV"}}
	issue := func(project string) string {
		return contracts.DispatchIssueSubject(project, project+"-1", "issue.updated")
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
		{"a private name of an own project", limited("PRIV"), listed, planOfPriv, Whole},
		{"a private name whose project is private no more", full("INFRA"), PrivateList{State: ListWhole}, planOfPriv, Withheld},
		{"a private name while the rights are unread", rightsUnread(), listed, planOfPriv, NotNow},
		{"a private name of no record while the rights are unread", rightsUnread(), listed, contracts.PrivateSubject("PRIV", issue("PRIV")), Withheld},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := JudgeSubject(row.reader, row.list, row.subject); got != row.want {
				t.Errorf("answer %d, want %d", got, row.want)
			}
		})
	}
}
