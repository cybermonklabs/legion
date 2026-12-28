package staticcensus

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natsgrant"
)

type staticUser struct {
	name, nkey string
	publishRules
	carried []string
}

func (u staticUser) identity() string {
	if u.name == "" {
		return "nkey:" + u.nkey
	}
	return "static:" + u.name
}

func (u staticUser) String() string {
	if u.name == "" {
		return "the static user of nkey " + u.nkey + ", whose name auth.conf does not give"
	}
	return "the static user " + u.name
}

func (u staticUser) publishesOn(subject string) bool {
	return Reaches(u.allow, u.deny, subject) ||
		slices.ContainsFunc(u.carried, func(carried string) bool { return natsgrant.SubjectsOverlap(carried, subject) })
}

var userLine = regexp.MustCompile(`^\s*\{[^{}]*"nkey":\s*"([A-Z0-9]+)"`)

const globalAccount = "$G"

func staticUsersOf(text string) ([]staticUser, error) {
	parsed, err := conf.Parse(text)
	if err != nil {
		return nil, err
	}
	names := nkeyNamesOf(text)
	var faults []error
	accounts, _ := read[any](&faults, "auth.conf", parsed, "accounts").(map[string]any)
	paths := importPathsOf(&faults, accounts)
	var users []staticUser
	collect := func(where, account string, block map[string]any) {
		var defaults publishRules
		if permissions := read[map[string]any](&faults, where, block, "default_permissions", "default_permission", "permissions"); permissions != nil {
			defaults = publishRulesOf(&faults, where+" default permissions", permissions)
		}
		for i, entry := range read[[]any](&faults, where, block, "users") {
			at := fmt.Sprintf("%s users[%d]", where, i)
			fields, ok := entry.(map[string]any)
			if !ok {
				faults = append(faults, fmt.Errorf("%s is no object", at))
				continue
			}
			user := staticUser{publishRules: defaults}
			user.nkey = read[string](&faults, at, fields, "nkey")
			user.name = cmp.Or(read[string](&faults, at, fields, "user", "username"), names[user.nkey])
			if permissions := read[map[string]any](&faults, at, fields, "permissions", "permission", "authorization"); permissions != nil {
				user.publishRules = publishRulesOf(&faults, at+" permissions", permissions)
			}
			user.carried = carriedOf(user, account, paths)
			users = append(users, user)
		}
	}
	authorization := read[map[string]any](&faults, "auth.conf", parsed, "authorization")
	for _, key := range slices.Sorted(maps.Keys(authorization)) {
		if slices.Contains([]string{"user", "username", "pass", "password", "token"}, strings.ToLower(key)) {
			faults = append(faults, fmt.Errorf("authorization %s is a credential outside users, whose user the census does not judge", key))
		}
	}
	collect("authorization", globalAccount, authorization)
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		if block, ok := accounts[name].(map[string]any); ok {
			collect("accounts."+name, name, block)
		}
	}
	if len(faults) == 0 && len(users) == 0 {
		faults = append(faults, errors.New("auth.conf declares no user, in its authorization block or in any account"))
	}
	if len(faults) > 0 {
		return nil, errors.Join(faults...)
	}
	return users, nil
}

func nkeyNamesOf(text string) map[string]string {
	names := map[string]string{}
	lines := strings.Split(text, "\n")
	for i := 1; i < len(lines); i++ {
		comment, isComment := strings.CutPrefix(strings.TrimSpace(lines[i-1]), "#")
		match := userLine.FindStringSubmatch(lines[i])
		if fields := strings.Fields(comment); isComment && match != nil && len(fields) == 1 && strings.Count(lines[i], "nkey") == 1 {
			names[match[1]] = fields[0]
		}
	}
	return names
}

type importPath struct{ from, on, into, onto string }

func importPathsOf(faults *[]error, accounts map[string]any) []importPath {
	var paths []importPath
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		block, _ := accounts[name].(map[string]any)
		for i, entry := range read[[]any](faults, "accounts."+name, block, "imports") {
			at := fmt.Sprintf("accounts.%s imports[%d]", name, i)
			fields, _ := entry.(map[string]any)
			service := read[map[string]any](faults, at, fields, "service")
			stream := read[map[string]any](faults, at, fields, "stream")
			source, isStream := service, stream != nil
			if isStream {
				source = stream
			}
			exporter := read[string](faults, at, source, "account")
			subject := read[string](faults, at, source, "subject")
			if isStream == (service != nil) || exporter == "" || subject == "" {
				*faults = append(*faults, fmt.Errorf("%s is no import of one service or one stream that names its account and subject", at))
				continue
			}
			to := read[string](faults, at, fields, "to")
			if isStream {
				onto := cmp.Or(to, subject)
				if prefix := read[string](faults, at, fields, "prefix"); prefix != "" {
					onto = strings.TrimSuffix(prefix, ".") + "." + subject
				}
				paths = append(paths, importPath{from: exporter, on: widened(subject), into: name, onto: widened(onto)})
				continue
			}
			for _, onto := range mappedFrom(faults, "accounts."+exporter, accounts[exporter], subject) {
				paths = append(paths, importPath{from: name, on: widened(cmp.Or(to, subject)), into: exporter, onto: widened(onto)})
			}
		}
	}
	return paths
}

