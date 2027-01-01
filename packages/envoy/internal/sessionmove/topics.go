package sessionmove

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Roles is the roles that the operator names as served by the role service.
type Roles struct {
	All   bool
	Names []string
}

// ReadRoles reads the roles that text names with commas between them, or all of them for "all".
func ReadRoles(text string) (Roles, error) {
	if text == everyRole {
		return Roles{All: true}, nil
	}
	names := strings.Split(text, ",")
	if slices.Contains(names, "") || slices.Contains(names, everyRole) {
		return Roles{}, errors.New("role names stand with commas between them, or the word all stands alone")
	}
	if at := slices.IndexFunc(names, isNoRole); at >= 0 {
		return Roles{}, fmt.Errorf("%s is no name of a role: %s", quoted(names[at]), roleForm)
	}
	return Roles{Names: names}, nil
}

const (
	everyRole = "all"
	roleForm  = "a role's name has small letters, digits, _ and -"
)

func isNoRole(name string) bool { return name == everyRole || !contracts.ValidRoleClaimKey(name) }

func (r Roles) held(roles []string) Reason {
	var nameless []string
	for _, role := range roles {
		if isNoRole(role) {
			nameless = append(nameless, quoted(role))
		}
	}
	if len(nameless) > 0 {
		return Reason{"holds_role", fmt.Sprintf("%s. --served-roles cannot name %s: %s, and the word all stands for every role. Let the session stop following such a topic",
			shown(roles...), strings.Join(nameless, ", "), roleForm)}
	}
	who := "it"
	if len(roles) > 1 {
		who = "them"
	}
	return Reason{"holds_role", fmt.Sprintf("%s. If the role service serves %s, name %s with --served-roles %s",
		shown(roles...), who, who, strings.Join(slices.Concat(r.Names, roles), ","))}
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
				lanes = append(lanes, fmt.Sprintf("nobody can tell how many messages the log holds on %s: %v", shown(topic), lane.Err))
			case lane.Held > 0:
				lanes = append(lanes, fmt.Sprintf("the log holds %d messages on %s. Upgrade the daemon that writes them, and wait until they have expired", lane.Held, shown(topic)))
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
		list.against = append(list.against, Reason{"only_old_path", fmt.Sprintf("the new path does not bring %s yet", shown(onlyOld...))})
	}
	if len(roles) > 0 {
		list.against = append(list.against, r.held(roles))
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
