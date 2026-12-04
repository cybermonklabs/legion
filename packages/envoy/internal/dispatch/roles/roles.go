// Package roles defines the roles a Dispatch process can run.
package roles

import (
	"fmt"
	"iter"
	"strings"
)

// Role is one Dispatch process role.
type Role uint8

const (
	API Role = 1 << iota
	Rooms
	Worker
)

// Set is a subset of Dispatch process roles. Its zero value is empty.
type Set uint8

// All is the set of all Dispatch process roles.
const All = Set(API | Rooms | Worker)

const (
	apiName    = "api"
	roomsName  = "rooms"
	workerName = "worker"
	allName    = "all"
)

// Of returns the set containing the given roles.
func Of(roles ...Role) Set {
	var set Set
	for _, role := range roles {
		set |= Set(role)
	}
	return set
}

// Parse reads a comma-separated list of distinct roles. An empty input or "all"
// means All. Role names are case-sensitive and whitespace is not ignored.
func Parse(value string) (Set, error) {
	if value == "" || value == allName {
		return All, nil
	}
	set, _, err := ParseWords(strings.SplitSeq(value, ","))
	return set, err
}

// ParseWords reads a nonempty list of distinct, case-sensitive role words.
// The second result is the rejected word's zero-based index, or -1 if no word was rejected.
func ParseWords(words iter.Seq[string]) (Set, int, error) {
	var set Set
	var firstIsAll bool
	index := -1
	for word := range words {
		index++
		if firstIsAll {
			return 0, 0, fmt.Errorf("role %q must appear alone", allName)
		}
		var role Role
		switch word {
		case apiName:
			role = API
		case roomsName:
			role = Rooms
		case workerName:
			role = Worker
		case allName:
			if index != 0 {
				return 0, index, fmt.Errorf("role %q must appear alone", word)
			}
			firstIsAll = true
			set = All
			continue
		case "":
			return 0, index, fmt.Errorf("empty role %q", word)
		default:
			return 0, index, fmt.Errorf("unknown role %q", word)
		}
		if set.Has(role) {
			return 0, index, fmt.Errorf("repeated role %q", word)
		}
		set |= Set(role)
	}
	if index < 0 {
		return 0, -1, fmt.Errorf("roles must contain at least one role word")
	}
	return set, -1, nil
}

// Has reports whether the set contains role.
func (s Set) Has(role Role) bool {
	return s&Set(role) != 0
}

// String returns "all" for All, or the role names in api, rooms, worker order.
func (s Set) String() string {
	switch s {
	case All:
		return allName
	case Set(API):
		return apiName
	case Set(Rooms):
		return roomsName
	case Set(Worker):
		return workerName
	case Set(API | Rooms):
		return apiName + "," + roomsName
	case Set(API | Worker):
		return apiName + "," + workerName
	case Set(Rooms | Worker):
		return roomsName + "," + workerName
	default:
		return ""
	}
}
