package api

import (
	"encoding/json"
	"net/http"
)

// decodeActorInput decodes a request's body, so the actor it holds is the request's.
func decodeActorInput(r *http.Request) actorInput {
	var in actorInput
	_ = json.NewDecoder(r.Body).Decode(&in)
	return in
}
