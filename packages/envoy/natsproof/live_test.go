package natsproof_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natsproof"
)

// Three servers that run the hub's file are proved: the open file, the closed one with the account of
// the link, the open one again, and after a reload that changed the file's own name alone, which each
// server then reports.
func TestLiveAccountsOfARightHubAreProved(t *testing.T) {
	t.Parallel()
	open := openText(t)
	r := startRig(t, open)
	r.requireProved(t)
	first, _ := r.proofs.proof(t)

	r.file = named(t, configMap, r.withUsers(t, closedText(t, open)))
	r.giveAll(t, r.file)
	r.requireProved(t)
	second, _ := r.proofs.proof(t)
	require.NotEqual(t, first, second)

	r.file = named(t, configMap, r.withUsers(t, open))
	r.giveAll(t, r.file)
	r.requireProved(t)
	again, _ := r.proofs.proof(t)
	require.Equal(t, first, again)

	r.file = named(t, "another-config", string(r.file))
	r.giveAll(t, r.file)
	r.requireProved(t)
}

// A hub that starts on its closed file has the listener of the link too, and an export with a time to
// answer in, neither of which a server reports. A hub of every account of the layout is proved as a
// small one is.
func TestLiveAccountsAreProvedInEachLayout(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"closed from the start": replacedOnce(t, closedText(t, openText(t)), `"service": "example.project-7.open"}`,
			`"service": "example.project-7.open", "response_type": "singleton", "response_threshold": "1m"}`) + "leafnodes {\n  port: -1\n}\n",
		"containment": golden(t, "authorization-containment.golden"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			startRig(t, text).requireProved(t)
		})
	}
}

// A hub in use has requests that cross into another account and are not answered yet. A server keeps an
// entry for each in the account that has to answer, which the hub's file does not hold. nats-server
// writes the type of such an entry as a number, which its own type of an import does not read.
func TestLiveAccountsThatHoldAnOpenAnswerAreProved(t *testing.T) {
	t.Parallel()
	const subject = "example.project-7.one"
	text := openText(t)
	seeds := map[string]string{}
	for _, account := range []string{"EXAMPLE_A", "EXAMPLE_B"} {
		seed, user := testnats.User(t)
		seeds[account] = seed
		text = replacedOnce(t, text, "  "+account+" {\n", fmt.Sprintf("  %s {\n    users: [\n      {\"nkey\": %q}\n    ]\n", account, user))
		text = replacedOnce(t, text, "auth_users: [", fmt.Sprintf("auth_users: [%q, ", user))
	}
	r := startRig(t, text)
	ctx := testwait.Context(t)
	responds := r.connect(t, seeds["EXAMPLE_A"])
	requests, err := responds.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, responds.FlushWithContext(ctx))
	asks := r.connect(t, seeds["EXAMPLE_B"])
	inbox := asks.NewRespInbox()
	answers, err := asks.SubscribeSync(inbox)
	require.NoError(t, err)
	require.NoError(t, asks.PublishRequest(subject, inbox, nil))
	request, err := requests.NextMsgWithContext(ctx)
	require.NoError(t, err)
	servers, err := r.read(ctx)
	require.NoError(t, err)
	require.Contains(t, string(servers[0].Accounts["EXAMPLE_A"]), `"responses":`)
	r.requireProved(t)
	require.NoError(t, request.Respond([]byte("an answer")))
	_, err = answers.NextMsgWithContext(ctx)
	require.NoError(t, err)
}

func edited(from, to string) func(t *testing.T, text string) string {
	return func(t *testing.T, text string) string { return replacedOnce(t, text, from, to) }
}

