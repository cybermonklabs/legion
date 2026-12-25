package main // want `no Handle or HandleFunc of the listener serves POST /v1/interests/subscribe with a pattern the rule reads` `the listener declares no apiAuth` `the listener declares no startingGate.ahead`

import "net/http"

type registrationRefusal string

const refusedMethod registrationRefusal = "method"

var registrationRefusalCauses = []registrationRefusal{refusedMethod}

const subscribeRoute = "/v1/interests/subscribe"

type registrationRefusals struct{}

func main() {
	_ = http.ListenAndServe("127.0.0.1:0", nil)
}
