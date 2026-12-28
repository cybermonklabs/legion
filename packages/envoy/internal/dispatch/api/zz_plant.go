package api

// SCRATCH PLANTS FOR INFRA-9347 tour-setup. NOT FOR MERGE.

import "net/http"

func plantedIssueMap(func(http.ResponseWriter, *http.Request)) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"code":"INTERNAL","error":"planted P7"}`))
	}
}