// One server of three runs other accounts and still names the hub's file. The comparison names that
// server, the account and the kind of what differs, whatever the other two run.
func TestLiveAccountsThatOneServerRunsOtherwiseAreFound(t *testing.T) {
	t.Parallel()
	const oneImport = `      {"service": {"account": "EXAMPLE_A", "subject": "example.project-7.one"}}` + "\n"
	const openExport = `      {"accounts": ["EXAMPLE_B"], "service": "example.project-7.open"}` + "\n"
	const sameExport = "  EXAMPLE_C {\n    exports: [\n      {\"accounts\": [\"EXAMPLE_B\"], \"service\": \"example.project-7.one\"}\n    ]\n  }\n"
	for group, rows := range map[string][]struct {
		name  string
		edit  func(t *testing.T, text string) string
		named []string
	}{
		"accounts and crossings": {
			{"an account too many", edited("  EXAMPLE_C {}\n", "  EXAMPLE_C {}\n  EXAMPLE_D {}\n"), []string{`has the account "EXAMPLE_D"`}},
			{"an account too few", edited("  EXAMPLE_C {}\n", ""), []string{`lacks the account "EXAMPLE_C"`}},
			{"an import too many", edited(oneImport, oneImport+strings.Replace(oneImport, ".one", ".two", 1)), []string{`"EXAMPLE_B" has 1 service import`}},
			{"an import too few", edited(oneImport, ""), []string{`"EXAMPLE_B" lacks 1 service import`}},
			{"an export too many", edited(openExport, openExport+`      {"stream": "example.project-7.more"}`+"\n"), []string{`"EXAMPLE_A" has 1 stream export`}},
			{"an export too few", edited(openExport, ""), []string{`"EXAMPLE_A" lacks 1 service export`}},
			{"an export to one more account", edited(`["EXAMPLE_B"], "service": "example.project-7.two"`, `["EXAMPLE_B", "EXAMPLE_C"], "service": "example.project-7.two"`), []string{`"EXAMPLE_A" lacks 1 service export of the file, has 1`}},
			{"an export with another kind of answer", edited(`"service": "example.project-7.two"`, `"response_type": "stream", "service": "example.project-7.two"`), []string{`"EXAMPLE_A" lacks 1 service export of the file, has 1`}},
			{"a crossing of one more machine", func(t *testing.T, text string) string {
				other := withMachine(t, text, "machine-9")
				requireOneDigest(t, []byte(text), []byte(other))
				return other
			}, []string{`"CLIENTS" has 1 stream import`, `"JETSTREAM" has 1 stream export`}},
			{"an import of the system account", func(t *testing.T, text string) string {
				text = replacedOnce(t, text, openExport, strings.Replace(openExport, `"EXAMPLE_B"`, `"EXAMPLE_B", "$SYS"`, 1))
				return replacedOnce(t, text, "  \"$SYS\" {\n", "  \"$SYS\" {\n    imports: [\n      {\"service\": {\"account\": \"EXAMPLE_A\", \"subject\": \"example.project-7.open\"}}\n    ]\n")
			}, []string{`"$SYS" has 1 service import`}},
		},
		"closed": {
			{"a crossing of the link too few", func(t *testing.T, text string) string {
				text = replacedOnce(t, text, `      {"service": "$JS.FC.EXAMPLE.*.*", "accounts": ["JETSTREAM"]}`+"\n", "")
				return replacedOnce(t, text, `      {"service": {"account": "HUB_LINK", "subject": "$JS.FC.EXAMPLE.*.*"}}`+"\n", "")
			}, []string{`"HUB_LINK" lacks 1 service export`, `"JETSTREAM" lacks 1 service import`}},
			{"a crossing of the link too many", edited(`      {"service": "$JS.FC.EXAMPLE.*.*", "accounts": ["JETSTREAM"]}`+"\n",
				`      {"service": "$JS.FC.EXAMPLE.*.*", "accounts": ["JETSTREAM"]}`+"\n"+`      {"stream": "MIRROR.OTHER.>", "accounts": ["JETSTREAM"]}`+"\n"), []string{`"HUB_LINK" has 1 stream export`}},
			{"a crossing to another account", edited(oneImport, strings.Replace(oneImport, "EXAMPLE_A", "EXAMPLE_C", 1)), []string{`"EXAMPLE_B" lacks 1 service import of the file, has 1`}},
		},
		"mappings and JetStream": {
			{"a mapping too many", edited(`"example.project-7.old": `, `"example.project-7.more": "example.new", "example.project-7.old": `), []string{`"EXAMPLE_A" has 1 mapping`}},
			{"a mapping too few", edited(`"example.project-7.old": "example.project-7.new", `, ""), []string{`"EXAMPLE_A" lacks 1 mapping`}},
			{"a mapping to another subject", edited(`"example.project-7.new"`, `"example.project-7.newer"`), []string{`"EXAMPLE_A" lacks 1 mapping of the file, has 1`}},
			{"a mapping of another weight", edited(`"weight": 30`, `"weight": 40`), []string{`"EXAMPLE_A" lacks 1 mapping of the file, has 1`}},
			{"a mapping of the global account", edited(`"example.project-7.moved"`, `"example.project-7.other"`), []string{`"$G" lacks 1 mapping of the file, has 1`}},
			{"JetStream too many", edited("  EXAMPLE_C {}\n", "  EXAMPLE_C {\n    jetstream: enabled\n  }\n"), []string{`"EXAMPLE_C"`, "jetstream_enabled"}},
			{"JetStream too few", edited("  EXAMPLE_B {\n    jetstream: enabled\n", "  EXAMPLE_B {\n"), []string{`"EXAMPLE_B"`, "jetstream_enabled"}},
		},
	} {
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			text := openText(t)
			if group == "closed" {
				text = closedText(t, replacedOnce(t, text, "  EXAMPLE_C {}\n", sameExport))
			}
			r := startRig(t, text)
			for _, row := range rows {
				other := row.edit(t, string(r.file))
				r.give(t, 2, []byte(other))
				err := r.requireRefused(t, r.hub(), true)
				for _, name := range append(row.named, `"n3"`) {
					require.Contains(t, err, name, row.name)
				}
				require.NotContains(t, err, `"n1"`, row.name)
				require.NotContains(t, err, `"n2"`, row.name)
				r.give(t, 2, r.file)
			}
			r.requireProved(t)
		})
	}
}

