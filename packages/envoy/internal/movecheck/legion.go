package movecheck

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

const legionRole = "legion-"

// LegionRoles names each role of Legion in the small group's list, one sentence each. The small group goes to the role service
// first, and Legion's roles go with the other group, once the first move has shown itself to be good.
func LegionRoles(small []string) []string {
	var why []string
	for _, key := range small {
		if claim, _ := contracts.RoleClaimOf(key); strings.HasPrefix(claim.Role, legionRole) {
			why = append(why, fmt.Sprintf("the small group names %s, which is a role of Legion, and those go with the other group. Take it out of the list with change-group --group small --roles", key))
		}
	}
	return why
}
