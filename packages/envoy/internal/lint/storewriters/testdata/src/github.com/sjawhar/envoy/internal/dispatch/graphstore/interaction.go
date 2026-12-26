package graphstore

// WriteRun writes a run's node from its row. It is a prior-lock site (graphstoretest.PlanBeforeWrite)
// that writes with no call of Register before its Write, which the rule reports.
func WriteRun(batch any) error { // want `^storewriters: graphstore/interaction\.go#WriteRun .*\(Register\).*\(Write\)`
	return Write(batch) // allowed: a listed site
}
