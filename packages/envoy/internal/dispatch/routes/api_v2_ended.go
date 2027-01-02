package routes

import (
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/routes/v2"
)

type endedRoutes struct {
	patterns   *http.ServeMux
	successors map[string]string
}

func newEndedRoutes(successors map[string]string) endedRoutes {
	patterns := http.NewServeMux()
	for route := range successors {
		patterns.Handle(route, http.NotFoundHandler())
	}
	return endedRoutes{patterns: patterns, successors: successors}
}

func (e endedRoutes) successorOf(req *http.Request) (successor string, ended bool) {
	_, pattern := e.patterns.Handler(req)
	successor, ended = e.successors[pattern]
	return successor, ended
}

func endedV2Refusal(call, successor string) (message, hint string) {
	noLonger := "Dispatch no longer serves " + call
	if successor == v2.NoSuccessor {
		return noLonger + ", and no route takes its place. " + storedNothing, "GET /api/v2"
	}
	if address, forPrograms := strings.CutPrefix(successor, v2.ForPrograms); forPrograms {
		return noLonger + ". Only Dispatch's own programs need it now, at " + address + ". " +
			storedNothing + " " + getTheNewestCommand, address
	}
	return noLonger + ". Use " + successor + " in its place. " +
		"If you typed this path or a script holds it, change it there. " +
		"If a dispatch command chose it, that command is old. " +
		storedNothing + " " + getTheNewestCommand, successor
}
