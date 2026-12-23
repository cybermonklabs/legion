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

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/listenerwire/native/subjectspec"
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

// holderKeys are the role form's holder pair.
var holderKeys = []string{"holder", "holder_generation", "holder_epoch"}

// The role form carries the holder pair of the refusal and keys its copy by the mailbox stream
// identity, the mailbox subject and the sequence alone: a replica's record after a holder change
// names the first writer's copy, and a subject and sequence reused under another stream identity
// name another copy. Its recipient is held to RoleDeadLetterSubject by the encoder and the decoder,
// and each recipient vector's identity names a mailbox subject within SubjectMaxBytes, so the
// recipient check alone refuses it, with its own reason.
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
			got.Holder != record["holder"] || float64(got.HolderGeneration) != record["holder_generation"] || float64(got.HolderEpoch) != record["holder_epoch"] {
			t.Errorf("%s: the holder pair read is %+v; want the vector's %v, %v, %v", row.Name, got.DeadLetterHolder, record["holder"], record["holder_generation"], record["holder_epoch"])
		}
		var keys map[string]any
		if err := json.Unmarshal([]byte(identity), &keys); err != nil || !slices.Equal(slices.Sorted(maps.Keys(keys)), []string{"mailbox_seq", "mailbox_stream_id", "mailbox_subject"}) {
			t.Errorf("%s: DeadLetterIdentity = %s, %v; want mailbox_stream_id, mailbox_subject and mailbox_seq alone", row.Name, identity, err)
		}
	}
	atLeast(t, "role-form records", roles, 3)

	// differOnly reports whether the records named by pair are equal but for keys, and differ in
	// those.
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
		t.Errorf("%q differ in more than the holder pair, or have two identities: %q", one, []string{identities[one[0]], identities[one[1]]})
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

// The two dead-letter forms' grant patterns, on a NATS server in the test process: a user allowed
// to publish on notifications.envoy.deadletter.*.* is refused a role-form subject, and one allowed
// on notifications.envoy.deadletter.r.*.* is refused each session-form subject, the session id r's
// included, while each publishes its own form. Each verdict is the server's. After each publish
// and a flush, a watcher with full rights publishes a marker: the next message the watcher reads is
// the publish where the server took it and the marker where it refused it, and a refused publish
// also comes back to its publisher as the server's permissions violation naming the subject.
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
	// connect connects as the user whose seed is seed, with the server's asynchronous errors on the
	// channel it returns.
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
	seen, err := watcher.SubscribeSync(subjectspec.DeadLetterPrefix + ">")
	if err != nil {
		t.Fatal(err)
	}
	if err := watcher.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the watcher's subscription: %v", err)
	}
	marker := subjectspec.DeadLetterPrefix + "marker"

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
		// A connection of its own for each publish, so the violation it reports is this publish's.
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
