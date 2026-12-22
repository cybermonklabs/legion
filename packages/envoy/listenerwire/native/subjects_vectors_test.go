//go:build natslive

// The native subject vectors, packages/contracts/fixtures/envoy-native/subjects.json, which the
// TypeScript builders run too (src/envoy-native-subjects.test.ts). The file sits behind the
// natslive tag because the contracts' checks name the envoy-go natslive run as their proof.

package native_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// readVectors reads packages/contracts/fixtures/envoy-native/<name>.json into v: the vectors the
// TypeScript twins run too (src/envoy-native-*.test.ts), so a case added for either language is run
// by both and the two cannot drift apart.
func readVectors(t *testing.T, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", name+".json"))
	if err != nil {
		t.Fatalf("read the shared %s vectors: %v", name, err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode the shared %s vectors: %v", name, err)
	}
}

// atLeast fails t when a section holds fewer rows than it held when this was written: a read that
// finds a handful of them, or none, passes while covering nothing.
func atLeast(t *testing.T, section string, got, want int) {
	t.Helper()
	if got < want {
		t.Fatalf("the shared %s hold %d rows, want at least %d", section, got, want)
	}
}

type builderVector struct {
	Fn   string `json:"fn"`
	Args []any  `json:"args"`
	Want string `json:"want"`
}

// text is args[i] as a string, an error when the vector holds another type, which the Go builder's
// own type then refuses.
func text(args []any, i int) (string, error) {
	if s, ok := args[i].(string); ok {
		return s, nil
	}
	return "", fmt.Errorf("argument %d is %v, not a string", i, args[i])
}

// partition is args[0] as a partition, an error when the vector holds anything but a whole number.
func partition(args []any) (uint64, error) {
	n, ok := args[0].(float64)
	if !ok || n < 0 || n != float64(uint64(n)) {
		return 0, fmt.Errorf("argument %v is no partition number", args[0])
	}
	return uint64(n), nil
}

// oneText calls build with a vector's one string argument.
func oneText(build func(string) (string, error)) func([]any) (string, error) {
	return func(args []any) (string, error) {
		value, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return build(value)
	}
}

// twoTexts calls build with a vector's two string arguments: a context's session and id, a role's
// project and name, a repository's owner and name.
func twoTexts(build func(first, second string) (string, error)) func([]any) (string, error) {
	return func(args []any) (string, error) {
		first, err := text(args, 0)
		if err != nil {
			return "", err
		}
		second, err := text(args, 1)
		if err != nil {
			return "", err
		}
		return build(first, second)
	}
}

// threeTexts calls build with a vector's three string arguments: a verb, a session and a context; a
// successor's session and context and its predecessor; or an agent input's token, session and kind.
func threeTexts(build func(first, second, third string) (string, error)) func([]any) (string, error) {
	return func(args []any) (string, error) {
		first, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return twoTexts(func(second, third string) (string, error) { return build(first, second, third) })(args[1:])
	}
}

var subjectBuilders = map[string]func(args []any) (string, error){
	"sessionMailboxSubject":      twoTexts(native.SessionMailboxSubject),
	"roleMailboxSubject":         twoTexts(native.RoleMailboxSubject),
	"sessionLiveSubject":         twoTexts(native.SessionLiveSubject),
	"repositoryAuthoritySubject": twoTexts(native.RepositoryAuthoritySubject),
	"contextSubject":             twoTexts(native.ContextSubject),
	"sessionReplyPrefix":         twoTexts(native.SessionReplyPrefix),
	"deadLetterSubject":          twoTexts(native.DeadLetterSubject),
	"roleDeadLetterSubject":      twoTexts(native.RoleDeadLetterSubject),
	"sessionServiceSubject":      threeTexts(native.SessionServiceSubject),
	"roleCatchupSubject":         twoTexts(native.RoleCatchupSubject),
	"roleChainSubject":           twoTexts(native.RoleChainSubject),
	"roleChainReplyPrefix":       twoTexts(native.RoleChainReplyPrefix),
	"copyFenceSubject": func(args []any) (string, error) {
		p, err := partition(args)
		return native.CopyFenceSubject(p), err
	},
	"mailboxFenceSubject": func(args []any) (string, error) {
		p, err := partition(args)
		return native.MailboxFenceSubject(p), err
	},
	"transferKeySubject":             oneText(native.TransferKeySubject),
	"presenceKeySubject":             twoTexts(native.PresenceKeySubject),
	"legacyPositionKeySubject":       oneText(native.LegacyPositionKeySubject),
	"nativePositionKeySubject":       twoTexts(native.NativePositionKeySubject),
	"nativePositionDirectGetSubject": twoTexts(native.NativePositionDirectGetSubject),
	"predecessorProgressKeySubject":  threeTexts(native.PredecessorProgressKeySubject),
	"agentInputSubject":              threeTexts(native.AgentInputSubject),
	"daemonReadSubject":              oneText(native.DaemonReadSubject),
	"daemonReplyPrefix":              oneText(native.DaemonReplyPrefix),
	"agentSubject":                   twoTexts(func(project, sid string) (string, error) { return contracts.AgentSubject(project, sid), nil }),
	"authorityPassSubject":           func([]any) (string, error) { return native.AuthorityPassSubject, nil },
	"authorityIndexSubject":          func([]any) (string, error) { return native.AuthorityIndexSubject, nil },
	"agentInputCutSubject":           func([]any) (string, error) { return native.AgentInputCutSubject, nil },
	"catchupVisibilitySubject":       func([]any) (string, error) { return native.CatchupVisibilitySubject, nil },
}

// sessionIDBuilders are the builders that take a session id, each in the session_id_bound
// section: a builder added here without a case there, or a case of a builder gone, fails.
var sessionIDBuilders = []string{
	"agentInputSubject",
	"agentSubject",
	"contextSubject",
	"deadLetterSubject",
	"legacyPositionKeySubject",
	"nativePositionDirectGetSubject",
	"nativePositionKeySubject",
	"predecessorProgressKeySubject",
	"presenceKeySubject",
	"roleCatchupSubject",
	"sessionLiveSubject",
	"sessionMailboxSubject",
	"sessionReplyPrefix",
	"sessionServiceSubject",
	"transferKeySubject",
}

// boundCase is a builder of the session_id_bound section, whose arguments hold {sid}, a session id
// of the section's fill repeated, and whose want, where it has one, holds it the same way.
type boundCase struct {
	Fn      string   `json:"fn"`
	Args    []string `json:"args"`
	Want    *string  `json:"want"`
	Refuses *bool    `json:"refuses"`
}

// sessionIDBound is the session_id_bound section of the shared vectors: the two session-id bounds,
// the inputs from which both languages derive the native one, and a case of each builder that
// takes a session id.
type sessionIDBound struct {
	NativeMaxBytes          int         `json:"native_max_bytes"`
	LegacyMaxBytes          int         `json:"legacy_max_bytes"`
	ControlLineMaxBytes     int         `json:"control_line_max_bytes"`
	ReplySuffixMaxBytes     int         `json:"reply_suffix_max_bytes"`
	SizeFieldMaxDigits      int         `json:"size_field_max_digits"`
	SubscriptionIDMaxDigits int         `json:"subscription_id_max_digits"`
	Fill                    string      `json:"fill"`
	Native                  []boundCase `json:"native"`
	Legacy                  []boundCase `json:"legacy"`
}

// at is the case's subject for a session id of bytes bytes of fill.
func (c boundCase) at(fill string, bytes int) (string, error) {
	sid := strings.Repeat(fill, bytes)
	args := make([]any, len(c.Args))
	for i, arg := range c.Args {
		args[i] = strings.ReplaceAll(arg, "{sid}", sid)
	}
	build, ok := subjectBuilders[c.Fn]
	if !ok {
		return "", fmt.Errorf("the shared vectors name a builder, %s, with no Go twin", c.Fn)
	}
	return build(args)
}

// Every native subject is the one its vector names, each argument a vector refuses is refused,
// every native family and the transfer key subject answer no project while a presence or position
// key subject names no row of SubjectProject, a role mailbox holds its project as a token of its
// own, and a session id is one the vectors take on the native path and on the legacy path. The
// session-id bounds and the inputs of the native one are the shared ones (the native libraries'
// reply suffix of 66 bytes and nats-server's control line of 4,096 among them), and every builder
// that takes a session id has a case of the session_id_bound section, which
// TestNativeSessionIDBoundFitsEveryLine derives the native bound from. Each native builder takes a
// 254-byte session id and one at the bound, to its want and to at most SubjectMaxBytes, the
// presence key of the longest instance id among them, and refuses one a byte longer; the legacy
// key takes LegacySessionIDMaxBytes and refuses a byte more.
func TestNativeSubjectVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Families   []string        `json:"families"`
		Builders   []builderVector `json:"builders"`
		Refused    []builderVector `json:"refused"`
		SessionIDs []struct {
			SID    string `json:"sid"`
			Native bool   `json:"native"`
			Legacy bool   `json:"legacy"`
		} `json:"sessionIds"`
		Bound sessionIDBound `json:"session_id_bound"`
	}
	readVectors(t, "subjects", &vectors)
	atLeast(t, "builders", len(vectors.Builders), 31)
	atLeast(t, "refusals", len(vectors.Refused), 30)
	atLeast(t, "session ids", len(vectors.SessionIDs), 29)
	atLeast(t, "session-id bound cases", len(vectors.Bound.Native), 14)
	if got := native.Families(); !slices.Equal(got, vectors.Families) {
		t.Errorf("Families() = %q, want the shared %q", got, vectors.Families)
	}
	for _, row := range vectors.Builders {
		build, ok := subjectBuilders[row.Fn]
		if !ok {
			t.Errorf("the shared vectors name a builder, %s, with no Go twin", row.Fn)
			continue
		}
		got, err := build(row.Args)
		if err != nil || got != row.Want {
			t.Errorf("%s(%v) = %q, %v; want %q", row.Fn, row.Args, got, err, row.Want)
		}
		project, repo, ok := contracts.SubjectProject(row.Want)
		switch {
		case strings.HasPrefix(row.Want, "notifications.envoy."), strings.HasPrefix(row.Want, "$KV."+native.TransfersBucket+"."):
			if project != contracts.NoProject || !ok {
				t.Errorf("SubjectProject(%q) = %q, %t; want no project", row.Want, project, ok)
			}
		case strings.HasPrefix(row.Want, "$KV."+native.PresenceBucket+"."), strings.HasPrefix(row.Want, "$KV."+native.PositionsBucket+"."):
			// Only the transfer keys have a row; a row for these buckets fails here.
			if project != "" || repo != "" || ok {
				t.Errorf("SubjectProject(%q) = %q, %q, %t; want no row", row.Want, project, repo, ok)
			}
		case strings.HasPrefix(row.Want, "$KV."):
			t.Errorf("%s(%v) = %q, a key subject of a bucket this test names no SubjectProject answer for", row.Fn, row.Args, row.Want)
		}
		if row.Fn == "roleMailboxSubject" {
			if tokens := strings.Split(row.Want, "."); len(tokens) != 6 || tokens[4] != row.Args[0] {
				t.Errorf("role mailbox %q does not hold its project %v as its fifth token", row.Want, row.Args[0])
			}
		}
	}
	for _, row := range vectors.Refused {
		build, ok := subjectBuilders[row.Fn]
		if !ok {
			t.Errorf("the shared vectors name a builder, %s, with no Go twin", row.Fn)
			continue
		}
		if got, err := build(row.Args); err == nil {
			t.Errorf("%s(%v) = %q, want a refusal", row.Fn, row.Args, got)
		}
	}
	for _, row := range vectors.SessionIDs {
		if nativeOK, legacyOK := native.ValidNativeSessionID(row.SID), native.ValidLegacySessionID(row.SID); nativeOK != row.Native || legacyOK != row.Legacy {
			t.Errorf("ValidNativeSessionID, ValidLegacySessionID(%q) = %t, %t; want %t, %t", row.SID, nativeOK, legacyOK, row.Native, row.Legacy)
		}
	}

	bound := vectors.Bound
	exported := []int{native.NativeSessionIDMaxBytes, native.LegacySessionIDMaxBytes, native.NatsMaxControlLineBytes, native.NativeReplySuffixMaxBytes, native.NatsSizeFieldMaxDigits, native.NatsSubscriptionIDMaxDigits}
	if shared := []int{bound.NativeMaxBytes, bound.LegacyMaxBytes, bound.ControlLineMaxBytes, bound.ReplySuffixMaxBytes, bound.SizeFieldMaxDigits, bound.SubscriptionIDMaxDigits}; !slices.Equal(exported, shared) {
		t.Errorf("NativeSessionIDMaxBytes, LegacySessionIDMaxBytes, NatsMaxControlLineBytes, NativeReplySuffixMaxBytes, NatsSizeFieldMaxDigits, NatsSubscriptionIDMaxDigits = %v; want the shared %v", exported, shared)
	}
	if native.NativeReplySuffixMaxBytes != 66 || native.NatsMaxControlLineBytes != 4096 {
		t.Errorf("NativeReplySuffixMaxBytes, NatsMaxControlLineBytes = %d, %d; want 66, 4096", native.NativeReplySuffixMaxBytes, native.NatsMaxControlLineBytes)
	}
	named := map[string]bool{}
	for _, row := range append(slices.Clone(bound.Native), bound.Legacy...) {
		named[row.Fn] = true
	}
	if got := slices.Sorted(maps.Keys(named)); !slices.Equal(got, sessionIDBuilders) {
		t.Errorf("the session_id_bound cases name %q, want every builder that takes a session id, %q", got, sessionIDBuilders)
	}
	for _, row := range bound.Native {
		for _, bytes := range []int{native.LegacySessionIDMaxBytes + 1, native.NativeSessionIDMaxBytes} {
			got, err := row.at(bound.Fill, bytes)
			if err != nil || len(got) > native.SubjectMaxBytes {
				t.Errorf("%s at a %d-byte session id = %d bytes, %v; want at most %d", row.Fn, bytes, len(got), err, native.SubjectMaxBytes)
			}
			if want := row.Want; want != nil && got != strings.ReplaceAll(*want, "{sid}", strings.Repeat(bound.Fill, bytes)) {
				t.Errorf("%s at a %d-byte session id = %q, want %q", row.Fn, bytes, got, *want)
			}
		}
		if row.Refuses == nil || *row.Refuses {
			if got, err := row.at(bound.Fill, native.NativeSessionIDMaxBytes+1); err == nil {
				t.Errorf("%s at a session id a byte past the native bound = %d bytes, want a refusal", row.Fn, len(got))
			}
		}
	}
	for _, row := range bound.Legacy {
		got, err := row.at(bound.Fill, native.LegacySessionIDMaxBytes)
		if row.Want == nil || err != nil || got != strings.ReplaceAll(*row.Want, "{sid}", strings.Repeat(bound.Fill, native.LegacySessionIDMaxBytes)) {
			t.Errorf("%s at the legacy bound = %q, %v", row.Fn, got, err)
		}
		if got, err := row.at(bound.Fill, native.LegacySessionIDMaxBytes+1); err == nil {
			t.Errorf("%s a byte past the legacy bound = %q, want a refusal", row.Fn, got)
		}
	}
	for _, family := range vectors.Families {
		subject := strings.TrimSuffix(family, ">") + "x"
		if !strings.HasSuffix(family, ">") {
			subject = family
		}
		if project, _, ok := contracts.SubjectProject(subject); project != contracts.NoProject || !ok {
			t.Errorf("SubjectProject(%q) = %q, %t; want no project", subject, project, ok)
		}
	}
}

