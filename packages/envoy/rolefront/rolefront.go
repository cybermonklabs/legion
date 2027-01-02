// Package rolefront reads what an Envoy and Open Policy Agent front says about a request's caller,
// for Dispatch, the listener and the secrets broker alike.
//
// The front verifies the caller's token, asks Open Policy Agent which of the front's groups hold
// the caller, removes every copy of its headers that the client sent, and sets them: Header to the
// addresses of those groups and PrincipalHeader to the caller's principal, and, for a request whose
// body carries a subject token it verifies, SubjectRolesHeader and SubjectPrincipalHeader to the
// same for that token's subject. A roles header is a comma-separated list of lowercase group
// addresses with no spaces, each once, in any order, an empty value naming no group; a principal
// header is exactly one lowercase service-account address. A server reads them only while its
// <SERVER>_ROLE_FRONT setting is enforce (Front.Enforced): with the setting unset or off, a
// client-sent copy decides nothing, and the server decides as it did without a front. Under
// enforce, a route that needs one refuses a request without it (ErrMissing), with it more than once
// (ErrRepeated), or with a value of another shape (ErrMalformed), and no list of accounts in the
// server decides in its place.
//
// A role is the part of a group address that the server's <SERVER>_ROLE_GROUP setting leaves to
// it: under access-dispatch-{role}@example.com, the group access-dispatch-admin@example.com is the
// role admin. A group that is not of that form names no role.
//
// A workload principal is a service account that the front maps a workload's projected token to,
// whose name begins with the server's <SERVER>_ROLE_PRINCIPAL_PREFIX setting. It acts only through
// that mapping: a server that verifies a Google-issued credential itself refuses one whose address
// is a workload principal (Front.WorkloadPrincipal), since the front's roles are then the roles of
// an account that nobody may sign in as.
package rolefront

