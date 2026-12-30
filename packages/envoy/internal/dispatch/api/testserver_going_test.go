package api

import "time"

type goingTestOptions struct {
	answerer      Answerer
	answerModel   string
	planningOff   bool
	goingRunLease time.Duration
}

func goingTestInput(options goingTestOptions) GoingDepsInput {
	input := GoingDepsInput{Answerer: options.answerer, AnswerModel: options.answerModel, GoingRunLease: options.goingRunLease}
	if options.answerer != nil && !options.planningOff {
		input.Decider = &Decider{timeout: time.Second}
	}
	return input
}
