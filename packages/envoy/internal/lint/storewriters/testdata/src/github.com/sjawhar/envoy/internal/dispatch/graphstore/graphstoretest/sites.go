package graphstoretest

// WriteFunctions names the store's writers, so the register beside it is read in this pass.
func WriteFunctions() []string { return []string{"Write"} }

// StoreWriteCallSites is the register, each site beside its driver.
func StoreWriteCallSites() map[string]string {
	return map[string]string{
		"asks/followers.go#Follow":         "asks#TestAFollowTakesTheStoreLockOrder",            // allowed: a driver of the form the register names
		"api/server.go#appendCausingEvent": "api TestEveryApiStoreWriterTakesTheStoreLockOrder", // want `^storewriters: StoreWriteCallSites names "api TestEveryApiStoreWriterTakesTheStoreLockOrder" beside api/server\.go#appendCausingEvent, which is no test that drives its lock steps: name one as "<package dir>#<TestName>", the package's directory named as a site's file is \(from internal/dispatch where it lives under it\), and a test of that package that runs api/server\.go#appendCausingEvent and holds each of its steps in another transaction to read where it waits$`
		"api/asks.go#openAsk":              "",                                                  // want `^storewriters: StoreWriteCallSites names "" beside api/asks\.go#openAsk, which is no test`
	}
}
