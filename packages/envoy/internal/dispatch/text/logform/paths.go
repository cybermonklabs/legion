// Package logform gives paths, event topics and error texts the form a log line may hold: the words
// of the routes, issue and project keys, and ids that a machine made. A placeholder stands in the
// place of each name that a person or an agent gave, such as the slug of a document's title.
package logform

import (
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	name = "{name}"
	rest = "{path}"
)

// Words are the fixed words of a set of routes, and which of them a name follows.
type Words struct {
	patterns, words, naming sync.Map
}

// Served are the words of the routes this process serves.
var Served Words

// WordsOf are the words of the routes of patterns.
func WordsOf(patterns ...string) *Words {
	var words Words
	for _, pattern := range patterns {
		words.Learn(pattern)
	}
	return &words
}

// Learn adds the words of a route's pattern. A value that is no pattern adds nothing.
func (v *Words) Learn(pattern string) {
	if !strings.HasPrefix(pattern, "/") {
		return
	}
	if _, known := v.patterns.LoadOrStore(pattern, true); known {
		return
	}
	previous := ""
	for segment := range strings.SplitSeq(pattern, "/") {
		if held, is := placeholder(segment); !is {
			v.words.Store(segment, true)
		} else if !holdsID(held) {
			v.naming.Store(previous, true)
		}
		previous = segment
	}
}

// Path is the form of a path whose route is not known, such as an address that no route serves.
// After the first segment that no route explains it shows no word: that word can be a name too.
func (v *Words) Path(path string) string {
	segments := strings.Split(path, "/")
	shown := make([]string, len(segments))
	named, lost := false, false
	for i, segment := range segments {
		_, word := v.words.Load(segment)
		switch {
		case segment == "", uuid.Validate(segment) == nil, !named && !lost && (word || isKey(segment) || isID(segment)):
			shown[i] = segment
		default:
			shown[i], lost = name, lost || !named
		}
		_, named = v.naming.Load(segment)
	}
	return strings.Join(shown, "/")
}

// Path is the form of a path that the route of pattern served. For a route that is no pattern it
// is the form that the words of the served routes give.
func Path(pattern, path string) string {
	route, segments := strings.Split(pattern, "/"), strings.Split(path, "/")
	last := len(route) - 1
	subtree := last > 0 && route[last] == "" || strings.HasSuffix(route[last], "...}")
	if !strings.HasPrefix(pattern, "/") || len(segments) < len(route) || len(segments) > len(route) && !subtree {
		return Served.Path(path)
	}
	shown := make([]string, len(route))
	for i, segment := range route {
		shown[i] = segment
		if held, is := placeholder(segment); is && shows(held, segments[i]) {
			shown[i] = segments[i]
		}
	}
	if subtree && strings.Join(segments[last:], "") != "" {
		shown[last] = rest
	}
	return strings.Join(shown, "/")
}

func placeholder(segment string) (string, bool) {
	held, opened := strings.CutPrefix(segment, "{")
	held, closed := strings.CutSuffix(held, "}")
	return held, opened && closed
}

func holdsID(held string) bool {
	switch held {
	case "key", "project", "session_id", "session", "id", "number", "generation", "place", "run", "receipt", "event_id", "attempt", "room":
		return true
	}
	return false
}

func shows(held, value string) bool {
	switch held {
	case "key", "project":
		return isKey(value) || isID(value)
	case "session_id", "session":
		return true
	}
	return holdsID(held) && isID(value)
}

func isKey(value string) bool { return text.IsIssueKey(value) || text.IsProjectKey(value) }

func isID(value string) bool {
	return uuid.Validate(value) == nil || value != "" && strings.Trim(value, "0123456789") == ""
}
