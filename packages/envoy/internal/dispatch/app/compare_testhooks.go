//go:build testhooks

package app

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type comparing struct{ api.RouteMux }

type object = map[string]any

var compareLock sync.Mutex

func note(route, what, detail string) {
	path := os.Getenv("NODES_COMPARE_OUT")
	if path == "" {
		return
	}
	compareLock.Lock()
	defer compareLock.Unlock()
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o666)
	if err != nil {
		panic(err)
	}
	defer file.Close()
	if len(detail) > 900 {
		detail = detail[:900]
	}
	line, _ := json.Marshal(object{"route": route, "what": what, "detail": detail})
	_, _ = file.Write(append(line, '\n'))
}

type oldRead struct {
	ask  func(r *http.Request) url.Values
	want func(body object) []object
	key  string
}

func ofIssue(more string) func(r *http.Request) url.Values {
	return func(r *http.Request) url.Values {
		asked, _ := url.ParseQuery(more)
		asked.Set("issue", r.PathValue("key"))
		if view := r.URL.Query().Get("view"); view != "" && asked.Get("kind") == "decision" {
			asked.Set("view", view)
		}
		asked.Set("limit", "200")
		return asked
	}
}

func list(body object, names ...string) []object {
	for _, name := range names {
		if rows, held := body[name].([]any); held {
			out := make([]object, len(rows))
			for index := range rows {
				out[index] = rows[index].(object)
			}
			return out
		}
	}
	return nil
}

func take(from object, names ...string) object {
	out := object{}
	for _, name := range names {
		if value, held := from[name]; held {
			out[name] = value
		}
	}
	return out
}

func without(from object, names ...string) object {
	out := maps.Clone(from)
	for _, name := range names {
		delete(out, name)
	}
	return out
}

