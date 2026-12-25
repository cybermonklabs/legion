package api

type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

type capabilityMatrixStates map[string]capabilityMatrixState

// The census is judged in this test pass. Each rule a row of the tree makes has a state, so the
// census's matrix check reports none of them.
var _ = capabilityMatrixStates{
	"api.refuseLockedHeader":       {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseForeignOrigin":      {noFixture: "a rule of the corpus's sink tree"},
	"api.relayUpstreamRefusal":     {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseByWord":             {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseDecided":            {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseFrozen":             {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseSealed":             {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseRecorded":           {noFixture: "a rule of the corpus's sink tree"},
	"api.redirectLocked":           {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseRetiredCoded":       {noFixture: "a rule of the corpus's sink tree"},
	"api.refuseOverSocket":         {noFixture: "a rule of the corpus's sink tree"},
	"api.answerRetiredArtifact":    {noFixture: "a rule of the corpus's sink tree"},
	"api.serveArtifactContent":     {noFixture: "a rule of the corpus's sink tree"},
	"api.serveArtifactFile":        {noFixture: "a rule of the corpus's sink tree"},
	"api.serveArtifactFromFS":      {noFixture: "a rule of the corpus's sink tree"},
	"api.redirectToArtifact":       {noFixture: "a rule of the corpus's sink tree"},
	"api.answerStoredStatus":       {noFixture: "a rule of the corpus's sink tree"},
	"api.server.relayToChecks":     {noFixture: "a rule of the corpus's sink tree"},
	"api.answerWithinDeadline":     {noFixture: "a rule of the corpus's sink tree"},
	"api.lockedWriter.WriteHeader": {noFixture: "a rule of the corpus's sink tree"},
}