// buildersOf is the rows of vectors whose builder is fn.
func buildersOf(vectors []builderVector, fn string) []builderVector {
	return slices.DeleteFunc(slices.Clone(vectors), func(row builderVector) bool { return row.Fn != fn })
}

// Every role dead-letter subject of the shared vectors holds r, its project and its role after
// DeadLetterPrefix, three tokens, and every session dead-letter subject holds its session and
// context, two, a session id r's included, so notifications.envoy.deadletter.r.*.* and
// notifications.envoy.deadletter.*.* match no common subject. Each subject is built here from its
// vector's arguments, so a builder that drops the r token fails here and not only at its vector.
// Both forms answer no project through the dead-letter family's one row of contracts.SubjectProject.
// The vectors also hold a role whose subject is SubjectMaxBytes and refuse that role a byte longer,
// so the refusal is the whole-subject bound's.
func TestRoleDeadLetterSubjectsAreDisjointFromSessionSubjects(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Builders []builderVector `json:"builders"`
		Refused  []builderVector `json:"refused"`
	}
	readVectors(t, "subjects", &vectors)
	roles := buildersOf(vectors.Builders, "roleDeadLetterSubject")
	sessions := buildersOf(vectors.Builders, "deadLetterSubject")
	atLeast(t, "role dead-letter subjects", len(roles), 3)
	if !slices.ContainsFunc(sessions, func(row builderVector) bool { return row.Args[0] == "r" }) {
		t.Errorf("the shared session dead-letter subjects hold none of the session id r")
	}
	for _, row := range slices.Concat(roles, sessions) {
		var want []string
		if row.Fn == "roleDeadLetterSubject" {
			want = []string{"r"}
		}
		for _, arg := range row.Args {
			token, _ := arg.(string)
			want = append(want, token)
		}
		subject, err := subjectBuilders[row.Fn](row.Args)
		rest, under := strings.CutPrefix(subject, native.DeadLetterPrefix)
		if got := strings.Split(rest, "."); err != nil || !under || !slices.Equal(got, want) {
			t.Errorf("%s(%v) = %q, %v; want the tokens %q after %s", row.Fn, row.Args, subject, err, want, native.DeadLetterPrefix)
		}
		if project, repo, ok := contracts.SubjectProject(subject); project != contracts.NoProject || repo != "" || !ok {
			t.Errorf("SubjectProject(%q) = %q, %q, %t; want no project", subject, project, repo, ok)
		}
	}
	var rows []string
	for _, family := range contracts.SubjectProjectFamilies() {
		if strings.HasPrefix(family, native.DeadLetterPrefix) {
			rows = append(rows, family)
		}
	}
	if want := []string{native.DeadLetterPrefix + ">"}; !slices.Equal(rows, want) {
		t.Errorf("the SubjectProject rows under %s are %q, want the one %q", native.DeadLetterPrefix, rows, want)
	}

	longest := slices.IndexFunc(roles, func(row builderVector) bool { return len(row.Want) == native.SubjectMaxBytes })
	if longest < 0 {
		t.Fatalf("no shared role dead-letter subject is %d bytes", native.SubjectMaxBytes)
	}
	project := roles[longest].Args[0]
	role, _ := roles[longest].Args[1].(string)
	longer := slices.IndexFunc(vectors.Refused, func(row builderVector) bool {
		if row.Fn != "roleDeadLetterSubject" {
			return false
		}
		refused, _ := row.Args[1].(string)
		return row.Args[0] == project && strings.HasPrefix(refused, role) && len(refused) == len(role)+1
	})
	if longer < 0 {
		t.Errorf("the shared refusals hold no role dead-letter subject of %v with a role one byte past the %d-byte role whose subject is %d bytes", project, len(role), native.SubjectMaxBytes)
	}
}

