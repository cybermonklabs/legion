package api

import "net/http"

func (s *server) listUsers(w http.ResponseWriter, r *http.Request)     {}
func (s *server) getCatalogue(w http.ResponseWriter, r *http.Request)  {}
func (s *server) quiesce(w http.ResponseWriter, r *http.Request)       {}
func (s *server) getIndexV2(w http.ResponseWriter, r *http.Request)    {}
func (s *server) uploadV2(w http.ResponseWriter, r *http.Request)      {}
func (s *server) putAskStateV2(w http.ResponseWriter, r *http.Request) {}
func (s *server) patchMarkV2(w http.ResponseWriter, r *http.Request)   {}
func (s *server) deleteItemV2(w http.ResponseWriter, r *http.Request)  {}

// listAll is a function, not a method of the server.
func listAll(s *server, w http.ResponseWriter, r *http.Request) {}

type usersQuery struct {
	Limit int `query:"limit"`
}

type indexQuery struct {
	Offset int `query:"offset"`
}

type quiesceInput struct {
	Room string `json:"room"`
}

type uploadInput struct {
	Actor string `json:"actor"`
}

type answerInput struct{}

type resolveInput struct{}

type issueMark struct{}

type agentMark struct{}

const goingCataloguePath = "/api/v1/going/catalogue"

var markArms = map[string]any{"issue": issueMark{}, "agent": agentMark{}}

// The values of the forms the reader does not know.
var (
	anyQuery    any = usersQuery{}
	versionsVar     = onlyV2
	hookVar         = true
	markedVar       = false
)

func patternOf() string             { return "/api/v1/odd" }
func scopesFor() routeScopeSet      { return nil }
func shapeFor() routeShape          { return routeShape{} }
func bodyFor() requestBody          { return requestBody{} }
func armsFor() map[string]any       { return nil }
func methodOf(name string) string   { return name }
func handlerOf() http.HandlerFunc   { return nil }
func queryOf() any                  { return nil }
func unusedPattern(p string) string { return p }

// pageLimits is what a routeRow's function computes before it returns the row.
func pageLimits() (least, most int) { return 1, 100 }

// The Replays a row names: a method, and a call that builds one.
func (s *server) replayFence(w http.ResponseWriter, r *http.Request, stored []byte)     {}
func (s *server) replayBroadcast(w http.ResponseWriter, r *http.Request, stored []byte) {}
func replayRecovered(s *server, replay keyedReplay) keyedReplay                         { return replay }

// The values of the write forms the reader does not know.
var (
	classVar  = scopeProject
	replayVar keyedReplay
)
