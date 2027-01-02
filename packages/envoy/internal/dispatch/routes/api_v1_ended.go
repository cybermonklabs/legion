package routes

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

var apiV1DeprecatedAt = time.Date(2026, time.November, 28, 0, 0, 0, 0, time.UTC)

var apiV1Deprecation = "@" + strconv.FormatInt(apiV1DeprecatedAt.Unix(), 10)

const apiV1Index = `</api/v2>; rel="successor-version"`

func apiV1EndedRefusal(call, successor string) string {
	use := "its /api/v2 route: "
	if successor != "" {
		use = successor + " in its place. "
	}
	return "Dispatch does not serve " + call + ". " +
		"If you typed this path or a script holds it, use " + use + "GET /api/v2 lists every route. " +
		"If a dispatch command chose it, or if dispatch api refuses /api/v2, your dispatch command is old. " +
		storedNothing + " " + getTheNewestCommand
}

const storedNothing = "This request stored nothing."

const getTheNewestCommand = "To get the newest command, in a Legion pod too, leave the installed plugin as it is and run: `d=$(mktemp -d /tmp/dispatch.XXXXXX); echo {} | tee $d/package.json; bun add --cwd $d --ignore-scripts @sjawhar/pi-dispatch@latest; find $d/node_modules/@sjawhar/pi-dispatch/bin/dispatch`. " +
	"If the last line is a path, call that path in place of dispatch from now on, and send this request again with it (a path that you typed: at its new route). " +
	"Never update a plugin that comes with an image or a dotfiles checkout (~/.omp/plugins is then a link), as in a Legion pod. " +
	"Only if a person installed it by hand, update it too; new sessions use it. " +
	"In Oh My Pi: omp plugin install @sjawhar/pi-envoy @sjawhar/pi-dispatch. " +
	"In Claude Code: claude plugin marketplace update legion-plugins, then npm_config_allow_remote=all claude plugin update claude-envoy@legion-plugins."

const endedPageMessage = "Dispatch was updated and no longer takes this request, so Retry will not help. " +
	"Copy any text you typed, then reload the page (in the Dispatch app: close it and open it again). " +
	"If your change is not there, make it again. If this message is still there, discard it."

func deprecateAPIV1(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if underAPIV1(req) {
			w.Header().Set("Deprecation", apiV1Deprecation)
			w.Header().Set("Link", apiV1Index)
		}
		next.ServeHTTP(w, req)
	})
}

// AwaitedAPIV1Routes are the /api/v1 routes that clients call before any build serves them. Until one
// does, their addresses answer 404 "no route for", which those clients send again; a 410 ends the call.
var AwaitedAPIV1Routes = []string{
	"GET /api/v1/agents/{session_id}/comments",
	"POST /api/v1/agents/{session_id}/comments",
	"PUT /api/v1/comments/{id}/deliveries/{attempt}/state",
	"POST /api/v1/comments/{id}/direct-replies",
}

var awaitedAPIV1 = func() *http.ServeMux {
	mux := http.NewServeMux()
	for _, route := range AwaitedAPIV1Routes {
		mux.Handle(route, http.NotFoundHandler())
	}
	return mux
}()

func awaitsAPIV1Route(req *http.Request) bool {
	_, pattern := awaitedAPIV1.Handler(req)
	return pattern != ""
}

func underAPIV1(req *http.Request) bool {
	return strings.HasPrefix(req.URL.Path, "/api/v1") && underAPI(req, "/api/v1")
}
