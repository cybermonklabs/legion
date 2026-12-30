package natslayout_test

import (
	"strings"
	"testing"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natslayout"
)

const (
	containmentGolden = "authorization-containment.golden"
	signInUser        = `{"nkey": "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", "permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}`
	clientUser        = `{"nkey": "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", "permissions": {"publish": {"allow": ["notifications.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}}`
	newHubAddress     = "example-new-hub.envoy.svc.cluster.local.:7422"
)

const otherHub = `server_tags: [ "envoy-private-projects", "envoy-layout-containment" ]
max_payload: 2MB
` + levelLine + `# closed, leafnodes, HUB_LINK and mappings are words of a comment here.
accounts {
	STORE {
		jetstream: enabled
		imports: [
			{"service": {"account": "SPARE", "subject": "spare.ask"}}
		]
	}
	"SPARE" {
		exports: [{"service": "spare.ask"}, {"stream": "spare.told.>"}]
	}
	JETSTREAM {
		imports: [{"stream": {"account": "SPARE", "subject": "spare.told.>"}}]
		jetstream: enabled
	}
	CLIENTS {
		users: [
			` + signInUser + `
		]
	}
}
authorization {
	auth_callout {
		issuer: "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
		account: "CLIENTS"
		auth_users: ["UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"]
	}
	timeout: 7
}`

func newHub(t *testing.T) string {
	t.Helper()
	var text strings.Builder
	for line := range strings.SplitAfterSeq(readGolden(t, containmentGolden), "\n") {
		client := strings.HasPrefix(line, `      {"nkey"`) && !strings.Contains(line, "$SYS.REQ.USER.AUTH")
		if !client && !strings.HasPrefix(line, "no_auth_user:") {
			text.WriteString(line)
		}
	}
	require.Contains(t, text.String(), signInUser)
	return text.String()
}

func linkPublicKey(t *testing.T) (public, seed string) {
	t.Helper()
	pair, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err = pair.PublicKey()
	require.NoError(t, err)
	raw, err := pair.Seed()
	require.NoError(t, err)
	return public, string(raw)
}

func closeHub(t *testing.T, open string) (closed, key string) {
	t.Helper()
	key, _ = linkPublicKey(t)
	closed, err := natslayout.CloseHub(open, key)
	require.NoError(t, err)
	require.NotEqual(t, open, closed)
	return closed, key
}

func parsedConf(t *testing.T, text string) map[string]any {
	t.Helper()
	parsed, err := conf.Parse(text)
	require.NoError(t, err)
	return parsed
}

func pieceOf(t *testing.T, text, from, to string) string {
	t.Helper()
	start := strings.Index(text, from)
	require.GreaterOrEqual(t, start, 0, "the text holds no %q", from)
	length := strings.Index(text[start+len(from):], to)
	require.GreaterOrEqual(t, length, 0, "the text holds no %q after %q", to, from)
	return text[start : start+len(from)+length+len(to)]
}

func without(t *testing.T, text string, pieces ...string) string {
	t.Helper()
	for _, piece := range pieces {
		require.Equal(t, 1, strings.Count(text, piece), "%q", piece)
		text = strings.Replace(text, piece, "", 1)
	}
	return text
}

func inserted(t *testing.T, text, after, piece string) string {
	t.Helper()
	require.Contains(t, text, after)
	return strings.Replace(text, after, after+piece, 1)
}

func newHubs(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{
		"render":               newHub(t),
		"another text":         otherHub,
		"an empty import list": inserted(t, newHub(t), "\n  STORE {", "\n    imports: [\n    ]"),
		"a login level":        inserted(t, newHub(t), `"$SYS.REQ.USER.AUTH`, " envoy-auth-1") + levelLine,
	}
}