// The catch-up visibility subject is one literal subject with no token after it, a family of its
// own that contracts.SubjectProject names as it is and reads as no project.
func TestCatchupVisibilitySubjectVectors(t *testing.T) {
	t.Parallel()
	literalFamilyVectors(t, "catchupVisibilitySubject", "notifications.envoy.catchup.visibility", native.CatchupVisibilitySubject)
}

// The authority index subject is one literal subject with no token after it, a family of its own
// that contracts.SubjectProject names as it is and reads as no project, as the pass subject is.
func TestAuthorityIndexSubjectVectors(t *testing.T) {
	t.Parallel()
	literalFamilyVectors(t, "authorityIndexSubject", "notifications.envoy.authority.index", native.AuthorityIndexSubject)
}

// literalFamilyVectors holds the one shared vector of builder fn to want, the subject constant to
// it, and the subject to a native family of its own with a SubjectProject row answering no project.
func literalFamilyVectors(t *testing.T, fn, want, constant string) {
	t.Helper()
	var vectors struct {
		Families []string        `json:"families"`
		Builders []builderVector `json:"builders"`
	}
	readVectors(t, "subjects", &vectors)
	rows := buildersOf(vectors.Builders, fn)
	if len(rows) != 1 || rows[0].Want != want {
		t.Fatalf("the shared %s vectors are %+v, want one of %s", fn, rows, want)
	}
	if got, err := subjectBuilders[fn](rows[0].Args); err != nil || got != want || constant != want {
		t.Errorf("%s = %q, %v, and its constant %q; want %q", fn, got, err, constant, want)
	}
	if !slices.Contains(vectors.Families, want) || !slices.Contains(native.Families(), want) {
		t.Errorf("%q is not among the shared families %q and Families() %q", want, vectors.Families, native.Families())
	}
	if !slices.Contains(contracts.SubjectProjectFamilies(), want) {
		t.Errorf("contracts.SubjectProject has no row of its own for %q", want)
	}
	if project, repo, ok := contracts.SubjectProject(want); project != contracts.NoProject || repo != "" || !ok {
		t.Errorf("SubjectProject(%q) = %q, %q, %t; want no project", want, project, repo, ok)
	}
}