func inList(t *testing.T, text, account, list, row string) string {
	t.Helper()
	start := strings.Index(text, "\n  "+account+" {\n")
	require.Positive(t, start, "the account %s", account)
	at := strings.Index(text[start:], "    "+list+": [\n")
	require.Positive(t, at, "the %s of %s", list, account)
	at += start + len("    "+list+": [\n")
	return text[:at] + "      " + row + "\n" + text[at:]
}

func requireOneDigest(t *testing.T, one, other []byte) {
	t.Helper()
	want, err := natslayout.DeclaredGraphDigestOf(one)
	require.NoError(t, err)
	got, err := natslayout.DeclaredGraphDigestOf(other)
	require.NoError(t, err)
	require.Equal(t, want, got, "the digest leaves the row out")
}

// One error names every difference: both servers that differ, the first and the second, and on one of them
// each account. Every other difference here is on the third, so no server is left out unnoticed.
func TestLiveAccountsThatDifferOnTwoServersAreAllNamed(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	text := string(r.file)
	r.give(t, 0, []byte(replacedOnce(t, text, "  EXAMPLE_C {}\n", "")))
	several := replacedOnce(t, text, "  EXAMPLE_C {}\n", "  EXAMPLE_C {}\n  EXAMPLE_D {}\n")
	r.give(t, 1, []byte(replacedOnce(t, several, `"weight": 30`, `"weight": 40`)))
	err := r.requireRefused(t, r.hub(), true)
	for _, name := range []string{`"n1"`, `lacks the account "EXAMPLE_C"`, `"n2"`, `has the account "EXAMPLE_D"`, `"EXAMPLE_A" lacks 1 mapping`} {
		require.Contains(t, err, name)
	}
	require.NotContains(t, err, `"n3"`)
}

// A server that runs the accounts of the hub's file and names another one, or none, runs another file.
// It is read again until the caller's time ends, and then refused.
func TestLiveAccountsOfAServerThatNamesAnotherFileAreRefused(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	text := string(r.file)
	entry, err := natslayout.FileEntryOf(r.file)
	require.NoError(t, err)
	line := fmt.Sprintf("server_metadata: {%q: %q}\n", natslayout.FileEntryKey, entry)
	for name, row := range map[string]struct {
		file  []byte
		named string
	}{
		"no file":                {[]byte(replacedOnce(t, text, line, "")), "no file"},
		"an older file":          {named(t, configMap, "# an older text\n"+text), configMap},
		"another ConfigMap":      {named(t, "another-config", text), "another-config"},
		"an entry of no pattern": {[]byte(replacedOnce(t, text, entry, "project-7")), "no ConfigMap's name and hash"},
	} {
		r.give(t, 2, row.file)
		err := r.requireRefusedInTime(t, r.hub(), true)
		require.Contains(t, err, `"n3" (nats-server 2.`, name)
		require.Contains(t, err, "runs another file", name)
		require.Contains(t, err, row.named, name)
		require.NotContains(t, err, `"n1"`, name)
	}
}

// A server that names the hub's file before its first answer and another one after its last runs that
// other one. One that names them the other way round took the file while it was read. Neither ran the
// hub's file for the whole of the reading, however often it is read.
func TestLiveAccountsOfAServerThatLeavesTheFileAreRefused(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	older := named(t, configMap, "# an older text\n"+string(r.file))
	for _, row := range []struct {
		name          string
		before, after []byte
		differs       bool
		says          string
	}{
		{"after the last answer", r.file, older, true, `"n3" (nats-server 2.`},
		{"before the first answer", older, r.file, false, `"n3" took the hub's file while it was read`},
	} {
		t.Run(row.name, func(t *testing.T) {
			hub := r.hub()
			hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
				r.give(t, 2, row.before)
				return r.readAround(ctx, func() { r.give(t, 2, row.after) })
			}
			err := r.requireRefusedInTime(t, hub, row.differs)
			require.Contains(t, err, row.says)
			require.Equal(t, row.differs, strings.Contains(err, "runs another file"), err)
		})
	}
}

