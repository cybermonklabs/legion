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

var visibilityNotReadyNote = fmt.Sprintf("503 VISIBILITY_NOT_READY with Retry-After: %d means that this process cannot answer the project's visibility "+
	"revision yet. The process raises that revision before its first answer for the project, and again where the project's row holds one below "+
	"the highest it answered or raised. A read is refused so when that raise or the read after it fails, or when they are not done %s after the "+
	"request arrived; a write when its raise fails; and either when the project's visibility-state row is missing. A refused write writes "+
	"nothing. A write that sets visibility raises the revision in its own update, whose failure is an ordinary database error, and restores a "+
	"missing row. A project deleted meanwhile is 404 PROJECT_NOT_FOUND.",
	startRaiseRetryAfter, secondsDescription(visibilityReadWait))

func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessNotOwnedRefusal, accessInputRefusal, visibilityNotReadyRefusal}, more...)
}
