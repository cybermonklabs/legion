package upkeep

import "time"

type IssueQueueStart struct {
	QueuedHash *string
	StoredHash *string
	VectorHash *string
}

type IssueTextMark struct {
	ID        int64
	WrittenAt time.Time
	Hash      *string
}

type QueueAction struct {
	Outcome   string
	Mark      *IssueTextMark
	Hash      *string
	Satisfied bool
}

func PlanIssueQueue(start IssueQueueStart, marks []IssueTextMark, current *string) (actions []QueueAction) {
	if len(marks) == 0 {
		return nil
	}

	previous := ""
	if start.QueuedHash != nil {
		previous = *start.QueuedHash
	} else if start.StoredHash != nil {
		previous = *start.StoredHash
	}
	enqueue := func(hash *string, mark *IssueTextMark) {
		satisfied := start.VectorHash != nil && *start.VectorHash == *hash
		outcome := "repair"
		if mark != nil {
			outcome = "queued"
			if satisfied {
				outcome = "satisfied"
			}
		}
		actions = append(actions, QueueAction{Outcome: outcome, Mark: mark, Hash: hash, Satisfied: satisfied})
	}
	for i := range marks {
		mark := &marks[i]
		switch {
		case mark.Hash == nil:
			actions = append(actions, QueueAction{Outcome: "clear", Mark: mark})
			previous = ""
		case *mark.Hash != previous:
			enqueue(mark.Hash, mark)
			previous = *mark.Hash
		}
	}
	if current == nil {
		actions = append(actions, QueueAction{Outcome: "clear"})
	} else if *current != previous {
		enqueue(current, nil)
	}
	return actions
}
