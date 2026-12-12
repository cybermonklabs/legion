//go:build natslive

// The native subject vectors, packages/contracts/fixtures/envoy-native/subjects.json, which the
// TypeScript builders run too (src/envoy-native-subjects.test.ts). The file sits behind the
// natslive tag because the contracts' checks name the envoy-go natslive run as their proof.

package native_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
	"sessionServiceSubject":      threeTexts(native.SessionServiceSubject),
	"roleSessionSubject": func(args []any) (string, error) {
		verb, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return twoTexts(func(sid, ctx string) (string, error) {
			return native.RoleSessionSubject(native.RoleSessionVerb(verb), sid, ctx)
		})(args[1:])
	},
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
	"agentInputCutSubject":           func([]any) (string, error) { return native.AgentInputCutSubject, nil },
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
// native session-id bound is computed from the builders: each session subject's length at a
// one-byte and a two-byte session id gives what each byte of the id adds, and so the longest id
// for which it fits SubjectMaxBytes; a digest key adds nothing and bounds nothing. The least is
// NativeSessionIDMaxBytes, so a builder whose subject grows fails here, and so does a bound taken
// from the session mailbox subject alone, 3,931 bytes. Each native builder takes a 254-byte session
// id and one at the bound, to its want and to at most SubjectMaxBytes, the presence key of the
// longest instance id among them, and refuses one a byte longer; the legacy key takes
// LegacySessionIDMaxBytes and refuses a byte more.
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
		Bound struct {
			NativeMaxBytes int         `json:"native_max_bytes"`
			LegacyMaxBytes int         `json:"legacy_max_bytes"`
			Fill           string      `json:"fill"`
			Native         []boundCase `json:"native"`
			Legacy         []boundCase `json:"legacy"`
		} `json:"session_id_bound"`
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
	if native.NativeSessionIDMaxBytes != bound.NativeMaxBytes || native.LegacySessionIDMaxBytes != bound.LegacyMaxBytes || native.NativeSessionIDMaxBytes > 3926 {
		t.Errorf("NativeSessionIDMaxBytes, LegacySessionIDMaxBytes = %d, %d; want the shared %d, %d, the native at most 3926",
			native.NativeSessionIDMaxBytes, native.LegacySessionIDMaxBytes, bound.NativeMaxBytes, bound.LegacyMaxBytes)
	}
	named := map[string]bool{}
	for _, row := range append(slices.Clone(bound.Native), bound.Legacy...) {
		named[row.Fn] = true
	}
	if got := slices.Sorted(maps.Keys(named)); !slices.Equal(got, sessionIDBuilders) {
		t.Errorf("the session_id_bound cases name %q, want every builder that takes a session id, %q", got, sessionIDBuilders)
	}
	computed := -1
	for _, row := range bound.Native {
		one, errOne := row.at(bound.Fill, 1)
		two, errTwo := row.at(bound.Fill, 2)
		if errOne != nil || errTwo != nil {
			t.Errorf("%s at a one- and a two-byte session id: %v, %v", row.Fn, errOne, errTwo)
			continue
		}
		if perByte := len(two) - len(one); perByte > 0 {
			if longest := (native.SubjectMaxBytes-len(one))/perByte + 1; computed < 0 || longest < computed {
				computed = longest
			}
		}
	}
	if computed != native.NativeSessionIDMaxBytes {
		t.Errorf("the largest session id for which every session subject fits %d bytes is %d, want NativeSessionIDMaxBytes %d", native.SubjectMaxBytes, computed, native.NativeSessionIDMaxBytes)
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
