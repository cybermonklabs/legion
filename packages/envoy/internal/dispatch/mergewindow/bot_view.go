package mergewindow

import (
	"context"
	"sync"
)

const takesAtOnce = 8

type HeadRef struct {
	Number int    `json:"number"`
	Head   string `json:"head"`
}

type BotView interface {
	Facts(ctx context.Context, s Snapshot) (*BotFacts, error)
	WouldTake(ctx context.Context, s Snapshot, pr PullRequest, base string) (take bool, unread string)
}

type BotFacts struct {
	InFlight  []HeadRef
	Excluded  []HeadRef
	Revisions map[int]string
	Unread    string
	Takes     map[int]BotTake `json:"-"`
}

type BotTake struct {
	Take   bool
	Unread string
}

func (e *Evaluator) botTakes(ctx context.Context, s Snapshot, w *window) map[int]BotTake {
	if e.Bot == nil || s.Bot == nil || s.Bot.Unread != "" {
		return nil
	}
	var asked []int
	for i := range w.prs {
		if w.maySetRank(i) {
			asked = append(asked, i)
		}
	}
	if len(asked) == 0 {
		return nil
	}
	answers := make([]BotTake, len(asked))
	slots := make(chan struct{}, takesAtOnce)
	var wg sync.WaitGroup
	for k, i := range asked {
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			pr := w.prs[i]
			answers[k].Take, answers[k].Unread = e.Bot.WouldTake(ctx, s, pr, w.bases[pr.BaseRef])
		})
	}
	wg.Wait()
	takes := make(map[int]BotTake, len(asked))
	for k, i := range asked {
		takes[w.prs[i].Number] = answers[k]
	}
	return takes
}
