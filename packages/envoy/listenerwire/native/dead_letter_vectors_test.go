//go:build natslive

package native_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestDeadLetterVectors(t *testing.T) {
	var vectors struct {
		Records []struct {
			Name     string
			Record   json.RawMessage
			JSON     string
			Identity string
		}
		Invalid []struct {
			Name, JSON, Reason string
			Splice             *byteSplice
		}
	}
	readVectors(t, "dead-letter", &vectors)
	identities := make([]string, len(vectors.Records))
	for i, row := range vectors.Records {
		t.Run(row.Name, func(t *testing.T) {
			got, err := native.DecodeDeadLetter([]byte(row.JSON))
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := native.EncodeDeadLetter(got)
			if err != nil || string(encoded) != row.JSON {
				t.Fatalf("EncodeDeadLetter = %s, %v; want %s", encoded, err, row.JSON)
			}
			var want, actual any
			if err := json.Unmarshal(row.Record, &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(encoded, &actual); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actual, want) {
				t.Fatalf("record = %#v; want %#v", actual, want)
			}
			identity, err := native.DeadLetterIdentity(got)
			if err != nil || identity != row.Identity {
				t.Fatalf("DeadLetterIdentity = %q, %v; want %q", identity, err, row.Identity)
			}
			identities[i] = identity
		})
	}
	if identities[2] == identities[3] || identities[2] != identities[4] {
		t.Fatalf("inherited identities collide or repeat changes: %q", identities)
	}
	for _, row := range vectors.Invalid {
		t.Run(row.Name, func(t *testing.T) {
			if got, err := native.DecodeDeadLetter(spliced(row.JSON, row.Splice)); !refusedFor(err, row.Reason) {
				t.Fatalf("DecodeDeadLetter = %+v, %v; want a refusal %s", got, err, row.Reason)
			}
		})
	}
}

var holderKeys = []string{"holder", "holder_epoch"}

func TestRoleDeadLetterVectors(t *testing.T) {
	type refusal struct{ Name, JSON, Reason string }
	var vectors struct {
		Records []struct {
			Name   string
			Record json.RawMessage
			JSON   string
		}
		Role struct {
			OneCopy    [2]string `json:"one_copy"`
			TwoCopies  [2]string `json:"two_copies"`
			Invalid    []refusal `json:"invalid"`
			Recipients []refusal `json:"recipients"`
		} `json:"role"`
	}
	readVectors(t, "dead-letter", &vectors)
	records := map[string]map[string]any{}
	identities := map[string]string{}
	roles := 0
	for _, row := range vectors.Records {
		got, err := native.DecodeDeadLetter([]byte(row.JSON))
		if err != nil {
			t.Fatalf("%s: %v", row.Name, err)
		}
		identity, err := native.DeadLetterIdentity(got)
		if err != nil {
			t.Fatalf("%s: DeadLetterIdentity: %v", row.Name, err)
		}
		records[row.Name], identities[row.Name] = fields(t, row.Record), identity
		if got.Form != native.DeadLetterFormRole {
			continue
		}
		roles++
		record := records[row.Name]
		if got.DeadLetterHolder == nil || slices.ContainsFunc(holderKeys, func(key string) bool { return record[key] == nil }) ||
			got.Holder != record["holder"] || float64(got.HolderEpoch) != record["holder_epoch"] {
			t.Errorf("%s: the holder and epoch read are %+v; want the vector's %v and %v", row.Name, got.DeadLetterHolder, record["holder"], record["holder_epoch"])
		}
		var keys map[string]any
		if err := json.Unmarshal([]byte(identity), &keys); err != nil || !slices.Equal(slices.Sorted(maps.Keys(keys)), []string{"mailbox_seq", "mailbox_stream_id", "mailbox_subject"}) {
			t.Errorf("%s: DeadLetterIdentity = %s, %v; want mailbox_stream_id, mailbox_subject and mailbox_seq alone", row.Name, identity, err)
		}
	}
	atLeast(t, "role-form records", roles, 3)

	differOnly := func(pair [2]string, keys ...string) bool {
		first, second := maps.Clone(records[pair[0]]), maps.Clone(records[pair[1]])
		if first == nil || second == nil || reflect.DeepEqual(first, second) {
			return false
		}
		for _, key := range keys {
			delete(first, key)
			delete(second, key)
		}
		return reflect.DeepEqual(first, second)
	}
	if one := vectors.Role.OneCopy; !differOnly(one, holderKeys...) || identities[one[0]] != identities[one[1]] {
		t.Errorf("%q differ in more than the holder and its epoch, or have two identities: %q", one, []string{identities[one[0]], identities[one[1]]})
	}
	if two := vectors.Role.TwoCopies; !differOnly(two, "mailbox_stream_id") || identities[two[0]] == identities[two[1]] {
		t.Errorf("%q differ in more than mailbox_stream_id, or have one identity: %q", two, []string{identities[two[0]], identities[two[1]]})
	}
	for _, row := range vectors.Role.Invalid {
		t.Run(row.Name, func(t *testing.T) {
			if got, err := native.DecodeDeadLetter([]byte(row.JSON)); !refusedFor(err, row.Reason) {
				t.Fatalf("DecodeDeadLetter = %+v, %v; want a refusal %s", got, err, row.Reason)
			}
		})
	}
	for _, row := range vectors.Role.Recipients {
		t.Run(row.Name, func(t *testing.T) {
			if got, err := native.DecodeDeadLetter([]byte(row.JSON)); !refusedFor(err, row.Reason) {
				t.Fatalf("DecodeDeadLetter = %+v, %v; want a refusal %s", got, err, row.Reason)
			}
			var value native.DeadLetter
			if err := json.Unmarshal([]byte(row.JSON), &value); err != nil {
				t.Fatal(err)
			}
			if encoded, err := native.EncodeDeadLetter(value); !refusedFor(err, row.Reason) {
				t.Fatalf("EncodeDeadLetter = %s, %v; want a refusal %s", encoded, err, row.Reason)
			}
		})
	}
}

