package signinclient_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/signinclient"
	"github.com/sjawhar/envoy/signinclient/signinclienttest"
)

type (
	question = signinclienttest.Question
	fields   = signinclienttest.Fields
	wire     = signinclienttest.Position
)

var (
	wireAt = signinclienttest.At
	ended  = signinclienttest.Ended
)

var signatureLength = base64.RawURLEncoding.EncodedLen(ed25519.SignatureSize)

func at(number int64) signinclient.Position { return signinclient.Position(wireAt(number)) }

func wireCursor(cursor signinclient.Cursor) signinclienttest.Cursor {
	return signinclienttest.Cursor{At: wire(cursor.At), After: cursor.After}
}

func segment(text []byte) string { return base64.RawURLEncoding.EncodeToString(text) }

func configFor(url string, key ed25519.PublicKey, kinds ...signinclient.Kind) signinclient.Config {
	if len(kinds) == 0 {
		kinds = []signinclient.Kind{
			signinclient.KindToken, signinclient.KindCredential, signinclient.KindSignIn, signinclient.KindRegistration,
			signinclient.KindBinding, signinclient.KindPerson, signinclient.KindService,
		}
	}
	return signinclient.Config{
		URL:    url,
		Source: signinclienttest.Source,
		Keys:   map[string]ed25519.PublicKey{signinclienttest.KeyID: key},
		Kinds:  kinds,
	}
}

func newClient(t *testing.T, config signinclient.Config) *signinclient.Client {
	t.Helper()
	client, err := signinclient.New(config)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

// serve keeps each request, so that a test can read what the client sent and count it.
func serve(t *testing.T, answer func(question) string) (string, <-chan question) {
	t.Helper()
	asked := make(chan question, 8)
	url := signinclienttest.Serve(t, func(q question) string {
		select {
		case asked <- q:
		default:
			t.Errorf("the client sent more requests than the test makes")
		}
		return answer(q)
	})
	return url, asked
}

func entryText(entries []signinclient.Entry) []string {
	var text []string
	for _, entry := range entries {
		text = append(text, fmt.Sprintf("%d %s %s %s", entry.Number, entry.ID, entry.Kind, entry.RecordID))
	}
	return text
}

func TestChangesGivesConsecutiveEnds(t *testing.T) {
	authority := signinclienttest.New(t)
	answer := func(q question) string {
		reply := q.Answer("changes", wireAt(4), ended(3, "token", "t-3"), ended(4, "binding", "session-a", "7"))
		reply["wait_ms"] = 1500
		return authority.Reply(reply)
	}
	url, asked := serve(t, answer)

	changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	q := <-asked
	if q.After == nil || *q.After != wireAt(2) || q.Snapshot != nil {
		t.Errorf("the request asks after %+v and for page %+v, want after position 2 only", q.After, q.Snapshot)
	}
	kinds := []string{"token", "credential", "signin", "registration", "binding", "person", "service"}
	if !slices.Equal(q.Kinds, kinds) {
		t.Errorf("the request names kinds %q, want %q", q.Kinds, kinds)
	}
	if changes.Position != at(4) || changes.Wait != 1500*time.Millisecond {
		t.Errorf("Changes reached %+v and waits %v, want position 4 and 1.5s", changes.Position, changes.Wait)
	}
	want := []string{"3 entry-3 token t-3", `4 entry-4 binding ["session-a","7"]`}
	if got := entryText(changes.Entries); !slices.Equal(got, want) {
		t.Fatalf("Changes gave entries %q, want %q", got, want)
	}
	if parts := changes.Entries[1].Parts; !slices.Equal(parts, []string{"session-a", "7"}) {
		t.Errorf("the binding has parts %q", parts)
	}
	for _, entry := range changes.Entries {
		if !entry.Time.Equal(signinclienttest.Time) {
			t.Errorf("entry %d has time %v, want %v", entry.Number, entry.Time, signinclienttest.Time)
		}
	}
	if string(changes.Signed) != answer(q) {
		t.Errorf("Signed is not the reply that the authority sent")
	}
}

func TestRepliesThatAreNotVerifiedGiveNoResult(t *testing.T) {
	authority, stranger := signinclienttest.New(t), signinclienttest.New(t)
	confirm := func(q question) fields { return q.Answer("changes", wireAt(2)) }
	changed := func(edit func(q question, reply fields)) func(question) string {
		return func(q question) string {
			reply := confirm(q)
			edit(q, reply)
			return authority.Reply(reply)
		}
	}
	signedWith := func(signer signinclienttest.Authority, edit func(header fields)) func(question) string {
		return func(q question) string {
			header := signinclienttest.Header()
			edit(header)
			return signer.Sign(header, signinclienttest.Encode(confirm(q)))
		}
	}

	t.Run("control", func(t *testing.T) {
		url, _ := serve(t, changed(func(question, fields) {}))
		if _, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2)); err != nil {
			t.Fatalf("Changes: %v", err)
		}
	})
	for _, test := range []struct {
		name  string
		reply func(question) string
	}{
		{"stranger's signature", signedWith(stranger, func(fields) {})},
		{"stranger's key in the header", signedWith(stranger, func(header fields) {
			header["jwk"] = fields{"kty": "OKP", "crv": "Ed25519", "x": segment(stranger.Public)}
		})},
		{"unknown key ID", signedWith(authority, func(header fields) { header["kid"] = "key-2" })},
		{"unknown header field", signedWith(authority, func(header fields) { header["x5u"] = "https://keys.example/v1" })},
		{"another type", signedWith(authority, func(header fields) { header["typ"] = "JWT" })},
		{"algorithm none", func(q question) string {
			header := signinclienttest.Header()
			header["alg"] = "none"
			return segment(signinclienttest.Encode(header)) + "." + segment(signinclienttest.Encode(confirm(q))) + "."
		}},
		{"wait changed after signing", func(q question) string {
			signed := strings.Split(authority.Reply(confirm(q)), ".")
			later := confirm(q)
			later["wait_ms"] = 60000
			signed[1] = segment(signinclienttest.Encode(later))
			return strings.Join(signed, ".")
		}},
		{"another challenge", changed(func(_ question, reply fields) { reply["challenge"] = "another" })},
		{"digest of a request with one kind fewer", changed(func(q question, reply fields) {
			reply["request"] = signinclienttest.Digest(bytes.Replace(q.Body, []byte(`,"service"]`), []byte("]"), 1))
		})},
		{"another source", changed(func(_ question, reply fields) { reply["source"] = "another-source" })},
		{"gap cut short", func(q question) string {
			whole := authority.Reply(q.Answer("gap", wireAt(9)))
			return whole[:len(whole)-1]
		}},
		{"line break after the reply", func(q question) string { return authority.Reply(confirm(q)) + "\n" }},
		{"line break inside the signature", func(q question) string {
			whole := authority.Reply(confirm(q))
			return whole[:len(whole)-10] + "\r\n" + whole[len(whole)-10:]
		}},
		{"padding after the signature", func(q question) string { return authority.Reply(confirm(q)) + "==" }},
		{"unused bits set in the signature", func(q question) string {
			const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
			whole := authority.Reply(confirm(q))
			last := strings.IndexByte(alphabet, whole[len(whole)-1])
			return whole[:len(whole)-1] + alphabet[last+1:last+2]
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, test.reply)
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
			var restart *signinclient.RestartError
			if !errors.Is(err, signinclient.ErrUnverified) || errors.As(err, &restart) ||
				!reflect.DeepEqual(changes, signinclient.Changes{}) {
				t.Errorf("Changes gave %+v, %v; want no result and ErrUnverified", changes, err)
			}
		})
	}
}

