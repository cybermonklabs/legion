package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type goingTestOptions struct {
	answerer    Answerer
	answerModel string
	planningOff bool
	webSearch   websearch.Provider
}

func goingTestInput(options goingTestOptions) GoingDepsInput {
	input := GoingDepsInput{Answerer: options.answerer, AnswerModel: options.answerModel, WebSearch: options.webSearch}
	if options.answerer != nil && !options.planningOff {
		input.Decider = &Decider{timeout: time.Second}
	}
	return input
}
