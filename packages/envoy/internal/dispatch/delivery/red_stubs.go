package delivery

// Red stubs (INFRA-3663 PR B, Task 1 red Job): the reader names the tests compile against, with
// today's behaviour. Task 4 replaces this file.

import (
	"strings"
)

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
