//go:build natslive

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
	"unicode/utf8"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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

func text(args []any, i int) (string, error) {
	if s, ok := args[i].(string); ok {
		return s, nil
	}
	return "", fmt.Errorf("argument %d is %v, not a string", i, args[i])
}

func partition(args []any) (uint64, error) {
	n, ok := args[0].(float64)
	if !ok || n < 0 || n != float64(uint64(n)) {
		return 0, fmt.Errorf("argument %v is no partition number", args[0])
	}
	return uint64(n), nil
}

func oneText(build func(string) (string, error)) func([]any) (string, error) {
	return func(args []any) (string, error) {
		value, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return build(value)
	}
}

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

func threeTexts(build func(first, second, third string) (string, error)) func([]any) (string, error) {
	return func(args []any) (string, error) {
		first, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return twoTexts(func(second, third string) (string, error) { return build(first, second, third) })(args[1:])
	}
}

func fourTexts(build func(first, second, third, fourth string) (string, error)) func([]any) (string, error) {
	return func(args []any) (string, error) {
		first, err := text(args, 0)
		if err != nil {
			return "", err
		}
		return threeTexts(func(second, third, fourth string) (string, error) { return build(first, second, third, fourth) })(args[1:])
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
	"roleCallSubject":            threeTexts(native.RoleCallSubject),
	"roleHoldersSubject":         oneText(native.RoleHoldersSubject),
	"sessionServiceReplyPrefix":  twoTexts(native.SessionServiceReplyPrefix),
	"roleChainSubject":           twoTexts(native.RoleChainSubject),
	"roleChainReplyPrefix":       twoTexts(native.RoleChainReplyPrefix),
	"dispatchEndpointSubject":    twoTexts(native.DispatchEndpointSubject),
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
	"brokerWakeSubject":              oneText(native.BrokerWakeSubject),
	"noticeSubject":                  twoTexts(native.NoticeSubject),
	"mergeStateSubject":              fourTexts(native.MergeStateSubject),
	"dispatchAgentSubject":           twoTexts(native.DispatchAgentSubject),
}

var sessionIDBuilders = []string{
	"agentInputSubject",
	"agentSubject",
	"brokerWakeSubject",
	"contextSubject",
	"deadLetterSubject",
	"dispatchAgentSubject",
	"legacyPositionKeySubject",
	"mergeStateSubject",
	"nativePositionDirectGetSubject",
	"nativePositionKeySubject",
	"noticeSubject",
	"predecessorProgressKeySubject",
	"presenceKeySubject",
	"roleCallSubject",
	"sessionLiveSubject",
	"sessionMailboxSubject",
	"sessionReplyPrefix",
	"sessionServiceReplyPrefix",
	"sessionServiceSubject",
	"transferKeySubject",
}

type boundCase struct {
	Fn      string   `json:"fn"`
	Args    []string `json:"args"`
	Want    *string  `json:"want"`
	Refuses *bool    `json:"refuses"`
}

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
	atLeast(t, "builders", len(vectors.Builders), 56)
	atLeast(t, "refusals", len(vectors.Refused), 81)
	atLeast(t, "session ids", len(vectors.SessionIDs), 29)
	atLeast(t, "session-id bound cases", len(vectors.Bound.Native), 20)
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
		case row.Fn == "noticeSubject", row.Fn == "dispatchAgentSubject":
			if project != row.Args[0] || !ok {
				t.Errorf("SubjectProject(%q) = %q, %t; want the project %v it was built under", row.Want, project, ok, row.Args[0])
			}
		case strings.HasPrefix(row.Want, "notifications.envoy."), strings.HasPrefix(row.Want, "$KV."+native.TransfersBucket+"."):
			if project != contracts.NoProject || !ok {
				t.Errorf("SubjectProject(%q) = %q, %t; want no project", row.Want, project, ok)
			}
		case strings.HasPrefix(row.Want, "$KV."+native.PresenceBucket+"."), strings.HasPrefix(row.Want, "$KV."+native.PositionsBucket+"."):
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
	vectors.Refused = append(vectors.Refused,
		builderVector{Fn: "mergeStateSubject", Args: []any{"a\xffb", "widgets", "7", "ses_a"}},
		builderVector{Fn: "mergeStateSubject", Args: []any{"acme", "a\xffb", "7", "ses_a"}},
	)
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

func TestEachPerSessionSubjectParserAnswersTheSharedParserVectors(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Parsers []struct {
			Fn      string   `json:"fn"`
			Subject string   `json:"subject"`
			Want    []string `json:"want"`
		} `json:"parsers"`
		MergeStateBound []struct {
			Fill   string `json:"fill"`
			Repeat int    `json:"repeat"`
			Bytes  int    `json:"bytes"`
			Valid  bool   `json:"valid"`
		} `json:"merge_state_bound"`
		Bound struct {
			Fill    string `json:"fill"`
			Parsers []struct {
				Fn      string   `json:"fn"`
				Subject string   `json:"subject"`
				Want    []string `json:"want"`
			} `json:"parsers"`
		} `json:"session_id_bound"`
	}
	readVectors(t, "subjects", &vectors)
	atLeast(t, "parser rows", len(vectors.Parsers), 48)
	atLeast(t, "merge-state bound rows", len(vectors.MergeStateBound), 4)
	atLeast(t, "session-id bound parser rows", len(vectors.Bound.Parsers), 4)
	parsers := map[string]func(string) ([]string, bool){
		"parseBrokerWakeSubject":    brokerWake,
		"parseNoticeSubject":        notice,
		"parseMergeStateSubject":    mergeState,
		"parseDispatchAgentSubject": dispatchAgent,
	}
	accepted, refused := map[string]bool{}, map[string]bool{}
	for _, row := range vectors.Parsers {
		if row.Want != nil {
			accepted[row.Fn] = true
		} else {
			refused[row.Fn] = true
		}
		parse, ok := parsers[row.Fn]
		if !ok {
			t.Errorf("the shared vectors name a parser, %s, with no Go twin", row.Fn)
			continue
		}
		got, ok := parse(row.Subject)
		if ok != (row.Want != nil) || (ok && !slices.Equal(got, row.Want)) {
			t.Errorf("%s(%q) = %q, %t; want %q, %t", row.Fn, row.Subject, got, ok, row.Want, row.Want != nil)
		}
	}
	for _, fn := range slices.Sorted(maps.Keys(parsers)) {
		if !accepted[fn] || !refused[fn] {
			t.Errorf("the shared parser rows of %s hold an accepted row: %t, a refused row: %t; want both", fn, accepted[fn], refused[fn])
		}
	}
	bounded := map[string]bool{}
	for _, row := range vectors.Bound.Parsers {
		bounded[row.Fn] = true
		parse, ok := parsers[row.Fn]
		if !ok {
			t.Errorf("the shared vectors name a parser, %s, with no Go twin", row.Fn)
			continue
		}
		for _, bytes := range []int{native.NativeSessionIDMaxBytes, native.NativeSessionIDMaxBytes + 1} {
			sid := strings.Repeat(vectors.Bound.Fill, bytes)
			want := make([]string, len(row.Want))
			for i, token := range row.Want {
				want[i] = strings.ReplaceAll(token, "{sid}", sid)
			}
			accepted := bytes <= native.NativeSessionIDMaxBytes
			if got, ok := parse(strings.ReplaceAll(row.Subject, "{sid}", sid)); ok != accepted || (ok && !slices.Equal(got, want)) {
				t.Errorf("%s(%s) with a %d-byte session id = %t, or other tokens than its want's; want %t", row.Fn, row.Subject, bytes, ok, accepted)
			}
		}
	}
	for _, fn := range slices.Sorted(maps.Keys(parsers)) {
		if !bounded[fn] {
			t.Errorf("the shared session-id bound holds no parser row of %s", fn)
		}
	}
	valid := map[bool]bool{}
	for _, row := range vectors.MergeStateBound {
		valid[row.Valid] = true
		repo := strings.Repeat(row.Fill, row.Repeat)
		subject := "notifications.github._._.merge_state.ses_a.acme." + repo + ".7"
		if len(subject) != row.Bytes {
			t.Fatalf("merge-state vector: %d bytes, want %d", len(subject), row.Bytes)
		}
		built, err := native.MergeStateSubject("acme", repo, "7", "ses_a")
		if (err == nil) != row.Valid || (row.Valid && built != subject) {
			t.Errorf("MergeStateSubject at %d bytes = %q, %v; valid = %t", row.Bytes, built, err, row.Valid)
		}
		got, ok := mergeState(subject)
		if ok != row.Valid || (ok && !slices.Equal(got, []string{"acme", repo, "7", "ses_a"})) {
			t.Errorf("ParseMergeStateSubject at %d bytes = %t; want %t with the builder's tokens", row.Bytes, ok, row.Valid)
		}
	}
	if !valid[true] || !valid[false] {
		t.Errorf("the shared merge_state_bound rows hold a valid row: %t, an invalid row: %t; want both", valid[true], valid[false])
	}
}

