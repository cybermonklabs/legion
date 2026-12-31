package visible

import (
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// JudgeSubject is what a message's subject alone decides, for a caller who would else read a text in vain.
//
// Withheld and AnotherSession are the answer of Judge too, whatever the text says. NotNow means that Judge
// shows nothing of the message now. With Whole the rest of Copy decides: it can name a project that hides
// the message, and on a subject of no project it can name the one that shows it.
func JudgeSubject(reader Reader, private PrivateList, subject string) Answer {
	copied := Copy{Subject: subject, Origin: subject}
	if copied.isInputTo(reader.Replaced) {
		return AnotherSession
	}
	worst := seen
	if reader.Member != FullMember && copied.isOf(contracts.GithubEvents) {
		worst = reader.seesBeyondRights()
	}
	var named []string
	if !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		named = contracts.SubjectProjects(subject)
	}
	return judge(reader, private, worst, named, nil, nil).Answer
}
