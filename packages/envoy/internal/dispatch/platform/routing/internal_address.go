package routing

import "cmp"

// Program is a program that an internal call is for. It gives the program no right: the route's caller
// rule decides who may call.
type Program string

// The programs that call /api/internal.
const (
	AnyProgram   Program = "any program"
	LegionDaemon Program = "the Legion daemon"
	WebPage      Program = "the web page"
	LegionWorker Program = "the dispatch command of a Legion worker"
	Launcher     Program = "the worker's launcher"
	Worker       Program = "the worker of the launch"
	LegionTool   Program = "the plugins' legion tool"
	PrivacyStore Program = "a store that holds a copy"
)

// InternalAddress is the address of a route under InternalRoot, beside its public one. An empty Method
// or Pattern is the route's own. Its path values are the route's own, by name and in order, since the
// route's project, its sight and the digest of its Idempotency-Key are found by them.
type InternalAddress struct {
	Programs []Program
	Method   string
	Pattern  string
}

// Stated says that the route has an address under InternalRoot.
func (address InternalAddress) Stated() bool {
	return len(address.Programs) > 0 || address.Method != "" || address.Pattern != ""
}

// AtInternal is the operation as it is served at its address under InternalRoot, as At is at a version's
// path, and false where the operation states none. An operation that is served there alone has none
// either: the composition refuses it.
func (facts OperationFacts) AtInternal() (OperationFacts, bool) {
	address := facts.Policy.Internal
	if facts.Policy.Versions == OnlyInternal || !address.Stated() {
		return facts, false
	}
	return facts.placed(facts.registeredAt(cmp.Or(address.Method, facts.Huma.Method), InternalRoot+cmp.Or(address.Pattern, facts.Huma.Path))), true
}
