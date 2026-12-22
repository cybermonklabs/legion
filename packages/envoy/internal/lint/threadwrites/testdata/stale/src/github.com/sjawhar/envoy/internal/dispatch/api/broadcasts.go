package api // want `^threadwrites: api/reviews\.go#recordReview closeAskTx is an entry of threadwrites\.Sites and makes that write no more: take it off the list, and its rows off ownDismissInventory \(internal/dispatch/api/own_dismiss_test\.go\)$`

type server struct{}

// writeBroadcast no longer inserts a message.
func (s *server) writeBroadcast() {} // want `^threadwrites: api/broadcasts\.go#writeBroadcast insert messages is an entry of threadwrites\.Sites and makes that write no more`
