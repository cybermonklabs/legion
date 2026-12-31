package logform

import (
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/credentialform"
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
// a path, so the word after it is a route's and stays. Each credential in s is masked first: a
// placeholder in the middle of one would leave a rest that no mask knows.
func Text(s string) string {
	masked, _ := credentialform.Mask(s)
	return formed(masked)
}

func formed(s string) string {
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

// Options give a handler the form of Text for every text of a line, its message included.
func Options() *slog.HandlerOptions { return &slog.HandlerOptions{ReplaceAttr: shownAttr} }

func shownAttr(_ []string, attr slog.Attr) slog.Attr {
	switch attr.Value.Kind() {
	case slog.KindString:
		attr.Value = slog.StringValue(Text(attr.Value.String()))
	case slog.KindAny:
		attr.Value = shownValue(attr.Value)
	}
	return attr
}

func shownValue(value slog.Value) slog.Value {
	if list, is := value.Any().([]string); is {
		shown := make([]string, len(list))
		for i, s := range list {
			shown[i] = Text(s)
		}
		return slog.AnyValue(shown)
	}
	given := fmt.Sprintf("%+v", value.Any())
	masked, _ := credentialform.Mask(given)
	if shown := formed(masked); shown != masked {
		return slog.StringValue(shown)
	}
	return value
}

func isPlaceholder(s string) bool {
	_, is := placeholder(s)
	return is
}
