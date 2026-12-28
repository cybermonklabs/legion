package staticcensus_test

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/natsgrant"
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
	return `    imports: [{service: {account: ` + account + `, subject: "` + subject + `"}, to: "` + to + `"}]` + "\n"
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

// The census of one stack's rendered static users judges each row of the family table whose
// capture overlaps a subject the stack captures, a wider capture included, and no other row: a
// user that allows notifications.> is judged on no row of the captures of legion-envoy-v45.0.0,
// which hold no protected family, and on the mailbox row where notifications.envoy.mailbox.> or
// notifications.envoy.> is captured. For each judged row it lists each static user that can publish
// on it: whose publish allow minus its denies, taken together, reaches the capture, or reaches the
// local subject of a service import of its account whose subject, or a mapping of that subject in
// the exporting account, reaches it, or the subject of a stream import another account takes from
// its account onto it, or a chain of those; a mapping's placeholder widens the subject from that
// token on. It refuses each one the row does not name a writer, and a user auth.conf names no one
// whatever the row names, and still returns the census; a user each row names, a deny that covers
// the captures, denies that cover a capture or an import's local subject only together, a user
// whose only rights on a capturing stream are its configuration calls ($JS.API.STREAM.CREATE,
// UPDATE and INFO of the stream), which publish under no capture, an import whose local subject the
// user cannot publish on and a mapping of the user's own account onto a subject its allow does not
// reach, which nats-server checks the allow against, pass. A user's name, permissions and defaults
// are read under each key nats-server reads them under. An empty table, no captured subject, and an
// auth.conf that holds no user, a credential outside users, one field under two keys or a value of
// another form than nats-server reads are refused. Each case's break is the rule it names dropped
// from the census.
func TestTheStaticUserCensusRefusesEachPublisherTheTableDoesNotName(t *testing.T) {
	t.Parallel()
	edgeB := namedUser("edge-b", userC, `">"`)
	unnamed := "    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"]}}}"
	const hold, control, mailbox = "notifications.envoy.hold.barrier", "notifications.envoy.control.>", "notifications.envoy.mailbox.>"
	bothRows := []string{hold, control}
	listener := namedUser("listener", userC, `"notifications.>"`)
	mailboxTable := append(censusTable(), staticcensus.Family{Capture: mailbox, Writers: []string{"kind:fanout", "Operator(held)"}})
	for _, c := range []censusCase{
		{name: "a passing stack", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.run", "harmless.run")), storeOf(exportOf("service", "jobs.run"))),
			want:     map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a rendered user the inventory does not name", families: censusTable(), authConf: stackUsers(edgeB),
			want:    map[string][]string{hold: {"static:holder", "static:edge-b"}, control: {"static:edge-b"}},
			refused: append(refusedOf(hold, "the static user edge-b"), refusedOf(control, "the static user edge-b")...)},
		{name: "that user once each row names it a writer", families: censusTable("static:edge-b"), authConf: stackUsers(edgeB),
			want: map[string][]string{hold: {"static:holder", "static:edge-b"}, control: {"static:edge-b"}}},
		{name: "a user auth.conf names no one, whatever the rows name", families: censusTable("nkey:"+userC, "static:", ""), authConf: stackUsers(unnamed),
			want: map[string][]string{hold: {"static:holder", "nkey:" + userC}, control: {"nkey:" + userC}},
			refused: append(refusedOf(hold, "the static user of nkey "+userC+", whose name auth.conf does not give"),
				refusedOf(control, "the static user of nkey "+userC+", whose name auth.conf does not give")...)},
		{name: "a deny that covers the captures", families: censusTable(),
			authConf: stackUsers("    # edge-b\n    {\"nkey\": \"" + userC + "\", \"permissions\": {\"publish\": {\"allow\": [\">\"], \"deny\": [\"notifications.envoy.>\"]}}}"),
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
		{name: "a mapping of the exporting account", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.in", "harmless.jobs")),
				storeOf(exportOf("service", "jobs.in")+`    mappings: {"jobs.in": "`+hold+`"}`+"\n")),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: nil},
			refused: refusedOf(hold, "the static user edge-c")},
		{name: "a mapping whose destination takes a wildcard, widened past it", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.hold", "harmless.jobs")),
				storeOf(exportOf("service", "jobs.*")+`    mappings: {"jobs.*": [{destination: "notifications.envoy.{{wildcard(1)}}.barrier", weight: 100}]}`+"\n")),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: {"static:edge-c"}},
			refused: append(refusedOf(hold, "the static user edge-c"), refusedOf(control, "the static user edge-c")...)},
		{name: "a mapping of the user's own account, whose destination its allow does not reach", families: censusTable(),
			authConf: stackUsers() + accountsOf(
				clientsOf(`"harmless.>"`, exportOf("stream", "notifications.envoy.control.x")+`    mappings: {"harmless.jobs": "notifications.envoy.control.x"}`+"\n"),
				storeOf(`    imports: [{stream: {account: CLIENTS, subject: "notifications.envoy.control.x"}}]`+"\n")),
			want: map[string][]string{hold: {"static:holder"}, control: nil}},
		{name: "a stream import another account takes from the user's account", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"events.>"`, exportOf("stream", "events.>")),
				storeOf(`    imports: [{stream: {account: CLIENTS, subject: "events.>"}, prefix: "notifications.envoy.control"}]`+"\n")),
			want:    map[string][]string{hold: {"static:holder"}, control: {"static:edge-c"}},
			refused: refusedOf(control, "the static user edge-c")},
		{name: "a chain of service imports", families: censusTable(),
			authConf: stackUsers() + accountsOf(
				clientsOf(`"harmless.>"`, serviceImport("RELAY", "relay.in", "harmless.relay")),
				storeOf(exportOf("service", hold)),
				accountOf("RELAY", exportOf("service", "relay.in")+serviceImport("JETSTREAM", hold, "relay.in"))),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: nil},
			refused: refusedOf(hold, "the static user edge-c")},
		{name: "nats-server's other names of a user's name and permissions, over the authorization block's default", families: censusTable(),
			authConf: `authorization {
  default_permission: {publish: "safe"}
  users: [
    {username: "edge-b", password: "p", permission: {pub: "notifications.envoy.control.x"}}
    {user: "edge-c", password: "p", authorization: {import: ["safe", "notifications.envoy.control.y"]}}
    {user: "quiet", password: "p"}
  ]
}`,
			want:    map[string][]string{hold: nil, control: {"static:edge-b", "static:edge-c"}},
			refused: refusedOf(control, "the static user edge-b", "the static user edge-c")},
		{name: "permissions of the authorization block, and default_permissions of an account, as its users' defaults", families: censusTable(),
			authConf: `authorization {
  permissions: {publish: "notifications.envoy.control.x"}
  users: [{user: "edge-b", password: "p"}, {user: "quiet", password: "p", permissions: {publish: "safe"}}]
}
accounts { CLIENTS {
  default_permissions: {publish: {allow: ">", deny: "notifications.envoy.control.>"}}
  users: [{user: "edge-c", password: "p"}]
} }`,
			want:    map[string][]string{hold: {"static:edge-c"}, control: {"static:edge-b"}},
			refused: append(refusedOf(hold, "the static user edge-c"), refusedOf(control, "the static user edge-b")...)},
		{name: "a mapping that names the imported subject by another placeholder", families: censusTable(),
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, serviceImport("JETSTREAM", "jobs.{{account-hash-import()}}", "harmless.jobs")),
				storeOf(exportOf("service", "jobs.{{account-hash()}}")+`    mappings: {"jobs.{{account-hash()}}": "`+hold+`"}`+"\n")),
			want:    map[string][]string{hold: {"static:holder", "static:edge-c"}, control: nil},
			refused: refusedOf(hold, "the static user edge-c")},
		{name: "a comment of one word above a line of two users, which names neither", families: censusTable("static:edge-b"),
			authConf: authConfOf(
				"# edge-b\n"+`{"nkey": "`+userC+`", "permissions": {"publish": "`+hold+`"}}, {"nkey": "`+userD+`", "permissions": {"publish": "`+hold+`"}}`,
				"# edge-b\n"+`{user: "quiet", password: "p", permissions: {publish: "safe"}}, {"nkey": "`+userE+`", "permissions": {"publish": "`+hold+`"}}`),
			want: map[string][]string{hold: {"nkey:" + userC, "nkey:" + userD, "nkey:" + userE}, control: nil},
			refused: refusedOf(hold, "the static user of nkey "+userC+", whose name auth.conf does not give",
				"the static user of nkey "+userD+", whose name auth.conf does not give",
				"the static user of nkey "+userE+", whose name auth.conf does not give")},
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
		{name: "an auth.conf it cannot read", authConf: "authorization {\n", families: censusTable(), captured: bothRows,
			refusal: "read the static users of auth.conf: "},
		{name: "an import of neither a service nor a stream", families: censusTable(), captured: bothRows,
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, `    imports: [{to: "harmless.jobs"}]`+"\n")),
			refusal:  "read the static users of auth.conf: accounts.CLIENTS imports[0] is no import of one service or one stream that names its account and subject"},
		{name: "an auth.conf of no user", families: censusTable(), captured: bothRows, authConf: "authorization { users: [] }",
			refusal: "read the static users of auth.conf: auth.conf declares no user, in its authorization block or in any account"},
		{name: "users that are no list", families: censusTable(), captured: bothRows,
			authConf: `authorization { users: {user: "edge-b", password: "p"} }` + "\n" + accountsOf(clientsOf(`"harmless.>"`, "")),
			refusal:  "read the static users of auth.conf: authorization users is no list"},
		{name: "a credential of the authorization block itself", families: censusTable(), captured: bothRows,
			authConf: `authorization { username: "edge-b", password: "p" }` + "\n" + accountsOf(clientsOf(`"harmless.>"`, "")),
			refusal:  "read the static users of auth.conf: authorization password is a credential outside users, whose user the census does not judge\nauthorization username is"},
		{name: "one field under two of its names", families: censusTable(), captured: bothRows,
			authConf: `authorization { users: [{user: "edge-b", password: "p", permission: {publish: ">"}, permissions: {publish: "safe"}}] }`,
			refusal:  "read the static users of auth.conf: authorization users[0] sets one field twice, as permission and permissions"},
		{name: "imports, and a mapping's destination, of another form", families: censusTable(), captured: bothRows,
			authConf: stackUsers() + accountsOf(clientsOf(`"harmless.>"`, `    imports: {service: {account: JETSTREAM, subject: "jobs.in"}}`+"\n"),
				accountOf("RELAY", serviceImport("JETSTREAM", "jobs.in", "relay.in"), namedUser("relay", userC, `"relay.in"`)), storeOf(`    mappings: {"jobs.in": 7}`+"\n")),
			refusal: "read the static users of auth.conf: accounts.CLIENTS imports is no list\naccounts.JETSTREAM mappings jobs.in names no destination"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			census, err := staticcensus.StaticUserCensus(c.authConf, c.families, c.captured)
			if err == nil || census != nil || !strings.HasPrefix(err.Error(), c.refusal) {
				t.Fatalf("the census is %v, refusing %v; want no census and a refusal starting %q", census, err, c.refusal)
			}
		})
	}
}

// The release's own rows judge a hub's static users as natsgrant grants them. A listener's user
// without the families' denies is refused by name on the mailbox row, and passes it with them. A
// row a listener writes names its user, and refuses the same grant under a name it does not hold.
// The breaks it catches are a ReleasedFamilies without natsgrant's rows or without their writers.
func TestTheReleasedFamiliesRefuseAHubUserThatReachesARow(t *testing.T) {
	t.Parallel()
	const mailbox, notice = "notifications.envoy.mailbox.>", "notifications.envoy.notice.>"
	undenied := natsgrant.Listener("example-host")
	denied := natsgrant.FamilyDeny(undenied, natsgrant.FamilyGrantListener)
	for _, c := range []struct {
		name, user, captured string
		grant                natsgrant.Permissions
		publishers, refused  []string
	}{
		{name: "a listener without the families' denies", user: "gke", captured: mailbox, grant: undenied,
			publishers: []string{"static:gke"}, refused: refusedOf(mailbox, "the static user gke")},
		{name: "that listener with them", user: "gke", captured: mailbox, grant: denied},
		{name: "a listener on a row that names it", user: "gke", captured: notice, grant: denied, publishers: []string{"static:gke"}},
		{name: "that grant under a name the row does not hold", user: "edge-b", captured: notice, grant: denied,
			publishers: []string{"static:edge-b"}, refused: refusedOf(notice, "the static user edge-b")},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			census, err := staticcensus.StaticUserCensus(authConfOf(grantedUser(c.user, userA, c.grant)), staticcensus.ReleasedFamilies(), []string{c.captured})
			var refused []string
			if err != nil {
				refused = strings.Split(err.Error(), "\n")
			}
			if len(census) != 1 || census[0].Capture != c.captured || !slices.Equal(census[0].Publishers, c.publishers) || !slices.Equal(refused, c.refused) {
				t.Fatalf("the census is %v, refusing %q; want the row %s alone with the publishers %v, refusing %q", census, refused, c.captured, c.publishers, c.refused)
			}
		})
	}
}
