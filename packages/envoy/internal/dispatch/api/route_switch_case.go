package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

var notListed = &switchCase{handler: http.NotFound}

func (served *routeSwitch) noteOnlyCase(w http.ResponseWriter) {
	if served.route.By.Pick != nil {
		return
	}
	for name := range served.route.Cases {
		accesslog.NoteCase(w, name)
	}
}
