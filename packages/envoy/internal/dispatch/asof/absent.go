package asof

import (
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
)

// AbsentField is absent.Field, which a route's policy names without importing asof.
//
//go:fix inline
type AbsentField = absent.Field

const (
	ReasonLiveness            = absent.ReasonLiveness
	ReasonGraph               = absent.ReasonGraph
	ReasonComponents          = absent.ReasonComponents
	ReasonPresentCursor       = absent.ReasonPresentCursor
	ReasonNoEvent             = absent.ReasonNoEvent
	ReasonPullRequest         = absent.ReasonPullRequest
	ReasonAnchorBlock         = absent.ReasonAnchorBlock
	ReasonNoToken             = absent.ReasonNoToken
	ReasonCheckRepository     = absent.ReasonCheckRepository
	ReasonUndatedBlockIndex   = absent.ReasonUndatedBlockIndex
	ReasonAnchorBlockID       = absent.ReasonAnchorBlockID
	ReasonRewrite             = absent.ReasonRewrite
	ReasonParts               = absent.ReasonParts
	ReasonProjectDefault      = absent.ReasonProjectDefault
	ReasonMigrationFill       = absent.ReasonMigrationFill
	ReasonGitHub              = absent.ReasonGitHub
	ReasonResultQualification = absent.ReasonResultQualification
	ReasonThreadMarks         = absent.ReasonThreadMarks
	ReasonPriorityRank        = absent.ReasonPriorityRank
)

// StillRequiring is fields with why as the StillRequired of each member that pointers name. It panics
// where fields hold no member of that pointer, so a row that names one stands for what it leaves out.
func StillRequiring(why string, fields []AbsentField, pointers ...string) []AbsentField {
	return absent.StillRequiring(why, fields, pointers...)
}

func IssueListingFields(prefix string) []AbsentField {
	return absent.IssueListingFields(prefix)
}

func EventLogFields() []AbsentField { return absent.EventLogFields() }

func UndatedCommentAttempt() []string { return absent.UndatedCommentAttempt() }

func UndatedMessageAttempt() []string { return absent.UndatedMessageAttempt() }

func CommentFields(prefix string) []AbsentField { return absent.CommentFields(prefix) }

func MessageFields(prefix string) []AbsentField { return absent.MessageFields(prefix) }

func AskFields(prefix string) []AbsentField { return absent.AskFields(prefix) }

func AskWordingFields(prefix string) []AbsentField {
	return absent.AskWordingFields(prefix)
}

func RouteReachFields(prefix string) []AbsentField {
	return absent.RouteReachFields(prefix)
}

func DocumentFields(prefix string) []AbsentField { return absent.DocumentFields(prefix) }

func BlockFields(prefix string) []AbsentField { return absent.BlockFields(prefix) }

func SessionAnswersFields() []AbsentField { return absent.SessionAnswersFields() }

func SearchFields() []AbsentField { return absent.SearchFields() }

// HeaderValue is the value of the Dispatch-As-Of-Absent header (contracts.DispatchAsOfAbsentHeader)
// that names pointers: each once, sorted, joined by commas.
func HeaderValue(pointers []string) string {
	names := slices.Clone(pointers)
	slices.Sort(names)
	return strings.Join(slices.Compact(names), ",")
}
