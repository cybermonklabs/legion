// Package roles defines the roles a Dispatch process can run.
package roles

import (
	"fmt"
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

	var set Set
	for word := range strings.SplitSeq(value, ",") {
		var role Role
		switch word {
		case apiName:
			role = API
		case roomsName:
			role = Rooms
		case workerName:
			role = Worker
		case allName:
			return 0, fmt.Errorf("role %q must appear alone", word)
		case "":
			return 0, fmt.Errorf("empty role %q", word)
		default:
			return 0, fmt.Errorf("unknown role %q", word)
		}
		if set.Has(role) {
			return 0, fmt.Errorf("repeated role %q", word)
		}
		set |= Set(role)
	}
	return set, nil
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
