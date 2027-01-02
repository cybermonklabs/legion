package staticcensus_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/staticcensus"
)

const (
	userA = "UCXQNI7DFELRJZHTK3AZZGYVZUMVD3DOMZRKU556A5KH6KETQM2B3P76"
	userB = "UAW7AQJF6AAVV62HZ2CTV34HOIEU76KJRQKMWG46CKLTYKJH3IH2M7NX"
	userC = "UCT7NX5PR44LRG5IZZSJWWKPSHSNAH64K744SSJ56Q5V4UFJTBZWP45E"
	userD = "UAV4FAALGMLOACJAT76XK7NLDHGPBLUEXR5OSBSU4HUBOEWSOD3FGMU5"
	userE = "UDLC6ALKD36R4T67PE7LILGYIRY6DOU7BTYE2EUHWXGHD5QWFB6LRY4B"
)

func authConfOf(users ...string) string {
	return "# envoy hub\nauthorization {\n  users: [\n" + strings.Join(users, "\n") + "\n  ]\n}\n"
}

func namedUser(name, key, allow string) string {
	return "    # " + name + "\n    {\"nkey\": \"" + key + "\", \"permissions\": {\"publish\": {\"allow\": [" + allow + "]}, \"subscribe\": {\"allow\": [\"_INBOX.>\"]}}}"
}

func grantedUser(name, key string, grant natsgrant.Permissions) string {
	var entry strings.Builder
	encoder := json.NewEncoder(&entry)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(map[string]any{"nkey": key, "permissions": map[string]any{
		"publish": map[string][]string{"allow": grant.Publish, "deny": grant.PublishDeny},
	}}); err != nil {
		panic(err)
	}
	return "    # " + name + "\n    " + entry.String()
}

func accountsOf(accounts ...string) string {
	return "accounts {\n" + strings.Join(accounts, "\n") + "\n}\n"
}

func accountOf(name, rules string, users ...string) string {
	return "  " + name + " {\n" + rules + "    users: [\n" + strings.Join(users, "\n") + "\n    ]\n  }"
}

func clientsOf(allow, rules string) string {
	return accountOf("CLIENTS", rules, namedUser("edge-c", userD, allow))
}

func storeOf(rules string) string {
	return accountOf("JETSTREAM", rules, namedUser("store", userE, `"$JS.API.>"`))
}

func serviceImport(account, subject, to string) string {
	return `    imports: [{service: {account: "` + account + `", subject: "` + subject + `"}, to: "` + to + `"}]` + "\n"
}

func exportOf(kind, subject string) string {
	return `    exports: [{` + kind + `: "` + subject + `"}]` + "\n"
}

type censusCase struct {
	name     string
	authConf string
	families []staticcensus.Family
	captured []string
	want     map[string][]string
	refused  []string
}

var v45Captured = []string{
	"$KV.envoy_listener.>",
	"envoy-measure.>",
	"$KV.legion_tasks.>",
	"$KV.envoy_private_projects.>",
	"notifications.ci.>",
	"envoy.intake.deliveries.github.>",
	"envoy.intake.deliveries.slack.>",
	"envoy.intake.deliveries.fence",
	"$O.envoy_intake_bodies.C.>",
	"$O.envoy_intake_bodies.M.>",
	"envoy.ci.copies.>",
	"envoy.ci.receipts.>",
}

func censusTable(alsoWriters ...string) []staticcensus.Family {
	return []staticcensus.Family{
		{Capture: "notifications.envoy.hold.barrier", Writers: append([]string{"Operator(held)", "static:holder"}, alsoWriters...)},
		{Capture: "notifications.envoy.control.>", Writers: append([]string{"kind:fanout"}, alsoWriters...)},
	}
}

func stackUsers(more ...string) string {
	return authConfOf(append([]string{namedUser("holder", userA, `"notifications.envoy.hold.barrier"`), namedUser("edge-a", userB, `"notifications.agent.>"`)}, more...)...)
}

func refusedOf(capture string, users ...string) []string {
	refused := make([]string, len(users))
	for i, user := range users {
		refused[i] = user + ", no writer of " + capture + ", can publish on it"
	}
	return refused
}

