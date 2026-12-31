package legion

import "slices"

type LineIssue struct {
	Phase string
	Slot  *int
}

type WaitingLineInput struct {
	Admission *Admission
	Withheld  map[string]bool
	Issue     func(key string) (LineIssue, bool)
	Tree      func(key string) (TreeNode, bool)
}

type WaitingLine struct {
	input    WaitingLineInput
	order    []string
	places   map[string]int
	blockers map[string][]string
	withheld map[string]bool
	columns  map[string]string
}

func NewWaitingLine(input WaitingLineInput) *WaitingLine {
	line := &WaitingLine{
		input:    input,
		places:   map[string]int{},
		blockers: map[string][]string{},
		columns:  map[string]string{},
	}
	if input.Admission == nil {
		return line
	}
	for index, key := range input.Admission.Waiting {
		if _, reported := input.Issue(key); !reported {
			continue
		}
		if _, numbered := line.places[key]; numbered {
			continue
		}
		line.order = append(line.order, key)
		line.places[key] = index + 1
	}
	line.blockers = input.Admission.Blockers()
	line.withheld = input.Withheld
	return line
}

func SameLine(a, b *Admission) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return slices.Equal(a.Waiting, b.Waiting) && slices.EqualFunc(a.Blocked, b.Blocked, func(x, y BlockedIssue) bool {
		return x.Issue == y.Issue && slices.Equal(x.BlockedBy, y.BlockedBy)
	})
}

func (l *WaitingLine) queued(key string) Queued {
	switch {
	case l.input.Admission == nil:
		return QueuedUnread
	case l.places[key] > 0 || len(l.blockers[key]) > 0 || l.withheld[key]:
		return QueuedYes
	default:
		return QueuedNo
	}
}

func (l *WaitingLine) Place(key string) *int {
	place, named := l.places[key]
	if !named {
		return nil
	}
	return &place
}

func (l *WaitingLine) BlockedBy(key string) []string {
	return l.blockers[key]
}

// BlockerWithheld is whether BlockedBy lacks an issue that the reader may not see.
func (l *WaitingLine) BlockerWithheld(key string) bool {
	return l.withheld[key]
}

func (l *WaitingLine) Column(key string) string {
	if held, known := l.columns[key]; known {
		return held
	}
	l.columns[key] = ""
	issue, reported := l.input.Issue(key)
	if !reported {
		return ""
	}
	if l.unstarted(key, issue) && l.nearestCard(key) != "" {
		return ""
	}
	held := ColumnOf(issue.Phase, issue.Slot, l.queued(key))
	l.columns[key] = held
	return held
}

func (l *WaitingLine) CountedOn(key string) string {
	issue, reported := l.input.Issue(key)
	if !reported || !l.unstarted(key, issue) {
		return ""
	}
	return l.nearestCard(key)
}

func (l *WaitingLine) Queue(keys []string) []string {
	queue := make([]string, 0, len(l.order)+len(l.blockers))
	for _, key := range l.order {
		if l.Column(key) == ColumnQueue {
			queue = append(queue, key)
		}
	}
	for _, key := range keys {
		if _, named := l.places[key]; named {
			continue
		}
		if l.Column(key) == ColumnQueue {
			queue = append(queue, key)
		}
	}
	return queue
}

func (l *WaitingLine) unstarted(key string, issue LineIssue) bool {
	return waitingForASlot(issue.Phase, issue.Slot) && l.queued(key) != QueuedYes
}

func (l *WaitingLine) nearestCard(key string) string {
	for _, above := range TreeChain(key, l.input.Tree)[1:] {
		if l.Column(above) != "" {
			return above
		}
	}
	return ""
}
