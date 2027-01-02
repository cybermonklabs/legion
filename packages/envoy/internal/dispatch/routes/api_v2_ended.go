package routes

import (
	"embed"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
)

//go:embed v1/ended v2/ended v2/going
var routeFiles embed.FS

const (
	endedV1Dir    = "v1/ended"
	endedV2Dir    = "v2/ended"
	goingV2Dir    = "v2/going"
	endedV2Readme = "README.md"
)

const (
	// NoSuccessor is the line of an ended route that no other took the place of.
	NoSuccessor = "none"
	// ForPrograms starts the line of an ended route that only Dispatch's own programs call now.
	ForPrograms = "for programs: "
	// SuccessorJoin stands between the routes of a line that names several.
	SuccessorJoin = " and "
)

// EndedV2Routes maps each route of v2/ended, as "METHOD /api/v2/...", to the line of its file.
var EndedV2Routes = mustLoadSuccessors(endedV2Dir)

var endedV1Routes = mustLoadSuccessors(endedV1Dir)

// EndedSessionKeys holds each ended route at which a session owned its own Idempotency-Keys
// (SessionOwnsKey). A route that shares the keys of an ended one must own them as that one did.
var EndedSessionKeys = map[string]bool{}

var goingV2Routes = mustLoadSuccessors(goingV2Dir)

func mustLoadSuccessors(dir string) map[string]string {
	successors, err := loadSuccessors(routeFiles, dir)
	if err != nil {
		panic(err)
	}
	return successors
}

func loadSuccessors(files fs.FS, dir string) (map[string]string, error) {
	listed, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, err
	}
	successors := map[string]string{}
	for _, file := range listed {
		if file.Name() == endedV2Readme {
			continue
		}
		name := path.Join(dir, file.Name())
		route, err := url.PathUnescape(file.Name())
		if err != nil || url.PathEscape(route) != file.Name() {
			return nil, fmt.Errorf("%s is not the escaped name of a route, such as %s", name, url.PathEscape("GET /api/v2/widgets/{id}"))
		}
		line, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		successors[route] = strings.TrimSpace(string(line))
	}
	return successors, nil
}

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
	if successor == NoSuccessor {
		return noLonger + ", and no route takes its place. " + storedNothing, "GET /api/v2"
	}
	if address, forPrograms := strings.CutPrefix(successor, ForPrograms); forPrograms {
		return noLonger + ". Only Dispatch's own programs need it now, at " + address + ". " +
			storedNothing + " " + getTheNewestCommand, address
	}
	return noLonger + ". Use " + successor + " in its place. " +
		"If you typed this path or a script holds it, change it there. " +
		"If a dispatch command chose it, that command is old. " +
		storedNothing + " " + getTheNewestCommand, successor
}