func TestReplySizeLimit(t *testing.T) {
	authority := signinclienttest.New(t)
	header := segment(signinclienttest.Encode(signinclienttest.Header()))
	fit := base64.RawURLEncoding.DecodedLen(signinclient.MaxReplyBytes - len(header) - len("..") - signatureLength)
	for _, test := range []struct {
		name     string
		payload  int
		compress bool
		want     error
	}{
		{"at the limit", fit, false, nil},
		{"over the limit", fit + 1, false, signinclient.ErrUnverified},
		{"at the limit after decompression", fit, true, nil},
		{"over the limit after decompression", fit + 1, true, signinclient.ErrUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q, err := signinclienttest.Read(r)
				if err != nil {
					t.Errorf("read the request: %v", err)
					return
				}
				payload := signinclienttest.Encode(q.Answer("changes", wireAt(2)))
				payload = append(payload, bytes.Repeat([]byte(" "), test.payload-len(payload))...)
				reply := authority.Sign(signinclienttest.Header(), payload)
				if (test.want == nil && len(reply) != signinclient.MaxReplyBytes) ||
					(test.want != nil && len(reply) <= signinclient.MaxReplyBytes) {
					t.Errorf("the reply has %d bytes; the case needs one at the limit or just over it", len(reply))
				}
				if !test.compress {
					_, _ = io.WriteString(w, reply)
					return
				}
				if !strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
					t.Errorf("the client does not accept a compressed reply")
				}
				w.Header().Set("Content-Encoding", "gzip")
				compressed := gzip.NewWriter(w)
				_, _ = io.WriteString(compressed, reply)
				_ = compressed.Close()
			}))
			t.Cleanup(server.Close)

			changes, err := newClient(t, configFor(server.URL, authority.Public)).Changes(t.Context(), at(2))
			if !errors.Is(err, test.want) || (err == nil) != (changes.Position == at(2)) {
				t.Errorf("Changes gave position %+v, %v; want error %v", changes.Position, err, test.want)
			}
		})
	}
}

func TestSignedRepliesThatBreakTheFormat(t *testing.T) {
	authority := signinclienttest.New(t)
	answer := func(outcome string, position wire, entries ...signinclienttest.Entry) func(question) string {
		return func(q question) string { return authority.Reply(q.Answer(outcome, position, entries...)) }
	}
	changed := func(edit func(reply fields)) func(question) string {
		return func(q question) string {
			reply := q.Answer("changes", wireAt(3), ended(3, "token", "t-3"))
			edit(reply)
			return authority.Reply(reply)
		}
	}
	rawPart := func(raw string) func(question) string {
		return func(q question) string {
			payload := signinclienttest.Encode(q.Answer("changes", wireAt(3), ended(3, "token", "PART")))
			return authority.Sign(signinclienttest.Header(), bytes.Replace(payload, []byte(`"PART"`), []byte(`"`+raw+`"`), 1))
		}
	}
	renumbered := ended(4, "token", "t-4")
	renumbered.EntryID = "entry-3"
	untimed := ended(3, "token", "t-3")
	untimed.Time = time.Time{}
	history := signinclienttest.History

	t.Run("control", func(t *testing.T) {
		url, _ := serve(t, changed(func(fields) {}))
		changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
		if err != nil || changes.Position != at(3) {
			t.Fatalf("Changes gave position %+v, %v; want position 3", changes.Position, err)
		}
	})
	for _, test := range []struct {
		name  string
		reply func(question) string
	}{
		{"missing wait", changed(func(reply fields) { delete(reply, "wait_ms") })},
		{"negative wait", changed(func(reply fields) { reply["wait_ms"] = -1 })},
		{"wait beyond a duration", changed(func(reply fields) { reply["wait_ms"] = int64(math.MaxInt64) })},
		{"unknown field", changed(func(reply fields) { reply["holds"] = []any{} })},
		{"more in changes", changed(func(reply fields) { reply["more"] = false })},
		{"missing entries", func(q question) string {
			reply := q.Answer("changes", wireAt(2))
			delete(reply, "entries")
			return authority.Reply(reply)
		}},
		{"null entries", func(q question) string {
			reply := q.Answer("changes", wireAt(2))
			reply["entries"] = nil
			return authority.Reply(reply)
		}},
		{"text after the JSON", func(q question) string {
			payload := signinclienttest.Encode(q.Answer("changes", wireAt(3), ended(3, "token", "t-3")))
			return authority.Sign(signinclienttest.Header(), append(payload, "{}"...))
		}},
		{"payload that is not JSON", func(question) string {
			return authority.Sign(signinclienttest.Header(), []byte("ends"))
		}},
		{"skipped number", answer("changes", wireAt(4), ended(4, "token", "t-4"))},
		{"skipped number beside an unsupported kind", answer("changes", wireAt(5),
			ended(3, "later", "x"), ended(5, "token", "t-5"))},
		{"entries out of order", answer("changes", wireAt(4), ended(4, "token", "t-4"), ended(3, "token", "t-3"))},
		{"entries that stop before the position", answer("changes", wireAt(4), ended(3, "token", "t-3"))},
		{"another entry ID at the position", answer("changes", wire{History: history, Number: 3, EntryID: "entry-x"},
			ended(3, "token", "t-3"))},
		{"higher number without entries", answer("changes", wireAt(3))},
		{"another history", answer("changes", wire{History: "history-2", Number: 2, EntryID: "entry-2"})},
		{"lower number", answer("changes", wireAt(1))},
		{"repeated entry ID", answer("changes", wire{History: history, Number: 4, EntryID: "entry-3"},
			ended(3, "token", "t-3"), renumbered)},
		{"repeated entry ID before the position", answer("changes", wireAt(5),
			ended(3, "token", "t-3"), renumbered, ended(5, "token", "t-5"))},
		{"entry ID of the asked position", answer("changes", wire{History: history, Number: 3, EntryID: "entry-2"},
			signinclienttest.Entry{Number: 3, EntryID: "entry-2", Time: signinclienttest.Time, Kind: "person", Parts: []string{"p"}})},
		{"generation not in shortest form", answer("changes", wireAt(3), ended(3, "binding", "session-a", "07"))},
		{"registration with three parts", answer("changes", wireAt(3),
			ended(3, "registration", "pod", "uid-1", "session-1"))},
		{"invalid UTF-8 in a part", rawPart("t\xff3")},
		{"lone surrogate in a part", rawPart(`t\ud8003`)},
		{"zero time", answer("changes", wireAt(3), untimed)},
		{"empty kind", answer("changes", wireAt(3), ended(3, "", "t-3"))},
		{"page in reply to changes", func(q question) string {
			reply := q.Answer("page", wireAt(2))
			reply["more"] = false
			return authority.Reply(reply)
		}},
		{"gap with entries", answer("gap", wireAt(9), ended(3, "token", "t-3"))},
		{"gap at the asked number", answer("gap", wireAt(2))},
		{"history that is the same", answer("history", wireAt(9))},
		{"conflict at the asked position", answer("conflict", wireAt(2))},
		{"unknown outcome", answer("later", wireAt(3))},
		{"negative number", answer("history", wire{History: "history-2", Number: -1})},
		{"empty history", answer("history", wire{Number: 9, EntryID: "entry-9"})},
		{"entry ID at number 0", answer("history", wire{History: "history-2", EntryID: "entry-0"})},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, test.reply)
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
			if !errors.Is(err, signinclient.ErrMalformed) || !reflect.DeepEqual(changes, signinclient.Changes{}) {
				t.Errorf("Changes gave %+v, %v; want no result and ErrMalformed", changes, err)
			}
			for _, received := range []string{"entry-", "history-2", "session-a", "later", "t-3"} {
				if strings.Contains(fmt.Sprint(err), received) {
					t.Errorf("the error text holds %q from the reply", received)
				}
			}
		})
	}
}

