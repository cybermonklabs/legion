//go:build natslive

// The native subject vectors, packages/contracts/fixtures/envoy-native/subjects.json, which the
// TypeScript builders run too (src/envoy-native-subjects.test.ts). The file sits behind the
// natslive tag because the contracts' checks name the envoy-go natslive run as their proof.

package native_test

import (
	"encoding/json"
	"fmt"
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

var subjectBuilders = map[string]func(args []any) (string, error){
	"sessionMailboxSubject":      twoTexts(native.SessionMailboxSubject),
	"roleMailboxSubject":         twoTexts(native.RoleMailboxSubject),
	"sessionLiveSubject":         twoTexts(native.SessionLiveSubject),
	"repositoryAuthoritySubject": twoTexts(native.RepositoryAuthoritySubject),
	"contextSubject":             twoTexts(native.ContextSubject),
	"sessionReplyPrefix":         twoTexts(native.SessionReplyPrefix),
	"deadLetterSubject":          twoTexts(native.DeadLetterSubject),
	"sessionServiceSubject": func(args []any) (string, error) {
		verb, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return twoTexts(func(sid, ctx string) (string, error) { return native.SessionServiceSubject(verb, sid, ctx) })(args[1:])
	},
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
	"transferKeySubject":       oneText(native.TransferKeySubject),
	"presenceKeySubject":       twoTexts(native.PresenceKeySubject),
	"legacyPositionKeySubject": oneText(native.LegacyPositionKeySubject),
	"nativePositionKeySubject": twoTexts(native.NativePositionKeySubject),
	"daemonReadSubject":        oneText(native.DaemonReadSubject),
	"daemonReplyPrefix":        oneText(native.DaemonReplyPrefix),
	"agentSubject":             twoTexts(func(project, sid string) (string, error) { return contracts.AgentSubject(project, sid), nil }),
	"authorityPassSubject":     func([]any) (string, error) { return native.AuthorityPassSubject, nil },
	"agentInputCutSubject":     func([]any) (string, error) { return native.AgentInputCutSubject, nil },
}

// Every native subject is the one its vector names, each argument a vector refuses is refused,
// every native family and the transfer key subject answer no project while a presence or position
// key subject names no row of SubjectProject, a role mailbox holds its project as a token of its
// own, and a session id is one the vectors take.
func TestNativeSubjectVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Families   []string        `json:"families"`
		Builders   []builderVector `json:"builders"`
		Refused    []builderVector `json:"refused"`
		SessionIDs []struct {
			SID   string `json:"sid"`
			Valid bool   `json:"valid"`
		} `json:"sessionIds"`
	}
	readVectors(t, "subjects", &vectors)
	atLeast(t, "builders", len(vectors.Builders), 28)
	atLeast(t, "refusals", len(vectors.Refused), 27)
	atLeast(t, "session ids", len(vectors.SessionIDs), 20)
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
		if got := native.ValidSessionID(row.SID); got != row.Valid {
			t.Errorf("ValidSessionID(%q) = %t, want %t", row.SID, got, row.Valid)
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