// The census of one stack's rendered static users judges each row of the family table whose capture
// overlaps a subject the stack captures, a wider capture included, and no other row: a user that
// allows notifications.> is judged on no row of the captures of legion-envoy-v45.0.0, which hold no
// protected family, and on the mailbox row where notifications.envoy.mailbox.> or
// notifications.envoy.> is captured. For each judged row it lists each static user that can publish
// on it: whose publish allow minus its denies, taken together, reaches the capture, or reaches the
// local subject of a service import of its account whose subject reaches it, or the subject of a
// stream import another account takes from its account onto it, or is a reply (_R_) to a service
// import another account takes from its account, or a chain of those. It refuses each one the row
// does not name a writer, and a user auth.conf names no one whatever the row names, and still
// returns the census; a user each row names, a deny that covers the captures, denies that cover a
// capture or an import's local subject only together, a user whose only rights on a capturing
// stream are its configuration calls ($JS.API.STREAM.CREATE, UPDATE and INFO of the stream), which
// publish under no capture, and an import whose local subject the user cannot publish on pass. A
// user has the name of the comment above it only where its whole line is its own object. An empty
// table, no captured subject, and an auth.conf that holds a seed, no user, a key the census does
// not know, or a text or a value of another form than the hub's render writes are refused, with no
// value quoted. Each case's break is the rule it names dropped from the census.
func TestTheStaticUserCensusRefusesEachPublisherTheTableDoesNotName(t *testing.T) {
	t.Parallel()
	edgeB := namedUser("edge-b", userC, `">"`)
	unnamed := "    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"]}}}"
	const hold, control, mailbox = "notifications.envoy.hold.barrier", "notifications.envoy.control.>", "notifications.envoy.mailbox.>"
	bothRows := []string{hold, control}
	onHold := func(key string) string {
		return `{"nkey": "` + key + `", "permissions": {"publish": {"allow": ["` + hold + `"]}}}`
	}
	listener := namedUser("listener", userC, `"notifications.>"`)
	mailboxTable := append(censusTable(), staticcensus.Family{Capture: mailbox, Writers: []string{"kind:fanout", "Operator(held)"}})
	for _, c := range []censusCase{
		{name: "a passing stack", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.run", "harmless.run")), storeOf(exportOf("service", "jobs.run"))),
			want:     map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a permission of tokens that nats-server reads as a placeholder in an import alone", families: censusTable(),
			authConf: stackUsers(namedUser("edge-b", userC, `"safe.$1x", "safe.$", "jobs.{a}.run", "safe.{{wildcard(1)}}", "`+hold+`"`)),
			want:     map[string][]string{hold: {"static:holder", "static:edge-b"}, control: nil}, refused: refusedOf(hold, "the static user edge-b")},
		{name: "a rendered user the inventory does not name", families: censusTable(), authConf: stackUsers(edgeB),
			want:    map[string][]string{hold: {"static:holder", "static:edge-b"}, control: {"static:edge-b"}},
			refused: append(refusedOf(hold, "the static user edge-b"), refusedOf(control, "the static user edge-b")...)},
		{name: "that user once each row names it a writer", families: censusTable("static:edge-b"), authConf: stackUsers(edgeB),
			want: map[string][]string{hold: {"static:holder", "static:edge-b"}, control: {"static:edge-b"}}},
		{name: "a user auth.conf names no one, whatever the rows name", families: censusTable("nkey:"+userC, "static:", ""), authConf: stackUsers(unnamed),
			want: map[string][]string{hold: {"static:holder", "nkey:" + userC}, control: {"nkey:" + userC}},
			refused: append(refusedOf(hold, "the static user of nkey "+userC+", whose name auth.conf does not give"),
				refusedOf(control, "the static user of nkey "+userC+", whose name auth.conf does not give")...)},
		{name: "a deny that covers the captures, beside one that holds a percent sign", families: censusTable(),
			authConf: stackUsers("    # edge-b\n    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"], \"deny\": [\"$JS.ACK._.*.EXAMPLE.example%2.>\", \"notifications.envoy.>\"]}}}"),
			want:     map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "two denies that cover a capture only together", families: censusTable(),
			authConf: stackUsers(grantedUser("edge-b", userC, natsgrant.Permissions{Publish: []string{"notifications.envoy.control.>"},
				PublishDeny: []string{"notifications.envoy.control.*", "notifications.envoy.control.*.>"}})),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "two denies that leave a subject of a capture", families: censusTable(),
			authConf: stackUsers(grantedUser("edge-b", userC, natsgrant.Permissions{Publish: []string{"notifications.envoy.control.>"},
				PublishDeny: []string{"notifications.envoy.control.*", "notifications.envoy.control.pass.>"}})),
			want:    map[string][]string{hold: {"static:holder"}, control: {"static:edge-b"}},
			refused: refusedOf(control, "the static user edge-b")},
		{name: "stream configuration calls of the capturing stream, CREATE, UPDATE and INFO, are no publish under its capture", families: censusTable(),
			authConf: stackUsers(namedUser("stream-maker", userC,
				`"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"`)),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a service import that carries a publish onto a capture", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "notifications.envoy.control.jobs", "harmless.jobs")),
				storeOf(exportOf("service", "notifications.envoy.control.jobs"))),
			want:    map[string][]string{hold: {"static:holder"}, control: {"static:edge-c"}},
			refused: refusedOf(control, "the static user edge-c")},
		{name: "a service import whose local subject the user cannot publish on", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"other.>"`, serviceImport("JETSTREAM", "notifications.envoy.control.jobs", "harmless.jobs")),
				storeOf(exportOf("service", "notifications.envoy.control.jobs"))),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a service import whose local subject two denies cover only together", families: censusTable(),
			authConf: stackUsers() + accountsOf(
				accountOf("CLIENTS", serviceImport("JETSTREAM", "notifications.envoy.control.>", "harmless.>"),
					grantedUser("edge-c", userD, natsgrant.Permissions{Publish: []string{"harmless.>"}, PublishDeny: []string{"harmless.*", "harmless.*.>"}})),
				storeOf(exportOf("service", "notifications.envoy.control.>"))),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a stream import another account takes from the user's account", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"events.>"`, exportOf("stream", "events.>")),
				storeOf(`    imports: [{stream: {account: "CLIENTS", subject: "events.>"}, prefix: "notifications.envoy.control"}]`+"\n")),
			want:    map[string][]string{hold: {"static:holder"}, control: {"static:edge-c"}},
			refused: refusedOf(control, "the static user edge-c")},
		{name: "a chain of service imports", families: censusTable(),
			authConf: stackUsers() + accountsOf(
				clientsOf(`"harmless.>"`, serviceImport("RELAY", "relay.in", "harmless.relay")),
				storeOf(exportOf("service", hold)),
				accountOf("RELAY", exportOf("service", "relay.in")+serviceImport("JETSTREAM", hold, "relay.in"))),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: nil},
			refused: refusedOf(hold, "the static user edge-c")},
		{name: "the reply to a service import, which reaches any subject of the importing account", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.run", "harmless.run")),
				accountOf("JETSTREAM", exportOf("service", "jobs.run"), namedUser("store", userE, `"_R_.>"`))),
			want:    map[string][]string{hold: {"static:holder", "static:store"}, control: {"static:store"}},
			refused: append(refusedOf(hold, "the static user store"), refusedOf(control, "the static user store")...)},
		{name: "a user whose line holds the text nkey twice", families: censusTable(),
			authConf: authConfOf("# holder\n" + `{"nkey": "` + userA + `", "permissions": {"publish": {"allow": ["` + hold + `"]}, "subscribe": {"allow": ["events.monkey"]}}}`),
			want:     map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a comment of one word above a line of two users, which names neither", families: censusTable(),
			authConf: authConfOf("# holder\n" + onHold(userA) + ", " + onHold(userB)),
			want:     map[string][]string{hold: {"nkey:" + userA, "nkey:" + userB}, control: nil},
			refused: refusedOf(hold, "the static user of nkey "+userA+", whose name auth.conf does not give",
				"the static user of nkey "+userB+", whose name auth.conf does not give")},
		{name: "a comment of two words, which names no user", families: censusTable(),
			authConf: authConfOf("# holder barrier\n" + onHold(userA)),
			want:     map[string][]string{hold: {"nkey:" + userA}, control: nil},
			refused:  refusedOf(hold, "the static user of nkey "+userA+", whose name auth.conf does not give")},
		{name: "a line of one word that is no comment, which names no user", families: censusTable(),
			authConf: "authorization {\nusers:[\n" + onHold(userA) + "\n]}\n",
			want:     map[string][]string{hold: {"nkey:" + userA}, control: nil},
			refused:  refusedOf(hold, "the static user of nkey "+userA+", whose name auth.conf does not give")},
		{name: "a comment of one word above a file of one line, which names none of its users", families: censusTable(),
			authConf: "# holder\n" + `{"authorization": {"users": [` + onHold(userA) + ", " + onHold(userB) + "]}}\n",
			want:     map[string][]string{hold: {"nkey:" + userA, "nkey:" + userB}, control: nil},
			refused: refusedOf(hold, "the static user of nkey "+userA+", whose name auth.conf does not give",
				"the static user of nkey "+userB+", whose name auth.conf does not give")},
		{name: "legion-envoy-v45.0.0 captures no protected family, so a user that allows notifications.> is judged on no row",
			families: mailboxTable, authConf: stackUsers(listener), captured: v45Captured, want: map[string][]string{}},
		{name: "a captured notifications.envoy.mailbox.> judges the mailbox row alone",
			families: mailboxTable, authConf: stackUsers(listener), captured: append(slices.Clone(v45Captured), mailbox),
			want: map[string][]string{mailbox: {"static:listener"}}, refused: refusedOf(mailbox, "the static user listener")},
		{name: "a wider captured notifications.envoy.> judges each row under it",
			families: mailboxTable, authConf: stackUsers(listener), captured: append(slices.Clone(v45Captured), "notifications.envoy.>"),
			want:    map[string][]string{hold: {"static:holder", "static:listener"}, control: {"static:listener"}, mailbox: {"static:listener"}},
			refused: slices.Concat(refusedOf(hold, "the static user listener"), refusedOf(control, "the static user listener"), refusedOf(mailbox, "the static user listener"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			captured := c.captured
			if captured == nil {
				captured = bothRows
			}
			census, err := staticcensus.StaticUserCensus(c.authConf, c.families, captured)
			got := map[string][]string{}
			var judged []string
			for _, row := range census {
				judged = append(judged, row.Capture)
				got[row.Capture] = row.Publishers
			}
			var wantJudged []string
			for _, row := range c.families {
				if _, judges := c.want[row.Capture]; judges {
					wantJudged = append(wantJudged, row.Capture)
				}
			}
			var refused []string
			if err != nil {
				refused = strings.Split(err.Error(), "\n")
			}
			sameCensus := maps.EqualFunc(got, c.want, func(a, b []string) bool { return slices.Equal(a, b) })
			if !slices.Equal(judged, wantJudged) || !sameCensus || !slices.Equal(refused, c.refused) {
				t.Fatalf("the census judged %v as %v, refusing %q; want %v in the table's order as %v, refusing %q", judged, got, refused, wantJudged, c.want, c.refused)
			}
		})
	}
	const read, form = "read the static users of auth.conf: ", " is no subject in the form that the render writes"
	pair, err := nkeys.CreateUser()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := pair.Seed()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, authConf string
		families       []staticcensus.Family
		captured       []string
		refusal        string
	}{
		{name: "an empty family table", authConf: stackUsers(edgeB), captured: bothRows,
			refusal: "the family table is empty, so the census judges no capture's writers"},
		{name: "no captured subject", authConf: stackUsers(listener), families: mailboxTable, captured: []string{},
			refusal: "no subject is captured, so the census judges no capture's writers"},
		{name: "a seed as the comment above a user", families: censusTable(), captured: bothRows, authConf: authConfOf(namedUser(string(seed), userA, `">"`)),
			refusal: read + "it holds a private key's seed"},
		{name: "a form of text that the render does not write", families: censusTable(), captured: bothRows, authConf: "include \"other.conf\"\n" + stackUsers(),
			refusal: read + "line 1: an include of a file the allowance does not name"},
		{name: "an auth.conf that nats-server's parser refuses, whose text the refusal does not quote", families: censusTable(), captured: bothRows,
			authConf: `authorization { users: [{user: "edge-b", password: 99999999999999999999}] }`,
			refusal:  read + "nats-server's configuration parser refuses it"},
		{name: "an auth.conf of no user", families: censusTable(), captured: bothRows, authConf: authConfOf(),
			refusal: read + "auth.conf declares no user, in its authorization block or in any account"},
		{name: "a user of no nkey", families: censusTable(), captured: bothRows, authConf: authConfOf(`{"permissions": {"publish": {"allow": [">"]}}}`),
			refusal: read + "authorization.users[0].nkey is no public user key"},
		{name: "users that are no list", families: censusTable(), captured: bothRows, authConf: "authorization { users: {nkey: \"" + userA + "\"} }\n",
			refusal: read + "authorization.users is no list"},
		{name: "a permission in nats-server's short form", families: censusTable(), captured: bothRows,
			authConf: authConfOf(`{"nkey": "` + userA + `", "permissions": {"publish": ">"}}`),
			refusal:  read + "authorization.users[0].permissions.publish is no object"},
		{name: "a list of account names", families: censusTable(), captured: bothRows, authConf: stackUsers() + "accounts: [\"CLIENTS\"]\n",
			refusal: read + "accounts is no object"},
		{name: "an import of neither a service nor a stream", families: censusTable(), captured: bothRows,
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, `    imports: [{to: "harmless.jobs"}]`+"\n")),
			refusal:  read + "accounts.CLIENTS.imports[0].service.account is no account that auth.conf declares\naccounts.CLIENTS.imports[0].service.subject" + form},
		{name: "a value of another form than the render writes, in each field it reads", families: censusTable(), captured: bothRows,
			authConf: `accounts { CLIENTS: {
  users: [{"nkey": "example-key", "permissions": {"publish": {
    "allow": ["safe..a", "safe a", "safe*", ">.safe", 7, ""], "deny": ["safe\ta"]}}}]
  imports: [
    {service: {account: "RELAY", subject: "safe.$1"}, to: "$1x.safe"}
    {stream: {account: 7, subject: "safe.{{x"}, to: "safe.$+1", prefix: "safe."}
    {service: {account: "CLIENTS", subject: "safe.$-1"}}
  ]
}}
`,
			refusal: read + strings.Join([]string{
				"accounts.CLIENTS.imports[0].service.account is no account that auth.conf declares",
				"accounts.CLIENTS.imports[0].service.subject" + form,
				"accounts.CLIENTS.imports[0].to" + form,
				"accounts.CLIENTS.imports[1].stream.account is no account that auth.conf declares",
				"accounts.CLIENTS.imports[1].stream.subject" + form,
				"accounts.CLIENTS.imports[1].to" + form,
				"accounts.CLIENTS.imports[1].prefix" + form,
				"accounts.CLIENTS.imports[2].service.subject" + form,
				"accounts.CLIENTS.users[0].nkey is no public user key",
				"accounts.CLIENTS.users[0].permissions.publish.allow[0]" + form,
				"accounts.CLIENTS.users[0].permissions.publish.allow[1]" + form,
				"accounts.CLIENTS.users[0].permissions.publish.allow[2]" + form,
				"accounts.CLIENTS.users[0].permissions.publish.allow[3]" + form,
				"accounts.CLIENTS.users[0].permissions.publish.allow[4]" + form,
				"accounts.CLIENTS.users[0].permissions.publish.allow[5]" + form,
				"accounts.CLIENTS.users[0].permissions.publish.deny[0]" + form,
			}, "\n")},
		{name: "accounts of nats-server's own, whose services every account imports and whose users answer them", families: censusTable(), captured: bothRows,
			authConf: "accounts {\n  \"$SYS\": { users: [" + onHold(userA) + "] }\n  \"$G\": {}\n}\n",
			refusal: read + "accounts.$G is no account name in the form that the render writes\n" +
				"accounts.$SYS is no account name in the form that the render writes"},
		{name: "another way in over a leaf connection than the link to other servers", families: censusTable(), captured: bothRows,
			authConf: stackUsers() + `mappings: {"$JS.OLD.API.>": "safe.>"}
leafnodes: {
  port: 7422
  host: "0.0.0.0"
  authorization: {"nkey": "` + userA + `", "account": "CLIENTS", "users": []}
  remotes: [{"url": "nats-leaf://new-hub:7422", "nkey": $NATS_HUB_LINK_SEED, "account": "CLIENTS"}]
}
`,
			refusal: read + strings.Join([]string{
				"mappings holds another row than the one of the link to other servers",
				"leafnodes holds the key host, which the census does not know",
				"leafnodes.authorization holds the key users, which the census does not know",
				"leafnodes.authorization.account is no account of the link to other servers",
				"leafnodes.remotes[0] holds the key account, which the census does not know",
			}, "\n")},
		{name: "a leaf listener for everybody", families: censusTable(), captured: bothRows,
			authConf: stackUsers() + "leafnodes: {port: 7422}\n",
			refusal:  read + "leafnodes.authorization.account is no account of the link to other servers"},
		{name: "a key it does not know, in each block it reads", families: censusTable(), captured: bothRows,
			authConf: `gateway: {}
authorization { default_permissions: {}, Users: [], users: [
  {"nkey": "` + userA + `", "password": "p", "permissions": {"allow_responses": true, "publish": {"Allow": [">"]}, "subscribe": {"Deny": []}}}
] }
accounts { CLIENTS { mappings: {}, imports: [
  {service: {account: "CLIENTS", subject: "a", latency: "b"}, prefix: "b"}
  {stream: {account: "CLIENTS", subject: "a", latency: "b"}, service: {account: "CLIENTS", subject: "b"}}
] } }
`,
			refusal: read + strings.Join([]string{
				"auth.conf holds the key gateway, which the census does not know",
				"authorization holds the key Users, which the census does not know",
				"authorization holds the key default_permissions, which the census does not know",
				"accounts.CLIENTS holds the key mappings, which the census does not know",
				"accounts.CLIENTS.imports[0] holds the key prefix, which the census does not know",
				"accounts.CLIENTS.imports[0].service holds the key latency, which the census does not know",
				"accounts.CLIENTS.imports[1] holds the key service, which the census does not know",
				"accounts.CLIENTS.imports[1].stream holds the key latency, which the census does not know",
				"authorization.users[0] holds the key password, which the census does not know",
				"authorization.users[0].permissions holds the key allow_responses, which the census does not know",
				"authorization.users[0].permissions.publish holds the key Allow, which the census does not know",
				"authorization.users[0].permissions.subscribe holds the key Deny, which the census does not know",
			}, "\n")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			census, err := staticcensus.StaticUserCensus(c.authConf, c.families, c.captured)
			if err == nil || census != nil || err.Error() != c.refusal {
				t.Fatalf("the census is %v, refusing %v; want no census and the refusal %q", census, err, c.refusal)
			}
		})
	}
}

