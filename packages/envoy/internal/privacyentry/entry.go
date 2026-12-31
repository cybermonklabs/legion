// Package privacyentry defines the private-project entry shared by Dispatch and Envoy.
package privacyentry

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

// The states recorded by a project's privacy switches.
const (
	Preparing = "preparing"
	Committed = "committed"
	Cancelled = "cancelled"
)

// Entry names a switch and its project's Slack channels. Nil channels are unknown.
type Entry struct {
	Revision      int64
	State         string
	SlackChannels []string
}

// Encode writes an entry, preserving unknown channels in the legacy form.
func Encode(entry Entry) []byte {
	value := strconv.FormatInt(entry.Revision, 10) + " " + entry.State
	if entry.SlackChannels != nil {
		channels, _ := json.Marshal(entry.SlackChannels)
		value += " " + string(channels)
	}
	return []byte(value)
}

// Decode reads a stored switch. A value naming no valid switch returns false.
func Decode(value []byte) (Entry, bool) {
	number, rest, found := strings.Cut(string(value), " ")
	revision, err := strconv.ParseInt(number, 10, 64)
	if !found || err != nil || revision <= 0 {
		return Entry{}, false
	}
	state, channels, known := strings.Cut(rest, " ")
	if state != Preparing && state != Committed {
		return Entry{}, false
	}
	entry := Entry{Revision: revision, State: state}
	if known {
		if err := json.Unmarshal([]byte(channels), &entry.SlackChannels); err != nil || entry.SlackChannels == nil {
			return Entry{}, false
		}
	}
	return entry, true
}

// Equal compares every stored value, including whether the channels are known.
func Equal(a, b Entry) bool {
	return a.Revision == b.Revision && a.State == b.State &&
		(a.SlackChannels == nil) == (b.SlackChannels == nil) && slices.Equal(a.SlackChannels, b.SlackChannels)
}
