// Package logform gives paths, event topics and error texts the form a log line may hold: the words
// of the routes, issue and project keys, and ids that a machine made. A placeholder stands in the
// place of each name that a person or an agent gave, such as the slug of a document's title.
package logform

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	name   = "{name}"
	rest   = "{path}"
	assets = "/assets/"

	pathBytes = 1 << 10
)

var builtFile = regexp.MustCompile(`^[\w-]+(?:\.[\w-]+)*\.(?:js|css|map|svg|png|woff2)$`)

// Words are the fixed words of a set of routes, and which of them a name follows.
type Words struct {
	words, naming map[string]bool
}

// WordsOf are the words of the routes of patterns. A pattern that is no path adds nothing.
func WordsOf(patterns ...string) *Words {
	v := &Words{words: map[string]bool{}, naming: map[string]bool{}}
	for _, pattern := range patterns {
		if !strings.HasPrefix(pattern, "/") {
			continue
		}
		previous := ""
		for segment := range strings.SplitSeq(pattern, "/") {
			if held, is := placeholder(segment); !is {
				v.words[segment] = true
			} else if shownAs[held] == nil {
				v.naming[previous] = true
			}
			previous = segment
		}
	}
	return v
}

// Path is the form of a path whose route is not known, such as an address that no route serves.
// After the first segment that no route explains it shows no word: that word can be a name too. It
// ends after pathBytes.
func (v *Words) Path(path string) string {
	var shown strings.Builder
	named, lost, before := false, false, ""
	for segment := range strings.SplitSeq(path, "/") {
		shown.WriteString(before)
		switch {
		case segment == "", uuid.Validate(segment) == nil, !named && !lost && (v.words[segment] || isKeyOrID(segment)):
			shown.WriteString(segment)
		default:
			shown.WriteString(name)
			lost = lost || !named
		}
		if shown.Len() > pathBytes {
			break
		}
		named, before = v.naming[segment], "/"
	}
	return shown.String()
}

// Path is the form of a path that the route of pattern served. A value stands as it was sent only
// where shownAs names its parameter as an id or a key: every other parameter can hold a name. What
// follows a route that ends in a slash stands only where it is a file's name as the dashboard's build
// writes one, beneath assets. Of a path that pattern does not serve, it shows keys and ids alone.
func Path(pattern, path string) string {
	route := strings.Split(pattern, "/")
	segments, last := strings.SplitN(path, "/", len(route)+1), len(route)-1
	subtree := last > 0 && route[last] == "" || strings.HasSuffix(route[last], "...}")
	if !strings.HasPrefix(pattern, "/") || len(segments) < len(route) || len(segments) > len(route) && !subtree {
		return new(Words).Path(path)
	}
	shown := make([]string, len(route))
	for i, segment := range route {
		shown[i] = segment
		held, is := placeholder(segment)
		if shows := shownAs[held]; is && shows != nil && shows(segments[i]) {
			shown[i] = segments[i]
		}
	}
	if beneath := strings.Join(segments[last:], "/"); subtree && strings.Trim(beneath, "/") != "" {
		shown[last] = rest
		if pattern == assets && builtFile.MatchString(beneath) {
			shown[last] = beneath
		}
	}
	return strings.Join(shown, "/")
}

var shownAs = map[string]func(string) bool{
	"key": isKeyOrID, "project": isKeyOrID,
	"session_id": isSession, "session": isSession,
	"id": isID, "number": isID, "generation": isID, "place": isID, "run": isID, "receipt": isID,
	"event_id": isID, "attempt": isID, "room": isID,
}

func isSession(value string) bool {
	session, err := url.PathUnescape(value)
	return err == nil && text.IsSessionID(session)
}

func placeholder(segment string) (string, bool) {
	held, opened := strings.CutPrefix(segment, "{")
	held, closed := strings.CutSuffix(held, "}")
	return held, opened && closed
}

func isKeyOrID(value string) bool { return isKey(value) || isID(value) }

func isKey(value string) bool { return text.IsIssueKey(value) || text.IsProjectKey(value) }

func isID(value string) bool {
	return uuid.Validate(value) == nil || value != "" && strings.Trim(value, "0123456789") == ""
}
