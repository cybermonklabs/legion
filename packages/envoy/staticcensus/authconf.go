package staticcensus

import (
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/topology"
)

type staticUser struct {
	name, nkey  string
	allow, deny []string
	carried     []string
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
		slices.ContainsFunc(u.carried, func(carried string) bool { return topology.SubjectsOverlap(carried, subject) })
}

var userLine = regexp.MustCompile(`^\s*\{.*"nkey":\s*"([A-Z0-9]+)"`)

const globalAccount = "$G"

// nats-server keeps no name for an nkey user, so a user's name is the comment line the render
// writes above its entry.
func staticUsersOf(text string) ([]staticUser, error) {
	parsed, err := conf.Parse(text)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	lines := strings.Split(text, "\n")
	for i := 1; i < len(lines); i++ {
		comment, isComment := strings.CutPrefix(strings.TrimSpace(lines[i-1]), "#")
		match := userLine.FindStringSubmatch(lines[i])
		if fields := strings.Fields(comment); isComment && match != nil && len(fields) == 1 {
			names[match[1]] = fields[0]
		}
	}
	accounts, _ := field(parsed, "accounts").(map[string]any)
	paths, err := importPathsOf(accounts)
	if err != nil {
		return nil, err
	}
	var users []staticUser
	collect := func(block map[string]any, account, where string) error {
		defaults, err := permissionsOf(field(block, "default_permissions"))
		if err != nil {
			return fmt.Errorf("%s default_permissions: %w", where, err)
		}
		entries, _ := field(block, "users").([]any)
		for i, entry := range entries {
			fields, ok := entry.(map[string]any)
			if !ok {
				return fmt.Errorf("%s users[%d] is no object", where, i)
			}
			user := staticUser{allow: defaults.allow, deny: defaults.deny}
			user.nkey, _ = field(fields, "nkey").(string)
			user.name, _ = field(fields, "user").(string)
			if user.name == "" {
				user.name = names[user.nkey]
			}
			if raw := field(fields, "permissions"); raw != nil {
				own, err := permissionsOf(raw)
				if err != nil {
					return fmt.Errorf("%s users[%d] permissions: %w", where, i, err)
				}
				user.allow, user.deny = own.allow, own.deny
			}
			user.carried = carriedOf(user, account, paths)
			users = append(users, user)
		}
		return nil
	}
	if block, ok := field(parsed, "authorization").(map[string]any); ok {
		if err := collect(block, globalAccount, "authorization"); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		if block, ok := accounts[name].(map[string]any); ok {
			if err := collect(block, name, "accounts."+name); err != nil {
				return nil, err
			}
		}
	}
	return users, nil
}

// strings.ToLower, by which nats-server reads the key include, gives i for U+0130 too.
var includeWord = regexp.MustCompile(`(?i)[i\x{130}]nclude`)

// nats-server's parser has no option that turns off an include or a variable, so the parser itself
// tells each from the same text in a string, a comment or a key. An include of an array is refused
// before a file is opened, with another error than a key of the same length, and a variable with a
// random name resolves to nothing. $2a$ starts a bcrypt hash, which the parser takes as it stands.
func selfContained(text string) error {
	probe := strings.NewReplacer("$2a$", "$2a$", "$", "$"+rand.Text()).Replace(text)
	for _, at := range includeWord.FindAllStringIndex(probe, -1) {
		if next, _ := utf8.DecodeRuneInString(probe[at[1]:]); !unicode.IsSpace(next) {
			continue
		}
		_, directive := conf.Parse(probe[:at[0]] + "include [")
		_, key := conf.Parse(probe[:at[0]] + "includX [")
		if fmt.Sprint(directive) != fmt.Sprint(key) {
			return errors.New("the configuration includes another file or refers to a variable")
		}
	}
	if _, err := conf.Parse(probe); err != nil {
		return errors.New("the configuration is malformed or refers to a variable")
	}
	return nil
}

type importPath struct{ from, on, into, onto string }

