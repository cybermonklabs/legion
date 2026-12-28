package steprecord

import (
	"regexp"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

const (
	KindStep  = contracts.StepKindStep
	KindRetro = contracts.StepKindRetro
	KindMerge = contracts.StepKindMerge
)

const (
	ResultPassed  = contracts.StepResultPassed
	ResultFailed  = contracts.StepResultFailed
	ResultStopped = contracts.StepResultStopped
)

const (
	CodeInput      = contracts.StepInputCode
	CodeWriter     = contracts.StepWriterCode
	CodeOtherIssue = contracts.StepOtherIssueCode
)

const (
	CodePlanInput      = contracts.PlanInputCode
	CodePlanOtherIssue = contracts.PlanOtherIssueCode
)

func AgentTextHolds(text string) bool {
	return contracts.StepAgentTextHolds(text)
}

const AnswersMax = contracts.StepAnswersMax

type AnswersFault = contracts.StepAnswersFault

const (
	AnswersHold      = contracts.StepAnswersHold
	AnswersTooMany   = contracts.StepAnswersTooMany
	AnswerModelForm  = contracts.StepAnswerModelForm
	AnswerNoCall     = contracts.StepAnswerNoCall
	AnswerModelTwice = contracts.StepAnswerModelTwice
)

func CheckAnswers[E any](answers []E, pair func(E) (model string, calls int64)) (AnswersFault, int) {
	return contracts.CheckStepAnswers(answers, pair)
}

const (
	TaskIDMax  = contracts.StepTaskMax
	TaskIDRule = contracts.StepTaskRule
)

var taskID = regexp.MustCompile(contracts.StepTaskPattern)

func TaskIDHolds(id string) bool {
	return taskID.MatchString(id)
}

func PlaceHolds(kind string, place int) bool {
	return contracts.StepPlaceHolds(kind, place)
}

const (
	RatingLeast     = contracts.PlanRatingLeast
	RatingMost      = contracts.PlanRatingMost
	RatingReasonMax = contracts.PlanReasonMax
)

type RatingFault = contracts.PlanRatingFault

const (
	RatingHolds       = contracts.PlanRatingHolds
	RatingOffScale    = contracts.PlanRatingOffScale
	RatingReasonBlank = contracts.PlanReasonBlank
	RatingReasonLong  = contracts.PlanReasonLong
)

func CheckRating(rating int, reason string) RatingFault {
	return contracts.CheckPlanRating(rating, reason)
}
