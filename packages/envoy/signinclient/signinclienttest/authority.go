// Package signinclienttest is a sign-in authority for tests. It makes its own key and signs what a test tells it to,
// also what no real authority would sign.
//
// It follows the wire format and does not import package signinclient, so a fault in one of them shows in the other.
package signinclienttest

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

const (
	Source  = "sign-in-example"
	KeyID   = "key-1"
	History = "history-1"
)

// Time is the time of every entry that Ended makes.
var Time = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

// Fields is a JSON object that a test can change before it is signed.
type Fields = map[string]any

type Position struct {
	History string `json:"history"`
	Number  int64  `json:"number"`
	EntryID string `json:"entry_id"`
}

// At is the position of entry number in History. Number 0 is the history before its first entry.
func At(number int64) Position {
	if number == 0 {
		return Position{History: History}
	}
	return Position{History: History, Number: number, EntryID: entryID(number)}
}

type Entry struct {
	Number  int64     `json:"number"`
	EntryID string    `json:"entry_id"`
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Parts   []string  `json:"parts"`
}

// Ended is entry number. Its ID is the one that At gives for the same number.
func Ended(number int64, kind string, parts ...string) Entry {
	return Entry{Number: number, EntryID: entryID(number), Time: Time, Kind: kind, Parts: parts}
}

func entryID(number int64) string { return "entry-" + strconv.FormatInt(number, 10) }

// Cursor is the place in a snapshot that a request asks for. It is zero for the first page.
type Cursor struct {
	At    Position `json:"at"`
	After int64    `json:"after"`
}

// Question is one request. Exactly one of After and Snapshot is set.
type Question struct {
	Body      []byte    `json:"-"`
	Challenge string    `json:"challenge"`
	Kinds     []string  `json:"kinds"`
	After     *Position `json:"after"`
	Snapshot  *Cursor   `json:"snapshot"`
}

// Read reads a request and refuses one that is not in the wire format.
func Read(r *http.Request) (Question, error) {
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
		return Question{}, errors.New("the request is not a POST of JSON")
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return Question{}, err
	}
	question := Question{Body: body}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&question); err != nil {
		return Question{}, err
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Question{}, errors.New("the request has more text after its JSON")
	}
	if question.Challenge == "" || len(question.Kinds) == 0 {
		return Question{}, errors.New("the request has no challenge or names no kinds")
	}
	if (question.After == nil) == (question.Snapshot == nil) {
		return Question{}, errors.New("the request asks for neither or both of changes and a snapshot page")
	}
	return question, nil
}

// Serve answers each request with the text that answer returns, and gives the address to ask.
func Serve(t testing.TB, answer func(Question) string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		question, err := Read(r)
		if err != nil {
			t.Errorf("read the request: %v", err)
			http.Error(w, "unreadable request", http.StatusBadRequest)
			return
		}
		_, _ = io.WriteString(w, answer(question))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// Answer is the content of a reply to q. A page also needs the field "more".
func (q Question) Answer(outcome string, position Position, entries ...Entry) Fields {
	return Fields{
		"challenge": q.Challenge,
		"request":   Digest(q.Body),
		"source":    Source,
		"outcome":   outcome,
		"position":  position,
		"wait_ms":   0,
		"entries":   append([]Entry{}, entries...),
	}
}

// Digest binds a reply to the exact body of its request.
func Digest(body []byte) string {
	sum := sha256.Sum256(body)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// Header is the header of every reply that a real authority signs with the key KeyID.
func Header() Fields {
	return Fields{"alg": "EdDSA", "kid": KeyID, "typ": "sign-in-ends.v1+jws"}
}

type Authority struct {
	Public  ed25519.PublicKey
	private ed25519.PrivateKey
}

// New makes an authority with a key of its own.
func New(t testing.TB) Authority {
	t.Helper()
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatalf("make the authority's key: %v", err)
	}
	return Authority{Public: public, private: private}
}

// Sign gives the compact JWS of payload. Ed25519 signatures are deterministic, so the same input gives the same text.
func (a Authority) Sign(header Fields, payload []byte) string { return a.SignText(Encode(header), payload) }

// SignText signs a header that Fields cannot hold, such as one that names a field twice.
func (a Authority) SignText(header, payload []byte) string {
	input := base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload)
	return input + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(a.private, []byte(input)))
}

// Reply signs fields as a real authority does.
func (a Authority) Reply(fields Fields) string { return a.Sign(Header(), Encode(fields)) }

// Encode gives the JSON text of fields.
func Encode(fields Fields) []byte {
	text, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}
	return text
}
