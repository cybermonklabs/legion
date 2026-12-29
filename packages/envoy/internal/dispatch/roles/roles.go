package roles

import (
	"fmt"
	"iter"
	"strings"
)

type Role uint8

const (
	API Role = 1 << iota
	Rooms
	Worker
	CodegraphBases
)

type Set uint8

const All = Set(API | Rooms | Worker)

const (
	apiName            = "api"
	roomsName          = "rooms"
	workerName         = "worker"
	codegraphBasesName = "codegraph-bases"
	allName            = "all"
)

func Of(roles ...Role) Set {
	var set Set
	for _, role := range roles {
		set |= Set(role)
	}
	return set
}

func Parse(value string) (Set, error) {
	if value == "" || value == allName {
		return All, nil
	}
	set, _, err := ParseWords(strings.SplitSeq(value, ","))
	return set, err
}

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
		case codegraphBasesName:
			role = CodegraphBases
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
	if set.Has(CodegraphBases) && set != Set(CodegraphBases) {
		return 0, 0, fmt.Errorf("role %q must appear alone", codegraphBasesName)
	}
	return set, -1, nil
}

func (s Set) Has(role Role) bool {
	return s&Set(role) != 0
}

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
	case Set(CodegraphBases):
		return codegraphBasesName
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
