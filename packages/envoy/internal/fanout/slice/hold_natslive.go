//go:build natslive

package slice

type holds struct {
	beforeCopy, afterCopy func(session string, logSeq uint64)
	afterList             func(logSeq uint64)
	beforeNewest          func(session string)
	beforeMail            func(seq uint64)
}

func (h holds) newestDue(session string) {
	if h.beforeNewest != nil {
		h.beforeNewest(session)
	}
}

func (h holds) mailDue(seq uint64) {
	if h.beforeMail != nil {
		h.beforeMail(seq)
	}
}

func (h holds) copyDue(session string, logSeq uint64) {
	if h.beforeCopy != nil {
		h.beforeCopy(session, logSeq)
	}
}

func (h holds) copyAnswered(session string, logSeq uint64) {
	if h.afterCopy != nil {
		h.afterCopy(session, logSeq)
	}
}

func (h holds) listPassed(logSeq uint64) {
	if h.afterList != nil {
		h.afterList(logSeq)
	}
}