func TestAClosedHubOpensToTheFileItWas(t *testing.T) {
	t.Parallel()
	for name, open := range newHubs(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			closed, key := closeHub(t, open)
			opened, err := natslayout.OpenHub(closed)
			require.NoError(t, err)
			require.Equal(t, open, opened)

			held, err := natslayout.HubLinkKey(closed)
			require.NoError(t, err)
			require.Equal(t, key, held)
			again, err := natslayout.CloseHub(opened, held)
			require.NoError(t, err)
			require.Equal(t, closed, again)
		})
	}
}

// What nats-server reads in a closed file beside the open one: the tag, a listener for one key's leaf
// connection, the account that takes it, which holds no user, and to each mirrored stream's account the
// create, the delete and the flow control of its mirror's consumer and the mirror's deliveries.
func TestAClosedHubHoldsTheLinkAndNothingElse(t *testing.T) {
	t.Parallel()
	open := newHub(t)
	closed, key := closeHub(t, open)
	was, is := parsedConf(t, open), parsedConf(t, closed)
	require.ElementsMatch(t, []any{"envoy-layout-containment", "closed"}, is["server_tags"])
	require.Equal(t, map[string]any{"port": int64(7422), "authorization": map[string]any{"nkey": key, "account": "HUB_LINK"}}, is["leafnodes"])

	crossings := map[string][]map[string]string{
		"JETSTREAM": {
			{"service": "$JS.OLD.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS"},
			{"service": "$JS.OLD.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.*"},
			{"service": "$JS.FC.ENVOY_NOTIFICATIONS.*.*"},
			{"stream": "MIRROR.ENVOY_NOTIFICATIONS.>"},
		},
		"STORE": {
			{"service": "$JS.OLD.API.CONSUMER.CREATE.ENVOY_CI_EVENTS"},
			{"service": "$JS.OLD.API.CONSUMER.DELETE.ENVOY_CI_EVENTS.*"},
			{"service": "$JS.FC.ENVOY_CI_EVENTS.*.*"},
			{"stream": "MIRROR.ENVOY_CI_EVENTS.>"},
		},
	}
	accounts := is["accounts"].(map[string]any)
	var exports []any
	for account, rows := range crossings {
		var imports []any
		for _, row := range rows {
			for kind, subject := range row {
				imports = append(imports, map[string]any{kind: map[string]any{"account": "HUB_LINK", "subject": subject}})
				exports = append(exports, map[string]any{kind: subject, "accounts": []any{account}})
			}
		}
		fields := accounts[account].(map[string]any)
		require.ElementsMatch(t, imports, fields["imports"], "%s", account)
		delete(fields, "imports")
	}
	link := accounts["HUB_LINK"].(map[string]any)
	require.ElementsMatch(t, exports, link["exports"])
	require.Len(t, link, 1, "HUB_LINK holds more than its exports: %v", link)

	delete(accounts, "HUB_LINK")
	delete(is, "leafnodes")
	is["server_tags"] = was["server_tags"]
	require.Equal(t, was, is)
}

func linkPieces(t *testing.T, closed string) map[string][]string {
	t.Helper()
	const imports = "\n    imports: [\n      {\"service\": {\"account\": \"HUB_LINK\", \"subject\": \"$JS.OLD.API.CONSUMER.CREATE."
	return map[string][]string{
		"the tag closed":            {`"closed", `},
		"the listener of the link":  {pieceOf(t, closed, "\nleafnodes {", "\n}")},
		"the account HUB_LINK":      {pieceOf(t, closed, "\n  # The link to the old hub", "\n  }")},
		"the crossings of the link": {pieceOf(t, closed, imports+"ENVOY_NOTIFICATIONS", "\n    ]"), pieceOf(t, closed, imports+"ENVOY_CI_EVENTS", "\n    ]")},
	}
}