// The release's own rows judge a hub's static users as natsgrant grants them. A listener's user
// without the families' denies is refused by name on the mailbox row and on each row within it that
// its own denies leave open, and passes them with the families' denies. A row a listener writes
// names its user, and refuses the same grant under a name it does not hold. The breaks it catches
// are a ReleasedFamilies without natsgrant's rows or without their writers, and a refusal too many.
func TestTheReleasedFamiliesRefuseAHubUserThatReachesARow(t *testing.T) {
	t.Parallel()
	const (
		mailbox = "notifications.envoy.mailbox."
		notice  = "notifications.envoy.notice.>"
		barrier = mailbox + "hold.barrier"
	)
	undenied := natsgrant.Listener("example-host", natslayout.StoreAccountWords())
	denied := natsgrant.FamilyDeny(undenied, natsgrant.FamilyGrantListener)
	mailboxes := []string{mailbox + ">", mailbox + "fence.>", barrier, mailbox + "session.>", mailbox + "role.>", mailbox + "role.*.*.*.>", mailbox + "role.*.cutoff.>", mailbox + "role.hold.barrier", mailbox + "role.*.hold.barrier"}
	rows := func(publisher string, captures ...string) []staticcensus.CapturePublishers {
		var census []staticcensus.CapturePublishers
		for _, capture := range captures {
			row := staticcensus.CapturePublishers{Capture: capture}
			if publisher != "" && capture != barrier {
				row.Publishers = []string{publisher}
			}
			census = append(census, row)
		}
		return census
	}
	for _, c := range []struct {
		name, user, captured string
		grant                natsgrant.Permissions
		census               []staticcensus.CapturePublishers
		refused              []string
	}{
		{name: "a listener without the families' denies, whose own grant refuses the barrier", user: "gke", captured: mailbox + ">", grant: undenied,
			census: rows("static:gke", mailboxes...),
			refused: slices.Concat(refusedOf(mailbox+">", "the static user gke"), refusedOf(mailbox+"fence.>", "the static user gke"),
				refusedOf(mailbox+"session.>", "the static user gke"), refusedOf(mailbox+"role.>", "the static user gke"),
				refusedOf(mailbox+"role.*.*.*.>", "the static user gke"), refusedOf(mailbox+"role.*.cutoff.>", "the static user gke"),
				refusedOf(mailbox+"role.hold.barrier", "the static user gke"),
				refusedOf(mailbox+"role.*.hold.barrier", "the static user gke"))},
		{name: "that listener with them", user: "gke", captured: mailbox + ">", grant: denied, census: rows("", mailboxes...)},
		{name: "a listener on a row that names it", user: "gke", captured: notice, grant: denied, census: rows("static:gke", notice)},
		{name: "that grant under a name the row does not hold", user: "edge-b", captured: notice, grant: denied,
			census: rows("static:edge-b", notice), refused: refusedOf(notice, "the static user edge-b")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			census, err := staticcensus.StaticUserCensus(authConfOf(grantedUser(c.user, userA, c.grant)), staticcensus.ReleasedFamilies(), []string{c.captured})
			var refused []string
			if err != nil {
				refused = strings.Split(err.Error(), "\n")
			}
			if !slices.EqualFunc(census, c.census, func(a, b staticcensus.CapturePublishers) bool {
				return a.Capture == b.Capture && slices.Equal(a.Publishers, b.Publishers)
			}) || !slices.Equal(refused, c.refused) {
				t.Fatalf("the census is %v, refusing %q; want %v, refusing %q", census, refused, c.census, c.refused)
			}
		})
	}
}

