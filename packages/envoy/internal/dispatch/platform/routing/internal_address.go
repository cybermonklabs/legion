package routing

// Program is a program that a call under InternalRoot is for. It gives the program no right: the
// route's caller rule decides who may call.
type Program string

// The programs that call /api/internal.
const (
	AgentPlugin          Program = "the plugin of an agent's session"
	AnyProgram           Program = "any program"
	CoverageProbe        Program = "the probe of the search index"
	CtxMemory            Program = "ctx-memory"
	DispatchCommand      Program = "the dispatch command"
	Launcher             Program = "the worker's launcher"
	LegionDaemon         Program = "the Legion daemon"
	LegionTool           Program = "the plugins' legion tool"
	LegionWorker         Program = "the dispatch command of a Legion worker"
	MergeBotCheck        Program = "merge-bot-check"
	PrivacyStore         Program = "a store that holds a copy"
	SearchMeasure        Program = "scripts/search-measure"
	SecretsBroker        Program = "the secrets broker"
	SessionDatabaseGuard Program = "the guard of the session databases"
	SessionWatch         Program = "the session watch"
	TheoremSession       Program = "theorem-session"
	WebPage              Program = "the web page"
	Worker               Program = "the worker of the launch"
)

// InternalAddress is the address of a route under InternalRoot and the programs that it is for. An
// empty Method or Pattern is the route's own.
type InternalAddress struct {
	Programs []Program
	Method   string
	Pattern  string
}

// Stated says that the route has an address under InternalRoot.
func (address InternalAddress) Stated() bool {
	return len(address.Programs) > 0 || address.Method != "" || address.Pattern != ""
}
