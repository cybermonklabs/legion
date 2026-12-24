package mergebot

import (
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const (
	QueueQueued   = "queued"
	QueueBuilding = "building"
	QueueFailed   = "failed"
	QueueMerged   = "merged"
	QueueLeft     = "left"
)

func QueueEntryID(repo string, number int, head string) string {
	var buf [192]byte
	name := append(buf[:0], "https://github.com/"...)
	name = append(name, strings.ToLower(repo)...)
	name = append(name, "/pull/"...)
	name = strconv.AppendInt(name, int64(number), 10)
	name = append(name, '#')
	name = append(name, strings.ToLower(head)...)
	return uuid.NewSHA1(uuid.NameSpaceURL, name).String()
}

func (l LeftOut) QueueRefusals() []CheckRefusal {
	if len(l.Failing) == 0 {
		if l.Check == "" {
			return nil
		}
		return []CheckRefusal{{CheckID: l.Check, Reason: string(l.Reason)}}
	}
	out := make([]CheckRefusal, 0, len(l.Failing)+len(l.Refusals))
	for _, check := range l.Failing {
		start := len(out)
		for _, refusal := range l.Refusals {
			if refusal.CheckID != check {
				continue
			}
			if refusal.Reason == "" {
				refusal.Reason = string(LeftOutIssueResultsNotPassed)
			}
			out = append(out, refusal)
		}
		if len(out) == start {
			out = append(out, CheckRefusal{CheckID: check, Reason: string(LeftOutIssueResultsNotPassed)})
		}
	}
	return out
}