func refusedBothWays(t *testing.T, text, holds, lacks string) {
	t.Helper()
	key, _ := linkPublicKey(t)
	closed, err := natslayout.CloseHub(text, key)
	require.ErrorContains(t, err, holds)
	require.Empty(t, closed)
	opened, err := natslayout.OpenHub(text)
	require.ErrorContains(t, err, lacks)
	require.Empty(t, opened)
	held, err := natslayout.HubLinkKey(text)
	require.ErrorContains(t, err, lacks)
	require.Empty(t, held)
}

func TestAHalfClosedHubPassesAsNeitherOpenNorClosed(t *testing.T) {
	t.Parallel()
	closed, _ := closeHub(t, newHub(t))
	pieces := linkPieces(t, closed)
	for part, own := range pieces {
		var others []string
		for name, texts := range pieces {
			if name != part {
				others = append(others, texts...)
			}
		}
		t.Run("without "+part, func(t *testing.T) {
			refusedBothWays(t, without(t, closed, own...), "already holds ", "lacks "+part)
		})
		t.Run("with "+part+" alone", func(t *testing.T) {
			refusedBothWays(t, without(t, closed, others...), "already holds "+part, "lacks ")
		})
	}

	const (
		altered = "in another form than CloseHub writes"
		clients = `{"service": {"account": "JETSTREAM", "subject": "$JS.API.INFO"}}`
	)
	require.Contains(t, closed, clients)
	for name, row := range map[string]struct{ text, holds, lacks string }{
		"the crossings of one stream missing": {without(t, closed, pieces["the crossings of the link"][1]), "already holds ", altered},
		"a crossing widened":                  {strings.ReplaceAll(closed, "CONSUMER.CREATE.ENVOY_CI_EVENTS", "CONSUMER.CREATE.>"), "already holds ", altered},
		"another port":                        {strings.Replace(closed, "port: 7422", "port: 7423", 1), "already holds ", altered},
		"a crossing into another account":     {strings.Replace(closed, clients, strings.Replace(clients, "JETSTREAM", "HUB_LINK", 1), 1), "already holds ", "holds the crossings of the link a second time"},
		"two listeners":                       {closed + "leafnodes {\n  port: 7422\n}\n", "holds leafnodes twice", "holds leafnodes twice"},
	} {
		t.Run(name, func(t *testing.T) {
			refusedBothWays(t, row.text, row.holds, row.lacks)
		})
	}
}

func TestClosedTwiceOrOpenedTwiceIsRefused(t *testing.T) {
	t.Parallel()
	open := newHub(t)
	closed, key := closeHub(t, open)
	another, _ := linkPublicKey(t)
	for _, linkKey := range []string{key, another} {
		_, err := natslayout.CloseHub(closed, linkKey)
		require.ErrorContains(t, err, "already holds the tag closed")
	}
	_, err := natslayout.OpenHub(open)
	require.ErrorContains(t, err, "is not closed")
	_, err = natslayout.HubLinkKey(open)
	require.ErrorContains(t, err, "is not closed")
}

func TestOnlyAPublicUserKeyLinksTheHubs(t *testing.T) {
	t.Parallel()
	public, seed := linkPublicKey(t)
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountKey, err := account.PublicKey()
	require.NoError(t, err)
	open := newHub(t)
	for name, key := range map[string]string{"seed": seed, "account": accountKey, "none": "", "cut": public[:55], "in quotes": `"` + public + `"`} {
		closed, err := natslayout.CloseHub(open, key)
		require.ErrorContains(t, err, "no public user key", "%s", name)
		require.Empty(t, closed)
		if key != "" {
			require.NotContains(t, err.Error(), key, "%s", name)
		}
	}
	closed, err := natslayout.CloseHub(open, public)
	require.NoError(t, err)
	seeded := strings.Replace(closed, public, seed, 1)
	for _, read := range []func(string) (string, error){natslayout.OpenHub, natslayout.HubLinkKey} {
		text, err := read(seeded)
		require.ErrorContains(t, err, "no public user key")
		require.NotContains(t, err.Error(), seed)
		require.Empty(t, text)
	}
}

