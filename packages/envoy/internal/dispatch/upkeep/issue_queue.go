package upkeep

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

type IssueQueueStart struct {
	Queue      QueueEnd
	StoredHash *string
	VectorHash *string
}

type IssueTextMark struct {
	ID            int64
	XID           pgtype.Uint64
	WrittenAt     time.Time
	Hash          *string
	Text          *string
	MarkdownBytes int64
}

type QueueEnd struct {
	Hash *string
	Dead bool
}

type QueueAction struct {
	Outcome   string
	Mark      *IssueTextMark
	Hash      *string
	Satisfied bool
}

func PlanIssueQueue(start IssueQueueStart, marks []IssueTextMark, current *string) (actions []QueueAction, end QueueEnd) {
	end = start.Queue
	if len(marks) == 0 {
		return actions, end
	}

	previous := ""
	if start.Queue.Hash != nil {
		previous = *start.Queue.Hash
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
		end = QueueEnd{}
		if !satisfied {
			end.Hash = hash
		}
	}
	for i := range marks {
		mark := &marks[i]
		switch {
		case mark.Hash == nil:
			actions = append(actions, QueueAction{Outcome: "clear", Mark: mark})
			end = QueueEnd{}
			previous = ""
		case *mark.Hash != previous:
			enqueue(mark.Hash, mark)
			previous = *mark.Hash
			if actions[len(actions)-1].Satisfied {
				return actions, end
			}
		}
	}
	if current == nil {
		actions = append(actions, QueueAction{Outcome: "clear"})
		end = QueueEnd{}
	} else if *current != previous {
		enqueue(current, nil)
	}
	return actions, end
}
