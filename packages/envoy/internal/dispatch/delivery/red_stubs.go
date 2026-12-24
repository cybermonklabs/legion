package delivery

// Red stubs (INFRA-3663 PR B, Task 1 red Job): the smallest names the tests compile against, with
// today's behaviour. Tasks 3 and 4 replace this file.

import (
	"strings"
)

type storedHead struct {
	name, readVia, own string
	id                 int64
	issueKey           string
}

type identitySource int

const (
	identityEvent identitySource = iota
	identityGitHubRead
	identityStoredPass
)

type identityAnswer int

const (
	identitySame identityAnswer = iota
	identityOther
	identityUnknown
)

type identityIn struct {
	rowKey, pullRepo, headName string
	headID                     int64
	stored                     storedHead
	source                     identitySource
}

type identityOut struct {
	answer              identityAnswer
	fork                bool
	heldName, keptIssue string
	writeName           string
	writeID             int64
}

func headIdentity(identityIn) identityOut { return identityOut{} }

func storedPassIdentity(string, *string, storedHead) (identityIn, bool) { return identityIn{}, false }

type recheckOutcome int

const (
	recheckSameRow recheckOutcome = iota
	recheckAgrees
	recheckOvertaken
)

func identityRecheck(identityOut, identityOut, storedHead, storedHead, bool, func(string, string) bool) recheckOutcome {
	return recheckSameRow
}

func (head AttributedHead) Names(repo string) bool { return strings.EqualFold(head.Repo, repo) }

func (head AttributedHead) Newest() NewestHead {
	return NewestHead{Repo: head.Repo, Number: head.Number, HeadSHA: head.HeadSHA}
}

func (h NewestHead) Names(repo string) bool { return strings.EqualFold(h.Repo, repo) }

func (h NewestHead) CIRecordRepo(func(string) (bool, error)) string { return h.Repo }

func (h NewestHead) ScopedRepo(scope string) string { return scope }

func HeadAt(heads []NewestHead, sha string) (NewestHead, bool) {
	for _, head := range heads {
		if head.HeadSHA == sha {
			return head, true
		}
	}
	return NewestHead{}, false
}

func AttributedHeadAt(heads []AttributedHead, sha string) (AttributedHead, bool) {
	for _, head := range heads {
		if head.HeadSHA == sha {
			return head, true
		}
	}
	return AttributedHead{}, false
}

func CIHeadFor(heads []NewestHead, _ string, _, _, _ func(NewestHead) bool) (NewestHead, bool) {
	if len(heads) == 0 {
		return NewestHead{}, false
	}
	return heads[0], true
}
