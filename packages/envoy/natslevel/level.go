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
	// JudgeQueue is the queue in which a second program sees each sign-in that a hub asks about, beside
	// the login service's queue. It is no level's.
	JudgeQueue = queueLevel0 + "-judge"
	// JudgeName is the name that stands for JudgeQueue in a hub's auth_users. Like UserName it admits
	// nobody, and no reload changes whether a server has that queue.
	JudgeName = "envoy-login-judge"

	queueLevel0 = "envoy-auth"
	userPrefix  = MetadataKey + "-"
	tagPrefix   = MetadataKey + ":"
	offerPrefix = "levels="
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

// Tag is the user tag of a client that a login service signed whose highest level is level.
func Tag(level int) string { return tagPrefix + strconv.Itoa(level) }

// IsTag reports whether tag is a level tag, whatever it says of the level.
func IsTag(tag string) bool { return strings.HasPrefix(tag, tagPrefix) }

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

// OfferName is the name of the connection of a login service that calls itself service and offers the
// levels from lowest to highest.
func OfferName(service string, lowest, highest int) string {
	return service + " " + offerPrefix + strconv.Itoa(lowest) + "-" + strconv.Itoa(highest)
}

// ParseOffer are the lowest and the highest level that a login service offers, as the name of its
// connection says. offers is false for a name without exactly one such word: that service offers no
// level.
func ParseOffer(name string) (lowest, highest int, offers bool) {
	for _, word := range strings.Fields(name) {
		text, found := strings.CutPrefix(word, offerPrefix)
		if !found {
			continue
		}
		first, last, _ := strings.Cut(text, "-")
		low, lowOK := ParseNumber(first)
		high, highOK := ParseNumber(last)
		if offers || !lowOK || !highOK || low > high {
			return 0, 0, false
		}
		lowest, highest, offers = low, high, true
	}
	return lowest, highest, offers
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
