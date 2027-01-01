package apirefusal

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"

// These names go when their last user names them in platform/refusalform.
type (
	ErrorBody = refusalform.ErrorBody
	Form      = refusalform.Form
)

const (
	ProblemContentType = refusalform.ProblemContentType
	V1                 = refusalform.V1
	V2                 = refusalform.V2
	V2Problem          = refusalform.V2Problem
)

var (
	InvocationStepsMember = refusalform.InvocationStepsMember
	IsProblem             = refusalform.IsProblem
	ProblemHeaderMembers  = refusalform.ProblemHeaderMembers
)