// A hub is not compared where one of its servers does not answer, nor where a server answers that the
// caller did not name. Neither says that anything differs. A server on another file is named beside one
// that does not answer.
func TestLiveAccountsOfAnotherSetOfServersAreNotCompared(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	t.Run("one that nobody named", func(t *testing.T) {
		r.servers = []string{"n1", "n2"}
		require.Contains(t, r.requireRefusedInTime(t, r.hub(), false), `"n3"`)
	})
	t.Run("one that does not answer", func(t *testing.T) {
		r.servers = []string{"n1", "n2", "n3"}
		r.cluster.Servers[1].Stop(t)
		require.Contains(t, r.requireRefusedInTime(t, r.hub(), false), `"n2" did not answer`)

		r.give(t, 2, named(t, configMap, "# an older text\n"+string(r.file)))
		refused := r.requireRefusedInTime(t, r.hub(), true)
		require.Regexp(t, `: "n3" \(nats-server 2\.[^;]* runs another file[^;]*; and could not compare: .*"n2" did not answer`, refused)
		require.NotContains(t, refused, `"n1" (nats-server`)
	})
}

// A server that takes the hub's file, leaves it for a moment or starts anew on it while Compare reads
// does not fail a good hub: the reading that it was in is not compared, and the next one is.
func TestLiveAccountsOfAServerThatIsAMomentLateAreReadAgain(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	text := string(r.file)
	older := named(t, configMap, "# an older text\n"+text)
	take := func(t *testing.T) { r.give(t, 2, r.file) }
	for _, row := range []struct {
		name          string
		first         []byte
		before, while func(t *testing.T)
	}{
		{"the file after the first reading", older, take, nil},
		{"the file between two answers", older, nil, take},
		{"another file between two answers", r.file, take, func(t *testing.T) { r.give(t, 2, older) }},
		{"a new start between two answers", r.file, nil, func(t *testing.T) {
			r.cluster.RestartMember(t, 2, string(r.file))
			r.cluster.AwaitReady(t)
		}},
	} {
		r.give(t, 2, row.first)
		hub, reads := r.hub(), 0
		hub.Read = func(ctx context.Context) ([]natscensus.ServerAccounts, error) {
			reads++
			if reads == 2 && row.before != nil {
				row.before(t)
			}
			if reads != 1 || row.while == nil {
				return r.read(ctx)
			}
			return r.readAround(ctx, func() { row.while(t) })
		}
		digest, err := natsproof.Prove(testwait.Context(t), hub, r.look())
		require.NoError(t, err, row.name)
		require.Equal(t, 2, reads, row.name)
		proof, _ := r.proofs.proof(t)
		require.Equal(t, digest, proof, row.name)
	}
}

// File A is proved. File B is written and one server does not take it. When file A comes back, no proof
// of it stands until every server runs it again.
func TestLiveAccountsOfAFileThatComesBackAreProvedAnew(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	r.requireProved(t)
	a := r.file
	r.file = named(t, configMap, replacedOnce(t, string(a), "  EXAMPLE_C {}\n", ""))
	r.give(t, 0, r.file)
	r.give(t, 1, r.file)
	r.requireRefusedInTime(t, r.hub(), true)
	r.file = a
	_, ok := r.proofs.proof(t)
	require.False(t, ok)
	r.requireRefusedInTime(t, r.hub(), true)
	r.giveAll(t, a)
	r.requireProved(t)
}

// Three servers that run a text whose entry was not renewed after a change do not make it the hub's
// file: the entry names the text of before.
func TestLiveAccountsOfAFileWhoseEntryWasNotRenewedAreNotCompared(t *testing.T) {
	t.Parallel()
	r := startRig(t, openText(t))
	r.requireProved(t)
	r.file = []byte(replacedOnce(t, string(r.file), "  EXAMPLE_C {}\n", "  EXAMPLE_C {}\n  EXAMPLE_D {}\n"))
	r.giveAll(t, r.file)
	require.Contains(t, r.requireRefused(t, r.hub(), false), natslayout.FileEntryKey)
	r.file = named(t, configMap, string(r.file))
	r.giveAll(t, r.file)
	r.requireProved(t)
}

// The server that reads the file in this process writes no line of a log: it would name crossings.
func TestLiveAccountsAreComparedWithoutALogLine(t *testing.T) {
	// Not parallel: it takes the process's standard output and error.
	r := startRig(t, openText(t))
	r.give(t, 2, []byte(replacedOnce(t, string(r.file), `"weight": 30`, `"weight": 40`)))
	path := filepath.Join(t.TempDir(), "output")
	output, err := os.Create(path)
	require.NoError(t, err)
	stdout, stderr, logged := os.Stdout, os.Stderr, log.Writer()
	os.Stdout, os.Stderr = output, output
	log.SetOutput(output)
	_, compared := natsproof.Compare(testwait.Context(t), r.hub(), r.look())
	os.Stdout, os.Stderr = stdout, stderr
	log.SetOutput(logged)
	require.NoError(t, output.Close())
	require.ErrorIs(t, compared, natsproof.ErrDiffers)
	text, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Empty(t, string(text))
}
