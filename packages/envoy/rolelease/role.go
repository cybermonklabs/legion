package rolelease

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ErrNoRole refuses a project and a name that are no role.
var ErrNoRole = errors.New("rolelease: no role")

// Role is a role of one project. Two projects can each have a role of one name.
type Role struct {
	// Project is contracts.NoProject for a role outside every project.
	Project string
	Name    string
}

var roleName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

// NewRole is the role that a call names, in the form that the listener takes in a claim. It refuses a
// project other than the one that the name itself works for, so nobody can claim or fill such a role
// beside the real one.
func NewRole(project, name string) (Role, error) {
	if project == "" || !roleName.MatchString(name) {
		return Role{}, fmt.Errorf("%w: %q in project %q", ErrNoRole, name, project)
	}
	if _, err := contracts.ClaimProject(name, project); err != nil {
		return Role{}, fmt.Errorf("%w: %w", ErrNoRole, err)
	}
	if _, err := native.RoleMailboxSubject(project, name); err != nil {
		return Role{}, fmt.Errorf("%w: %w", ErrNoRole, err)
	}
	return Role{Project: project, Name: name}, nil
}

// Key names the role in a store, in the list of a group and in a wake, as the listener's claims do.
func (r Role) Key() string { return contracts.RoleClaimKey(r.Project, r.Name) }

// ParseRole is the role with this Key.
func ParseRole(key string) (Role, error) {
	r, err := NewRole(contracts.ParseRoleClaimKey(key))
	if err == nil && r.Key() != key {
		return Role{}, fmt.Errorf("%w: %q is not the key of %v", ErrNoRole, key, r)
	}
	return r, err
}

// Mailbox is the branch of subjects that holds the role's messages.
func (r Role) Mailbox() string { return native.RoleMailboxPrefix + r.Project + "." + r.Name }

// RoleOfMailbox is the role with this Mailbox.
func RoleOfMailbox(mailbox string) (Role, error) {
	rest, ok := strings.CutPrefix(mailbox, native.RoleMailboxPrefix)
	project, name, cut := strings.Cut(rest, ".")
	if !ok || !cut {
		return Role{}, fmt.Errorf("%w: %q is no mailbox of a role", ErrNoRole, mailbox)
	}
	return NewRole(project, name)
}
