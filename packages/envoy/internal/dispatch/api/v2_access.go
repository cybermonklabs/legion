package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

// The refusals of the access routes (project_access.go, members.go, access_answer.go) and of a
// personal token's list of projects (tokenProjects).
var (
	accessInputRefusal          = apicode.Refusal{Condition: apicode.AccessInputInvalid, Code: apicode.ProjectAccessInput}
	accessNotOwnedRefusal       = apicode.Refusal{Condition: apicode.AccessNotOwned, Code: apicode.ProjectOwnerRequired}
	accessOwnerRefusal          = apicode.Refusal{Condition: apicode.AccessOwnerNotAllowed, Code: apicode.OwnerNotAllowed}
	accessListFullRefusal       = apicode.Refusal{Condition: apicode.AccessListAtCapacity, Code: apicode.AccessListFull}
	privateUnprovisionedRefusal = apicode.Refusal{Condition: apicode.PrivateProjectUnprovisioned, Code: apicode.PrivateProjectNotProvisioned}
	approvalInFlightRefusal     = apicode.Refusal{Condition: apicode.MachineApprovalPending, Code: apicode.MachineLoginApprovalInFlight}
	adminRequiredRefusal        = apicode.Refusal{Condition: apicode.AdminMissing, Code: apicode.AdminRequired}
	memberInputRefusal          = apicode.Refusal{Condition: apicode.MemberInputInvalid, Code: apicode.MemberInput}
	memberUnknownRefusal        = apicode.Refusal{Condition: apicode.MemberUnknown, Code: apicode.MemberNotFound}
	memberOwnsRefusal           = apicode.Refusal{Condition: apicode.MemberStillOwns, Code: apicode.MemberOwns}
	accessAccountRefusal        = apicode.Refusal{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired}
	accessPersonMissingRefusal  = apicode.Refusal{Condition: apicode.AccessPersonMissing, Code: apicode.InvalidQuery}
	tokenProjectsRefusal        = apicode.Refusal{Condition: apicode.TokenProjectsInvalid, Code: apicode.TokenProjectsInput}
	tokenProjectsMissing        = apicode.Refusal{Condition: apicode.TokenProjectsMissing, Code: apicode.ProjectsRequired}
)

// projectAccessWriteRefusals are the refusals every write of a project's access answers, with the
// write's own after them.
func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, accessNotOwnedRefusal, accessInputRefusal}, more...)
}