// sentLine is one subject or one whole protocol line a session's client sends, and its limit.
type sentLine struct {
	name  string
	text  string
	limit int
}

// clientLine is one whole protocol line a client sends: its verb, each argument after a space, and
// the closing CRLF.
func clientLine(verb string, args ...string) string {
	return verb + " " + strings.Join(args, " ") + "\r\n"
}

// boundContext is the context id of the reply prefixes the bound's lines carry.
const boundContext = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace"

// sentAt is what a session's client sends for a session id of bytes bytes of the fill: each
// session subject the bound's native cases build, the reply subject (the session's reply prefix and
// suffix) and each PUB, HPUB and SUB line that carries them, each size field size and the
// subscription id subscriptionID. Past NativeSessionIDMaxBytes the builders refuse the session id,
// so each subject is the one at the bound with the longer session id put in by string. A builder
// that refuses a session id at or below the bound is an entry no limit admits, as in the
// TypeScript twin.
func sentAt(t *testing.T, bound sessionIDBound, bytes int, suffix, size, subscriptionID string) []sentLine {
	t.Helper()
	at := min(bytes, native.NativeSessionIDMaxBytes)
	atBound := strings.Repeat(bound.Fill, native.NativeSessionIDMaxBytes)
	withSID := func(built string) string {
		if bytes <= native.NativeSessionIDMaxBytes {
			return built
		}
		return strings.Replace(built, atBound, strings.Repeat(bound.Fill, bytes), 1)
	}
	prefix, err := native.SessionReplyPrefix(strings.Repeat(bound.Fill, at), boundContext)
	if err != nil {
		t.Fatalf("SessionReplyPrefix at a %d-byte session id: %v", at, err)
	}
	reply := withSID(prefix) + suffix
	limit := native.NatsMaxControlLineBytes
	sent := []sentLine{{"the reply subject", reply, native.SubjectMaxBytes}}
	for _, row := range bound.Native {
		name := row.Fn + "(" + strings.Join(row.Args, ", ") + ")"
		built, err := row.at(bound.Fill, at)
		if err != nil {
			// A builder that refuses a session id at or below the bound is an entry no limit admits.
			sent = append(sent, sentLine{fmt.Sprintf("%s refused at %d bytes (%v)", name, at, err), "x", 0})
			continue
		}
		subject := withSID(built)
		sent = append(sent,
			sentLine{name, subject, native.SubjectMaxBytes},
			sentLine{"PUB of " + name, clientLine("PUB", subject, reply, size), limit},
			sentLine{"HPUB of " + name, clientLine("HPUB", subject, reply, size, size), limit},
			sentLine{"SUB of " + name, clientLine("SUB", subject, subscriptionID), limit},
		)
	}
	return append(sent, sentLine{"SUB of the reply subject", clientLine("SUB", reply, subscriptionID), limit})
}

