// Package v2routes tells which routes of /api/v2 stand in their final form, where each refusal goes out
// in the code of the case that it meets (apicode.Condition, refusalform.V2Final). It reads two folders
// with one file for each route, which the file's escaped name gives. final/ has the routes that the
// API is meant to have. refusalfaults/ has the old ones that answer a case in a way of their own, with
// a line for each such refusal: its code, and the condition that the route declares.
package v2routes

import (
	"embed"
	"fmt"
	"io/fs"
	"net/url"
	"path"
)

//go:embed final/*%2F* refusalfaults/*%2F*
var files embed.FS

var (
	final         = filesByRoute(files, "final")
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

// FollowsTheCases reports whether route, as "METHOD /api/v2/...", stands in its final form: its
// address is final, and no file of refusalfaults/ says that an old form is still served there.
func FollowsTheCases(route string) bool {
	_, atFinal := final[route]
	_, old := refusalFaults[route]
	return atFinal && !old
}
