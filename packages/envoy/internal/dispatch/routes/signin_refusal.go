package routes

import (
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { apirefusal.Forwards(refuseWait, refuseFailure) }

func refuseWait(w http.ResponseWriter, req *http.Request, err error) bool {
	return apirefusal.WriteWaitRefusal(w, req, routing.FormOfPath(req), err)
}

func refuseFailure(w http.ResponseWriter, req *http.Request, err error, code apicode.Code, message, line string, fields ...any) {
	if refuseWait(w, req, err) {
		return
	}
	if !core.AnswersConflict(req, err) && !accesslog.ClosedByClient(w, err) {
		slog.Error(line, append(fields, apirefusal.LogFields(err)...)...)
	}
	apirefusal.Write(w, req, routing.FormOfPath(req), code, message)
}
