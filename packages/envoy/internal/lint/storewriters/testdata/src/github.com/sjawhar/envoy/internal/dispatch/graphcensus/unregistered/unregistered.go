// Package unregistered declares the store's writers with no register of their call sites beside
// them.
package unregistered

func WriteFunctions() []string { return []string{"Write"} } // want `^storewriters: github\.com/sjawhar/envoy/internal/dispatch/graphcensus/unregistered declares WriteFunctions and no register of their call sites beside it: StoreWriteCallSites, a function that returns the register's map literal, sits in the package of the writers' names, where the rule reads each site's driver$`
