package api

import (
	"bufio"
	"context"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lonecr"
)

type successorValues struct {
	values map[string][]string
}

type successorValuesKey struct{}

func successorValue(r *http.Request, name, value string) {
	holder, held := r.Context().Value(successorValuesKey{}).(*successorValues)
	if !held {
		return
	}
	if holder.values == nil {
		holder.values = map[string][]string{}
	}
	if !slices.Contains(holder.values[name], value) {
		holder.values[name] = append(holder.values[name], value)
	}
}

const storedSuccessorValue = "successor value "

func withSuccessorValues(r *http.Request, headers http.Header) http.Header {
	holder, held := r.Context().Value(successorValuesKey{}).(*successorValues)
	if !held || len(holder.values) == 0 {
		return headers
	}
	stored := make(http.Header, len(headers)+len(holder.values))
	maps.Copy(stored, headers)
	for name, values := range holder.values {
		stored[storedSuccessorValue+name] = values
	}
	return stored
}

func takeSuccessorValues(stored http.Header) map[string][]string {
	var values map[string][]string
	for key, recorded := range stored {
		name, kept := strings.CutPrefix(key, storedSuccessorValue)
		if !kept || key == storedFilePickerUpload {
			continue
		}
		if values == nil {
			values = map[string][]string{}
		}
		values[name] = recorded
		delete(stored, key)
	}
	return values
}

func recordStoredSuccessorValues(r *http.Request, values map[string][]string) {
	for name, recorded := range values {
		for _, value := range recorded {
			successorValue(r, name, value)
		}
	}
}

const successorRel = `; rel="successor-version"`

type linkSource int

const (
	fromText linkSource = iota
	fromPath
	fromQuery
	fromHandler
)

type linkPart struct {
	source  linkSource
	text    string
	inQuery bool
}

type successorLink struct {
	path, query []linkPart
	resolves    string
	unfilled    string
	none        string
}

func newSuccessorLink(route apiRoute) *successorLink {
	next := route.Successor
	if next.Method == "" {
		return &successorLink{unfilled: "</api/v2>" + successorRel}
	}
	carried := patternWildcards(route.Pattern)
	link := &successorLink{unfilled: "</api/v2>" + successorRel + `; title="` + next.Method + " /api/v2" + next.Pattern + `"`}
	if next.None != "" {
		link.none = "</api/v2" + next.None + ">" + successorRel
	}
	fromRequest := func(inQuery bool) func(string) []linkPart {
		return func(name string) []linkPart {
			if slices.Contains(carried, name) {
				return []linkPart{{source: fromPath, text: name, inQuery: inQuery}}
			}
			return []linkPart{{source: fromQuery, text: name, inQuery: inQuery}}
		}
	}
	link.path = templateParts(next.Pattern, func(name string) []linkPart {
		if binding, bound := next.Path[name]; bound {
			return templateParts(binding, fromRequest(false))
		}
		if slices.Contains(carried, name) {
			return []linkPart{{source: fromPath, text: name}}
		}
		link.resolves = name
		return []linkPart{{source: fromHandler, text: name}}
	})
	link.query = templateParts(next.Query, fromRequest(true))
	return link
}

func templateParts(template string, value func(name string) []linkPart) []linkPart {
	var parts []linkPart
	for template != "" {
		text, rest, found := strings.Cut(template, "{")
		if text != "" {
			parts = append(parts, linkPart{text: text})
		}
		if !found {
			break
		}
		name, after, _ := strings.Cut(rest, "}")
		parts = append(parts, value(name)...)
		template = after
	}
	return parts
}

func (link *successorLink) values(r *http.Request, recorded map[string][]string, status int) []string {
	refusal := status >= http.StatusBadRequest
	if link.resolves == "" {
		if filled, ok := link.fill(r, "", refusal); ok {
			return []string{filled}
		}
		return link.unfilledFor(status)
	}
	resolved := recorded[link.resolves]
	if len(resolved) == 0 {
		return link.unfilledFor(status)
	}
	links := make([]string, 0, len(resolved))
	for _, value := range resolved {
		filled, ok := link.fill(r, value, refusal)
		if !ok {
			return link.unfilledFor(status)
		}
		links = append(links, filled)
	}
	return links
}

func (link *successorLink) unfilledFor(status int) []string {
	if link.none != "" && status < http.StatusBadRequest {
		return []string{link.none}
	}
	return []string{link.unfilled}
}

func (link *successorLink) fill(r *http.Request, resolved string, refusal bool) (string, bool) {
	var text strings.Builder
	text.WriteString("</api/v2")
	if !writeParts(&text, link.path, r, resolved, refusal) {
		return "", false
	}
	if len(link.query) > 0 {
		text.WriteByte('?')
		if !writeParts(&text, link.query, r, resolved, refusal) {
			return "", false
		}
	}
	text.WriteString(">" + successorRel)
	return text.String(), true
}

func writeParts(text *strings.Builder, parts []linkPart, r *http.Request, resolved string, refusal bool) bool {
	for _, part := range parts {
		var value string
		switch part.source {
		case fromText:
			text.WriteString(part.text)
			continue
		case fromPath:
			value = r.PathValue(part.text)
		case fromQuery:
			value = r.URL.Query().Get(part.text)
		case fromHandler:
			value = resolved
		}
		if value == "" || refusal && lonecr.HoldsALoneCR(value) {
			return false
		}
		if part.inQuery {
			text.WriteString(url.QueryEscape(value))
		} else {
			text.WriteString(url.PathEscape(value))
		}
	}
	return true
}

func linkSuccessor(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	link := newSuccessorLink(route)
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &successorWriter{ResponseWriter: w, link: link, request: r}
		if link.resolves != "" {
			r = r.WithContext(context.WithValue(r.Context(), successorValuesKey{}, &answer.recorded))
		}
		handler(answer, r)
	}
}

type successorWriter struct {
	http.ResponseWriter
	link     *successorLink
	request  *http.Request
	recorded successorValues
	linked   bool
}

func (w *successorWriter) setLink(status int) {
	if w.linked {
		return
	}
	w.linked = true
	w.Header()["Link"] = w.link.values(w.request, w.recorded.values, status)
}

// WriteHeader sets the Link on the answer's final status; an informational one (100 Continue)
// carries none.
func (w *successorWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.setLink(status)
	}
	w.ResponseWriter.WriteHeader(status)
}

// Write sets the Link for a handler that writes a body without a status of its own, which
// net/http answers 200 for.
func (w *successorWriter) Write(body []byte) (int, error) {
	w.setLink(http.StatusOK)
	return w.ResponseWriter.Write(body)
}

// ReadFrom, Flush and Hijack are forwarded as typedWriter forwards them (response_compression.go):
// the v1 event stream
// (GET /api/v1/going/requests/{id}/stream) flushes, and a file's bytes are copied with ReadFrom.
// ReadFrom and Flush each set the Link first, since each can be the moment the answer's head goes
// out; Hijack sets none, since past the upgrade the connection's bytes are the handler's frames,
// not an answer.
func (w *successorWriter) ReadFrom(body io.Reader) (int64, error) {
	w.setLink(http.StatusOK)
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(w.ResponseWriter, body)
}

func (w *successorWriter) Flush() {
	w.setLink(http.StatusOK)
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *successorWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	w.linked = true
	return hijacker.Hijack()
}

// Unwrap gives http.ResponseController the writer beneath, so a handler that moves its
// connection's deadlines (the drain's read deadline) reaches it through this wrapper.
func (w *successorWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
