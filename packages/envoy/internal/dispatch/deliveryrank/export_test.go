package deliveryrank

// The walk's parts, for TestEveryRankInputAdvancesItsRevision, which drives Dispatch's own writers
// from outside this package: the API imports this package, so only an outside test can serve it.
var (
	WalkRankColumns = walkRankColumns
	WalkStatuses    = walkStatuses
	ReadRankInputs  = readRankInputs
	AdvancedKeys    = advancedKeys
)
