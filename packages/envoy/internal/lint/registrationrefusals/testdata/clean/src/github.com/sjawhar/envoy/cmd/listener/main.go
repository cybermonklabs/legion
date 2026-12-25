package main

import "net/http"

type webhookRoute struct {
	path    string
	handler http.Handler
}

func webhookRoutes(github, slack bool) []webhookRoute {
	var routes []webhookRoute
	if github {
		routes = append(routes, webhookRoute{"/webhook/github", http.NotFoundHandler()})
	}
	if slack {
		routes = append(routes, webhookRoute{path: "/webhook/slack", handler: http.NotFoundHandler()})
	}
	return routes
}

func main() {
	refusals := &registrationRefusals{refused: map[registrationRefusal]int{}}
	mux := http.NewServeMux()
	for _, hook := range webhookRoutes(true, true) {
		mux.Handle(hook.path, hook.handler)
	}
	gate := &startingGate{refusals: refusals}
	v1Handler := v1API(listenerAPIAuth{token: "token", refusals: refusals}, gate)
	mux.Handle("/v1", v1Handler)
	mux.Handle("/v1/", v1Handler)
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{refusals: refusals, store: map[string]string{}})
	gate.open(routes)
	_ = http.ListenAndServe("127.0.0.1:0", mux)
}
