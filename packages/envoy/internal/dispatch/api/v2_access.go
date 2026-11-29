package api

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

var (
	accessGroupMissingRefusal     = apicode.Refusal{Condition: apicode.AccessGroupMissing, Code: apicode.GroupNotFound}
	accessGroupOwnerRefusal       = apicode.Refusal{Condition: apicode.AccessGroupNotOwned, Code: apicode.GroupOwnerRequired}
	accessInputRefusal            = apicode.Refusal{Condition: apicode.AccessInputInvalid, Code: apicode.ProjectAccessInput}
	accessListFullRefusal         = apicode.Refusal{Condition: apicode.AccessListAtCapacity, Code: apicode.AccessListFull}
	accessAccountRefusal          = apicode.Refusal{Condition: apicode.AccessAccountMissing, Code: apicode.AccessAccountRequired}
	adminRequiredRefusal          = apicode.Refusal{Condition: apicode.AdminMissing, Code: apicode.AdminRequired}
	databaseUnavailableRefusal    = apicode.Refusal{Condition: apicode.DatabaseMissing, Code: apicode.DatabaseUnavailable}
	fullMemberRefusal             = apicode.Refusal{Condition: apicode.FullMemberMissing, Code: apicode.FullMemberRequired}
	projectOwnerRefusal           = apicode.Refusal{Condition: apicode.ProjectAccessNotOwned, Code: apicode.ProjectOwnerRequired}
	projectTokenMissingRefusal    = apicode.Refusal{Condition: apicode.ProjectTokenMissing, Code: apicode.ProjectTokenNotFound}
	machineApprovalPendingRefusal = apicode.Refusal{Condition: apicode.MachineApprovalPending, Code: apicode.MachineLoginApprovalInFlight}
	bucketUnavailableRefusal      = apicode.Refusal{Condition: apicode.PrivateBucketMissing, Code: apicode.PrivateBucketUnavailable}
	bucketValueTooLargeRefusal    = apicode.Refusal{Condition: apicode.PrivateBucketValuePastPayload, Code: apicode.PrivateBucketValueTooLarge}
)

// projectAccessWriteRefusals are the refusals every write of a project's access can answer.
func projectAccessWriteRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append([]apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, projectOwnerRefusal, databaseUnavailableRefusal}, more...)
}
