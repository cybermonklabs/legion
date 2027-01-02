package visible

import (
	"strings"

	"github.com/cybermonklabs/legion/internal/contracts"
)

// JudgeSubject is what a message's subject alone decides, for a caller who would else read a text in vain. It knows
// nothing of the daemon's instructions, which Judge keeps from the session after the one that they were for.
//
// Withheld is the answer of Judge too, whatever the text says. NotNow means that Judge shows nothing of the message now.
// With Whole the rest of Copy decides: it can name a project that hides the message, and on a subject of no project it
// can name the one that shows it.
func JudgeSubject(reader Reader, private PrivateList, subject string) Answer {
	worst := seen
	if HasPrivateName(subject, "") {
		owner, valid := PrivateEventOwnerOf(subject)
		if !valid {
			return Withheld
		}
		worst = reader.seesPrivate(owner.Project, private)
	}
	if reader.Member != FullMember && contracts.VisibilityEventFamily(subject) == contracts.GithubEvents {
		worst = max(worst, reader.seesBeyondRights())
	}
	var named []string
	if !strings.HasPrefix(subject, contracts.AgentTopicPrefix) {
		named = contracts.SubjectProjects(subject)
	}
	return judge(reader, private, worst, named, nil, nil).Answer
}
