package api

type serverPrioritiesState struct {
	priorityMembers       fillRecordRead
	priorityMembersFields fillRecordRead
	priorityMembersOrder  fillRecordRead
	priorityPageOff       bool
	issueResolved         fillRecordRead
	priorityShares        priorityShareRead
	prioritySide          prioritySide
}