func TestATextThatIsNoHubWithAccountsIsRefused(t *testing.T) {
	t.Parallel()
	key, _ := linkPublicKey(t)
	open := newHub(t)
	for name, row := range map[string]struct{ text, want string }{
		"no configuration":         {"accounts { this is no configuration", "auth.conf"},
		"an include":               {"include other.conf\n" + open, "auth.conf"},
		"the render of an old hub": {readGolden(t, "authorization-callout-private.golden"), "names no layout step"},
		"an unknown step":          {strings.Replace(open, "envoy-layout-containment", "envoy-layout-other", 1), "envoy-layout-other"},
		"no store account":         {strings.Replace(open, "\n  STORE {", "\n  STORED {", 1), "has no STORE {"},
		"an account on one line":   {strings.Replace(open, "\n  STORE {\n    jetstream", "\n  STORE { jetstream", 1), "opens back to its text"},
		"two JETSTREAM blocks":     {inserted(t, open, "\naccounts {", "\n  JETSTREAM {\n  }"), "holds JETSTREAM twice"},
	} {
		t.Run(name, func(t *testing.T) {
			closed, err := natslayout.CloseHub(row.text, key)
			require.ErrorContains(t, err, row.want)
			require.Empty(t, closed)
		})
	}
	for _, read := range []func(string) (string, error){natslayout.OpenHub, natslayout.HubLinkKey, natslayout.UnlinkOldHub} {
		_, err := read("accounts { this is no configuration")
		require.ErrorContains(t, err, "auth.conf")
	}
}

// A closed hub lets nobody in but whom the auth service admits, so a file that lets a client in by
// itself is refused, and one that was closed is refused once such a client stands in it.
func TestAHubThatLetsAClientInHoldsNoLink(t *testing.T) {
	t.Parallel()
	open := newHub(t)
	key, _ := linkPublicKey(t)
	t.Run("the render with static users", func(t *testing.T) {
		_, err := natslayout.CloseHub(readGolden(t, containmentGolden), key)
		require.ErrorContains(t, err, "accounts.CLIENTS.users[0]")
	})
	closed, err := natslayout.CloseHub(open, key)
	require.NoError(t, err)
	after := func(place, piece string) func(t *testing.T, text string) string {
		return func(t *testing.T, text string) string {
			t.Helper()
			return inserted(t, text, place, piece)
		}
	}
	atTheEnd := func(piece string) func(t *testing.T, text string) string {
		return func(_ *testing.T, text string) string { return text + piece }
	}
	for name, row := range map[string]struct {
		add    func(t *testing.T, text string) string
		client string
	}{
		"a user beside the auth service":          {after(signInUser, "\n      "+clientUser), "accounts.CLIENTS.users[1]"},
		"a user of a store account":               {after("\n  JETSTREAM {", "\n    users: ["+clientUser+"]"), "accounts.JETSTREAM.users[0]"},
		"a user of the authorization block":       {after("\nauthorization {", "\n  users: ["+clientUser+"]"), "authorization.users[0]"},
		"a name and a password":                   {after("\nauthorization {", "\n  user: \"a\"\n  password: \"b\""), "authorization.user"},
		"a token":                                 {after("\nauthorization {", "\n  token: \"a\""), "authorization.token"},
		"a client without a credential":           {atTheEnd("no_auth_user: \"a\"\n"), "no_auth_user"},
		"a websocket client without a credential": {atTheEnd("websocket {\n  port: 443\n  no_auth_user: \"a\"\n}\n"), "websocket.no_auth_user"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := natslayout.CloseHub(row.add(t, open), key)
			require.ErrorContains(t, err, "lets a client in at "+row.client)
			for _, read := range []func(string) (string, error){natslayout.OpenHub, natslayout.HubLinkKey} {
				_, err := read(row.add(t, closed))
				require.ErrorContains(t, err, "lets a client in at "+row.client)
			}
		})
	}
	for name, user := range map[string]string{
		"hears more":     strings.Replace(signInUser, `["$SYS.REQ.USER.AUTH"]`, `["$SYS.REQ.USER.AUTH", "notifications.>"]`, 1),
		"publishes more": strings.Replace(signInUser, `["$SYS._INBOX.>"]`, `["$SYS._INBOX.>", "$JS.API.>"]`, 1),
		"has no limits":  `{"nkey": "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"}`,
	} {
		t.Run("an auth service that "+name, func(t *testing.T) {
			_, err := natslayout.CloseHub(strings.Replace(open, signInUser, user, 1), key)
			require.ErrorContains(t, err, "lets a client in at accounts.CLIENTS.users[0]")
		})
	}
	t.Run("no auth service", func(t *testing.T) {
		_, err := natslayout.CloseHub(without(t, open, pieceOf(t, open, "\n  auth_callout {", "\n  }")), key)
		require.ErrorContains(t, err, "authorization has no auth_callout")
	})
}

