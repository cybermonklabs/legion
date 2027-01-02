// Package v2 holds the list of the /api/v2 routes that ended and the list of those on their way out.
// Each route has a file of its own, whose line says what takes the route's place. The package imports
// nothing of Dispatch, so package app can read the lists while a test of package routes imports app.
package v2

import (
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"strings"
)

const (
	// NoSuccessor is the line of a route that no other takes the place of.
	NoSuccessor = "none"
	// ForPrograms starts the line of a route that only Dispatch's own programs call.
	ForPrograms = "for programs: "
	// SuccessorJoin stands between the routes of a line that names several.
	SuccessorJoin = " and "
)

//go:embed ended going
var files embed.FS

const readme = "README.md"

// Ended maps each route of the folder ended, as "METHOD /api/v2/...", to the line of its file.
var Ended = mustLoad("ended")

// EndedSessionKeys holds each ended route at which a session owned its own Idempotency-Keys
// (SessionOwnsKey). A route that shares the keys of an ended one must own them as that one did.
var EndedSessionKeys = map[string]bool{}

// Going maps each route of the folder going as Ended does.
var Going = mustLoad("going")

func mustLoad(dir string) map[string]string {
	successors, err := load(files, dir)
	if err != nil {
		panic(err)
	}
	return successors
}

func load(files fs.FS, dir string) (map[string]string, error) {
	listed, err := fs.ReadDir(files, dir)
	if err != nil {
		return nil, err
	}
	successors := map[string]string{}
	for _, file := range listed {
		if file.Name() == readme {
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
