package sessionmove

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Roles is the roles that the operator names as served by the role service.
type Roles struct {
	All   bool
	Names []string
}

// ReadRoles reads the roles that text names with commas between them, or all of them for "all".
func ReadRoles(text string) (Roles, error) {
	if text == "all" {
		return Roles{All: true}, nil
	}
	names := strings.Split(text, ",")
	if slices.Contains(names, "") || slices.Contains(names, "all") {
		return Roles{}, errors.New("role names stand with commas between them, or the word all stands alone")
	}
	return Roles{Names: names}, nil
}

type topicList struct {
	taken, left []string
	behind      []behind
	against     []Reason
}

type behind struct{ topic, code string }

func (r Roles) sort(sessionID string, old OldState) topicList {
	var list topicList
	var roles, onlyOld, lanes []string
	seen := map[string]bool{}
	for _, topic := range old.Topics {
		if seen[topic] {
			continue
		}
		seen[topic] = true
		if role, named := roleframe.RoleOfTopic(topic); named {
			if !r.All && !slices.Contains(r.Names, role) {
				list.behind = append(list.behind, behind{topic, "holds_role"})
				if !slices.Contains(roles, role) {
					roles = append(roles, role)
				}
			}
			list.left = append(list.left, topic)
			continue
		}
		if lane, is := old.Lanes[topic]; is {
			if lane.Err != nil || lane.Held > 0 {
				list.behind = append(list.behind, behind{topic, "controller_lane"})
			}
			switch {
			case lane.Err != nil:
				lanes = append(lanes, fmt.Sprintf("nobody can tell how many messages the log holds on %s: %v", topic, lane.Err))
			case lane.Held > 0:
				lanes = append(lanes, fmt.Sprintf("the log holds %d messages on %s. Upgrade the daemon that writes them, and wait until they have expired", lane.Held, topic))
			}
			list.left = append(list.left, topic)
			continue
		}
		switch native.FollowRefusal(sessionID, topic).Kind {
		case native.Taken:
			list.taken = append(list.taken, topic)
		case native.OnlyOldPath:
			onlyOld = append(onlyOld, topic)
			list.behind = append(list.behind, behind{topic, "only_old_path"})
			list.left = append(list.left, topic)
		case native.NothingToday:
			list.left = append(list.left, topic)
		}
	}
	if size := native.ListedTopicsSize(list.taken); size > native.ListedTopicsMaxBytes {
		list.against = append(list.against, Reason{"list_too_large", fmt.Sprintf("its topics take %d bytes, the limit is %d", size, native.ListedTopicsMaxBytes)})
	}
	if len(onlyOld) > 0 {
		list.against = append(list.against, Reason{"only_old_path", fmt.Sprintf("the new path does not bring %s yet", strings.Join(onlyOld, ", "))})
	}
	if len(roles) > 0 {
		who := "it"
		if len(roles) > 1 {
			who = "them"
		}
		list.against = append(list.against, Reason{"holds_role", fmt.Sprintf("%s. If the role service serves %s, name %s with --served-roles %s",
			strings.Join(roles, ", "), who, who, strings.Join(slices.Concat(r.Names, roles), ","))})
	}
	for _, lane := range lanes {
		list.against = append(list.against, Reason{"controller_lane", lane})
	}
	return list
}

func (l topicList) fitted() topicList {
	size := 0
	fits := topicList{left: slices.Clone(l.left), behind: slices.Clone(l.behind)}
	for _, topic := range l.taken {
		if needed := native.ListedTopicsSize([]string{topic}); size+needed <= native.ListedTopicsMaxBytes {
			size += needed
			fits.taken = append(fits.taken, topic)
			continue
		}
		fits.left = append(fits.left, topic)
		fits.behind = append(fits.behind, behind{topic, "list_too_large"})
	}
	return fits
}
