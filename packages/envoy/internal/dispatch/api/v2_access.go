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
	"later requests are refused at once. A read that repairs a restored visibility revision bounds its owner-lock and state-update "+
	"statements to half that window each, and reads its answer in the same transaction. An unfinished start raise, a missing visibility "+
	"state row, or a failed repair is 503 VISIBILITY_NOT_READY with Retry-After: %d; a refused write writes nothing.", secondsDescription(startRaiseWait), startRaiseRetryAfter)

func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessNotOwnedRefusal, accessInputRefusal, visibilityNotReadyRefusal}, more...)
}