func importPathsOf(accounts map[string]any) ([]importPath, error) {
	var paths []importPath
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		block, _ := accounts[name].(map[string]any)
		entries, _ := field(block, "imports").([]any)
		for i, entry := range entries {
			fields, _ := entry.(map[string]any)
			service, isService := field(fields, "service").(map[string]any)
			stream, isStream := field(fields, "stream").(map[string]any)
			source := service
			if isStream {
				source = stream
			}
			exporter, _ := field(source, "account").(string)
			subject, _ := field(source, "subject").(string)
			if isService == isStream || exporter == "" || subject == "" {
				return nil, fmt.Errorf("accounts.%s imports[%d] is no import of one service or one stream that names its account and subject", name, i)
			}
			to, _ := field(fields, "to").(string)
			if isStream {
				onto := cmp.Or(to, subject)
				if prefix, _ := field(fields, "prefix").(string); prefix != "" {
					onto = strings.TrimSuffix(prefix, ".") + "." + subject
				}
				paths = append(paths, importPath{from: exporter, on: widened(subject), into: name, onto: widened(onto)})
				continue
			}
			landings, err := mappedFrom(accounts[exporter], subject)
			if err != nil {
				return nil, fmt.Errorf("accounts.%s mappings %w", exporter, err)
			}
			for _, onto := range landings {
				paths = append(paths, importPath{from: name, on: widened(cmp.Or(to, subject)), into: exporter, onto: widened(onto)})
			}
		}
	}
	return paths, nil
}

func mappedFrom(account any, subject string) ([]string, error) {
	block, _ := account.(map[string]any)
	mappings, _ := field(block, "mappings", "maps").(map[string]any)
	landings := []string{subject}
	for _, source := range slices.Sorted(maps.Keys(mappings)) {
		if !topology.SubjectsOverlap(source, subject) {
			continue
		}
		destinations, err := destinationsOf(mappings[source])
		if err != nil {
			return nil, fmt.Errorf("%s %w", source, err)
		}
		landings = append(landings, destinations...)
	}
	return landings, nil
}

func destinationsOf(raw any) ([]string, error) {
	switch value := raw.(type) {
	case string:
		return []string{value}, nil
	case map[string]any:
		if destination, ok := field(value, "dest", "destination").(string); ok {
			return []string{destination}, nil
		}
	case []any:
		var destinations []string
		for _, each := range value {
			more, err := destinationsOf(each)
			if err != nil {
				return nil, err
			}
			destinations = append(destinations, more...)
		}
		return destinations, nil
	}
	return nil, fmt.Errorf("maps to %v, which is no destination", raw)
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
			if path.from == next.account && topology.SubjectsOverlap(path.on, next.subject) {
				queue = append(queue, landing{path.into, path.onto})
			}
		}
	}
	return carried
}

type publishRules struct{ allow, deny []string }

func permissionsOf(raw any) (publishRules, error) {
	if raw == nil {
		return publishRules{}, nil
	}
	block, ok := raw.(map[string]any)
	if !ok {
		return publishRules{}, errors.New("is no object")
	}
	publish := field(block, "publish", "pub", "import")
	if publish == nil {
		return publishRules{}, nil
	}
	if rules, ok := publish.(map[string]any); ok {
		allow, err := subjectsOf(field(rules, "allow"))
		if err != nil {
			return publishRules{}, fmt.Errorf("publish allow %w", err)
		}
		deny, err := subjectsOf(field(rules, "deny"))
		if err != nil {
			return publishRules{}, fmt.Errorf("publish deny %w", err)
		}
		return publishRules{allow: allow, deny: deny}, nil
	}
	allow, err := subjectsOf(publish)
	if err != nil {
		return publishRules{}, fmt.Errorf("publish %w", err)
	}
	return publishRules{allow: allow}, nil
}

func subjectsOf(raw any) ([]string, error) {
	switch value := raw.(type) {
	case nil:
		return nil, nil
	case string:
		return []string{value}, nil
	case []any:
		subjects := make([]string, 0, len(value))
		for _, each := range value {
			subject, ok := each.(string)
			if !ok {
				return nil, fmt.Errorf("holds %v, which is no subject", each)
			}
			subjects = append(subjects, subject)
		}
		return subjects, nil
	}
	return nil, fmt.Errorf("is %v, which is no subject or list of subjects", raw)
}

func field(block map[string]any, names ...string) any {
	for key, value := range block {
		if slices.Contains(names, strings.ToLower(key)) {
			return value
		}
	}
	return nil
}