// The native session-id bound fits every subject and every line a session's client sends, and is
// the largest that does. Each line is measured whole: its verb, its spaces and its closing CRLF, a
// few bytes more than the argument nats-server measures against its max_control_line. The inputs
// are built as their sources build them: the native libraries' reply suffix (a dot and a 128-bit
// hexadecimal inbox id, then a dot and a request id of the same form), within which nats.go's own
// request reply falls; nats-server's largest size field, 999,999,999 (parseSize reads at most nine
// digits); and nats.go's largest subscription id, the largest int64. The bound is derived from the
// two limits with the builders: each subject's, reply subject's and line's length at a one-byte
// and a two-byte session id gives what each byte of the id adds, and so the longest id for which it
// fits its limit. The least is NativeSessionIDMaxBytes, below 3,926 and at least 254. At it every
// subject and whole line fits, a presence put's request on the presence key of the longest
// instance id among them; one byte past it every native builder refuses the session id, and the
// same subjects and lines built by string break a limit, so the bound is the largest that fits.
func TestNativeSessionIDBoundFitsEveryLine(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Bound sessionIDBound `json:"session_id_bound"`
	}
	readVectors(t, "subjects", &vectors)
	bound := vectors.Bound
	atLeast(t, "session-id bound cases", len(bound.Native), 14)

	suffix := "." + strings.Repeat("a", 32) + "." + strings.Repeat("b", 32)
	size := "999999999"
	subscriptionID := strconv.FormatInt(math.MaxInt64, 10)
	if len(suffix) != native.NativeReplySuffixMaxBytes || len(size) != native.NatsSizeFieldMaxDigits || len(subscriptionID) != native.NatsSubscriptionIDMaxDigits {
		t.Errorf("the native reply suffix, the largest size field and the largest subscription id are %d, %d and %d bytes; want NativeReplySuffixMaxBytes %d, NatsSizeFieldMaxDigits %d and NatsSubscriptionIDMaxDigits %d",
			len(suffix), len(size), len(subscriptionID), native.NativeReplySuffixMaxBytes, native.NatsSizeFieldMaxDigits, native.NatsSubscriptionIDMaxDigits)
	}
	prefix, err := native.SessionReplyPrefix(bound.Fill, boundContext)
	if err != nil {
		t.Fatal(err)
	}
	goReply := (&natsgo.Conn{Opts: natsgo.Options{InboxPrefix: prefix}}).NewRespInbox()
	if !strings.HasPrefix(goReply, prefix+".") || len(goReply)-len(prefix) > native.NativeReplySuffixMaxBytes {
		t.Errorf("nats.go's request reply under %q is %q, a suffix of %d bytes; want one of at most NativeReplySuffixMaxBytes %d", prefix, goReply, len(goReply)-len(prefix), native.NativeReplySuffixMaxBytes)
	}

	one := sentAt(t, bound, 1, suffix, size, subscriptionID)
	two := sentAt(t, bound, 2, suffix, size, subscriptionID)
	derived := -1
	for i, line := range one {
		if perByte := len(two[i].text) - len(line.text); perByte > 0 {
			if longest := (line.limit-len(line.text))/perByte + 1; derived < 0 || longest < derived {
				derived = longest
			}
		}
	}
	if derived != native.NativeSessionIDMaxBytes || derived != bound.NativeMaxBytes {
		t.Errorf("the largest session id for which every subject fits %d bytes and every whole line %d is %d; want NativeSessionIDMaxBytes %d and the shared %d",
			native.SubjectMaxBytes, native.NatsMaxControlLineBytes, derived, native.NativeSessionIDMaxBytes, bound.NativeMaxBytes)
	}
	if native.NativeSessionIDMaxBytes >= 3926 || native.NativeSessionIDMaxBytes < native.LegacySessionIDMaxBytes+1 {
		t.Errorf("NativeSessionIDMaxBytes = %d; want below 3926 and at least %d", native.NativeSessionIDMaxBytes, native.LegacySessionIDMaxBytes+1)
	}

	presencePut := ""
	for _, row := range bound.Native {
		if row.Fn == "presenceKeySubject" && len(row.Args) == 2 && len(row.Args[1]) == native.PresenceClientInstanceIDMaxBytes {
			presencePut = "HPUB of " + row.Fn + "(" + strings.Join(row.Args, ", ") + ")"
		}
	}
	atTheBound := sentAt(t, bound, native.NativeSessionIDMaxBytes, suffix, size, subscriptionID)
	if !slices.ContainsFunc(atTheBound, func(line sentLine) bool { return presencePut != "" && line.name == presencePut }) {
		t.Errorf("no presence put's request line on the presence key of a %d-byte instance id", native.PresenceClientInstanceIDMaxBytes)
	}
	for _, line := range atTheBound {
		if len(line.text) > line.limit {
			t.Errorf("%s at the bound, measured whole with its verb, spaces and CRLF, is %d bytes; want at most %d", line.name, len(line.text), line.limit)
		}
	}
	for _, row := range bound.Native {
		if row.Refuses != nil && !*row.Refuses {
			continue
		}
		if got, err := row.at(bound.Fill, native.NativeSessionIDMaxBytes+1); err == nil {
			t.Errorf("%s at a session id a byte past the bound = %d bytes, want a refusal", row.Fn, len(got))
		}
	}
	broken := 0
	for _, line := range sentAt(t, bound, native.NativeSessionIDMaxBytes+1, suffix, size, subscriptionID) {
		if len(line.text) > line.limit {
			broken++
		}
	}
	if broken == 0 {
		t.Errorf("one byte past NativeSessionIDMaxBytes %d every subject and every whole line still fits its limit; the bound is not the largest that fits", native.NativeSessionIDMaxBytes)
	}
}