func oldHubs(t *testing.T) map[string]string {
	t.Helper()
	hubs := map[string]string{"other": "authorization {\n\ttoken: \"a\"\n}\n" + levelLine + "max_payload: 2MB", "a login level": readGolden(t, "authorization-login-level-1.golden")}
	for _, name := range coreGoldens {
		if name != containmentGolden {
			hubs[name] = readGolden(t, name)
		}
	}
	return hubs
}

func TestALinkedOldHubGoesBackToTheFileItWas(t *testing.T) {
	t.Parallel()
	for name, unlinked := range oldHubs(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			linked, err := natslayout.LinkOldHub(unlinked, newHubAddress)
			require.NoError(t, err)
			back, err := natslayout.UnlinkOldHub(linked)
			require.NoError(t, err)
			require.Equal(t, unlinked, back)

			require.Contains(t, linked, "nkey: $NATS_HUB_LINK_SEED\n")
			was, is := parsedConf(t, unlinked), parsedConf(t, strings.Replace(linked, "$NATS_HUB_LINK_SEED", `"seed"`, 1))
			require.Equal(t, map[string]any{"$JS.OLD.API.>": "$JS.API.>"}, is["mappings"])
			require.Equal(t, map[string]any{"remotes": []any{map[string]any{"url": "nats-leaf://" + newHubAddress, "nkey": "seed"}}}, is["leafnodes"])
			delete(is, "mappings")
			delete(is, "leafnodes")
			require.Equal(t, was, is)
		})
	}
}

type hubChange struct {
	file         string
	change, back func(conf string) (string, error)
}

func hubChanges(t *testing.T) map[string]hubChange {
	t.Helper()
	key, _ := linkPublicKey(t)
	changes := map[string]hubChange{}
	for name, file := range newHubs(t) {
		changes["new hub, "+name] = hubChange{file, func(conf string) (string, error) { return natslayout.CloseHub(conf, key) }, natslayout.OpenHub}
	}
	for name, file := range oldHubs(t) {
		changes["old hub, "+name] = hubChange{file, func(conf string) (string, error) { return natslayout.LinkOldHub(conf, newHubAddress) }, natslayout.UnlinkOldHub}
	}
	return changes
}

// A file that names itself (natslayout.FileEntryKey) does so by its hash, so whoever changes the file
// writes the entry again, and a file without one gets none.
func TestAChangedHubFileNamesItselfAnew(t *testing.T) {
	t.Parallel()
	for name, hub := range hubChanges(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			unnamed, err := hub.change(hub.file)
			require.NoError(t, err)
			require.NotContains(t, unnamed, natslayout.FileEntryKey)

			was := withEntry(t, "example-config", hub.file)
			changed, err := hub.change(was)
			require.NoError(t, err)
			_, err = natslayout.FileEntryOf([]byte(changed))
			require.NoError(t, err)
			require.Equal(t, withEntry(t, "example-config", unnamed), changed)

			back, err := hub.back(changed)
			require.NoError(t, err)
			_, err = natslayout.FileEntryOf([]byte(back))
			require.NoError(t, err)
			require.Equal(t, was, back)
		})
	}
}

