package changeplan

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/going/question"
)

// Survive is deferred in each goroutine that ReadLine starts. It recovers a panic of the decision
// that the goroutine reads, says so, and calls then, which leaves the decision unread.
type Survive func(doing, run string, then func())

// ReadLine reads the words with the two typed decisions the first line needs, at the same time:
// what the words would write, and whether they ask a question or for more than one new issue. The
// caller bounds the time, and
// question.FirstLine turns the reading into the line. A decision that fails, panics or runs out of
// time is left unread, which FirstLine takes as not decided. The command bar's line route reads
// the line of words as they are typed, and a run that starts with no line reads its own with it.
func ReadLine(ctx context.Context, decide Decide, request Request, survive Survive) question.Reading {
	type asked struct{ asks, alone *bool }
	writes, asks := make(chan *question.Writes, 1), make(chan asked, 1)
	go func() {
		defer survive("read what a first line changes", "", func() { writes <- nil })
		wants, err := ReadWants(ctx, decide, request)
		if err != nil {
			writes <- nil
			return
		}
		writes <- &question.Writes{Create: wants.Create, Change: wants.Change}
	}()
	go func() {
		defer survive("read whether a first line asks", "", func() { asks <- asked{} })
		state, _ := json.Marshal(map[string]string{"request": request.Words})
		found, err := decide(ctx, state, question.AsksQuestions())
		if err != nil {
			asks <- asked{}
			return
		}
		asks <- asked{asks: new(question.Asks(found)), alone: new(question.Alone(found))}
	}()
	read := <-asks
	return question.Reading{Writes: <-writes, Asks: read.asks, Alone: read.alone}
}
