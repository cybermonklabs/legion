//go:build testhooks

package app_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/app/scratch/scratchops"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

const (
	wetCoat = `{"state":"wet","name":"red","finish":{"gloss":true}}`
	dryCoat = `{"state":"dry","hours":3}`
)

// TestTheScratchWriteProvesTheForm sends two of the scratch module's writes, one whose body is one of
// two types and one whose body has one type, to the operation and to the same operation served as a row:
// the two answer alike, name the write's recipients alike, and keep and replay one answer for one key. They
// refuse a body alike where the decoder reads it.
func TestTheScratchWriteProvesTheForm(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	const newPaint = `{"name":"red","finish":{"gloss":true}}`
	for _, write := range []struct {
		form, path, body, answer, other string
	}{
		{"a write of one of two types", "/projects/ACME/scratch-coats", wetCoat, `{"state":"wet","name":"red","finish":{"gloss":true},"hours":0,`, dryCoat},
		{"a write of one type", "/projects/ACME/scratch-paints", newPaint, `{"name":"red","shade":"","finish":{"gloss":true},`, `{"name":"blue"}`},
	} {
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			send := func(query, body string, headers ...string) scratchRequest {
				return scratchRequest{method: http.MethodPost, path: prefix + write.path + query, person: "alice", body: body, headers: headers}
			}
			why := prefix + ", " + write.form
			created := forms.answers(t, why, send("", write.body), http.StatusCreated, write.answer)
			if !strings.Contains(created.Body.String(), `"write_recipients":{`) || created.Header().Get("Vary") == "" {
				t.Errorf("%s: the row answered %v %s, want its recipients and what the answer varies on", why, created.Header(), created.Body)
			}
			forms.answers(t, why+" with a session", send("?session=a-session", write.body), http.StatusCreated, write.answer)
			forms.answers(t, why+" with an unknown member in its nested object", send("", strings.Replace(write.body, `"gloss":true`, `"gloss":true,"sheen":2`, 1)),
				http.StatusCreated, write.answer)
			forms.answers(t, why+" with an unknown member", send("", strings.Replace(write.body, `{`, `{"sheen":2,`, 1)), http.StatusCreated, write.answer)
			forms.refuses(t, why+" with a body that is no JSON", send("", `{"name"`), refusal{http.StatusBadRequest, `{"code":"INVALID_JSON",`}, invalidInput)
			forms.answers(t, why+" that its handler refuses", send("", map[string]string{
				"/projects/ACME/scratch-coats": `{"state":"dry","hours":-1}`, "/projects/ACME/scratch-paints": `{"name":""}`,
			}[write.path]), http.StatusBadRequest, `{"code":"INVALID_BODY",`)

			key := "a-key" + strings.ReplaceAll(prefix+write.path, "/", "-")
			first := forms.answers(t, why+" under a key", send("", write.body, "Idempotency-Key", key), http.StatusCreated, write.answer)
			again := forms.answers(t, why+" again under its key", send("", write.body, "Idempotency-Key", key), http.StatusCreated, write.answer)
			if again.Body.String() != first.Body.String() || first.Header().Get("Idempotency-Replayed") != "" || again.Header().Get("Idempotency-Replayed") != "?1" {
				t.Errorf("%s: under one key the row answered %v %q and then %v %q, want the first answer replayed", why, first.Header(), first.Body, again.Header(), again.Body)
			}
			forms.answers(t, why+" of another body under its key", send("", write.other, "Idempotency-Key", key), http.StatusUnprocessableEntity, `{"code":"KEY_REUSED",`)
		}
	}

	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		coat := func(query, body string) scratchRequest {
			return scratchRequest{method: http.MethodPost, path: prefix + "/projects/ACME/scratch-coats" + query, person: "alice", body: body}
		}
		forms.answers(t, prefix+", the other arm", coat("?tags=a,b", dryCoat), http.StatusCreated, `{"state":"dry","name":"","finish":{"gloss":false},"hours":3,"tags":["a","b"],`)
		forms.refuses(t, prefix+", a state of no arm", coat("", `{"state":"damp"}`), refusal{http.StatusBadRequest, `{"code":"STATE_INVALID",`}, invalidInput)
		forms.same(t, prefix+", an arm with a member missing", coat("", `{"state":"dry"}`))
	}

	client, address := forms.called(t)
	answer, err := apptest.Call(t.Context(), scratchops.ApplyCoat, client, address, scratchops.ApplyCoatInput{
		Project: "ACME", Tags: []string{"a", "b"}, Body: scratchops.WetCoat{State: "wet", Name: "red", Finish: scratchops.Finish{Gloss: true}},
	})
	want := scratchops.Coat{State: "wet", Name: "red", Finish: scratchops.Finish{Gloss: true}, Tags: []string{"a", "b"}, Version: 2, By: "alice"}
	if err != nil || answer.Status != http.StatusCreated || !reflect.DeepEqual(answer.Output.Body, want) || answer.WriteRecipients == nil {
		t.Errorf("the called operation answered %d %+v with the recipients %s, %v, want 201 %+v with its recipients", answer.Status, answer.Output, answer.WriteRecipients, err, want)
	}
}

