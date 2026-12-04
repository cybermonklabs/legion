package graphstore // want `^storewriters: graphstoretest\.StoreWriteCallSites lists graphstore/scope\.go#FillScopes, and no file of the module holds a call of a store writer there any more`

// scope is what is left of the file: FillScopes is gone from it.
type scope struct{}