func TestARefusalWithoutASenderIsARecord(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Records []struct {
			Name, JSON string
			Record     map[string]any
		}
	}
	readVectors(t, "dead-letter", &vectors)
	forms := map[string]bool{}
	for _, row := range vectors.Records {
		if row.Record["sender_routing"] != nil {
			continue
		}
		got, err := native.DecodeDeadLetter([]byte(row.JSON))
		if err != nil || got.SenderRouting != (native.DeadLetterSenderRouting{}) {
			t.Fatalf("%s: DecodeDeadLetter = %+v, %v; want a record without a sender", row.Name, got, err)
		}
		if encoded, err := native.EncodeDeadLetter(got); err != nil || string(encoded) != row.JSON {
			t.Fatalf("%s: EncodeDeadLetter = %s, %v; want %s", row.Name, encoded, err, row.JSON)
		}
		forms[got.Form] = true
	}
	atLeast(t, "forms without a sender", len(forms), 3)
}

type reasonVector struct {
	Name    string
	Reason  json.RawMessage
	Refused string
}

func (v reasonVector) check(t *testing.T, body string, decode func([]byte) (native.DeadLetterReason, error), encode func(native.DeadLetterReason) ([]byte, error)) {
	t.Helper()
	var want native.DeadLetterReason
	if err := json.Unmarshal(v.Reason, &want); err != nil {
		t.Fatal(err)
	}
	got, err := decode([]byte(body))
	written, writeErr := encode(want)
	if v.Refused != "" {
		if !refusedFor(err, v.Refused) || writeErr == nil {
			t.Fatalf("%s is read as %+v, %v and written as %q; want neither, for %q", v.Reason, got, err, written, v.Refused)
		}
		return
	}
	if err != nil || writeErr != nil || got != want {
		t.Fatalf("%s is read as %+v, %v and written as %q, %v", v.Reason, got, err, written, writeErr)
	}
	if again, err := decode(written); err != nil || again != want {
		t.Fatalf("%q is read as %+v, %v; want %+v", written, again, err, want)
	}
}

func TestARefusalKeepsAWordThatIsNotKnown(t *testing.T) {
	t.Parallel()
	var vectors struct {
		Records []struct{ Record map[string]json.RawMessage }
		Reasons []reasonVector
	}
	readVectors(t, "dead-letter", &vectors)
	atLeast(t, "reasons", len(vectors.Reasons), 12)
	records := map[string]map[string]json.RawMessage{}
	for _, row := range vectors.Records {
		records[string(row.Record["form"])] = row.Record
	}
	atLeast(t, "forms of a dead letter", len(records), 3)
	role := native.RoleRefuseRequest{RoleReceiptRequest: native.RoleReceiptRequest{
		HeldRole: native.HeldRole{Role: "architect", Project: "INFRA", HolderEpoch: 1}, Copy: strings.Repeat("a", 64), Seq: 1,
	}}
	for _, row := range vectors.Reasons {
		for form, record := range records {
			t.Run(row.Name+"/"+strings.Trim(form, `"`), func(t *testing.T) {
				refused := maps.Clone(record)
				refused["reason"] = row.Reason
				body, err := json.Marshal(refused)
				if err != nil {
					t.Fatal(err)
				}
				var letter native.DeadLetter
				if err := json.Unmarshal(body, &letter); err != nil {
					t.Fatal(err)
				}
				row.check(t, string(body), func(raw []byte) (native.DeadLetterReason, error) {
					got, err := native.DecodeDeadLetter(raw)
					return got.Reason, err
				}, func(reason native.DeadLetterReason) ([]byte, error) {
					letter.Reason = reason
					return native.EncodeDeadLetter(letter)
				})
			})
		}
		t.Run(row.Name+"/role call", func(t *testing.T) {
			body := fmt.Sprintf(`{"protocol":1,"role":"architect","project":"INFRA","holder_epoch":1,"copy":%q,"seq":1,"reason":%s}`, role.Copy, row.Reason)
			row.check(t, body, func(raw []byte) (native.DeadLetterReason, error) {
				got, err := native.DecodeRoleRefuseRequest(raw)
				return got.Reason, err
			}, func(reason native.DeadLetterReason) ([]byte, error) {
				ask := role
				ask.Reason = reason
				return native.EncodeRoleRefuseRequest(ask)
			})
		})
	}

	for word, known := range map[string]bool{
		native.AgentInputRefusalRoleMailbox: true, native.AgentInputRefusalOtherSession: true, native.AgentInputRefusalProjectMismatch: true,
		native.AgentInputRefusalUnsupportedVersionOrKind: true, native.AgentInputRefusalMalformed: true, "later-case": false, "": false,
	} {
		if native.KnownRefusalCase(word) != known {
			t.Errorf("KnownRefusalCase(%q) = %t", word, !known)
		}
	}
}