// The way back could not give the file its wrong hash again.
func TestAHubFileUnderAnotherFilesHashIsRefused(t *testing.T) {
	t.Parallel()
	for name, hub := range hubChanges(t) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			was := withEntry(t, "example-config", hub.file)
			changed, err := hub.change("# a change by hand\n" + was)
			require.ErrorContains(t, err, "holds a hash that is not the hash of this file; render the file again, then repeat the command")
			require.Empty(t, changed)
		})
	}
}

func TestAHalfLinkedOldHubPassesAsNeither(t *testing.T) {
	t.Parallel()
	unlinked := readGolden(t, "authorization-callout.golden")
	linked, err := natslayout.LinkOldHub(unlinked, newHubAddress)
	require.NoError(t, err)
	mapping, connection := pieceOf(t, linked, "\nmappings {", "\n}"), pieceOf(t, linked, "\nleafnodes {", "\n}")
	for name, row := range map[string]struct{ text, holds, lacks string }{
		"the mapping alone":    {without(t, linked, connection), "already holds the mapping", "lacks the connection"},
		"the connection alone": {without(t, linked, mapping), "already holds the connection", "lacks the mapping"},
		"linked":               {linked, "already holds the mapping", ""},
		"not linked":           {unlinked, "", "is not linked"},
		"another mapping":      {strings.Replace(linked, `"$JS.OLD.API.>": "$JS.API.>"`, `"$JS.OLD.API.>": ">"`, 1), "already holds the mapping", "in another form than LinkOldHub writes"},
		"another address":      {strings.Replace(linked, newHubAddress, "a:1/b", 1), "already holds the mapping", "in another form than LinkOldHub writes"},
	} {
		t.Run(name, func(t *testing.T) {
			if row.holds != "" {
				text, err := natslayout.LinkOldHub(row.text, newHubAddress)
				require.ErrorContains(t, err, row.holds)
				require.Empty(t, text)
			}
			if row.lacks != "" {
				text, err := natslayout.UnlinkOldHub(row.text)
				require.ErrorContains(t, err, row.lacks)
				require.Empty(t, text)
			}
		})
	}
	t.Run("a hub with accounts", func(t *testing.T) {
		_, err := natslayout.LinkOldHub(newHub(t), newHubAddress)
		require.ErrorContains(t, err, "declares accounts")
	})
	t.Run("no authorization block", func(t *testing.T) {
		_, err := natslayout.LinkOldHub("max_payload: 2MB\n", newHubAddress)
		require.ErrorContains(t, err, "authorization")
	})
}

func TestTheNewHubsAddressIsAHostAndAPort(t *testing.T) {
	t.Parallel()
	_, seed := linkPublicKey(t)
	unlinked := readGolden(t, "authorization-callout.golden")
	for _, address := range []string{"", "new-hub", ":7422", "new-hub:", "new-hub:0", "nats-leaf://new-hub:7422", seed + "@new-hub:7422", "a:" + seed + "@new-hub:7422", seed, "new-hub:7422\"", "new hub:7422", "new-hub:7422\n"} {
		linked, err := natslayout.LinkOldHub(unlinked, address)
		require.ErrorContains(t, err, "no host and port", "%q", address)
		require.NotContains(t, err.Error(), seed)
		require.Empty(t, linked)
	}
}

func TestTheMirrorsNamesOfTheOldHub(t *testing.T) {
	t.Parallel()
	require.Equal(t, "$JS.OLD.API", natslayout.OldHubAPI)
	require.Equal(t, "MIRROR.ENVOY_CI_EVENTS", natslayout.MirrorDelivery("ENVOY_CI_EVENTS"))
}