func TestRestartAnswers(t *testing.T) {
	authority := signinclienttest.New(t)
	for _, test := range []struct {
		name    string
		outcome string
		latest  wire
		reason  signinclient.Reason
	}{
		{"gap", "gap", wireAt(9), signinclient.ReasonGap},
		{"new history", "history", wire{History: "history-2", Number: 1, EntryID: "entry-a"}, signinclient.ReasonHistory},
		{"new history without entries", "history", wire{History: "history-2"}, signinclient.ReasonHistory},
		{"lower number", "conflict", wireAt(1), signinclient.ReasonConflict},
		{"another entry at the asked number", "conflict", wire{History: signinclienttest.History, Number: 2, EntryID: "entry-b"},
			signinclient.ReasonConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, func(q question) string {
				reply := q.Answer(test.outcome, test.latest)
				reply["wait_ms"] = 60000
				return authority.Reply(reply)
			})
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
			var restart *signinclient.RestartError
			if !errors.As(err, &restart) || !reflect.DeepEqual(changes, signinclient.Changes{}) {
				t.Fatalf("Changes gave %+v, %v; want no result and a RestartError", changes, err)
			}
			if restart.Reason != test.reason || restart.Latest != signinclient.Position(test.latest) ||
				restart.Wait != time.Minute {
				t.Errorf("RestartError is %+v, want reason %q at %+v after a minute", restart, test.reason, test.latest)
			}
		})
	}
}

func TestUnsupportedKindsConfirmNothing(t *testing.T) {
	authority := signinclienttest.New(t)
	url, asked := serve(t, func(q question) string {
		return authority.Reply(q.Answer("changes", wireAt(5),
			ended(3, "token", "t-3"),
			ended(4, "registration", "pod", "uid-1", "session-1", "row-1"),
			ended(5, "later", "x")))
	})
	client := newClient(t, configFor(url, authority.Public, signinclient.KindToken, signinclient.KindBinding))

	changes, err := client.Changes(t.Context(), at(2))
	var unsupported *signinclient.UnsupportedKindError
	if !errors.As(err, &unsupported) || !reflect.DeepEqual(changes, signinclient.Changes{}) {
		t.Fatalf("Changes gave %+v, %v; want no result and an UnsupportedKindError", changes, err)
	}
	if got, want := entryText(unsupported.Known), []string{"3 entry-3 token t-3"}; unsupported.Count != 2 ||
		!slices.Equal(got, want) {
		t.Errorf("UnsupportedKindError counts %d and knows %q, want 2 and %q", unsupported.Count, got, want)
	}
	if q := <-asked; !slices.Equal(q.Kinds, []string{"token", "binding"}) {
		t.Errorf("the request names kinds %q, want token and binding", q.Kinds)
	}
}

func TestEachRequestHasAFreshChallenge(t *testing.T) {
	authority := signinclienttest.New(t)
	url, asked := serve(t, func(q question) string { return authority.Reply(q.Answer("changes", wireAt(2))) })
	client := newClient(t, configFor(url, authority.Public))
	for range 2 {
		if _, err := client.Changes(t.Context(), at(2)); err != nil {
			t.Fatalf("Changes: %v", err)
		}
	}
	if first, second := <-asked, <-asked; first.Challenge == "" || first.Challenge == second.Challenge {
		t.Errorf("the requests have challenges %q and %q, want two different ones", first.Challenge, second.Challenge)
	}
}

func TestNewKeepsItsOwnCopyOfTheConfiguration(t *testing.T) {
	authority, stranger := signinclienttest.New(t), signinclienttest.New(t)
	url, asked := serve(t, func(q question) string { return authority.Reply(q.Answer("changes", wireAt(2))) })
	key := slices.Clone(authority.Public)
	kinds := []signinclient.Kind{signinclient.KindToken, signinclient.KindBinding}
	config := configFor(url, key, kinds...)
	client := newClient(t, config)

	copy(key, stranger.Public)
	delete(config.Keys, signinclienttest.KeyID)
	kinds[0] = signinclient.KindPerson

	if _, err := client.Changes(t.Context(), at(2)); err != nil {
		t.Fatalf("Changes after the configuration changed: %v", err)
	}
	if q := <-asked; !slices.Equal(q.Kinds, []string{"token", "binding"}) {
		t.Errorf("the request names kinds %q, want the kinds given to New", q.Kinds)
	}
}

func TestNewRefusesBadConfiguration(t *testing.T) {
	key := signinclienttest.New(t).Public
	good := func() signinclient.Config { return configFor("https://ends.example/v1", key, signinclient.KindToken) }
	if _, err := signinclient.New(good()); err != nil {
		t.Fatalf("New refused a good configuration: %v", err)
	}
	for _, test := range []struct {
		name string
		edit func(*signinclient.Config)
	}{
		{"empty URL", func(c *signinclient.Config) { c.URL = "" }},
		{"relative URL", func(c *signinclient.Config) { c.URL = "/v1" }},
		{"another scheme", func(c *signinclient.Config) { c.URL = "ftp://ends.example/v1" }},
		{"no host", func(c *signinclient.Config) { c.URL = "https:///v1" }},
		{"no host name", func(c *signinclient.Config) { c.URL = "https://:443/v1" }},
		{"user name", func(c *signinclient.Config) { c.URL = "https://user@ends.example/v1" }},
		{"empty user name", func(c *signinclient.Config) { c.URL = "https://@ends.example/v1" }},
		{"fragment", func(c *signinclient.Config) { c.URL = "https://ends.example/v1#part" }},
		{"empty fragment", func(c *signinclient.Config) { c.URL = "https://ends.example/v1#" }},
		{"two host names", func(c *signinclient.Config) { c.URL = "https://ends.example,other.example/v1" }},
		{"host name outside ASCII", func(c *signinclient.Config) { c.URL = "https://ends\u3002example/v1" }},
		{"network zone", func(c *signinclient.Config) { c.URL = "https://[fe80::1%25eth0]/v1" }},
		{"empty port", func(c *signinclient.Config) { c.URL = "https://ends.example:/v1" }},
		{"port out of range", func(c *signinclient.Config) { c.URL = "https://ends.example:65536/v1" }},
		{"http to a host name", func(c *signinclient.Config) { c.URL = "http://ends.example/v1" }},
		{"http to another address", func(c *signinclient.Config) { c.URL = "http://192.0.2.1/v1" }},
		{"http to localhost by name", func(c *signinclient.Config) { c.URL = "http://localhost/v1" }},
		{"http to a name like loopback", func(c *signinclient.Config) { c.URL = "http://127.0.0.1.ends.example/v1" }},
		{"http to a short loopback address", func(c *signinclient.Config) { c.URL = "http://127.1/v1" }},
		{"empty source", func(c *signinclient.Config) { c.Source = "" }},
		{"line break in the source", func(c *signinclient.Config) { c.Source = "sign-in\nexample" }},
		{"no keys", func(c *signinclient.Config) { c.Keys = nil }},
		{"empty key ID", func(c *signinclient.Config) { c.Keys = map[string]ed25519.PublicKey{"": key} }},
		{"short key", func(c *signinclient.Config) {
			c.Keys = map[string]ed25519.PublicKey{signinclienttest.KeyID: key[:31]}
		}},
		{"no kinds", func(c *signinclient.Config) { c.Kinds = nil }},
		{"unknown kind", func(c *signinclient.Config) { c.Kinds = []signinclient.Kind{"later"} }},
		{"repeated kind", func(c *signinclient.Config) {
			c.Kinds = []signinclient.Kind{signinclient.KindToken, signinclient.KindToken}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := good()
			test.edit(&config)
			if client, err := signinclient.New(config); err == nil || client != nil {
				t.Errorf("New gave %v, %v; want a refusal", client, err)
			}
		})
	}
}

