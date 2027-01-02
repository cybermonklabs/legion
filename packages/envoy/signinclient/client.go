// Package signinclient asks a sign-in authority which records it has ended, and checks its signed replies.
//
// The authority numbers each end. A service applies the ends in order and saves the position that it reached. It starts
// with a snapshot, page by page, and then asks for the changes after it.
//
// The package checks each reply on its own. It keeps nothing between calls and reads no clock, so the rest is the
// service's duty.
//
// For each reply:
//   - Read the sending time before each call of Changes. Instances that share saved state read it from the clock of
//     their shared database.
//   - Discard a reply that a later request has superseded, before any fault is reported and before any change of
//     freshness.
//   - Stop and alert on ErrMalformed, also when the signed fault is a number that went back, and on a RestartError
//     for a new history or a conflict. Alert on an UnsupportedKindError, and apply its known ends.
//   - Compare it with the saved position. In one history the number never goes back. The saved number never comes with
//     another entry ID, nor the saved entry ID with another number. No index of all earlier entry IDs is needed.
//   - Save the applied ends, Changes.Position, Changes.Signed and the sending time in one transaction. The authority
//     appends each end once. If a later entry repeats a record all the same, keep the first end for good.
//
// Only Changes with a nil error can open access or extend freshness. No page does. After a gap or a restore:
//   - Keep every end that was applied before, also when the new history is empty.
//   - Apply all pages of one snapshot. Remember the ID of the last entry of each page, because Cursor.After holds only
//     its number, and stop and alert if the next page uses that ID again.
//   - Catch up with Changes from the snapshot's Position, and then get a fresh confirmation from Changes. Stay closed
//     until then.
//
// The service sets a time limit for each call. Its freshness deadlines count the time that a machine was suspended, and
// no error extends them. After any other error it asks again, with a delay that grows up to a limit.
package signinclient

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// MaxReplyBytes is the longest reply that the client accepts, counted after any decompression. An authority with more
// changes than fit answers with a gap.
const MaxReplyBytes = 1 << 20

type Config struct {
	// URL is the full address of the authority's read: https, or http to a literal loopback address. It has no user name
	// and no fragment.
	URL string
	// Source is the name that the authority signs as its own. It stays the same when the authority is restored.
	Source string
	// Keys holds the trusted keys by key ID. The client takes no key from a reply.
	Keys map[string]ed25519.PublicKey
	// Kinds holds the kinds that the service can apply.
	Kinds []Kind
	// HTTP sends the requests, and its transport adds the service's credentials. Nil means http.Client's zero value.
	HTTP *http.Client
}

type Client struct {
	url    string
	source string
	keys   map[string]ed25519.PublicKey
	kinds  []Kind
	http   http.Client
}

func New(config Config) (*Client, error) {
	if !safeAddress(config.URL) {
		return nil, errors.New("signinclient: the URL is not a plain https address, or http to a literal loopback address")
	}
	if !plain(config.Source) {
		return nil, errors.New("signinclient: the source is empty or has a character that is not allowed")
	}
	if len(config.Keys) == 0 {
		return nil, errors.New("signinclient: no trusted key is configured")
	}
	keys := make(map[string]ed25519.PublicKey, len(config.Keys))
	for id, key := range config.Keys {
		if !plain(id) || len(key) != ed25519.PublicKeySize {
			return nil, errors.New("signinclient: a trusted key has no usable key ID or is not an Ed25519 public key")
		}
		keys[id] = slices.Clone(key)
	}
	if len(config.Kinds) == 0 {
		return nil, errors.New("signinclient: no supported kind is configured")
	}
	for i, kind := range config.Kinds {
		if kind.parts() == 0 || slices.Contains(config.Kinds[:i], kind) {
			return nil, errors.New("signinclient: a supported kind is unknown or named twice")
		}
	}
	client := &Client{url: config.URL, source: config.Source, keys: keys, kinds: slices.Clone(config.Kinds)}
	if config.HTTP != nil {
		client.http = *config.HTTP
	}
	// The transport adds credentials to every request, so a followed redirect would give them to another address.
	client.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, nil
}