func TestTheReleasedFamiliesAdmitTheEdgeListenersOfAHubsFile(t *testing.T) {
	grant, err := natsgrant.Edge("edge-a", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	conf := func(user string) string {
		return authConfOf(grantedUser(user, userA, natsgrant.FamilyDeny(grant, natsgrant.FamilyGrantEdge)))
	}
	captured := append(bus.StreamCapturableSubjects(), "$KV.>")
	for _, user := range []string{"edge-a", "edge-b"} {
		if _, err := staticcensus.StaticUserCensus(conf(user), staticcensus.ReleasedFamilies(), captured); err != nil {
			t.Errorf("the census refuses %s: %v", user, err)
		}
	}
	_, err = staticcensus.StaticUserCensus(conf("edge-c"), staticcensus.ReleasedFamilies(), captured)
	want := slices.Concat(refusedOf("notifications.envoy.resume.>", "the static user edge-c"), refusedOf("notifications.envoy.exceptions.notifications.agent.>", "the static user edge-c"),
		refusedOf("$KV.envoy_presence.>", "the static user edge-c"), refusedOf("$KV.envoy_presence._listeners", "the static user edge-c"))
	if err == nil || !slices.Equal(strings.Split(err.Error(), "\n"), want) {
		t.Errorf("the census of a user that no row names is %v, not %q", err, want)
	}
}
