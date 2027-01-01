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

//go:embed v2/ended
var endedV2Files embed.FS

const (
	endedV2Dir    = "v2/ended"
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
var EndedV2Routes = func() map[string]string {
	ended, err := loadEndedV2(endedV2Files)
	if err != nil {
		panic(err)
	}
	return ended
}()

func loadEndedV2(files fs.FS) (map[string]string, error) {
	listed, err := fs.ReadDir(files, endedV2Dir)
	if err != nil {
		return nil, err
	}
	ended := map[string]string{}
	for _, file := range listed {
		if file.Name() == endedV2Readme {
			continue
		}
		name := path.Join(endedV2Dir, file.Name())
		route, err := url.PathUnescape(file.Name())
		if err != nil || url.PathEscape(route) != file.Name() {
			return nil, fmt.Errorf("%s is not the escaped name of a route, such as %s", name, url.PathEscape("GET /api/v2/widgets/{id}"))
		}
		line, err := fs.ReadFile(files, name)
		if err != nil {
			return nil, err
		}
		ended[route] = strings.TrimSpace(string(line))
	}
	return ended, nil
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
