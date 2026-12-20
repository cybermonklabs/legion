package api // want `^lockorderdoc: inbox_read\.go declares no func \(s \*server\) markInboxReadThreads, whose doc comment states the store's lock order`

type server struct{}

// markInboxReadThreads, a function of no receiver, is not the order's declaration.
func markInboxReadThreads() {}