import (
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

// The headers that the front alone sets: the caller's roles and principal, and the roles and
// principal of the subject token a request's body carries.
const (
	Header                 = "X-Theorem-Roles"
	PrincipalHeader        = "X-Theorem-Principal"
	SubjectRolesHeader     = "X-Theorem-Subject-Roles"
	SubjectPrincipalHeader = "X-Theorem-Subject-Principal"
)

// RolePlace is where <SERVER>_ROLE_GROUP puts the role in a group address.
const RolePlace = "{role}"

var (
	// ErrMissing is a request that carries no copy of a header the front sets on every request it
	// passes: it did not come through the front.
	ErrMissing = errors.New("the request carries no role front header")
	// ErrRepeated is a request that carries one of the front's headers more than once, which the
	// front never sends.
	ErrRepeated = errors.New("the request carries a role front header more than once")
	// ErrMalformed is a header of the front whose value is of no shape the front sends.
	ErrMalformed = errors.New("a role front header is of no shape the front sends")
)

type headerError struct {
	kind  error
	words string
}

func (e *headerError) Error() string { return e.words }

func (e *headerError) Unwrap() error { return e.kind }

func missing(header string) error {
	return &headerError{ErrMissing, "the request carries no " + header + " header, which the role front sets on every request it passes"}
}

func repeated(header string) error {
	return &headerError{ErrRepeated, "the request carries the " + header + " header more than once, and the role front sets it once"}
}

func malformed(header, why string) error {
	return &headerError{ErrMalformed, "the " + header + " header " + why}
}

var (
	roleShape            = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	addressShape         = regexp.MustCompile(`^[a-z0-9._%+-]+@[a-z0-9-]+(\.[a-z0-9-]+)+$`)
	principalShape       = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*@([a-z0-9-]+\.)+gserviceaccount\.com$`)
	principalPrefixShape = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
)

// Front is a server's role front as its settings give it: whether the server honours Header, the
// group address of each role, and the prefix of its workload principals' names. The zero Front is
// off.
type Front struct {
	enforce         bool
	prefix, suffix  string
	principalPrefix string
}

// SettingError is Load's refusal of one setting: Setting names it, and Err says why without
// holding any setting's value.
type SettingError struct {
	Setting string
	Err     error
}

func (e *SettingError) Error() string { return e.Err.Error() }

func (e *SettingError) Unwrap() error { return e.Err }

// Load reads a server's role front from three settings: modeSetting, unset, off or enforce;
// groupSetting, the group address of a role with RolePlace where the role goes; and
// principalSetting, the lowercase start of every workload principal's name, such as wp-. The
// group and principal settings are required under enforce. An error is a *SettingError that names
// the setting and never holds another setting's value.
func Load(getenv func(string) string, modeSetting, groupSetting, principalSetting string) (Front, error) {
	var front Front
	switch mode := strings.TrimSpace(getenv(modeSetting)); mode {
	case "", "off":
	case "enforce":
		front.enforce = true
	default:
		return Front{}, &SettingError{modeSetting, fmt.Errorf("%s must be off or enforce, or unset for off; got a value of %d characters", modeSetting, len(mode))}
	}
	form := strings.TrimSpace(getenv(groupSetting))
	switch {
	case form == "" && front.enforce:
		return Front{}, &SettingError{groupSetting, fmt.Errorf("%s is required when %s is enforce: it gives the group address of each role, such as access-server-%s@example.com", groupSetting, modeSetting, RolePlace)}
	case form != "":
		prefix, suffix, found := strings.Cut(form, RolePlace)
		if !found || strings.Contains(suffix, RolePlace) || strings.Contains(prefix, "@") || !strings.Contains(suffix, "@") ||
			!addressShape.MatchString(prefix+"role"+suffix) {
			return Front{}, &SettingError{groupSetting, fmt.Errorf("%s must be one lowercase group address with %s once in the part before @, such as access-server-%s@example.com", groupSetting, RolePlace, RolePlace)}
		}
		front.prefix, front.suffix = prefix, suffix
	}
	principalPrefix := strings.TrimSpace(getenv(principalSetting))
	switch {
	case principalPrefix == "" && front.enforce:
		return Front{}, &SettingError{principalSetting, fmt.Errorf("%s is required when %s is enforce: it is the start of every workload principal's name, such as wp-, so that the server refuses a Google-issued credential of one", principalSetting, modeSetting)}
	case principalPrefix != "" && !principalPrefixShape.MatchString(principalPrefix):
		return Front{}, &SettingError{principalSetting, fmt.Errorf("%s must be the lowercase start of a service account's name, letters, digits and hyphens, such as wp-", principalSetting)}
	}
	front.principalPrefix = principalPrefix
	return front, nil
}

// Enforce is a front that enforces, whose role group addresses are of form (Load's groupSetting)
// and whose workload principals' names begin with principalPrefix (Load's principalSetting). It is
// for tests and for servers built in code.
func Enforce(form, principalPrefix string) (Front, error) {
	return Load(func(name string) string {
		switch name {
		case "mode":
			return "enforce"
		case "group":
			return form
		}
		return principalPrefix
	}, "mode", "group", "principal")
}

// Enforced reports whether the server honours Header: its mode setting is enforce.
func (f Front) Enforced() bool { return f.enforce }

// Group is the group address of role. It is empty for a front with no group form.
func (f Front) Group(role string) string {
	if f.prefix == "" && f.suffix == "" {
		return ""
	}
	return f.prefix + role + f.suffix
}

// WorkloadPrincipal reports whether address is one of the server's workload principals: a
// service-account address, in any case, whose name begins with the front's principal prefix. Name
// is the rest of the name, in lower case. A server refuses a Google-issued credential (an access
// token, an identity token or a signed JWT) whose address is a workload principal. It answers from
// the prefix alone, whatever the front's mode, so a server asks Enforced first; a front with no
// principal prefix names no workload principal.
func (f Front) WorkloadPrincipal(address string) (name string, ok bool) {
	if f.principalPrefix == "" {
		return "", false
	}
	address = strings.ToLower(address)
	if !principalShape.MatchString(address) {
		return "", false
	}
	local, _, _ := strings.Cut(address, "@")
	name, ok = strings.CutPrefix(local, f.principalPrefix)
	if !ok || name == "" {
		return "", false
	}
	return name, true
}

// Roles reads the roles that Header in h gives (RolesFrom).
func (f Front) Roles(h http.Header) (Roles, error) { return f.RolesFrom(h, Header) }

// RolesFrom reads the roles that the roles header named header in h gives, Header or
// SubjectRolesHeader: the roles whose groups it names, each once. The value is a comma-separated
// list of lowercase group addresses with no spaces, each once, in any order, and an empty value
// names no group; an empty entry, an entry with a space or a capital letter, an entry that is no
// address and an entry named twice are ErrMalformed. It reads the header whatever the front's mode,
// so a server asks Enforced first.
func (f Front) RolesFrom(h http.Header, header string) (Roles, error) {
	value, err := one(h, header)
	if err != nil || value == "" {
		return Roles{}, err
	}
	groups := strings.Split(value, ",")
	var roles []string
	for i, group := range groups {
		switch {
		case group == "":
			return Roles{}, malformed(header, "holds an empty entry")
		case !addressShape.MatchString(group):
			return Roles{}, malformed(header, "holds an entry that is no lowercase group address without spaces")
		case slices.Contains(groups[:i], group):
			return Roles{}, malformed(header, "names one group twice")
		}
		if role, ok := f.roleOf(group); ok {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	return Roles{held: roles}, nil
}

// Principal reads the principal that the principal header named header in h gives,
// PrincipalHeader or SubjectPrincipalHeader: exactly one lowercase service-account address. A value
// of any other shape, an empty one included, is ErrMalformed.
func Principal(h http.Header, header string) (string, error) {
	value, err := one(h, header)
	if err != nil {
		return "", err
	}
	if !principalShape.MatchString(value) {
		return "", malformed(header, "is not one lowercase service-account address")
	}
	return value, nil
}

func one(h http.Header, header string) (string, error) {
	switch values := h.Values(header); len(values) {
	case 0:
		return "", missing(header)
	case 1:
		return values[0], nil
	default:
		return "", repeated(header)
	}
}

func (f Front) roleOf(group string) (string, bool) {
	if f.prefix == "" && f.suffix == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(group, f.prefix)
	if !ok {
		return "", false
	}
	role, ok := strings.CutSuffix(rest, f.suffix)
	return role, ok && roleShape.MatchString(role)
}

// Roles are the roles that one request's Header gives its caller.
type Roles struct {
	held []string
}

// Holds reports whether the caller holds role.
func (r Roles) Holds(role string) bool {
	_, found := slices.BinarySearch(r.held, role)
	return found
}

// Named is the roles that begin with prefix, less the prefix, in order: under prefix service-,
// the role service-legion-daemon is legion-daemon. A role that is prefix alone is not named.
func (r Roles) Named(prefix string) []string {
	var named []string
	for _, role := range r.held {
		if rest, ok := strings.CutPrefix(role, prefix); ok && rest != "" {
			named = append(named, rest)
		}
	}
	return named
}

// All is every role the caller holds, in order.
func (r Roles) All() []string { return slices.Clone(r.held) }
