// Package api declares the judges of its routes as the Dispatch server's package does, with one
// declareCapabilityJudge call per route, and each form the reader cannot read.
package api

type server struct{}

type judgeOption struct{ readsTargets bool }

func (s *server) judgeA() {}
func (s *server) judgeB() {}
func (s *server) readB()  {}

var judgeReadsTargets = judgeOption{readsTargets: true}

func readsBodyTargets(read func(*server)) judgeOption { return judgeOption{} }

var otherOption = judgeOption{}

func declareCapabilityJudge(parts ...any) bool { return true }

var (
	routeVar = "POST /api/v2/route-var"
	judgeVar = (*server).judgeA
)

var _ = declareCapabilityJudge("POST /api/v2/a", (*server).judgeA) // want `^\Qjudges: judged POST /api/v2/a by judgeA\E$`

var _ = declareCapabilityJudge("POST /api/v2/b", (*server).judgeB, judgeReadsTargets, readsBodyTargets((*server).readB)) // want `^\Qjudges: judged POST /api/v2/b by judgeB reading readB\E$`

var _ = declareCapabilityJudge("POST /api/v2/arguments") // want `^\Qjudges: fault arguments ""\E$`

var _ = declareCapabilityJudge(routeVar, (*server).judgeA) // want `^\Qjudges: fault route ""\E$`

var _ = declareCapabilityJudge("POST /api/v2/judge", judgeVar) // want `^\Qjudges: fault judge "POST /api/v2/judge"\E$`

var _ = declareCapabilityJudge("POST /api/v2/a", (*server).judgeB) // want `^\Qjudges: fault second "POST /api/v2/a"\E$`

var _ = declareCapabilityJudge("POST /api/v2/option", (*server).judgeA, otherOption) // want `^\Qjudges: fault option "POST /api/v2/option"\E$` `^\Qjudges: judged POST /api/v2/option by judgeA\E$`