// safeAddress says whether credentials may go to an address. A name such as localhost can resolve to another machine,
// so http needs the loopback address itself.
func safeAddress(text string) bool {
	address, err := url.Parse(text)
	if err != nil || address.User != nil || strings.Contains(text, "#") {
		return false
	}
	host, port := address.Hostname(), address.Port()
	ip := net.ParseIP(host)
	if ip == nil && (host == "" || strings.ContainsFunc(host, notInHostName)) {
		return false
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil && (port != "" || strings.HasSuffix(address.Host, ":")) {
		return false
	}
	return address.Scheme == "https" || (address.Scheme == "http" && ip.IsLoopback())
}

func notInHostName(r rune) bool {
	return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._", r)
}

// Position is a place in one history of the authority. Number 0, without an entry ID, is the place before entry 1.
type Position struct {
	History string `json:"history"`
	Number  int64  `json:"number"`
	EntryID string `json:"entry_id,omitempty"`
}

func (p Position) valid() bool {
	if p.Number == 0 {
		return plain(p.History) && p.EntryID == ""
	}
	return p.Number > 0 && plain(p.History) && plain(p.EntryID)
}

// Entry is one signed end of one record. The authority appends each end once. A record that is named again all the same
// comes back as an entry of its own, because only the service knows which ends it has applied. It keeps the first.
type Entry struct {
	Number int64     `json:"number"`
	ID     string    `json:"entry_id"`
	Time   time.Time `json:"time"`
	Kind   Kind      `json:"kind"`
	Parts  []string  `json:"parts"`
	// RecordID is computed with RecordID(Kind, Parts...). It is not in the signed JSON, and the JSON of an Entry leaves
	// it out.
	RecordID string `json:"-"`
}

// Changes holds every entry after the position that was asked from, up to Position, in the order of their numbers.
type Changes struct {
	Position Position
	Entries  []Entry
	// Wait is the signed time to wait before the next request. The reply itself is applied right away.
	Wait time.Duration
	// Signed is the whole signed reply as it was received, for the service to save beside Position.
	Signed []byte
}

// Changes asks for the entries after a position. With a nil error, the service is at Changes.Position once it has
// applied them. Any error confirms nothing.
func (c *Client) Changes(ctx context.Context, after Position) (Changes, error) {
	if !after.valid() {
		return Changes{}, errors.New("signinclient: the position to ask from is not one that an authority gives")
	}
	reply, err := c.ask(ctx, request{After: &after})
	if err != nil {
		return Changes{}, err
	}
	if reply.Outcome != "changes" {
		return Changes{}, reply.restart(after)
	}
	read, err := c.follow(after, reply)
	if err != nil {
		return Changes{}, err
	}
	if read.reached != reply.Position || reply.More != nil {
		return Changes{}, malformed("the changes do not end at the signed position")
	}
	if read.unsupported > 0 {
		return Changes{}, &UnsupportedKindError{Count: read.unsupported, Known: read.known, Wait: reply.wait}
	}
	return Changes{Position: reply.Position, Entries: read.known, Wait: reply.wait, Signed: reply.signed}, nil
}

// Cursor is a place in the snapshot at one position. The zero Cursor asks for the first page of a new snapshot.
type Cursor struct {
	At    Position `json:"at,omitzero"`
	After int64    `json:"after"`
}

// Page is a part of the snapshot at Position. All pages of a snapshot together hold every entry from number 1 to
// Position.
type Page struct {
	Position Position
	Entries  []Entry
	// Next asks for the page after this one. After the last page, Snapshot refuses it.
	Next Cursor
	Last bool
	// Wait is the signed time to wait before the next request. The page itself is applied right away.
	Wait time.Duration
	// Signed is the whole signed reply as it was received. It shows one page, not that the others were applied.
	Signed []byte
}

// Snapshot asks for one page of a snapshot. No page opens access or extends freshness: after the last one, ask Changes
// from its Position.
func (c *Client) Snapshot(ctx context.Context, from Cursor) (Page, error) {
	first := from == Cursor{}
	if !first && (!from.At.valid() || from.After <= 0 || from.After >= from.At.Number) {
		return Page{}, errors.New("signinclient: the cursor is not one that an earlier page of the snapshot gives")
	}
	reply, err := c.ask(ctx, request{Snapshot: &from})
	if err != nil {
		return Page{}, err
	}
	if reply.Outcome != "page" {
		if first {
			return Page{}, malformed("the first page of a snapshot has another outcome")
		}
		return Page{}, reply.restart(from.At)
	}
	if !first && reply.Position != from.At {
		return Page{}, malformed("the pages of the snapshot have different positions")
	}
	read, err := c.follow(Position{History: reply.Position.History, Number: from.After}, reply)
	if err != nil {
		return Page{}, err
	}
	last := read.reached == reply.Position
	if !last && (len(reply.Entries) == 0 || read.reached.Number >= reply.Position.Number) {
		return Page{}, malformed("the page does not lead to the signed position")
	}
	if reply.More == nil || *reply.More == last {
		return Page{}, malformed("the page does not say correctly whether more follow")
	}
	if read.unsupported > 0 {
		return Page{}, &UnsupportedKindError{Count: read.unsupported, Known: read.known, Wait: reply.wait}
	}
	return Page{
		Position: reply.Position,
		Entries:  read.known,
		Next:     Cursor{At: reply.Position, After: read.reached.Number},
		Last:     last,
		Wait:     reply.wait,
		Signed:   reply.signed,
	}, nil
}

type request struct {
	Challenge string    `json:"challenge"`
	Kinds     []Kind    `json:"kinds"`
	After     *Position `json:"after,omitempty"`
	Snapshot  *Cursor   `json:"snapshot,omitempty"`
}

func (c *Client) ask(ctx context.Context, question request) (answer, error) {
	question.Challenge = rand.Text()
	question.Kinds = c.kinds
	body, err := json.Marshal(question)
	if err != nil {
		return answer{}, fmt.Errorf("signinclient: write the request: %w", err)
	}
	call, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return answer{}, fmt.Errorf("signinclient: make the request: %w", err)
	}
	call.Header.Set("Content-Type", "application/json")
	response, err := c.http.Do(call)
	if err != nil {
		return answer{}, transferError{err}
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return answer{}, &StatusError{Code: response.StatusCode}
	}
	signed, err := io.ReadAll(io.LimitReader(response.Body, MaxReplyBytes+1))
	if err != nil {
		return answer{}, transferError{err}
	}
	return c.open(signed, question.Challenge, body)
}
