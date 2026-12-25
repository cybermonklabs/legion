package main

import "net/http"

type registrationRefusal string

const refusedMethod registrationRefusal = "method"

var registrationRefusalCauses = []registrationRefusal{refusedMethod}

const subscribeRoute = "/v1/interests/subscribe"

type registrationRefusals struct{} // want `the code of the registration route \(POST /v1/interests/subscribe\) makes no call of a method of registrationRefusals, so the rule reads none of its refusals`

func (c *registrationRefusals) writeError(w http.ResponseWriter, r *http.Request, cause registrationRefusal, status int, message string) {
	http.Error(w, message, status)
}

type startingGate struct{}

func (g *startingGate) ahead(next http.Handler) http.Handler { // want `startingGate.ahead, the /v1/ middleware, is not on the walk of the registration route \(POST /v1/interests/subscribe\)`
	return next
}

func apiAuth(next http.Handler) http.Handler { // want `apiAuth, the /v1/ middleware, is not on the walk of the registration route \(POST /v1/interests/subscribe\)`
	return next
}

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc(subscribeRoute, func(w http.ResponseWriter, r *http.Request) {})
	mux.Handle("/v1/messages/", apiAuth((&startingGate{}).ahead(http.NotFoundHandler())))
	_ = http.ListenAndServe("127.0.0.1:0", mux)
}
