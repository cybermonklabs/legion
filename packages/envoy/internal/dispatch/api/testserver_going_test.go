package api

type goingTestOptions struct {
	answerer    Answerer
	answerModel string
}

func goingTestInput(options goingTestOptions) GoingDepsInput {
	return GoingDepsInput{Answerer: options.answerer, AnswerModel: options.answerModel}
}
