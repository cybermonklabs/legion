package logform

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts/keyshape"
)

const (
	slug = "{slug}"

	separator = `(?:/|%2[Ff])`
	owner     = `(?:` + keyshape.IssueKeyShape + `|` + keyshape.ProjectKeyShape + `|agent/[^\s/]+)`
	segment   = `[^\s"'` + "`" + `\\/#@?,;:)\]]*[^\s"'` + "`" + `\\/#@?,;:)\].]`
)

var (
	documentTopic   = regexp.MustCompile(`(\bdispatch\.document\.[^.\s]+\.)[^\s"'` + "`" + `\\,;:)\].*>]+`)
	documentPath    = regexp.MustCompile(`(\b(?:artifacts?|documents)` + separator + `)(` + segment + `)`)
	documentAddress = regexp.MustCompile(`((?:\b(issues|projects)` + separator + `|\b|%2[Ff])` + owner + separator + `)(` + segment + `)(/[\w{][\w-]*)?`)

	version     = regexp.MustCompile(`^\d+(?:\.\d+)+$`)
	httpVersion = regexp.MustCompile(`^\d(?:\.[\dx])?$`)
)

// Text is s with a placeholder for the slug in each topic and each address of a document: after
// `artifact/`, `artifacts/` or `documents/`, and after the document's owner, as in
// `<issue key>/<slug>` and `agent/<session>/<slug>`. A key after `issues/` or `projects/` is part of
// a path, so the word after it is a route's and stays.
func Text(s string) string {
	if strings.Contains(s, "dispatch.document.") {
		s = documentTopic.ReplaceAllString(s, "${1}"+slug)
	}
	if !strings.ContainsAny(s, "/%") {
		return s
	}
	s = documentAddress.ReplaceAllStringFunc(s, func(found string) string {
		part := documentAddress.FindStringSubmatch(found)
		before, route, held, after := part[1], part[2], part[3], part[4]
		switch {
		case route != "", before == "HTTP/" && httpVersion.MatchString(held), isPlaceholder(held), version.MatchString(held), isID(strings.TrimPrefix(after, "/")),
			after != "" && (held == "artifact" || held == "artifacts" || held == "documents"):
			return found
		}
		return before + slug + after
	})
	return documentPath.ReplaceAllStringFunc(s, func(found string) string {
		part := documentPath.FindStringSubmatch(found)
		if held := part[2]; isPlaceholder(held) || isKey(held) || uuid.Validate(held) == nil {
			return found
		}
		return part[1] + slug
	})
}

// Options give a handler the form of Text for every text of a line, its message included. Where first
// is not nil, each text passes it before its form. A handler masks credentials there: a placeholder in
// the middle of one leaves a rest that no mask knows.
func Options(first func(s string) string) *slog.HandlerOptions {
	if first == nil {
		first = func(s string) string { return s }
	}
	return &slog.HandlerOptions{ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
		switch attr.Value.Kind() {
		case slog.KindString:
			attr.Value = slog.StringValue(Text(first(attr.Value.String())))
		case slog.KindAny:
			attr.Value = shownValue(attr.Value, first)
		}
		return attr
	}}
}

func shownValue(value slog.Value, first func(s string) string) slog.Value {
	if list, is := value.Any().([]string); is {
		shown := make([]string, len(list))
		for i, s := range list {
			shown[i] = Text(first(s))
		}
		return slog.AnyValue(shown)
	}
	given := first(fmt.Sprintf("%+v", value.Any()))
	if shown := Text(given); shown != given {
		return slog.StringValue(shown)
	}
	return value
}

func isPlaceholder(s string) bool {
	_, is := placeholder(s)
	return is
}