func firstLine(name string) string {
	for _, line := range strings.Split(name, "\n") {
		if strings.TrimSpace(line) != "" {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

var lensRead = oldRead{key: "address", ask: func(r *http.Request) url.Values {
	return url.Values{"on": {r.URL.Query().Get("on")}, "limit": {"200"}}
}, want: func(body object) []object {
	var out []object
	for _, lens := range list(body, "lenses") {
		item := take(lens, "address", "state", "visibility", "author", "created_at")
		item["kind"] = "lens"
		item["lens"] = without(lens, "address", "state", "visibility", "author", "created_at")
		out = append(out, item)
	}
	return out
}}

var targetsRead = oldRead{key: "ref", ask: func(r *http.Request) url.Values {
	return url.Values{"ref": r.URL.Query()["ref"], "include": {"made_by"}, "limit": {"200"}}
}, want: func(body object) []object {
	var out []object
	for _, target := range list(body, "targets") {
		item := take(target, "ref", "kind", "ambiguous", "edited_at", "deleted_at", "deleted_by")
		if target["gone"] == true {
			item["state"] = "gone"
		} else {
			item["not gone"] = true
		}
		item["title"] = firstLine(target["name"].(string))
		if tree, held := target["name_tree"]; held {
			item["title_tree"] = tree
		}
		if author, held := target["author"]; held {
			item["made_by"] = author
		}
		if status, held := target["status"]; held {
			item["issue"] = object{"status": status}
		}
		if part, held := target["ask_part"]; held {
			item["ask"] = object{"part": part}
		}
		if name, held := target["document_name"]; held {
			item["document"] = object{"name": name}
		}
		if block := take(target, "text_tree", "pin", "index_owed"); len(block) > 0 {
			item["block"] = block
		}
		out = append(out, item)
	}
	return out
}}

var oldReads = map[string]oldRead{
	"GET /api/v1/issues/{key}/constraints": {key: "address", ask: ofIssue("kind=constraint"), want: func(body object) []object {
		var out []object
		for _, held := range list(body, "constraints", "items") {
			item := take(held, "address", "id", "state", "visibility", "author", "created_at")
			item["kind"], item["constraint"] = "constraint", without(held, "address", "id", "state", "visibility", "author", "created_at")
			out = append(out, item)
		}
		return out
	}},
	"GET /api/v1/issues/{key}/decisions": {key: "address", ask: ofIssue("kind=decision"), want: func(body object) []object {
		var out []object
		for _, entry := range list(body, "entries") {
			item := take(entry, "state")
			node := entry["node"].(object)
			item["address"], item["kind"], item["id"] = entry["ref"], node["kind"], node["id"]
			if document, held := entry["document"].(object); held {
				item["document"] = object{"artifact_id": document["artifact_id"], "address": document["ref"], "block_id": document["block_id"]}
			}
			item["decision"] = without(entry, "node", "ref", "document", "state")
			out = append(out, item)
		}
		return out
	}},
	"GET /api/v1/issues/{key}/proposed": {key: "address", ask: ofIssue("state=proposed"), want: func(body object) []object {
		var out []object
		for _, held := range list(body, "nodes") {
			node := held["node"].(object)
			item := take(node, "state", "visibility", "issue_key", "edited_at", "deleted_at", "deleted_by", "kind", "id")
			item["address"], item["created_at"] = node["ref"], node["made_at"]
			if excerpt, held := held["excerpt"].(object); held {
				item["title"] = firstLine(fmt.Sprint(excerpt["text"]))
			}
			out = append(out, item)
		}
		return out
	}},
	"GET /api/v1/lenses":            lensRead,
	"GET /api/v2/lenses":            lensRead,
	"GET /api/v1/reference-targets": targetsRead,
	"GET /api/v2/reference-targets": targetsRead,
	"GET /api/v1/people/{login}/nodes": {key: "id", ask: func(r *http.Request) url.Values {
		asked := url.Values{"person": {r.PathValue("login")}}
		for _, name := range []string{"limit", "offset"} {
			if value := r.URL.Query().Get(name); value != "" {
				asked.Set(name, value)
			}
		}
		return asked
	}, want: func(body object) []object {
		var out []object
		for _, row := range list(body, "rows") {
			item := without(row, "title_piece")
			if item["kind"] == "lens_block" {
				item["kind"] = "finding"
			}
			out = append(out, item)
		}
		return out
	}},
}

func (mux comparing) Handle(pattern string, handler http.Handler) {
	if read, old := oldReads[pattern]; old {
		if server, serves := mux.RouteMux.(http.Handler); serves {
			handler = compareWith(pattern, read, handler, server)
		}
	}
	mux.RouteMux.Handle(pattern, handler)
}

func (mux comparing) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	mux.Handle(pattern, http.HandlerFunc(handler))
}

func compareWith(route string, read oldRead, handler, server http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if os.Getenv("NODES_COMPARE_OUT") == "" || r.Header.Get("Dispatch-As-Of") != "" || r.URL.Query().Has("as_of") {
			handler.ServeHTTP(w, r)
			return
		}
		old := httptest.NewRecorder()
		handler.ServeHTTP(old, r.Clone(r.Context()))
		defer func() {
			if fault := recover(); fault != nil {
				note(route, "panic", fmt.Sprint(fault, " ", r.URL))
			}
			maps.Copy(w.Header(), old.Header())
			w.WriteHeader(old.Code)
			_, _ = w.Write(old.Body.Bytes())
		}()
		address := "/api/v2/nodes?" + read.ask(r).Encode()
		asked := httptest.NewRequestWithContext(r.Context(), http.MethodGet, address, nil)
		asked.Header, asked.Host, asked.RemoteAddr = r.Header.Clone(), r.Host, r.RemoteAddr
		asked.Header.Del("If-None-Match")
		got := httptest.NewRecorder()
		server.ServeHTTP(got, asked)
		code := func(answer *httptest.ResponseRecorder) string {
			var refusal struct{ Code, Error string }
			_ = json.Unmarshal(answer.Body.Bytes(), &refusal)
			return fmt.Sprintf("%d %s", answer.Code, refusal.Code)
		}
		if old.Code != http.StatusOK || got.Code != http.StatusOK {
			if code(old) != code(got) {
				note(route, "status "+code(old)+" -> "+code(got), r.URL.String()+" | "+address+" | "+old.Body.String()+" | "+got.Body.String())
			} else {
				note(route, "same status "+code(old), "")
			}
			return
		}
		var was, is object
		if json.Unmarshal(old.Body.Bytes(), &was) != nil || json.Unmarshal(got.Body.Bytes(), &is) != nil {
			note(route, "unreadable", address)
			return
		}
		want, items := read.want(was), list(is, "items")
		byKey := map[any][]object{}
		for _, item := range items {
			byKey[item[read.key]] = append(byKey[item[read.key]], item)
		}
		note(route, "compared", fmt.Sprint(len(want)))
		if len(want) != len(items) {
			note(route, "count", fmt.Sprintf("%d -> %d | %s", len(want), len(items), address))
		}
		for _, one := range want {
			held := byKey[one[read.key]]
			if len(held) == 0 {
				note(route, "missing "+fmt.Sprint(one["kind"]), fmt.Sprintf("%v | %s", one[read.key], address))
				continue
			}
			differ(route, fmt.Sprint(one["kind"]), one, held[0], address)
		}
		if owed, held := was["index_owed"]; held && !reflect.DeepEqual(owed, is["index_owed"]) {
			note(route, "index_owed", fmt.Sprintf("%v -> %v", owed, is["index_owed"]))
		}
		if total, held := was["total"]; held && total != is["total"] {
			note(route, "total", fmt.Sprintf("%v -> %v | %s", total, is["total"], address))
		}
		if route != "GET /api/v1/people/{login}/nodes" && is["total"] != float64(len(items)) {
			note(route, "total is not the count", address)
		}
	})
}

func differ(route, at string, want, got any, address string) {
	switch want := want.(type) {
	case object:
		held, ok := got.(object)
		if !ok {
			note(route, "differs "+at, fmt.Sprintf("%v -> %v | %s", brief(want), brief(got), address))
			return
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if name == "not gone" {
				if held["state"] == "gone" {
					note(route, "differs "+at+": now gone", address)
				}
				continue
			}
			if name == "title" && !strings.Contains(route, "/people/") {
				was, is := fmt.Sprint(want[name]), strings.TrimSuffix(fmt.Sprint(held[name]), "…")
				if strings.HasPrefix(was, is) && (len(was) == len(is) || len(is) > 100) {
					continue
				}
			}
			differ(route, at+"."+name, want[name], held[name], address)
		}
	case []any:
		held, ok := got.([]any)
		if !ok || len(held) != len(want) || strings.HasSuffix(at, "_tree") {
			if !reflect.DeepEqual(any(want), got) {
				note(route, "differs "+at, fmt.Sprintf("%v -> %v | %s", brief(want), brief(got), address))
			}
			return
		}
		for index := range want {
			differ(route, at+"[]", want[index], held[index], address)
		}
	default:
		if !reflect.DeepEqual(want, got) {
			note(route, "differs "+at, fmt.Sprintf("%v -> %v | %s", brief(want), brief(got), address))
		}
	}
}

func brief(value any) string {
	text, _ := json.Marshal(value)
	if len(text) > 300 {
		return string(text[:300]) + "…"
	}
	return string(text)
}
