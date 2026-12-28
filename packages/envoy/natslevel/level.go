// Package natslevel names the login levels of a clustered hub and holds their records: what each
// login service that answers at a level promises. The hub component, the login service and the
// checks of both take a level's names and its record from here.
package natslevel

import (
	"strconv"
	"strings"
)

const (
	// MetadataKey is the server_metadata key under which a hub's server reports its level.
	MetadataKey = "envoy-login-level"
	// NoneQueue is a queue that no level uses, so only a hub without a level accepts it.
	NoneQueue = queueLevel0 + "-none"

	queueLevel0 = "envoy-auth"
	userPrefix  = MetadataKey + "-"
	tagPrefix   = MetadataKey + ":"
)

// Queue is the queue group that a hub at level lets its login service subscribe to.
func Queue(level int) string {
	if level == 0 {
		return queueLevel0
	}
	return queueLevel0 + "-" + strconv.Itoa(level)
}

// ParseQueue is the level whose queue is queue, and false for NoneQueue and for any other name.
func ParseQueue(queue string) (int, bool) {
	if queue == queueLevel0 {
		return 0, true
	}
	number, found := strings.CutPrefix(queue, queueLevel0+"-")
	level, ok := ParseNumber(number)
	return level, found && ok && level > 0
}

// UserName is the name that stands for level in a hub's auth_users. It admits nobody. nats-server
// refuses a reload that changes that list, so no reload changes a server's level.
func UserName(level int) string { return userPrefix + strconv.Itoa(level) }

// ParseUserName is the level that name stands for in auth_users.
func ParseUserName(name string) (int, bool) {
	number, found := strings.CutPrefix(name, userPrefix)
	level, ok := ParseNumber(number)
	return level, found && ok
}

// Tag is the user tag of a client that a login service signed whose highest level is level.
func Tag(level int) string { return tagPrefix + strconv.Itoa(level) }

// ParseTags is the level that a client's tags name, and false unless exactly one of them is a
// level tag and it holds a level's number.
func ParseTags(tags []string) (int, bool) {
	level, found := 0, false
	for _, tag := range tags {
		number, tagged := strings.CutPrefix(tag, tagPrefix)
		if !tagged {
			continue
		}
		parsed, ok := ParseNumber(number)
		if !ok || found {
			return 0, false
		}
		level, found = parsed, true
	}
	return level, found
}

// ParseNumber is the level that text spells. A level has one spelling: decimal digits with no sign
// and no leading zero.
func ParseNumber(text string) (int, bool) {
	level, err := strconv.Atoi(text)
	if err != nil || level < 0 || strconv.Itoa(level) != text {
		return 0, false
	}
	return level, true
}