func brokerWake(subject string) ([]string, bool) {
	sid, ok := native.ParseBrokerWakeSubject(subject)
	return []string{sid}, ok
}

func notice(subject string) ([]string, bool) {
	project, sid, ok := native.ParseNoticeSubject(subject)
	return []string{project, sid}, ok
}

func mergeState(subject string) ([]string, bool) {
	owner, repo, pullRequest, sid, ok := native.ParseMergeStateSubject(subject)
	return []string{owner, repo, pullRequest, sid}, ok
}

func dispatchAgent(subject string) ([]string, bool) {
	project, sid, ok := native.ParseDispatchAgentSubject(subject)
	return []string{project, sid}, ok
}

func buildersOf(vectors []builderVector, fn string) []builderVector {
	return slices.DeleteFunc(slices.Clone(vectors), func(row builderVector) bool { return row.Fn != fn })
}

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

func TestCatchupVisibilitySubjectVectors(t *testing.T) {
	t.Parallel()
	literalFamilyVectors(t, "catchupVisibilitySubject", "notifications.envoy.catchup.visibility", native.CatchupVisibilitySubject)
}

func TestAuthorityIndexSubjectVectors(t *testing.T) {
	t.Parallel()
	literalFamilyVectors(t, "authorityIndexSubject", "notifications.envoy.authority.index", native.AuthorityIndexSubject)
}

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

