package api

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var (
	accessInputRefusal         = apicode.Refusal{Condition: apicode.AccessInputInvalid, Code: apicode.ProjectAccessInput}
	accessNotOwnedRefusal      = apicode.Refusal{Condition: apicode.AccessNotOwned, Code: apicode.ProjectOwnerRequired}
	accessOwnerRefusal         = apicode.Refusal{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed}
	defaultAssigneeRefusal     = apicode.Refusal{Condition: apicode.DefaultAssigneeNotOwner, Code: apicode.AssigneeNotAllowed}
	accessListFullRefusal      = apicode.Refusal{Condition: apicode.AccessListAtCapacity, Code: apicode.AccessListFull}
	privateSwitchRefusal       = apicode.Refusal{Condition: apicode.PrivateSwitchOff, Code: apicode.PrivateSwitchUnavailable}
	restrictedMemberRefusal    = apicode.Refusal{Condition: apicode.RestrictedMemberOff, Code: apicode.RestrictedMemberUnavailable}
	approvalInFlightRefusal    = apicode.Refusal{Condition: apicode.MachineApprovalPending, Code: apicode.MachineLoginApprovalInFlight}
	adminRequiredRefusal       = apicode.Refusal{Condition: apicode.AdminMissing, Code: apicode.AdminRequired}
	memberInputRefusal         = apicode.Refusal{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput}
	memberUnknownRefusal       = apicode.Refusal{Condition: apicode.MemberUnknown, Code: apicode.MemberNotFound}
	memberOwnsRefusal          = apicode.Refusal{Condition: apicode.MemberStillOwns, Code: apicode.MemberOwns}
	accessAccountRefusal       = apicode.Refusal{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired}
	accessPersonMissingRefusal = apicode.Refusal{Condition: apicode.AccessPersonMissing, Code: apicode.InvalidQuery}
	tokenProjectsRefusal       = apicode.Refusal{Condition: apicode.TokenProjectsInvalid, Code: apicode.TokenProjectsInput}
	tokenProjectsMissing       = apicode.Refusal{Condition: apicode.TokenProjectsMissing, Code: apicode.ProjectsRequired}
	visibilityNotReadyRefusal  = apicode.Refusal{Condition: apicode.VisibilityRaisePending, Code: apicode.VisibilityNotReady}
)

var visibilityNotReadyNote = fmt.Sprintf("While this process's start raise is unfinished, requests wait only until %s after that raise began; "+
	"later requests are refused at once. A read's deadline for repair waits and rereads is request arrival plus %s, recorded before the "+
	"caller's sight is read; its first database read runs without that deadline. This process shares one repair per project, independent "+
	"of every request. A repair only raises the row, with half that interval as PostgreSQL's statement_timeout for the owner lock and "+
	"the row update separately, and twice that interval as its own backstop. Waiting reads hold no connection, read again after success "+
	"within their own deadlines, and are refused immediately after failure. Every reread checks the served revision again. An unfinished or stopped start raise, a missing "+
	"visibility-state row on a read or an access write that does not set visibility, or a failed repair is 503 VISIBILITY_NOT_READY with "+
	"Retry-After: %d; a refused write writes nothing. A visibility write restores a missing state row.", secondsDescription(startRaiseWait),
	secondsDescription(startRaiseWait), startRaiseRetryAfter)

func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessNotOwnedRefusal, accessInputRefusal, visibilityNotReadyRefusal}, more...)
}
