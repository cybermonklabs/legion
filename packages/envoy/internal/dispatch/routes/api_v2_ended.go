package routes

import (
	"embed"
	"fmt"
	"io/fs"
	"iter"
	"maps"
	"net/http"
	"net/url"
	"path"
	"strings"
)

//go:embed v2/ended v2/going
var v2RouteFiles embed.FS

const (
	endedV2Dir    = "v2/ended"
	goingV2Dir    = "v2/going"
	endedV2Readme = "README.md"
)

const (
	noSuccessor   = "none"
	forPrograms   = "for programs: "
	successorJoin = " and "
)

// Successor is what took the place of an ended route: the routes at Addresses, each as
// "METHOD /path", or nothing where there are none. ForPrograms says that only Dispatch's own
// programs call them.
type Successor struct {
	Addresses   []string
	ForPrograms bool
}

// ParseSuccessor reads the line of a file of v2/ended or v2/going.
func ParseSuccessor(line string) Successor {
	if line == noSuccessor {
		return Successor{}
	}
	if address, ours := strings.CutPrefix(line, forPrograms); ours {
		return Successor{Addresses: []string{address}, ForPrograms: true}
	}
	return Successor{Addresses: strings.Split(line, successorJoin)}
}

// EndedV2Routes maps each route of v2/ended, as "METHOD /api/v2/...", to what took its place.
var EndedV2Routes = mustLoadSuccessors(endedV2Dir)

var goingV2Routes = mustLoadSuccessors(goingV2Dir)

func mustLoadSuccessors(dir string) map[string]Successor {
	successors, err := loadSuccessors(v2RouteFiles, dir)
	if err != nil {
		panic(err)
	}
	return successors
}

func loadSuccessors(files fs.FS, dir string) (map[string]Successor, error) {
	listed, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, err
	}
	successors := map[string]Successor{}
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
		successors[route] = ParseSuccessor(strings.TrimSpace(string(line)))
	}
	return successors, nil
}

// RouteMatcher answers which of the routes, each as "METHOD /path/{name}", a request's address is, or "".
func RouteMatcher(routes iter.Seq[string]) func(req *http.Request) string {
	mux := http.NewServeMux()
	for route := range routes {
		mux.Handle(route, http.NotFoundHandler())
	}
	return func(req *http.Request) string {
		_, route := mux.Handler(req)
		return route
	}
}

type endedRoutes struct {
	match      func(req *http.Request) string
	successors map[string]Successor
}

func newEndedRoutes(successors map[string]Successor) endedRoutes {
	return endedRoutes{match: RouteMatcher(maps.Keys(successors)), successors: successors}
}

func (e endedRoutes) successorOf(req *http.Request) (successor Successor, ended bool) {
	successor, ended = e.successors[e.match(req)]
	return successor, ended
}

func endedV2Refusal(call string, successor Successor) (message, hint string) {
	noLonger := "Dispatch no longer serves " + call
	addresses := strings.Join(successor.Addresses, successorJoin)
	switch {
	case addresses == "":
		return noLonger + ", and no route takes its place. " + storedNothing, "GET /api/v2"
	case successor.ForPrograms:
		return noLonger + ". Only Dispatch's own programs need it now, at " + addresses + ". " +
			storedNothing + " " + getTheNewestCommand, addresses
	}
	return noLonger + ". Use " + addresses + " in its place. " +
		"If you typed this path or a script holds it, change it there. " +
		"If a dispatch command chose it, that command is old. " +
		storedNothing + " " + getTheNewestCommand, addresses
}
