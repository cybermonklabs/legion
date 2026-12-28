package natsgrant

import (
	"fmt"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func roleDaemon(project string) (Permissions, error) {
	token, err := listenerwire.LegionProjectToken(project)
	if err != nil {
		return Permissions{}, err
	}
	send, err := native.RoleSendSubject(native.RoleCallerDaemon, token, "")
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the role send of project %q: %w", project, err)
	}
	question, err := native.RoleServiceSubject(native.RoleCallVerbRead, native.RoleCallerDaemon, token, "")
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the question of project %q who holds a role: %w", project, err)
	}
	replies, err := native.RoleServiceReplyPrefix(native.RoleCallerDaemon, token, "")
	if err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the role service's replies to project %q: %w", project, err)
	}
	return Permissions{Publish: []string{send, question}, Subscribe: []string{replies + ".>"}}, nil
}
