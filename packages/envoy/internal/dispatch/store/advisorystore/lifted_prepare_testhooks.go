//go:build testhooks

package advisorystore

// LiftedPrepareStatementsForTest are the two statements that a lock wait in a transaction sends
// around the prepare of its statements under its lift (prepareUnderLift), for a test that reads
// them on the wire.
var LiftedPrepareStatementsForTest = []string{liftInSavepoint, endSavepoint}