// A project's wake lane goes through LegionProjectToken: INFRA wakes on
// notifications.legion.infra.wake and cybermonklabs/legion on
// notifications.legion.cybermonklabslegion.wake, and a private project keeps its private.<P>.
// prefix before that subject.
func TestLegionWakeSubjectVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Wakes []struct {
			Project string `json:"project"`
			Private bool   `json:"private"`
			Want    string `json:"want"`
			Refused bool   `json:"refused"`
		} `json:"wakes"`
	}
	readVectors(t, "subjects", &vectors)
	atLeast(t, "wakes", len(vectors.Wakes), 7)
	for _, row := range vectors.Wakes {
		got, err := listenerwire.ProjectWakeSubject(row.Project, row.Private)
		switch {
		case row.Refused && err == nil:
			t.Errorf("ProjectWakeSubject(%q, %t) = %q, want a refusal", row.Project, row.Private, got)
		case !row.Refused && (err != nil || got != row.Want):
			t.Errorf("ProjectWakeSubject(%q, %t) = %q, %v; want %q", row.Project, row.Private, got, err, row.Want)
		}
	}
}

// roleChainParse is a parse case of the role_chain section: a subject ParseRoleChainSubject reads
// back to its caller and identity, or one it refuses.
type roleChainParse struct {
	Subject  string `json:"subject"`
	Caller   string `json:"caller"`
	Identity string `json:"identity"`
	Refused  bool   `json:"refused"`
}

