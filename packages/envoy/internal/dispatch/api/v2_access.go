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

var visibilityNotReadyNote = fmt.Sprintf("Before this process first answers a project's visibility revision, it commits a raise of that project's "+
	"revision. It raises the revision again where the project's row holds one below the highest this process answered or raised for the "+
	"project. One project's raise keeps no other project's request waiting. A read's deadline for raise waits and rereads is request "+
	"arrival plus %s, recorded before the caller's sight is read; its first database read runs without that deadline. This process shares "+
	"one raise per project, independent of every request. A raise that a read starts has half that interval as PostgreSQL's "+
	"statement_timeout for the owner lock and the row update separately, and twice that interval as its own backstop. Waiting reads hold "+
	"no connection, read again after success within their own deadlines, and are refused immediately after failure. Every reread compares "+
	"the revision again. An access write waits for its project's owner lock without that deadline, and raises the revision in its own "+
	"transaction when needed. A read whose deadline passes, a missing visibility-state row on a read or an access write that does not set "+
	"visibility, or a failed raise or reread is 503 VISIBILITY_NOT_READY with Retry-After: %d; a refused write writes nothing. A "+
	"visibility write raises the revision in its own update, whose failure is an ordinary database error, and restores a missing state "+
	"row.", secondsDescription(visibilityReadWait), startRaiseRetryAfter)

func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessNotOwnedRefusal, accessInputRefusal, visibilityNotReadyRefusal}, more...)
}