func TestInputThatNoAuthorityGivesSendsNoRequest(t *testing.T) {
	authority := signinclienttest.New(t)
	url, asked := serve(t, func(q question) string { return authority.Reply(q.Answer("changes", wireAt(2))) })
	client := newClient(t, configFor(url, authority.Public))
	history := signinclienttest.History
	for _, position := range []signinclient.Position{
		{},
		{Number: 2, EntryID: "entry-2"},
		{History: history, Number: -1},
		{History: history, EntryID: "entry-0"},
		{History: history, Number: 2},
		{History: history, Number: 2, EntryID: "entry\n2"},
	} {
		changes, err := client.Changes(t.Context(), position)
		if err == nil || !reflect.DeepEqual(changes, signinclient.Changes{}) {
			t.Errorf("Changes(%+v) gave %+v, %v; want an error", position, changes, err)
		}
	}
	for _, cursor := range []signinclient.Cursor{
		{At: at(5)},
		{At: at(5), After: 5},
		{At: at(5), After: 6},
		{At: at(5), After: -1},
		{After: 3},
		{At: signinclient.Position{Number: 5, EntryID: "entry-5"}, After: 3},
	} {
		page, err := client.Snapshot(t.Context(), cursor)
		if err == nil || !reflect.DeepEqual(page, signinclient.Page{}) {
			t.Errorf("Snapshot(%+v) gave %+v, %v; want an error", cursor, page, err)
		}
	}
	if len(asked) != 0 {
		t.Errorf("the client sent %d requests for input that no authority gives", len(asked))
	}
	if _, err := client.Changes(t.Context(), at(2)); err != nil || len(asked) != 1 {
		t.Errorf("Changes from position 2 gave %v after %d requests, want one request and no error", err, len(asked))
	}
}

type transport func(*http.Request) (*http.Response, error)

func (send transport) RoundTrip(r *http.Request) (*http.Response, error) { return send(r) }

func TestRedirectsAreNotFollowed(t *testing.T) {
	authority := signinclienttest.New(t)
	target := signinclienttest.Serve(t, func(q question) string {
		return authority.Reply(q.Answer("changes", wireAt(2)))
	})
	ask := func(t *testing.T, url string) (signinclient.Changes, error) {
		t.Helper()
		var sent []string
		caller := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			sent = append(sent, r.URL.String())
			return http.DefaultTransport.RoundTrip(r)
		})}
		config := configFor(url, authority.Public)
		config.HTTP = caller
		changes, err := newClient(t, config).Changes(t.Context(), at(2))
		if !slices.Equal(sent, []string{url}) {
			t.Errorf("the caller's transport sent requests to %q, want one to %q", sent, url)
		}
		if caller.CheckRedirect != nil {
			t.Errorf("New changed the caller's http.Client")
		}
		return changes, err
	}

	t.Run("control", func(t *testing.T) {
		if changes, err := ask(t, target); err != nil || changes.Position != at(2) {
			t.Errorf("Changes at the target gave %+v, %v; want position 2", changes, err)
		}
	})
	for _, code := range []int{
		http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect,
	} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			redirect := httptest.NewServer(http.RedirectHandler(target, code))
			t.Cleanup(redirect.Close)
			changes, err := ask(t, redirect.URL)
			var status *signinclient.StatusError
			if !errors.As(err, &status) || status.Code != code || !reflect.DeepEqual(changes, signinclient.Changes{}) {
				t.Errorf("Changes gave %+v, %v; want no result and status %d", changes, err, code)
			}
		})
	}
}

func TestCancelEndsTheCall(t *testing.T) {
	arrived := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		// The server sees that the client is gone only after the handler has read the whole request.
		_, _ = io.Copy(io.Discard, r.Body)
		close(arrived)
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := newClient(t, configFor(server.URL, signinclienttest.New(t).Public))

	returned := make(chan error, 1)
	go func() {
		_, err := client.Changes(ctx, at(2))
		returned <- err
	}()
	select {
	case <-arrived:
		cancel()
		if err := <-returned; !errors.Is(err, context.Canceled) {
			t.Errorf("Changes gave %v after the cancel, want context.Canceled", err)
		}
	case err := <-returned:
		t.Fatalf("Changes returned before the authority answered: %v", err)
	}
}

func TestReplyCutShortInTransitIsNotAGap(t *testing.T) {
	authority := signinclienttest.New(t)
	for _, test := range []struct {
		name    string
		missing int
	}{
		{"whole", 0},
		{"one byte missing after the signature", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q, err := signinclienttest.Read(r)
				if err != nil {
					t.Errorf("read the request: %v", err)
					return
				}
				reply := authority.Reply(q.Answer("gap", wireAt(9)))
				w.Header().Set("Content-Length", strconv.Itoa(len(reply)+test.missing))
				_, _ = io.WriteString(w, reply)
			}))
			t.Cleanup(server.Close)

			changes, err := newClient(t, configFor(server.URL, authority.Public)).Changes(t.Context(), at(2))
			var restart *signinclient.RestartError
			if gap := errors.As(err, &restart); err == nil || gap != (test.missing == 0) ||
				!reflect.DeepEqual(changes, signinclient.Changes{}) {
				t.Errorf("Changes gave %+v, %v; want a gap only from the whole reply", changes, err)
			}
		})
	}
}

