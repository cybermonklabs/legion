package api

import (
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/nuljson"
)

// PostgreSQL's text and jsonb cannot hold U+0000, nor its text a byte sequence that is not UTF-8,
// so any statement given caller text holding either fails (text.Storable). The API's input layer
// refuses such text before anything is written: a JSON body when it is decoded (decodeJSON, and the
// two readers that read one themselves: an artifact upload's and a credential relay's), a multipart
// upload's fields, its markdown file and a binary file part's Content-Type, and every path and
// query parameter (the last two wrapped around every route in Register). Each refusal is 400,
// NUL_CHARACTER or INVALID_UTF8, naming where the caller wrote the character. A JSON body can only
// hold the first, since decoding writes each byte that is not UTF-8 as U+FFFD. A browser's edit
// reaches a document past this layer: the document's update decoder refuses text that is not
// UTF-8, and the text Dispatch takes from the document's tree carries a U+0000 as U+FFFD (pmdoc's
// nulAsReplacement).

// unstorableText refuses value when it holds U+0000 or a byte that is not UTF-8, naming field and
// where the first such character stands, counted from 1 in UTF-16 units as the caps count (len16).
func unstorableText(field, value string) *apiError {
	if text.Storable(value) {
		return nil
	}
	for at := 0; at < len(value); {
		char, width := utf8.DecodeRuneInString(value[at:])
		switch {
		case char == 0:
			return errorf(apicode.NULCharacter,
				"%s holds a NUL character (U+0000) at character %d, which Dispatch cannot store", field, itemblocks.Units16(value[:at])+1)
		case char == utf8.RuneError && width == 1:
			return errorf(apicode.InvalidUTF8,
				"%s holds a byte that is not UTF-8 (0x%02X) at character %d, which Dispatch cannot store", field, value[at], itemblocks.Units16(value[:at])+1)
		}
		at += width
	}
	return nil
}

// unstorableJSON refuses the first string of the JSON value data opens with - a member name or a
// value, in the order data writes them - that holds U+0000, naming it as the caller wrote it under
// prefix (nuljson.NulInJSON, the one walk of a value's strings, which reads every copy of a repeated
// member and stops where data stops being JSON, which the route's own decoder refuses).
func unstorableJSON(prefix string, data []byte) *apiError {
	place, value, found := nuljson.NulInJSON(prefix, data)
	if !found {
		return nil
	}
	return unstorableText(place, value)
}

// unstorableForm refuses a multipart form field holding text unstorableText refuses, naming the
// field.
func unstorableForm(values map[string][]string) *apiError {
	for _, name := range slices.Sorted(maps.Keys(values)) {
		for _, value := range values[name] {
			if refusal := unstorableText(nuljson.NulEscaped(name), value); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}

// patternWildcard is a ServeMux pattern's {name} or {name...}.
var patternWildcard = regexp.MustCompile(`\{([^}.$]+)(?:\.\.\.)?\}`)

// wildcardsByPattern holds wildcardNames's answer for each pattern it has read. Every server of a
// process mounts the same patterns, and patternWildcard's match allocates its backtracking state
// on every call, so a match for each route of each server would be nearly half of what building a
// server allocates.
var wildcardsByPattern sync.Map

// wildcardNames names the path parameters of a ServeMux pattern, in order: patternWildcard's
// names. Every caller of one pattern shares the slice it answers, so no caller writes to it.
func wildcardNames(pattern string) []string {
	if wildcards, read := wildcardsByPattern.Load(pattern); read {
		return wildcards.([]string)
	}
	var wildcards []string
	for _, match := range patternWildcard.FindAllStringSubmatch(pattern, -1) {
		wildcards = append(wildcards, match[1])
	}
	stored, _ := wildcardsByPattern.LoadOrStore(pattern, wildcards)
	return stored.([]string)
}

// refuseUnstorableParameters serves handler only when none of the request's path or query
// parameters holds text unstorableText refuses: a parameter reaches a query as text, where
// PostgreSQL refuses it on a read as on a write. pattern is the route's ServeMux pattern, whose
// wildcards name the path parameters.
func (s *server) refuseUnstorableParameters(pattern string, handler http.HandlerFunc) http.HandlerFunc {
	wildcards := wildcardNames(pattern)
	return func(w http.ResponseWriter, r *http.Request) {
		if refusal := unstorableParameter(r, wildcards); refusal != nil {
			s.writeHandlerError(w, r, refusal)
			return
		}
		handler(w, r)
	}
}

func unstorableParameter(r *http.Request, wildcards []string) *apiError {
	for _, wildcard := range wildcards {
		if refusal := unstorableText("path parameter "+wildcard, r.PathValue(wildcard)); refusal != nil {
			return refusal
		}
	}
	return unstorableQuery(r.URL.RawQuery)
}

// unstorableQuery refuses a query string holding, in a parameter's name or value, text
// unstorableText refuses, naming the parameter: the URL's query a route is sent, and the query a
// live socket's subscribe frame names for its delivery view.
func unstorableQuery(raw string) *apiError {
	// A query without a percent escape decodes to the text it is written as, plus spaces for its
	// plus signs, so when that text is storable every name and value is, and the query is not
	// parsed here a second time.
	if strings.IndexByte(raw, '%') < 0 && text.Storable(raw) {
		return nil
	}
	query, _ := url.ParseQuery(raw)
	for _, name := range slices.Sorted(maps.Keys(query)) {
		field := "query parameter " + nuljson.NulEscaped(name)
		if refusal := unstorableText(field, name); refusal != nil {
			return refusal
		}
		for _, value := range query[name] {
			if refusal := unstorableText(field, value); refusal != nil {
				return refusal
			}
		}
	}
	return nil
}
