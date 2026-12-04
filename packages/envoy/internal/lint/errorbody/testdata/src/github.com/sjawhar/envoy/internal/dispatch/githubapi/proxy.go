package githubapi

import "net/http"

type response struct {
	status int
	body   []byte
}

func proxyREST(w http.ResponseWriter, answer response, upstream bool, refusal response) {
	w.Header().Set("Content-Type", "application/json")
	if !upstream {
		w.WriteHeader(refusal.status) // want `^errorbody: WriteHeader with an error or non-constant status`
		_, _ = w.Write(refusal.body)
		return
	}
	w.WriteHeader(answer.status) // allowed: GitHub's own answer, not a Dispatch refusal
	_, _ = w.Write(answer.body)
}