// The chain endpoint's subjects, the twin of describe("TestRoleChainSubjectVectors") in
// src/envoy-native-subjects.test.ts. The role_chain section's identity bound and the inputs that
// twin derives it from are the generated ones. For each builder and each caller the vectors build
// an identity at the bound and refuse that identity a byte longer, so the refusal is the bound's.
// ParseRoleChainSubject reads each request subject the vectors build back to its caller and
// identity, refuses each parse case the vectors refuse, and refuses each request subject built by
// string from a refused row's arguments, so it refuses whatever the builders refuse.
func TestRoleChainSubjectVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Builders  []builderVector `json:"builders"`
		Refused   []builderVector `json:"refused"`
		RoleChain struct {
			IdentityMaxBytes    int              `json:"identity_max_bytes"`
			SubjectMaxBytes     int              `json:"subject_max_bytes"`
			ControlLineMaxBytes int              `json:"control_line_max_bytes"`
			ReplySuffixMaxBytes int              `json:"reply_suffix_max_bytes"`
			SizeFieldMaxDigits  int              `json:"size_field_max_digits"`
			Parse               []roleChainParse `json:"parse"`
		} `json:"role_chain"`
	}
	readVectors(t, "subjects", &vectors)
	chain := vectors.RoleChain
	atLeast(t, "role chain parse cases", len(chain.Parse), 12)
	exported := []int{native.RoleChainIdentityMaxBytes, native.SubjectMaxBytes, native.NatsMaxControlLineBytes, native.NativeReplySuffixMaxBytes, native.NatsSizeFieldMaxDigits}
	if shared := []int{chain.IdentityMaxBytes, chain.SubjectMaxBytes, chain.ControlLineMaxBytes, chain.ReplySuffixMaxBytes, chain.SizeFieldMaxDigits}; !slices.Equal(exported, shared) {
		t.Errorf("RoleChainIdentityMaxBytes, SubjectMaxBytes, NatsMaxControlLineBytes, NativeReplySuffixMaxBytes, NatsSizeFieldMaxDigits = %v; want the shared %v", exported, shared)
	}

	for _, fn := range []string{"roleChainSubject", "roleChainReplyPrefix"} {
		for _, caller := range []string{native.RoleChainCallerCatchup, native.RoleChainCallerFanout} {
			built := buildersOf(vectors.Builders, fn)
			at := slices.IndexFunc(built, func(row builderVector) bool {
				identity, _ := row.Args[1].(string)
				return row.Args[0] == caller && len(identity) == native.RoleChainIdentityMaxBytes
			})
			if at < 0 {
				t.Errorf("the shared %s vectors build no %s identity of RoleChainIdentityMaxBytes, %d bytes", fn, caller, native.RoleChainIdentityMaxBytes)
				continue
			}
			identity, _ := built[at].Args[1].(string)
			if !slices.ContainsFunc(buildersOf(vectors.Refused, fn), func(row builderVector) bool {
				refused, _ := row.Args[1].(string)
				return row.Args[0] == caller && strings.HasPrefix(refused, identity) && len(refused) == len(identity)+1
			}) {
				t.Errorf("the shared %s refusals hold no %s identity one byte past the %d-byte identity at the bound", fn, caller, len(identity))
			}
		}
	}

	for _, row := range chain.Parse {
		caller, identity, ok := native.ParseRoleChainSubject(row.Subject)
		if ok == row.Refused || caller != row.Caller || identity != row.Identity {
			t.Errorf("ParseRoleChainSubject(%q) = %q, %q, %t; want %q, %q, %t", row.Subject, caller, identity, ok, row.Caller, row.Identity, !row.Refused)
		}
	}
	for _, row := range buildersOf(vectors.Builders, "roleChainSubject") {
		if caller, identity, ok := native.ParseRoleChainSubject(row.Want); !ok || caller != row.Args[0] || identity != row.Args[1] {
			t.Errorf("ParseRoleChainSubject(%q) = %q, %q, %t; want %v, %v, true", row.Want, caller, identity, ok, row.Args[0], row.Args[1])
		}
	}
	for _, row := range buildersOf(vectors.Refused, "roleChainSubject") {
		caller, _ := row.Args[0].(string)
		identity, _ := row.Args[1].(string)
		subject := native.RoleServicePrefix + native.RoleChainVerb + "." + caller + "." + identity
		if gotCaller, gotIdentity, ok := native.ParseRoleChainSubject(subject); ok {
			t.Errorf("ParseRoleChainSubject(%q) = %q, %q, true, the subject of the refused %s(%v); want a refusal", subject, gotCaller, gotIdentity, row.Fn, row.Args)
		}
	}
}