func TestDeadLetterGrantPatternsRefuseTheOtherForm(t *testing.T) {
	const (
		sessionPattern = "notifications.envoy.deadletter.*.*"
		rolePattern    = "notifications.envoy.deadletter.r.*.*"
		contextID      = "c20b9f433fbd8005ec339bde4e04de0363a672a4750190b6c8e6be7c6ebfbace"
	)
	sessionSubject, err := native.DeadLetterSubject("ses_a", contextID)
	if err != nil {
		t.Fatal(err)
	}
	sessionRSubject, err := native.DeadLetterSubject("r", contextID)
	if err != nil {
		t.Fatal(err)
	}
	roleSubject, err := native.RoleDeadLetterSubject("INFRA", "architect")
	if err != nil {
		t.Fatal(err)
	}

	sessionSeed, sessionPublic := testnats.User(t)
	roleSeed, rolePublic := testnats.User(t)
	watcherSeed, watcherPublic := testnats.User(t)
	grant := func(pattern string) string { return fmt.Sprintf("{ publish: { allow: [%q] } }", pattern) }
	_, uri := testnats.StartNkeyUsers(t,
		testnats.NkeyUser{Public: sessionPublic, Permissions: grant(sessionPattern)},
		testnats.NkeyUser{Public: rolePublic, Permissions: grant(rolePattern)},
		testnats.NkeyUser{Public: watcherPublic},
	)
	ctx := testnats.Context(t)
	connect := func(name, seed string) (*natsgo.Conn, <-chan error) {
		t.Helper()
		violations := make(chan error, 16)
		conn, err := testnats.ConnectSeed(t, uri, seed, natsgo.Name(t.Name()+"-"+name),
			natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { violations <- err }))
		if err != nil {
			t.Fatalf("connect the %s user: %v", name, err)
		}
		t.Cleanup(conn.Close)
		return conn, violations
	}
	watcher, _ := connect("watcher", watcherSeed)
	seen, err := watcher.SubscribeSync(native.DeadLetterPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the watcher's subscription: %v", err)
	}
	marker := native.DeadLetterPrefix + "marker"

	for _, c := range []struct {
		user, seed, subject string
		allowed             bool
	}{
		{"session", sessionSeed, sessionSubject, true},
		{"session", sessionSeed, sessionRSubject, true},
		{"session", sessionSeed, roleSubject, false},
		{"role", roleSeed, roleSubject, true},
		{"role", roleSeed, sessionSubject, false},
		{"role", roleSeed, sessionRSubject, false},
	} {
		conn, violations := connect(c.user, c.seed)
		if err := conn.Publish(c.subject, []byte(c.user)); err != nil {
			t.Fatalf("the %s user's publish to %s: %v", c.user, c.subject, err)
		}
		if err := conn.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush the %s user's publish to %s: %v", c.user, c.subject, err)
		}
		if err := watcher.Publish(marker, nil); err != nil {
			t.Fatalf("publish the marker: %v", err)
		}
		first, err := seen.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("the watcher's next message after the %s user's publish to %s: %v", c.user, c.subject, err)
		}
		delivered := first.Subject != marker
		if delivered {
			if first.Subject != c.subject || string(first.Data) != c.user {
				t.Fatalf("after the %s user's publish to %s the watcher read %q from %q", c.user, c.subject, first.Subject, first.Data)
			}
			if next, err := seen.NextMsgWithContext(ctx); err != nil || next.Subject != marker {
				t.Fatalf("after the %s user's publish to %s the watcher read %v, %v; want the marker", c.user, c.subject, next, err)
			}
		}
		switch {
		case delivered != c.allowed:
			t.Errorf("the %s user's publish to %s: the server delivered it %t, want %t", c.user, c.subject, delivered, c.allowed)
		case !c.allowed:
			select {
			case err := <-violations:
				if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), `Permissions Violation for Publish to "`+c.subject+`"`) {
					t.Errorf("the %s user's publish to %s was refused with %v; want the server's permissions violation for it", c.user, c.subject, err)
				}
			case <-ctx.Done():
				t.Fatalf("the %s user's publish to %s was not delivered, and no permissions violation came: %v", c.user, c.subject, ctx.Err())
			}
		}
	}
}
