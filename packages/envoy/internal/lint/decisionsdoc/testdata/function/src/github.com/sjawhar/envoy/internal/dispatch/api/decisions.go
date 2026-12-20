package api

import "net/http"

// keepDecision is the Keep of a decision node, declared as a function.
func keepDecision(w http.ResponseWriter, r *http.Request) {} // allowed: a function is the Keep, as a method is