func TestErrorTextsQuoteNoPeer(t *testing.T) {
	for _, test := range []struct {
		name   string
		answer func(http.ResponseWriter) error
	}{
		{"answer that is not HTTP", func(w http.ResponseWriter) error {
			connection, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return err
			}
			_, err = io.WriteString(connection, "marker\r\n\r\n")
			return errors.Join(err, connection.Close())
		}},
		{"redirect to a broken address", func(w http.ResponseWriter) error {
			w.Header().Set("Location", "http://[marker")
			w.WriteHeader(http.StatusFound)
			return nil
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if err := test.answer(w); err != nil {
					t.Errorf("answer: %v", err)
				}
			}))
			t.Cleanup(server.Close)

			_, err := newClient(t, configFor(server.URL, signinclienttest.New(t).Public)).Changes(t.Context(), at(2))
			if err == nil || strings.Contains(err.Error(), "marker") {
				t.Errorf("Changes gave %v, want an error without the peer's text", err)
			}
			if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), "marker") {
				t.Errorf("the cause is %v; without the peer's text in it, this case shows nothing", cause)
			}
		})
	}
}

func TestSnapshotThenChangesGivesEveryEnd(t *testing.T) {
	authority := signinclienttest.New(t)
	snapshot := wireAt(3)
	url := signinclienttest.Serve(t, func(q question) string {
		var reply fields
		switch {
		case q.Snapshot != nil && *q.Snapshot == (signinclienttest.Cursor{}):
			reply = q.Answer("page", snapshot, ended(1, "token", "t-1"), ended(2, "binding", "session-a", "2"))
			reply["more"] = true
		case q.Snapshot != nil && *q.Snapshot == (signinclienttest.Cursor{At: snapshot, After: 2}):
			reply = q.Answer("page", snapshot, ended(3, "registration", "pane", "machine-1", "session-b", "row-1"))
			reply["more"] = false
		case q.After != nil && *q.After == snapshot:
			reply = q.Answer("changes", wireAt(5), ended(4, "person", "p-1"), ended(5, "service", "svc-1"))
		case q.After != nil && *q.After == wireAt(5):
			reply = q.Answer("changes", wireAt(5))
		default:
			t.Errorf("unexpected request after %+v for page %+v", q.After, q.Snapshot)
			return ""
		}
		return authority.Reply(reply)
	})
	client := newClient(t, configFor(url, authority.Public))

	var ends []string
	keep := func(entries []signinclient.Entry) {
		for _, entry := range entries {
			ends = append(ends, string(entry.Kind)+" "+entry.RecordID)
		}
	}
	var last signinclient.Page
	for cursor, pages := (signinclient.Cursor{}), 0; !last.Last; pages++ {
		if pages == 3 {
			t.Fatalf("the snapshot has no last page")
		}
		page, err := client.Snapshot(t.Context(), cursor)
		if err != nil {
			t.Fatalf("Snapshot: %v", err)
		}
		keep(page.Entries)
		last, cursor = page, page.Next
	}
	position := last.Position
	for confirmed, asks := false, 0; !confirmed; asks++ {
		if asks == 3 {
			t.Fatalf("the authority confirmed no position")
		}
		changes, err := client.Changes(t.Context(), position)
		if err != nil {
			t.Fatalf("Changes: %v", err)
		}
		keep(changes.Entries)
		confirmed = changes.Position == position
		position = changes.Position
	}
	want := []string{
		"token t-1",
		`binding ["session-a","2"]`,
		`registration ["pane","machine-1","session-b","row-1"]`,
		"person p-1",
		"service svc-1",
	}
	if !slices.Equal(ends, want) || position != at(5) {
		t.Errorf("the reader reached %+v with ends %q, want position 5 with %q", position, ends, want)
	}
	if _, err := client.Snapshot(t.Context(), last.Next); err == nil {
		t.Errorf("Snapshot accepted the cursor after the last page")
	}
}

func TestEmptySnapshotAtFirstSetup(t *testing.T) {
	authority := signinclienttest.New(t)
	answer := func(q question) string {
		if q.Snapshot != nil {
			reply := q.Answer("page", wireAt(0))
			reply["more"] = false
			return authority.Reply(reply)
		}
		return authority.Reply(q.Answer("changes", wireAt(0)))
	}
	url, asked := serve(t, answer)
	client := newClient(t, configFor(url, authority.Public))

	page, err := client.Snapshot(t.Context(), signinclient.Cursor{})
	if err != nil || !page.Last || page.Position != at(0) || len(page.Entries) != 0 {
		t.Fatalf("Snapshot gave %+v, %v; want an empty last page at position 0", page, err)
	}
	if string(page.Signed) != answer(<-asked) {
		t.Errorf("Signed is not the page that the authority sent")
	}
	changes, err := client.Changes(t.Context(), page.Position)
	if err != nil || changes.Position != at(0) || len(changes.Entries) != 0 {
		t.Errorf("Changes gave %+v, %v; want a confirmation of position 0", changes, err)
	}
}

