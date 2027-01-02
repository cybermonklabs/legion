//go:build testhooks

package app_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestTheScratchReadAnswersAPastTime sends the scratch module's reads an as_of, as operations and as
// rows. The one that answers it reads at the cut and leaves out the member that no record gives,
// which it gives at the present; the others refuse it.
func TestTheScratchReadAnswersAPastTime(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	const (
		sent    = "2026-01-02T03:04:05.1234567%2B01:00"
		cut     = "2026-01-02T02:04:05.123456Z"
		present = `{"name":"ACME red","at":"","viewers":2}` + "\n"
		past    = `{"name":"ACME red","at":"` + cut + `"}` + "\n"
	)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/projects/ACME/scratch-recall"
		for _, read := range []struct{ why, query, body, cut, absent string }{
			{"the present", "", present, "", ""},
			{"a past time", "?as_of=" + sent, past, cut, "/viewers"},
		} {
			row := forms.answers(t, prefix+", "+read.why, scratchRead(path+read.query, "alice"), http.StatusOK, read.body)
			named, left := row.Header().Get(contracts.DispatchAsOfHeader), row.Header().Get(contracts.DispatchAsOfAbsentHeader)
			if row.Body.String() != read.body || named != read.cut || left != read.absent {
				t.Errorf("%s, %s: the row answered %q at the cut %q without %q, want %q at %q without %q",
					prefix, read.why, row.Body, named, left, read.body, read.cut, read.absent)
			}
		}
		for _, refused := range []struct {
			why, path string
			status    int
			starting  string
		}{
			{"an as_of that is no time", path + "?as_of=yesterday", http.StatusBadRequest, unfit(prefix, apicode.InvalidAsOf)},
			{"two of them", path + "?as_of=" + sent + "&as_of=" + sent, http.StatusBadRequest, unfit(prefix, apicode.InvalidAsOf)},
			{"a past time with an unknown key", path + "?colour=red&as_of=" + sent, http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`},
			{"a past time of a private project", prefix + "/projects/HIDDEN/scratch-recall?as_of=" + sent, http.StatusNotFound, `{"code":"PROJECT_NOT_FOUND",`},
			{"a past time of a read that keeps no history", prefix + "/projects/ACME/scratch-drying?hours=2&as_of=" + sent, http.StatusBadRequest, `{"code":"AS_OF_NOT_SERVED",`},
		} {
			forms.answers(t, prefix+", "+refused.why, scratchRead(refused.path, "alice"), refused.status, refused.starting)
		}
	}

	client, address := forms.called(t)
	answer, err := apptest.Call(t.Context(), scratchops.RecallPaint, client, address, scratchops.RecallPaintInput{Project: "ACME", PastTime: routing.PastTime{AsOf: cut}})
	if err != nil || answer.Output.Body != (scratchops.Recall{Name: "ACME red", At: cut}) || answer.Header.Get(contracts.DispatchAsOfAbsentHeader) != "/viewers" {
		t.Errorf("the called operation answered %+v with the headers %v, %v, want the paint at %s without its viewers", answer.Output, answer.Header, err, cut)
	}
}
