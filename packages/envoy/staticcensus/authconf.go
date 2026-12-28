package staticcensus

import (
	"encoding/json"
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
	name, nkey           string
	allow, deny, carried []string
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

const globalAccount = "$G"

func staticUsersOf(text string) ([]staticUser, error) {
	parsed, err := conf.ParseWithChecks(text)
	if err != nil {
		return nil, errors.New("nats-server's configuration parser refuses it")
	}
	var faults []error
	top := blockOf(&faults, "auth.conf", parsed, "accounts", "authorization", "no_auth_user", "ping_interval", "ping_max", "server_tags", "http")
	authorization := blockOf(&faults, "authorization", top["authorization"], "users", "auth_callout", "timeout")
	declared := objectOf(&faults, "accounts", top["accounts"])
	accounts := map[string]map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		accounts[name] = blockOf(&faults, "accounts."+name, declared[name], "jetstream", "users", "exports", "imports")
	}
	paths := importPathsOf(&faults, accounts)
	lines := strings.Split(text, "\n")
	var users []staticUser
	collect := func(where, account string, block map[string]any) {
		for i, entry := range listOf(&faults, where+".users", block["users"]) {
			at := fmt.Sprintf("%s.users[%d]", where, i)
			fields := blockOf(&faults, at, entry, "nkey", "permissions", "allowed_connection_types")
			permissions := blockOf(&faults, at+".permissions", fields["permissions"], "publish", "subscribe")
			publish := blockOf(&faults, at+".permissions.publish", permissions["publish"], "allow", "deny")
			user := staticUser{
				name:  nameAbove(lines, fields["nkey"]),
				nkey:  textOf(&faults, at+".nkey", fields["nkey"]),
				allow: subjectsOf(&faults, at+".permissions.publish.allow", publish["allow"]),
				deny:  subjectsOf(&faults, at+".permissions.publish.deny", publish["deny"]),
			}
			user.carried = carriedOf(user, account, paths)
			users = append(users, user)
		}
	}
	collect("authorization", globalAccount, authorization)
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		collect("accounts."+name, name, accounts[name])
	}
	if len(faults) == 0 && len(users) == 0 {
		faults = append(faults, errors.New("auth.conf declares no user, in its authorization block or in any account"))
	}
	if len(faults) > 0 {
		return nil, errors.Join(faults...)
	}
	return users, nil
}

func nameAbove(lines []string, nkey any) string {
	token, ok := nkey.(interface {
		Line() int
		SourceFile() string
	})
	if !ok || token.SourceFile() != "" || token.Line() < 2 || token.Line() > len(lines) {
		return ""
	}
	comment, isComment := strings.CutPrefix(strings.TrimSpace(lines[token.Line()-2]), "#")
	words := strings.Fields(comment)
	var user map[string]any
	if !isComment || len(words) != 1 || json.Unmarshal([]byte(lines[token.Line()-1]), &user) != nil {
		return ""
	}
	return words[0]
}

type importPath struct{ from, on, into, onto string }

func importPathsOf(faults *[]error, accounts map[string]map[string]any) []importPath {
	var paths []importPath
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		where := "accounts." + name + ".imports"
		for i, entry := range listOf(faults, where, accounts[name]["imports"]) {
			at := fmt.Sprintf("%s[%d]", where, i)
			fields := blockOf(faults, at, entry, "service", "stream", "to", "prefix")
			kind := "service"
			if fields["stream"] != nil {
				kind = "stream"
			}
			source := blockOf(faults, at+"."+kind, fields[kind], "account", "subject")
			exporter := textOf(faults, at+"."+kind+".account", source["account"])
			subject := textOf(faults, at+"."+kind+".subject", source["subject"])
			if kind == "stream" && fields["service"] != nil {
				*faults = append(*faults, fmt.Errorf("%s imports both a service and a stream", at))
			}
			onto := subject
			if fields["to"] != nil {
				onto = textOf(faults, at+".to", fields["to"])
			}
			if kind == "service" {
				paths = append(paths, importPath{from: name, on: widened(onto), into: exporter, onto: widened(subject)})
				continue
			}
			if fields["prefix"] != nil {
				onto = strings.TrimSuffix(textOf(faults, at+".prefix", fields["prefix"]), ".") + "." + subject
			}
			paths = append(paths, importPath{from: exporter, on: widened(subject), into: name, onto: widened(onto)})
		}
	}
	return paths
}

var placeholder = regexp.MustCompile(`^\$[+-]?\d+$|\{\{`)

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

func blockOf(faults *[]error, where string, raw any, known ...string) map[string]any {
	block := objectOf(faults, where, raw)
	for _, key := range slices.Sorted(maps.Keys(block)) {
		if !slices.Contains(known, key) {
			*faults = append(*faults, fmt.Errorf("%s holds the key %s, which the census does not know", where, key))
		}
	}
	return block
}

func objectOf(faults *[]error, where string, raw any) map[string]any {
	object, ok := plain(raw).(map[string]any)
	if raw != nil && !ok {
		*faults = append(*faults, fmt.Errorf("%s is no object", where))
	}
	return object
}

func listOf(faults *[]error, where string, raw any) []any {
	list, ok := plain(raw).([]any)
	if raw != nil && !ok {
		*faults = append(*faults, fmt.Errorf("%s is no list", where))
	}
	return list
}

func textOf(faults *[]error, where string, raw any) string {
	text, _ := plain(raw).(string)
	if text == "" {
		*faults = append(*faults, fmt.Errorf("%s is no text", where))
	}
	return text
}

func subjectsOf(faults *[]error, where string, raw any) []string {
	var subjects []string
	for i, subject := range listOf(faults, where, raw) {
		subjects = append(subjects, textOf(faults, fmt.Sprintf("%s[%d]", where, i), subject))
	}
	return subjects
}

func plain(value any) any {
	if token, ok := value.(interface{ Value() any }); ok {
		return token.Value()
	}
	return value
}
