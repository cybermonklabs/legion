package core

import (
	"bytes"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// HeldAnswer is the answer a handler wrote before its caller decided to send it.
type HeldAnswer struct {
	heldCodedRefusal `dispatch:"private"`
	outer            http.ResponseWriter
	header           http.Header
	status           int
	body             bytes.Buffer
}

// HoldAnswer starts an answer to w's request with the headers that w has.
func HoldAnswer(w http.ResponseWriter) *HeldAnswer {
	return &HeldAnswer{outer: w, header: w.Header().Clone()}
}

func (answer *HeldAnswer) Header() http.Header { return answer.header }

// Unwrap gives http.ResponseController and accesslog.MarkClosedByClient the request's own writer.
func (answer *HeldAnswer) Unwrap() http.ResponseWriter { return answer.outer }

func (answer *HeldAnswer) WriteHeader(status int) {
	if answer.status == 0 {
		answer.status = status
	}
}

func (answer *HeldAnswer) Write(body []byte) (int, error) {
	answer.WriteHeader(http.StatusOK)
	return answer.body.Write(body)
}

// Rename writes to for each from in the headers and the body.
func (answer *HeldAnswer) Rename(from, to string) {
	for _, values := range answer.header {
		for index, value := range values {
			values[index] = strings.ReplaceAll(value, from, to)
		}
	}
	body := bytes.ReplaceAll(answer.body.Bytes(), []byte(from), []byte(to))
	answer.body = *bytes.NewBuffer(body)
	if answer.header.Get("Content-Length") != "" {
		answer.header.Set("Content-Length", strconv.Itoa(len(body)))
	}
}

// Send writes the answer to the writer it was held from, whose headers it replaces.
func (answer *HeldAnswer) Send() {
	answer.sendHead()
	if answer.status != 0 {
		answer.outer.WriteHeader(answer.status)
		_, _ = answer.outer.Write(answer.body.Bytes())
	}
}

func (answer *HeldAnswer) sendHead() {
	clear(answer.outer.Header())
	maps.Copy(answer.outer.Header(), answer.header)
	answer.passOn(answer.outer)
}

type heldCodedRefusal struct {
	HeldRefusal `dispatch:"private"`
	code        apicode.Code
	callStatus  int
}

// RecordRefusalCode keeps the code of the refusal the handler wrote, so that it implements
// apirefusal.CodeRecorder: only the answer that goes out hands its code to the request's writer.
func (held *heldCodedRefusal) RecordRefusalCode(code apicode.Code, callStatus int) {
	held.code, held.callStatus = code, callStatus
}

func (held *heldCodedRefusal) passOn(w http.ResponseWriter) {
	held.NoteRefusal(w)
	if !held.code.IsZero() {
		apirefusal.RecordCode(w, held.code, held.callStatus)
	}
}
