//go:build natslive

package slice

type holds struct {
	beforeCopy, afterCopy func(session string, logSeq uint64)
	afterList             func(logSeq uint64)
	beforeNewest          func(session string)
	beforeMail, beforeLog func(seq uint64)
	afterCount            func(session string)
	beforeCompare         func(session string)
	beforeMissing         func(session string)
}

func (h holds) mailCounted(session string) {
	if h.afterCount != nil {
		h.afterCount(session)
	}
}

func (h holds) compareDue(session string) {
	if h.beforeCompare != nil {
		h.beforeCompare(session)
	}
}

func (h holds) missingDue(session string) {
	if h.beforeMissing != nil {
		h.beforeMissing(session)
	}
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

func (h holds) logDue(seq uint64) {
	if h.beforeLog != nil {
		h.beforeLog(seq)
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
