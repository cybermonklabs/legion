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
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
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

const serviceReplies = "_R_.>"

func staticUsersOf(text string) ([]staticUser, error) {
	if natscred.HoldsSeed(text) {
		return nil, errors.New("it holds a private key's seed")
	}
	prepared, err := natslayout.PrepareConf([]byte(text), natslayout.ConfAllowance{Variables: natslayout.HubLinkVariables()})
	if err != nil {
		return nil, err
	}
	parsed, err := conf.ParseWithChecks(string(prepared))
	if err != nil {
		return nil, errors.New("nats-server's configuration parser refuses it")
	}
	var faults []error
	top := blockOf(&faults, "auth.conf", parsed, "accounts", "authorization", "no_auth_user", "ping_interval", "ping_max", "server_tags", "server_metadata", "http", "mappings", "leafnodes")
	linkOf(&faults, top)
	authorization := blockOf(&faults, "authorization", top["authorization"], "users", "auth_callout", "timeout")
	declared := objectOf(&faults, "accounts", top["accounts"])
	accounts := map[string]map[string]any{}
	for _, name := range slices.Sorted(maps.Keys(declared)) {
		textOf(&faults, "accounts."+name, name, "account name in the form that the render writes", accountForm.MatchString)
		accounts[name] = blockOf(&faults, "accounts."+name, declared[name], "jetstream", "users", "exports", "imports")
	}
	paths := importPathsOf(&faults, accounts)
	lines := strings.Split(string(prepared), "\n")
	var users []staticUser
	collect := func(where, account string, block map[string]any) {
		for i, entry := range listOf(&faults, where+".users", block["users"]) {
			at := fmt.Sprintf("%s.users[%d]", where, i)
			fields := blockOf(&faults, at, entry, "nkey", "permissions", "allowed_connection_types")
			permissions := blockOf(&faults, at+".permissions", fields["permissions"], "publish", "subscribe")
			publish := blockOf(&faults, at+".permissions.publish", permissions["publish"], "allow", "deny")
			blockOf(&faults, at+".permissions.subscribe", permissions["subscribe"], "allow", "deny")
			nkey := textOf(&faults, at+".nkey", fields["nkey"], "public user key", nkeys.IsValidPublicUserKey)
			user := staticUser{
				name:  nameAbove(lines, fields["nkey"], nkey),
				nkey:  nkey,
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

func linkOf(faults *[]error, top map[string]any) {
	for from, to := range objectOf(faults, "mappings", top["mappings"]) {
		if from != natslayout.OldHubAPI+".>" || plain(to) != any("$JS.API.>") {
			*faults = append(*faults, errors.New("mappings holds another row than the one of the link to other servers"))
			break
		}
	}
	leafnodes := blockOf(faults, "leafnodes", top["leafnodes"], "port", "authorization", "remotes")
	if authorization := blockOf(faults, "leafnodes.authorization", leafnodes["authorization"], "nkey", "account"); leafnodes["port"] != nil || authorization != nil {
		textOf(faults, "leafnodes.authorization.account", authorization["account"], "account of the link to other servers", func(account string) bool { return account == natslayout.HubLinkAccount })
	}
	for i, remote := range listOf(faults, "leafnodes.remotes", leafnodes["remotes"]) {
		blockOf(faults, fmt.Sprintf("leafnodes.remotes[%d]", i), remote, "url", "nkey")
	}
}

func nameAbove(lines []string, token any, nkey string) string {
	placed, ok := token.(interface{ Line() int })
	if !ok || placed.Line() < 2 {
		return ""
	}
	comment, isComment := strings.CutPrefix(strings.TrimSpace(lines[placed.Line()-2]), "#")
	words := strings.Fields(comment)
	var user map[string]any
	if !isComment || len(words) != 1 || json.Unmarshal([]byte(lines[placed.Line()-1]), &user) != nil || user["nkey"] != any(nkey) {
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
			kind, known := "service", []string{"service", "to", "share"}
			if fields, _ := plain(entry).(map[string]any); fields["stream"] != nil {
				kind, known = "stream", []string{"stream", "to", "prefix"}
			}
			fields := blockOf(faults, at, entry, known...)
			source := blockOf(faults, at+"."+kind, fields[kind], "account", "subject")
			exporter := textOf(faults, at+"."+kind+".account", source["account"], "account that auth.conf declares", func(account string) bool {
				_, declared := accounts[account]
				return declared
			})
			subject := importSubjectOf(faults, at+"."+kind+".subject", source["subject"])
			onto := subject
			if fields["to"] != nil {
				onto = importSubjectOf(faults, at+".to", fields["to"])
			}
			if kind == "service" {
				paths = append(paths,
					importPath{from: name, on: onto, into: exporter, onto: subject},
					importPath{from: exporter, on: serviceReplies, into: name, onto: ">"})
				continue
			}
			if fields["prefix"] != nil {
				onto = importSubjectOf(faults, at+".prefix", fields["prefix"]) + "." + subject
			}
			paths = append(paths, importPath{from: exporter, on: subject, into: name, onto: onto})
		}
	}
	return paths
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

func textOf(faults *[]error, where string, raw any, form string, valid func(string) bool) string {
	text, _ := plain(raw).(string)
	if !valid(text) {
		*faults = append(*faults, fmt.Errorf("%s is no %s", where, form))
	}
	return text
}

var (
	accountForm = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	subjectForm = regexp.MustCompile(`^((\*|[^\p{Cc}\pZ.*>]+)\.)*(\*|>|[^\p{Cc}\pZ.*>]+)$`)
	placeholder = regexp.MustCompile(`(^|\.)\$[0-9+-]|\{\{`)
)

const renderedSubject = "subject in the form that the render writes"

func importSubjectOf(faults *[]error, where string, raw any) string {
	return textOf(faults, where, raw, renderedSubject, func(subject string) bool {
		return subjectForm.MatchString(subject) && !placeholder.MatchString(subject)
	})
}

func subjectsOf(faults *[]error, where string, raw any) []string {
	var subjects []string
	for i, subject := range listOf(faults, where, raw) {
		subjects = append(subjects, textOf(faults, fmt.Sprintf("%s[%d]", where, i), subject, renderedSubject, subjectForm.MatchString))
	}
	return subjects
}

func plain(value any) any {
	if token, ok := value.(interface{ Value() any }); ok {
		return token.Value()
	}
	return value
}
