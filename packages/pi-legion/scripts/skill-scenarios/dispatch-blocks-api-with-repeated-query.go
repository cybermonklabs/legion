// This file is the skill-scenario rig's, not Dispatch's: the repeated-query glue form for an
// api package that declares server.refuseRepeatedQueryKeys. dispatch-blocks-glue.ts selects it
// from that declaration and adds it to the served checkout's api package with go build -overlay.
package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
)

// SkillScenariosRepeatedQuery is the mounted route's own repeated-query refusal, or a zero
// status where no route or policy refuses it. Go's router chooses the route, including HEAD's
// match of GET and escaped path segments. Only that route's decoder and middleware are built;
// no real handler runs, and no list metadata is copied out of Dispatch's route declarations.
func SkillScenariosRepeatedQuery(method, target string) (int, []byte) {
	s := &server{}
	routes := s.routes()
	mux := http.NewServeMux()
	accepted := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	for index := range routes {
		route := &routes[index]
		mux.HandleFunc(route.Method+" "+route.Pattern, accepted)
	}
	request := httptest.NewRequest(method, target, nil)
	_, pattern := mux.Handler(request)
	matchedMethod, matchedPattern, _ := strings.Cut(pattern, " ")
	for index := range routes {
		route := &routes[index]
		if route.Method != matchedMethod || route.Pattern != matchedPattern {
			continue
		}
		var decoder *v2Decoder
		if route.decoded() {
			decoder = mustV2Decoder(*route)
		}
		answer := httptest.NewRecorder()
		s.refuseRepeatedQueryKeys(*route, decoder, accepted)(answer, request)
		if answer.Code == http.StatusNoContent {
			return 0, nil
		}
		return answer.Code, answer.Body.Bytes()
	}
	return 0, nil
}