type sentLine struct {
	name  string
	text  string
	limit int
}

func clientLine(verb string, args ...string) string {
	return verb + " " + strings.Join(args, " ") + "\r\n"
}

const boundContext = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace"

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
	atLeast(t, "wakes", len(vectors.Wakes), 8)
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

func TestAPrivateWakeSubjectTakesTheLongestKeyThatFits(t *testing.T) {
	t.Parallel()
	shortest, err := listenerwire.ProjectWakeSubject("A", true)
	if err != nil {
		t.Fatal(err)
	}
	longest := strings.Repeat("A", native.SubjectMaxBytes-len(shortest)+1)
	if got, err := listenerwire.ProjectWakeSubject(longest, true); err != nil || len(got) != native.SubjectMaxBytes {
		t.Errorf("a key of %d bytes gives a subject of %d bytes, %v; want %d", len(longest), len(got), err, native.SubjectMaxBytes)
	}
	if got, err := listenerwire.ProjectWakeSubject(longest+"A", true); err == nil {
		t.Errorf("a key one byte longer gives a subject of %d bytes, want a refusal", len(got))
	}
}

type roleChainParse struct {
	Subject  string `json:"subject"`
	Caller   string `json:"caller"`
	Identity string `json:"identity"`
	Refused  bool   `json:"refused"`
}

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
	atLeast(t, "role chain parse cases", len(chain.Parse), 16)
	exported := []int{native.RoleChainIdentityMaxBytes, native.SubjectMaxBytes, native.NatsMaxControlLineBytes, native.NativeReplySuffixMaxBytes, native.NatsSizeFieldMaxDigits}
	if shared := []int{chain.IdentityMaxBytes, chain.SubjectMaxBytes, chain.ControlLineMaxBytes, chain.ReplySuffixMaxBytes, chain.SizeFieldMaxDigits}; !slices.Equal(exported, shared) {
		t.Errorf("RoleChainIdentityMaxBytes, SubjectMaxBytes, NatsMaxControlLineBytes, NativeReplySuffixMaxBytes, NatsSizeFieldMaxDigits = %v; want the shared %v", exported, shared)
	}

	multiByte := func(identity string, bytes int) bool {
		return len(identity) == bytes && len(identity) > utf8.RuneCountInString(identity)
	}
	for _, fn := range []string{"roleChainSubject", "roleChainReplyPrefix"} {
		built := buildersOf(vectors.Builders, fn)
		for _, caller := range []string{native.RoleChainCallerCatchup, native.RoleChainCallerListener} {
			at := slices.IndexFunc(built, func(row builderVector) bool {
				identity, _ := row.Args[1].(string)
				return row.Args[0] == caller && multiByte(identity, native.RoleChainIdentityMaxBytes)
			})
			if at < 0 {
				t.Errorf("the shared %s vectors build no %s identity of RoleChainIdentityMaxBytes, %d bytes, with fewer characters than bytes", fn, caller, native.RoleChainIdentityMaxBytes)
				continue
			}
			identity, _ := built[at].Args[1].(string)
			if !slices.ContainsFunc(buildersOf(vectors.Refused, fn), func(row builderVector) bool {
				refused, _ := row.Args[1].(string)
				return row.Args[0] == caller && strings.HasPrefix(refused, identity) && multiByte(refused, len(identity)+1)
			}) {
				t.Errorf("the shared %s refusals hold no %s identity one byte past the %d-byte identity at the bound, with fewer characters than bytes", fn, caller, len(identity))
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
