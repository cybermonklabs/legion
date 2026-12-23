package upkeep

import (
	"time"

	"github.com/jackc/pgx/v5/pgtype"
)

// IssueQueueStart is the issue's queue row and hashes before applying any marks.
// StoredHash can exist without VectorHash when the stored text has no vector.
type IssueQueueStart struct {
	Queue      QueueEnd
	StoredHash *string
	VectorHash *string
}

// IssueTextMark describes one committed write. A nil Hash means deletion.
// Text is present only if the reader requested it and the issue still existed at this mark.
// MarkdownBytes is the markdown the reader read for the mark, in bytes: its version's, where
// that row still stands, plus its kept markdown's, where it has one (which then wins), so a mark
// read twice counts both reads. A mark that read neither, as a deleted issue's, has 0.
type IssueTextMark struct {
	ID            int64
	XID           pgtype.Uint64
	WrittenAt     time.Time
	Hash          *string
	Text          *string
	MarkdownBytes int64
}

// QueueEnd is the queue row after planning. A nil Hash means no row.
type QueueEnd struct {
	Hash *string
	Dead bool
}

// QueueAction records one queued, satisfied, repair, or clear operation. A clear
// has no hash and writes no witness. A repair has no originating mark and can
// either queue work or be satisfied by the stored vector.
type QueueAction struct {
	Outcome   string
	Mark      *IssueTextMark
	Hash      *string
	Satisfied bool
}

// PlanIssueQueue applies marks in order and then reconciles with the current text.
// With no text marks the worker does not touch the queue. The actions and end
// borrow references to the inputs; planning reads no text and does not change them.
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