func TestSnapshotPages(t *testing.T) {
	authority := signinclienttest.New(t)
	first, later := signinclient.Cursor{}, signinclient.Cursor{At: at(5), After: 2}
	largest := signinclient.Cursor{At: at(math.MaxInt64), After: math.MaxInt64 - 1}
	token := func(number int64) signinclienttest.Entry {
		return ended(number, "token", "t-"+strconv.FormatInt(number, 10))
	}
	page := func(position wire, more bool, entries ...signinclienttest.Entry) func(question) fields {
		return func(q question) fields {
			reply := q.Answer("page", position, entries...)
			reply["more"] = more
			return reply
		}
	}
	other := func(outcome string, position wire, entries ...signinclienttest.Entry) func(question) fields {
		return func(q question) fields { return q.Answer(outcome, position, entries...) }
	}
	renamed := token(5)
	renamed.EntryID = "entry-x"
	reused := token(1)
	reused.EntryID = "entry-5"
	elsewhere := wireAt(5)
	elsewhere.History = "history-2"
	ask := func(t *testing.T, from signinclient.Cursor, reply func(question) fields) (signinclient.Page, error) {
		t.Helper()
		url, _ := serve(t, func(q question) string {
			if q.Snapshot == nil || *q.Snapshot != wireCursor(from) {
				t.Errorf("the request asks for page %+v, want %+v", q.Snapshot, wireCursor(from))
			}
			return authority.Reply(reply(q))
		})
		return newClient(t, configFor(url, authority.Public)).Snapshot(t.Context(), from)
	}

	t.Run("first page", func(t *testing.T) {
		got, err := ask(t, first, page(wireAt(5), true, token(1), token(2)))
		if err != nil || got.Last || got.Position != at(5) || got.Next != later || len(got.Entries) != 2 {
			t.Errorf("Snapshot gave %+v, %v; want two entries and the next page after 2", got, err)
		}
	})
	t.Run("last page", func(t *testing.T) {
		got, err := ask(t, later, page(wireAt(5), false, token(3), token(4), token(5)))
		if err != nil || !got.Last || got.Position != at(5) || len(got.Entries) != 3 {
			t.Errorf("Snapshot gave %+v, %v; want the last page with three entries", got, err)
		}
	})
	t.Run("last page at the largest number", func(t *testing.T) {
		got, err := ask(t, largest, page(wireAt(math.MaxInt64), false, token(math.MaxInt64)))
		if err != nil || !got.Last || got.Position != at(math.MaxInt64) || len(got.Entries) != 1 {
			t.Errorf("Snapshot gave %+v, %v; want the last page with one entry", got, err)
		}
	})
	t.Run("unsupported kind", func(t *testing.T) {
		got, err := ask(t, later, page(wireAt(5), false, token(3), ended(4, "later", "x"), token(5)))
		var unsupported *signinclient.UnsupportedKindError
		if !errors.As(err, &unsupported) || unsupported.Count != 1 || len(unsupported.Known) != 2 ||
			!reflect.DeepEqual(got, signinclient.Page{}) {
			t.Errorf("Snapshot gave %+v, %v; want no result, one unsupported entry and two known ones", got, err)
		}
	})
	for _, test := range []struct {
		name  string
		from  signinclient.Cursor
		reply func(question) fields
	}{
		{"missing more", first, other("page", wireAt(1), token(1))},
		{"gap on a first page", first, other("gap", wireAt(5))},
		{"history on a first page", first, other("history", wireAt(5))},
		{"first page without entries", first, page(wireAt(5), true)},
		{"first page that starts at 2", first, page(wireAt(2), false, token(2))},
		{"more at number 0", first, page(wireAt(0), true)},
		{"entry above the position", first, page(wireAt(1), false, token(1), token(2))},
		{"entry after the largest number", largest,
			page(wireAt(math.MaxInt64), true, token(math.MaxInt64), token(math.MinInt64))},
		{"skipped number", later, page(wireAt(5), false, token(3), token(5))},
		{"entries out of order", later, page(wireAt(5), false, token(4), token(3), token(5))},
		{"another entry ID at the position", later, page(wireAt(5), false, token(3), token(4), renamed)},
		{"entry ID of the position on an earlier entry", first, page(wireAt(5), true, reused)},
		{"no more before the position", later, page(wireAt(5), false, token(3), token(4))},
		{"more at the position", later, page(wireAt(5), true, token(3), token(4), token(5))},
		{"later page without entries", later, page(wireAt(5), true)},
		{"entry at the cursor again", later, page(wireAt(5), false, token(2), token(3), token(4), token(5))},
		{"later page at another number", later, page(wireAt(6), false, token(3), token(4), token(5), token(6))},
		{"later page of another history", later, page(elsewhere, false, token(3), token(4), token(5))},
		{"changes in reply to a page", later, other("changes", wireAt(5), token(3), token(4), token(5))},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := ask(t, test.from, test.reply)
			if !errors.Is(err, signinclient.ErrMalformed) || !reflect.DeepEqual(got, signinclient.Page{}) {
				t.Errorf("Snapshot gave %+v, %v; want no result and ErrMalformed", got, err)
			}
		})
	}
	for _, test := range []struct {
		name   string
		reply  func(question) fields
		reason signinclient.Reason
	}{
		{"gap during a snapshot", other("gap", wireAt(9)), signinclient.ReasonGap},
		{"new history during a snapshot", other("history", wire{History: "history-2", Number: 9, EntryID: "entry-9"}),
			signinclient.ReasonHistory},
		{"number that went back during a snapshot", other("conflict", wireAt(4)), signinclient.ReasonConflict},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := ask(t, later, test.reply)
			var restart *signinclient.RestartError
			if !errors.As(err, &restart) || restart.Reason != test.reason || !reflect.DeepEqual(got, signinclient.Page{}) {
				t.Errorf("Snapshot gave %+v, %v; want no result and reason %q", got, err, test.reason)
			}
		})
	}
}

func TestAddressesThatCredentialsMayGoTo(t *testing.T) {
	authority := signinclienttest.New(t)
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := signinclienttest.Read(r)
		if err != nil {
			t.Errorf("read the request: %v", err)
			return
		}
		_, _ = io.WriteString(w, authority.Reply(q.Answer("changes", wireAt(2))))
	})
	loopback, secure := httptest.NewServer(answer), httptest.NewTLSServer(answer)
	t.Cleanup(loopback.Close)
	t.Cleanup(secure.Close)
	for _, test := range []struct {
		name   string
		url    string
		server *httptest.Server
	}{
		{"http to IPv4 loopback", "http://127.0.0.1:8080/v1", loopback},
		{"http to another IPv4 loopback address", "http://127.8.8.8/v1", loopback},
		{"http to IPv6 loopback", "http://[::1]:8080/v1", loopback},
		{"https to a host name", "https://example.com/v1", secure},
		{"https to a port", "https://example.com:8443/v1", secure},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The test server answers for each address, so that no case needs IPv6 or a name that resolves.
			network := test.server.Client().Transport.(*http.Transport).Clone()
			network.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
				return new(net.Dialer).DialContext(ctx, "tcp", test.server.Listener.Addr().String())
			}
			t.Cleanup(network.CloseIdleConnections)
			config := configFor(test.url, authority.Public)
			config.HTTP = &http.Client{Transport: network}
			changes, err := newClient(t, config).Changes(t.Context(), at(2))
			if err != nil || changes.Position != at(2) {
				t.Errorf("Changes gave %+v, %v; want position 2", changes, err)
			}
		})
	}
}

func jsonValue(t *testing.T, text []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(text, &value); err != nil {
		t.Fatalf("read the JSON: %v", err)
	}
	return value
}

