package docs

type server struct{}

// markInboxReadThreads outside api states none of the order.
func (s *server) markInboxReadThreads() {} // allowed: the rule is judged in api's pass alone
