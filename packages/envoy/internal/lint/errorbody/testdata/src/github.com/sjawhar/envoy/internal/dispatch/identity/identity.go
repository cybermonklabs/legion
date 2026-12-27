package identity

import (
	"encoding/json"
	"net/http"
)

func refuse(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]string{"code": "UNAUTHORIZED", "error": "sign in"}) // want "a refusal map passed to a JSON write"
}