func TestRequestsHaveExactlyTheirFields(t *testing.T) {
	type call func(context.Context, *signinclient.Client) error
	changes := func(after signinclient.Position) call {
		return func(ctx context.Context, client *signinclient.Client) error {
			_, err := client.Changes(ctx, after)
			return err
		}
	}
	page := func(from signinclient.Cursor) call {
		return func(ctx context.Context, client *signinclient.Client) error {
			_, err := client.Snapshot(ctx, from)
			return err
		}
	}
	for _, test := range []struct {
		name string
		ask  call
		want string
	}{
		{"changes", changes(at(2)), `"after":{"history":"history-1","number":2,"entry_id":"entry-2"}`},
		{"changes from number 0", changes(at(0)), `"after":{"history":"history-1","number":0}`},
		{"first page", page(signinclient.Cursor{}), `"snapshot":{"after":0}`},
		{"later page", page(signinclient.Cursor{At: at(5), After: 2}),
			`"snapshot":{"at":{"history":"history-1","number":5,"entry_id":"entry-5"},"after":2}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, asked := serve(t, func(question) string { return "" })
			key := signinclienttest.New(t).Public
			client := newClient(t, configFor(url, key, signinclient.KindToken, signinclient.KindBinding))
			if err := test.ask(t.Context(), client); !errors.Is(err, signinclient.ErrUnverified) {
				t.Fatalf("the call gave %v, want ErrUnverified for an empty reply", err)
			}
			q := <-asked
			want := `{"challenge":"` + q.Challenge + `","kinds":["token","binding"],` + test.want + `}`
			if !reflect.DeepEqual(jsonValue(t, q.Body), jsonValue(t, []byte(want))) {
				t.Errorf("the request is %s, want %s", q.Body, want)
			}
		})
	}
}

func TestAuthorityRefusesIncompleteRequests(t *testing.T) {
	const after = `"after":{"history":"history-1","number":2,"entry_id":"entry-2"}}`
	for _, test := range []struct {
		name     string
		body     string
		complete bool
	}{
		{"complete", `{"challenge":"c-1","kinds":["token"],` + after, true},
		{"missing challenge", `{"kinds":["token"],` + after, false},
		{"empty challenge", `{"challenge":"","kinds":["token"],` + after, false},
		{"missing kinds", `{"challenge":"c-1",` + after, false},
		{"no kinds", `{"challenge":"c-1","kinds":[],` + after, false},
		{"unknown field", `{"challenge":"c-1","kinds":["token"],"holds":[],` + after, false},
		{"JSON after the request", `{"challenge":"c-1","kinds":["token"],` + after + `{}`, false},
		{"text after the request", `{"challenge":"c-1","kinds":["token"],` + after + `x`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(test.body))
			r.Header.Set("Content-Type", "application/json")
			if _, err := signinclienttest.Read(r); (err == nil) != test.complete {
				t.Errorf("Read gave %v for a request with complete = %v", err, test.complete)
			}
		})
	}
}

func TestEachKeyVerifiesOnlyItsOwnID(t *testing.T) {
	first, second := signinclienttest.New(t), signinclienttest.New(t)
	for _, test := range []struct {
		name   string
		signer signinclienttest.Authority
		keyID  string
		want   error
	}{
		{"first key", first, "key-1", nil},
		{"second key", second, "key-2", nil},
		{"first key under the ID of the second", first, "key-2", signinclient.ErrUnverified},
		{"second key under the ID of the first", second, "key-1", signinclient.ErrUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, func(q question) string {
				header := signinclienttest.Header()
				header["kid"] = test.keyID
				return test.signer.Sign(header, signinclienttest.Encode(q.Answer("changes", wireAt(2))))
			})
			config := configFor(url, first.Public)
			config.Keys["key-2"] = second.Public
			changes, err := newClient(t, config).Changes(t.Context(), at(2))
			if !errors.Is(err, test.want) || (err == nil) != (changes.Position == at(2)) {
				t.Errorf("Changes gave %+v, %v; want error %v", changes, err, test.want)
			}
		})
	}
}

func TestHeaderHasExactlyItsFields(t *testing.T) {
	authority := signinclienttest.New(t)
	const rest = `"kid":"key-1","typ":"sign-in-ends.v1+jws"}`
	for _, test := range []struct {
		name   string
		header string
		want   error
	}{
		{"exact", `{"alg":"EdDSA",` + rest, nil},
		{"repeated field", `{"alg":"none","alg":"EdDSA",` + rest, signinclient.ErrUnverified},
		{"field in another case", `{"ALG":"EdDSA",` + rest, signinclient.ErrUnverified},
		{"field in two cases", `{"alg":"none","Alg":"EdDSA",` + rest, signinclient.ErrUnverified},
		{"text after the JSON", `{"alg":"EdDSA",` + rest + `{}`, signinclient.ErrUnverified},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, func(q question) string {
				return authority.SignText([]byte(test.header), signinclienttest.Encode(q.Answer("changes", wireAt(2))))
			})
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
			if !errors.Is(err, test.want) || (err == nil) != (changes.Position == at(2)) {
				t.Errorf("Changes gave %+v, %v; want error %v", changes, err, test.want)
			}
		})
	}
}

func TestSignedJSONHasExactlyItsFields(t *testing.T) {
	authority := signinclienttest.New(t)
	const (
		wait     = `"wait_ms":0`
		position = `"number":3,"entry_id":"entry-3"}`
		kind     = `"kind":"token"`
		parts    = `"parts":["t-3"]`
	)
	for _, test := range []struct {
		name    string
		old     string
		changed string
		want    error
	}{
		{"unchanged", wait, wait, nil},
		{"repeated field", wait, wait + `,"wait_ms":0`, signinclient.ErrMalformed},
		{"field in two cases", wait, wait + `,"Wait_MS":0`, signinclient.ErrMalformed},
		{"field in another case", `"outcome":`, `"Outcome":`, signinclient.ErrMalformed},
		{"null wait", wait, `"wait_ms":null`, signinclient.ErrMalformed},
		{"null more", wait, wait + `,"more":null`, signinclient.ErrMalformed},
		{"repeated number in the position", position, `"number":3,` + position, signinclient.ErrMalformed},
		{"position field in another case", position, `"Number":3,"entry_id":"entry-3"}`, signinclient.ErrMalformed},
		{"unknown field in the position", position, `"more":false,` + position, signinclient.ErrMalformed},
		{"repeated kind in an entry", kind, kind + `,` + kind, signinclient.ErrMalformed},
		{"entry field in another case", kind, `"KIND":"token"`, signinclient.ErrMalformed},
		{"record ID in an entry", kind, kind + `,"RecordID":"t-3"`, signinclient.ErrMalformed},
		{"no parts for an unsupported kind", kind + `,` + parts, `"kind":"later"`, signinclient.ErrMalformed},
		{"null part of an unsupported kind", kind + `,` + parts, `"kind":"later","parts":["x",null]`,
			signinclient.ErrMalformed},
		{"damaged part of an unsupported kind", kind + `,` + parts, `"kind":"later","parts":["x\ud800"]`,
			signinclient.ErrMalformed},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, func(q question) string {
				content := string(signinclienttest.Encode(q.Answer("changes", wireAt(3), ended(3, "token", "t-3"))))
				if strings.Count(content, test.old) != 1 {
					t.Errorf("the content does not have %s exactly once, so the case changes something else", test.old)
				}
				return authority.Sign(signinclienttest.Header(), []byte(strings.Replace(content, test.old, test.changed, 1)))
			})
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
			if !errors.Is(err, test.want) || (err == nil) != (changes.Position == at(3)) {
				t.Errorf("Changes gave %+v, %v; want error %v", changes, err, test.want)
			}
		})
	}
}

func TestPositionZeroNamesItsNumber(t *testing.T) {
	authority := signinclienttest.New(t)
	for _, test := range []struct {
		name     string
		position string
		want     error
	}{
		{"no entry ID", `{"history":"history-1","number":0}`, nil},
		{"empty entry ID", `{"history":"history-1","number":0,"entry_id":""}`, nil},
		{"missing number", `{"history":"history-1"}`, signinclient.ErrMalformed},
		{"null number", `{"history":"history-1","number":null}`, signinclient.ErrMalformed},
		{"number in another case", `{"history":"history-1","Number":0}`, signinclient.ErrMalformed},
		{"repeated number", `{"history":"history-1","number":0,"number":0}`, signinclient.ErrMalformed},
		{"null entry ID", `{"history":"history-1","number":0,"entry_id":null}`, signinclient.ErrMalformed},
		{"null position", `null`, signinclient.ErrMalformed},
	} {
		t.Run(test.name, func(t *testing.T) {
			url, _ := serve(t, func(q question) string {
				reply := q.Answer("changes", wireAt(0))
				reply["position"] = json.RawMessage(test.position)
				return authority.Reply(reply)
			})
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(0))
			if !errors.Is(err, test.want) || (err == nil) != (changes.Position == at(0)) {
				t.Errorf("Changes gave %+v, %v; want error %v", changes, err, test.want)
			}
		})
	}
}

func TestRepeatedEndsAreReturnedInOrder(t *testing.T) {
	authority := signinclienttest.New(t)
	binding := func(number int64) signinclienttest.Entry { return ended(number, "binding", "session-a", "7") }
	url, _ := serve(t, func(q question) string {
		if q.After != nil {
			return authority.Reply(q.Answer("changes", wireAt(4), binding(3), binding(4)))
		}
		reply := q.Answer("page", wireAt(2), binding(q.Snapshot.After+1))
		reply["more"] = q.Snapshot.After == 0
		return authority.Reply(reply)
	})
	client := newClient(t, configFor(url, authority.Public))

	first, err := client.Snapshot(t.Context(), signinclient.Cursor{})
	if err != nil || first.Last {
		t.Fatalf("Snapshot gave %+v, %v; want a first page with more after it", first, err)
	}
	second, err := client.Snapshot(t.Context(), first.Next)
	if err != nil || !second.Last {
		t.Fatalf("Snapshot gave %+v, %v; want the last page", second, err)
	}
	changes, err := client.Changes(t.Context(), second.Position)
	if err != nil {
		t.Fatalf("Changes: %v", err)
	}
	want := []string{
		`1 entry-1 binding ["session-a","7"]`,
		`2 entry-2 binding ["session-a","7"]`,
		`3 entry-3 binding ["session-a","7"]`,
		`4 entry-4 binding ["session-a","7"]`,
	}
	if got := entryText(slices.Concat(first.Entries, second.Entries, changes.Entries)); !slices.Equal(got, want) {
		t.Errorf("the replies gave entries %q, want %q", got, want)
	}
}

func TestPagesAndUnsupportedKindsCarryTheSignedWait(t *testing.T) {
	authority := signinclienttest.New(t)
	url, _ := serve(t, func(q question) string {
		reply := q.Answer("changes", wireAt(3), ended(3, "later", "x"))
		if q.Snapshot != nil {
			reply = q.Answer("page", wireAt(1), ended(1, "token", "t-1"))
			reply["more"] = false
		}
		reply["wait_ms"] = 2500
		return authority.Reply(reply)
	})
	client := newClient(t, configFor(url, authority.Public))

	page, err := client.Snapshot(t.Context(), signinclient.Cursor{})
	if err != nil || page.Wait != 2500*time.Millisecond {
		t.Errorf("Snapshot gave a wait of %v, %v; want 2.5s", page.Wait, err)
	}
	_, err = client.Changes(t.Context(), at(2))
	var unsupported *signinclient.UnsupportedKindError
	if !errors.As(err, &unsupported) || unsupported.Wait != 2500*time.Millisecond {
		t.Errorf("Changes gave %+v, want an UnsupportedKindError with a wait of 2.5s", err)
	}
}

type readThen struct {
	io.ReadCloser
	after func()
}

func (body readThen) Read(text []byte) (int, error) {
	count, err := body.ReadCloser.Read(text)
	body.after()
	return count, err
}

func TestCancelPartwayThroughAReplyEndsTheCall(t *testing.T) {
	authority := signinclienttest.New(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q, err := signinclienttest.Read(r)
		if err != nil {
			t.Errorf("read the request: %v", err)
			return
		}
		reply := authority.Reply(q.Answer("gap", wireAt(9)))
		w.Header().Set("Content-Length", strconv.Itoa(len(reply)))
		_, _ = io.WriteString(w, reply[:len(reply)/2])
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("send the first half: %v", err)
		}
		<-r.Context().Done()
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	config := configFor(server.URL, authority.Public)
	config.HTTP = &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		response, err := http.DefaultTransport.RoundTrip(r)
		if err == nil {
			response.Body = readThen{response.Body, cancel}
		}
		return response, err
	})}

	changes, err := newClient(t, config).Changes(ctx, at(2))
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(changes, signinclient.Changes{}) {
		t.Errorf("Changes gave %+v, %v; want no result and context.Canceled", changes, err)
	}
}

func TestGapToAnotherNumberHasAnotherEntryID(t *testing.T) {
	authority := signinclienttest.New(t)
	for _, test := range []struct {
		name    string
		entryID string
		gap     bool
	}{
		{"new entry ID", "entry-9", true},
		{"entry ID of the asked position", "entry-2", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			latest := wire{History: signinclienttest.History, Number: 9, EntryID: test.entryID}
			url, _ := serve(t, func(q question) string { return authority.Reply(q.Answer("gap", latest)) })
			changes, err := newClient(t, configFor(url, authority.Public)).Changes(t.Context(), at(2))
			var restart *signinclient.RestartError
			gap := errors.As(err, &restart) && restart.Reason == signinclient.ReasonGap
			if gap != test.gap || errors.Is(err, signinclient.ErrMalformed) == test.gap ||
				!reflect.DeepEqual(changes, signinclient.Changes{}) {
				t.Errorf("Changes gave %+v, %v; want a gap = %v, else ErrMalformed", changes, err, test.gap)
			}
		})
	}
}

func TestASignedEndWithAnIDOverTheLimitGivesNoResult(t *testing.T) {
	authority := signinclienttest.New(t)
	const most = 2048
	// A registration's ID is the JSON text of its row with these 18 bytes around it.
	registration := func(row string) []string { return []string{"pod", "m", "s", row} }
	for _, test := range []struct {
		name  string
		kind  string
		parts []string
		// want is empty for an ID that is refused.
		want string
	}{
		{"direct ID at the limit", "token", []string{strings.Repeat("t", most)}, strings.Repeat("t", most)},
		{"direct ID one byte over", "token", []string{strings.Repeat("t", most+1)}, ""},
		{
			"escaped registration at the limit", "registration", registration(strings.Repeat(`"`, (most-18)/2)),
			`["pod","m","s","` + strings.Repeat(`\"`, (most-18)/2) + `"]`,
		},
		{
			"escaped registration one byte over", "registration",
			registration(strings.Repeat(`"`, (most-18)/2) + "r"), "",
		},
	} {
		ask := func(t *testing.T, outcome string) *signinclient.Client {
			t.Helper()
			url, _ := serve(t, func(q question) string {
				reply := q.Answer(outcome, wireAt(2), ended(1, "token", "t-1"), ended(2, test.kind, test.parts...))
				if outcome == "page" {
					reply["more"] = false
				}
				return authority.Reply(reply)
			})
			return newClient(t, configFor(url, authority.Public))
		}
		check := func(t *testing.T, reached signinclient.Position, entries []signinclient.Entry, empty bool, err error) {
			t.Helper()
			if test.want == "" {
				if !errors.Is(err, signinclient.ErrMalformed) || !empty {
					t.Errorf("the reply gave position %d and %d entries, %v; want no result and ErrMalformed", reached.Number, len(entries), err)
				}
				return
			}
			if err != nil || reached != at(2) || len(entries) != 2 {
				t.Fatalf("the reply gave position %+v and %d entries, %v; want position 2 and both entries", reached, len(entries), err)
			}
			if last := entries[1]; last.RecordID != test.want || len(last.RecordID) != most || !slices.Equal(last.Parts, test.parts) {
				t.Errorf("the last entry has an ID of %d bytes or parts that differ from the signed ones", len(last.RecordID))
			}
		}
		t.Run(test.name+" in changes", func(t *testing.T) {
			changes, err := ask(t, "changes").Changes(t.Context(), at(0))
			check(t, changes.Position, changes.Entries, reflect.DeepEqual(changes, signinclient.Changes{}), err)
		})
		t.Run(test.name+" in a snapshot", func(t *testing.T) {
			page, err := ask(t, "page").Snapshot(t.Context(), signinclient.Cursor{})
			check(t, page.Position, page.Entries, reflect.DeepEqual(page, signinclient.Page{}), err)
		})
	}
}
