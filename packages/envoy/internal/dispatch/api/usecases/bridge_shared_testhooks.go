//go:build testhooks

package usecases

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var KeyedMethodForTest = KeyedMethod

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var CallerHeaderValueForTest = callerHeaderValue

var DocumentRowOfForTest = documentRowOf

const MaintenanceLeaseForTest = maintenanceLease

var MaintenancePassForTest = maintenancePass

var MustV2DecoderForTest = MustV2Decoder

var RunMaintenanceSweepOnForTest = runMaintenanceSweepOn

var KeptNamesReadableQueryForTest = keptNamesReadableQuery

var KeptPlacesOfForTest = keptPlacesOf

var KeptAnswerForTest = (*Server).keptAnswerFor

var UndecodableRoutesForTest = UndecodableRoutes
