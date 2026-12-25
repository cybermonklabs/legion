package main

import (
	"net/http"
	"time"
)

type webhookRoute struct {
	path    string
	handler http.Handler
}

func webhookRoutes(github bool, extra string) []webhookRoute {
	var routes []webhookRoute
	if github {
		routes = append(routes, webhookRoute{"/webhook/github", http.NotFoundHandler()})
	}
	if extra != "" {
		routes = append(routes, webhookRoute{path: "/webhook/" + extra, handler: http.NotFoundHandler()})
	}
	return routes
}

type v1Chain struct {
	next http.Handler
}

func (c *v1Chain) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeJSONError(w, http.StatusTeapot, "chain") // want `writeJSONError is handed the writer here and can write an answer of the registration route \(POST /v1/interests/subscribe\) around the registration refusal writer: w.WriteHeader \(a method of the writer other than Header\) at api.go:25; json.NewEncoder handed the writer \(code of another package\) at api.go:26; the route reaches this call through \(\*v1Chain\).ServeHTTP \(main.go:42\)`
	c.next.ServeHTTP(w, r)
}

func main() {
	refusals := &registrationRefusals{refused: map[registrationRefusal]int{}}
	mux := http.NewServeMux()
	for _, hook := range webhookRoutes(true, "slack") {
		mux.Handle(hook.path, hook.handler) // want `the route pattern hook.path is a field, path, written with "/webhook/" \+ extra, which is no constant`
	}
	gate := &startingGate{refusals: refusals}
	v1Handler := v1API(listenerAPIAuth{token: "token", refusals: refusals}, gate)
	mux.Handle("/v1", v1Handler)
	mux.Handle("/v1/", &v1Chain{next: v1Handler})
	for _, prefix := range []string{"/v1/"} {
		mux.Handle(prefix, v1Handler) // want `the route pattern prefix is no constant, so the rule cannot tell whether it serves the registration route \(POST /v1/interests/subscribe\)`
	}
	edge := func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusTeapot, "edge") // want `writeJSONError is handed the writer here and can write an answer of the registration route \(POST /v1/interests/subscribe\) around the registration refusal writer: w.WriteHeader \(a method of the writer other than Header\) at api.go:25; json.NewEncoder handed the writer \(code of another package\) at api.go:26; the route reaches this call through the handler of its mount`
	}
	mux.Handle("edge.example.com/v1/", http.HandlerFunc(edge))
	mux.Handle("guard.example.com/v1/", guard(http.NotFoundHandler()))
	metrics := http.NotFoundHandler() // want `the handler of "metrics.example.com/v1/", which can serve the registration route \(POST /v1/interests/subscribe\), is http.NotFoundHandler\(\), a handler made by net/http.NotFoundHandler, code of another package`
	mux.Handle("metrics.example.com/v1/", metrics)
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{refusals: refusals, store: map[string]string{}})
	gate.open(routes)
	_ = http.ListenAndServe("127.0.0.1:0", http.TimeoutHandler(mux, time.Second, "slow")) // want `http.TimeoutHandler is handed mux, a handler of the registration route`
}

func guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r) // want `next.ServeHTTP handed the writer \(http.NotFoundHandler\(\), a handler made by net/http.NotFoundHandler, code of another package, which can write an answer of its own, at main.go:50\) can write an answer`
	})
}
