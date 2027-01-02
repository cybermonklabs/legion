// Package v2routes tells which routes of /api/v2 follow the cases, so that each refusal goes out in the
// code of the case that it meets (apicode.Condition, refusalform.V2Cases), and which are old. It reads
// two folders with one file for each old route, which the file's escaped name gives. going/ has the
// routes that go, each with what takes its place. refusalfaults/ has the ones that answer a case in a
// way of their own, with a line for each such refusal: its code, and the condition that the route
// declares.
package v2routes

import (
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"strings"
)

//go:embed going/*%2F* refusalfaults/*%2F*
var files embed.FS

var (
	going         = filesByRoute(files, "going")
	refusalFaults = filesByRoute(files, "refusalfaults")
)

func filesByRoute(listed fs.FS, folder string) map[string]string {
	names, err := fs.Glob(listed, folder+"/*")
	if err != nil {
		panic(err)
	}
	byRoute := make(map[string]string, len(names))
	for _, name := range names {
		route, err := url.PathUnescape(path.Base(name))
		if err != nil || url.PathEscape(route) != path.Base(name) {
			panic(fmt.Sprintf("routes/v2/%s is not the escaped name of a route, such as %s", name, url.PathEscape("GET /api/v2/widgets/{id}")))
		}
		byRoute[route] = name
	}
	return byRoute
}

// Successors maps each route of going/, as "METHOD /api/v2/...", to the line of its file, which names what
// takes the route's place.
func Successors() map[string]string {
	lines := make(map[string]string, len(going))
	for route, name := range going {
		line, err := files.ReadFile(name)
		if err != nil {
			panic(err)
		}
		lines[route] = strings.TrimSpace(string(line))
	}
	return lines
}

// FollowsTheCases reports whether route, as "METHOD /api/v2/...", follows the cases: neither going/ nor
// refusalfaults/ has a file for it, so a new route follows by itself.
func FollowsTheCases(route string) bool {
	_, goes := going[route]
	_, faulty := refusalFaults[route]
	return !goes && !faulty
}
