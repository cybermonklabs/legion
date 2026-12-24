// Package replay is a package under a test helper, apitest, which the rule does not read.
package replay

import (
	"encoding/json"
	"net/http"
)

func refuse(w http.ResponseWriter, status int) {
	w.WriteHeader(status) // allowed: a package under a test helper
	_ = json.NewEncoder(w).Encode(map[string]string{"code": "X", "error": "refused"})
}