func mappedFrom(faults *[]error, where string, account any, subject string) []string {
	block, _ := account.(map[string]any)
	mappings := read[map[string]any](faults, where, block, "mappings", "maps")
	landings := []string{subject}
	for _, source := range slices.Sorted(maps.Keys(mappings)) {
		if natsgrant.SubjectsOverlap(widened(source), widened(subject)) {
			landings = append(landings, destinationsOf(faults, where+" mappings "+source, mappings[source])...)
		}
	}
	return landings
}

func destinationsOf(faults *[]error, where string, raw any) []string {
	switch value := raw.(type) {
	case string:
		return []string{value}
	case map[string]any:
		if destination := read[string](faults, where, value, "dest", "destination"); destination != "" {
			return []string{destination}
		}
	case []any:
		var destinations []string
		for _, each := range value {
			destinations = append(destinations, destinationsOf(faults, where, each)...)
		}
		return destinations
	}
	*faults = append(*faults, fmt.Errorf("%s names no destination", where))
	return nil
}

var placeholder = regexp.MustCompile(`^\$\d+$|\{\{`)

func widened(subject string) string {
	tokens := strings.Split(subject, ".")
	for i, token := range tokens {
		if placeholder.MatchString(token) {
			return strings.Join(append(tokens[:i:i], ">"), ".")
		}
	}
	return subject
}

func carriedOf(user staticUser, account string, paths []importPath) []string {
	type landing struct{ account, subject string }
	var queue []landing
	for _, path := range paths {
		if path.from == account && Reaches(user.allow, user.deny, path.on) {
			queue = append(queue, landing{path.into, path.onto})
		}
	}
	if len(queue) == 0 {
		return nil
	}
	seen := map[landing]bool{}
	var carried []string
	for len(queue) > 0 {
		next := queue[0]
		queue = queue[1:]
		if seen[next] {
			continue
		}
		seen[next] = true
		carried = append(carried, next.subject)
		for _, path := range paths {
			if path.from == next.account && natsgrant.SubjectsOverlap(path.on, next.subject) {
				queue = append(queue, landing{path.into, path.onto})
			}
		}
	}
	return carried
}

type publishRules struct{ allow, deny []string }

func publishRulesOf(faults *[]error, where string, permissions map[string]any) publishRules {
	publish := read[any](faults, where, permissions, "publish", "pub", "import")
	if rules, ok := publish.(map[string]any); ok {
		return publishRules{
			allow: subjectsOf(faults, where+" publish allow", read[any](faults, where+" publish", rules, "allow")),
			deny:  subjectsOf(faults, where+" publish deny", read[any](faults, where+" publish", rules, "deny")),
		}
	}
	return publishRules{allow: subjectsOf(faults, where+" publish", publish)}
}

func subjectsOf(faults *[]error, where string, raw any) []string {
	switch value := raw.(type) {
	case nil:
		return nil
	case string:
		return []string{value}
	case []any:
		subjects := make([]string, 0, len(value))
		for _, each := range value {
			if subject, ok := each.(string); ok {
				subjects = append(subjects, subject)
				continue
			}
			*faults = append(*faults, fmt.Errorf("%s holds an entry that is no subject", where))
		}
		return subjects
	}
	*faults = append(*faults, fmt.Errorf("%s is no subject or list of subjects", where))
	return nil
}

func read[T any](faults *[]error, where string, block map[string]any, names ...string) T {
	var value T
	var held []string
	for _, key := range slices.Sorted(maps.Keys(block)) {
		if !slices.Contains(names, strings.ToLower(key)) {
			continue
		}
		held = append(held, key)
		var ok bool
		if value, ok = block[key].(T); !ok {
			form := "string"
			switch any(value).(type) {
			case []any:
				form = "list"
			case map[string]any:
				form = "object"
			}
			*faults = append(*faults, fmt.Errorf("%s %s is no %s", where, key, form))
		}
	}
	if len(held) > 1 {
		*faults = append(*faults, fmt.Errorf("%s sets one field twice, as %s", where, strings.Join(held, " and ")))
	}
	return value
}