// TestThePolicyLayerRunsTodaysOrder sends the scratch module's typed write requests that two layers
// each refuse, as an operation and as a row: both answer the refusal of the layer that runs first,
// and a request refused before its handler claims no key. At /api/v2 Huma reads the operation's input behind
// the layers, so a layer's refusal stands before one of the input.
func TestThePolicyLayerRunsTodaysOrder(t *testing.T) {
	t.Parallel()
	forms := newScratchForms(t)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		own, others := prefix+"/projects/ACME/scratch-coats", prefix+"/projects/HIDDEN/scratch-coats"
		send := func(path, token, body string, headers ...string) scratchRequest {
			return scratchRequest{method: http.MethodPost, path: path, token: token, body: body, headers: headers}
		}
		for _, refused := range []struct {
			why      string
			sent     scratchRequest
			status   int
			starting string
			huma     refusal
		}{
			{"another project's credential", send(others, ofACME, wetCoat), http.StatusForbidden, `{"code":"PROJECT_SCOPE",`, refusal{}},
			{"an unknown query key", send(own+"?colour=red", ofACME, wetCoat), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`, refusal{}},
			{"an unknown query key with another project's credential", send(others+"?colour=red", ofACME, wetCoat), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`,
				refusal{http.StatusForbidden, `{"code":"PROJECT_SCOPE",`}},
			{"a refused body", send(own, ofACME, `{"state":"damp"}`), http.StatusBadRequest, `{"code":"STATE_INVALID",`, invalidInput},
			{"a refused body with another project's credential", send(others, ofACME, `{"state":"damp"}`), http.StatusForbidden, `{"code":"PROJECT_SCOPE",`, refusal{}},
			{"a read-only token", send(own, readOnly, wetCoat), http.StatusForbidden, `{"code":"READ_ONLY_TOKEN",`, refusal{}},
			{"a read-only token with an unknown query key", send(own+"?colour=red", readOnly, wetCoat), http.StatusForbidden, `{"code":"READ_ONLY_TOKEN",`, refusal{}},
			{"an unknown query key with no caller", send(own+"?colour=red", "", wetCoat), http.StatusUnauthorized, `{"code":"NO_IDENTITY",`, refusal{}},
		} {
			if refused.huma == (refusal{}) {
				forms.answers(t, prefix+", "+refused.why, refused.sent, refused.status, refused.starting)
				continue
			}
			forms.refuses(t, prefix+", "+refused.why, refused.sent, refusal{refused.status, refused.starting}, refused.huma)
		}
		key := []string{"Idempotency-Key", "a-key" + strings.ReplaceAll(prefix, "/", "-")}
		forms.answers(t, prefix+", an unknown query key under a key", send(own+"?colour=red", ofACME, wetCoat, key...), http.StatusBadRequest, `{"code":"QUERY_KEY_UNKNOWN",`)
		forms.refuses(t, prefix+", a refused body under the same key", send(own, ofACME, `{"state":"damp"}`, key...), refusal{http.StatusBadRequest, `{"code":"STATE_INVALID",`}, invalidInput)
		admitted := forms.answers(t, prefix+", a good request under the same key", send(own, ofACME, wetCoat, key...), http.StatusCreated, `{"state":"wet",`)
		if admitted.Header().Get("Idempotency-Replayed") != "" {
			t.Errorf("%s: the row replayed an answer under a key that only refused requests had sent: %v", prefix, admitted.Header())
		}
	}
}
