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
//     freshness. Check this again, with the saved positions, in the transaction that saves the result.
//   - Stop and alert on ErrMalformed, also when the signed fault is a number that went back, and on a RestartError
//     for a new history or a conflict. Alert on an UnsupportedKindError, and apply its known ends.
//   - Save the applied ends, Changes.Position, Changes.Signed and the sending time in one transaction. The authority
//     appends each end once. If a later entry repeats a record all the same, keep the first end for good.
//
// The service also saves each verified position that it has not applied yet. It can have several at once, and they
// outlive its own restart. With them it finds an authority that was restored under the same history name, if that
// authority never gives an entry ID twice:
//   - Verified positions are Changes.Position, Page.Position, UnsupportedKindError.Latest and the Latest of a gap.
//     Save each before the next call.
//   - Pass the greatest saved or applied position to each call as highest. Choose it before the first page of a
//     snapshot, and pass the same one for all its pages. An answer that cannot contain it is a RestartError.
//   - The call compares no other saved position. So compare each one yourself when the entries reach its number: the
//     entry with that number must have its entry ID. Otherwise stop and alert as after a conflict, and apply nothing
//     from that answer.
//   - Remove a saved position only in the transaction that applies the entries up to its number, and only if its entry
//     matched. That an answer ends higher is not enough. An UnsupportedKindError removes none and extends no
//     freshness, because Known can leave that entry out.
//   - After a new history or a conflict, only an operator's decision resets these positions. Snapshot takes the zero
//     Position if the service has no verified position yet. Changes needs one.
//
// Only Changes with a nil error can open access or extend freshness. No page does. After a gap or a restore:
//   - Keep every end that was applied before, also when the new history is empty.
//   - Apply all pages of one snapshot, and pass the same highest position for each. Remember the ID of the last entry
//     of each page, because Cursor.After holds only its number, and stop and alert if the next page uses that ID again.
//   - Catch up with Changes from the snapshot's Position, and then get a fresh confirmation: one more Changes with a
//     nil error, with or without entries. Stay closed until then.
//
// The service sets a time limit for each call. Its freshness deadlines count the time that a machine was suspended, and
// no error extends them. After any other error it asks again, with a delay that grows up to a limit. It alerts when such
// errors last, because some do not end by themselves: a new key that the service was not given, or a saved position that
// Changes refuses. The text of a network error leaves its cause out. errors.Unwrap gives that cause, and it can quote
// what the peer sent.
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

// Config is what New needs. Only HTTP can be left out.
//   - URL is the full address of the authority's read: https, or http to a literal loopback address, because a name
//     such as localhost can resolve to another machine. It has no user name and no fragment.
//   - Source is the name that the authority signs as its own. It stays the same when the authority is restored.
//   - Keys holds the trusted keys by key ID. The client takes no key from a reply.
//   - Kinds holds the kinds that the service applies. It is no filter: an entry of another kind stops Changes and
//     Snapshot with an UnsupportedKindError until the service applies that kind too. Never name a kind that it does
//     not apply.
//   - HTTP sends the requests, and its transport adds the service's credentials. Nil means http.Client's zero value.
type Config struct {
	URL    string
	Source string
	Keys   map[string]ed25519.PublicKey
	Kinds  []Kind
	HTTP   *http.Client
}

// Client asks one authority. Goroutines can share it. It never changes, so a new key needs a new Client.
type Client struct {
	url    string
	source string
	keys   map[string]ed25519.PublicKey
	kinds  []Kind
	http   http.Client
}

// New checks and copies config. It refuses a key of zeros, because anyone can make signatures for a key that was never
// filled in. Its copy of config.HTTP follows no redirect, which would take the credentials to another address.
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
		if !plain(id) || len(key) != ed25519.PublicKeySize || bytes.Equal(key, make([]byte, ed25519.PublicKeySize)) {
			return nil, fmt.Errorf("signinclient: the trusted key %q has no usable ID or is no usable Ed25519 public key", id)
		}
		keys[id] = slices.Clone(key)
	}
	if len(config.Kinds) == 0 {
		return nil, errors.New("signinclient: no supported kind is configured")
	}
	for i, kind := range config.Kinds {
		if kind.parts() == 0 || slices.Contains(config.Kinds[:i], kind) {
			return nil, fmt.Errorf("signinclient: the supported kind %q is unknown or named twice", kind)
		}
	}
	client := &Client{url: config.URL, source: config.Source, keys: keys, kinds: slices.Clone(config.Kinds)}
	if config.HTTP != nil {
		client.http = *config.HTTP
	}
	client.http.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return client, nil
}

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

func (p Position) reaches(q Position) bool {
	return p == q || (p.History == q.History && p.Number > q.Number && p.EntryID != q.EntryID)
}

// Entry is one signed end of one record. The authority appends each end once. A record that is named again all the same
// comes back as an entry of its own, because only the service knows which ends it has applied. It keeps the first.
// RecordID is RecordID(Kind, Parts...), which the client computes. It is not in the signed JSON, and an Entry that is
// saved as JSON loses it.
type Entry struct {
	Number   int64     `json:"number"`
	ID       string    `json:"entry_id"`
	Time     time.Time `json:"time"`
	Kind     Kind      `json:"kind"`
	Parts    []string  `json:"parts"`
	RecordID string    `json:"-"`
}

// Changes holds every entry after the position that was asked from, up to Position, in the order of their numbers.
//
// Wait is the signed time to wait before the next request. The entries are applied right away. Signed is the whole
// signed reply as it was received, for the service to save beside Position as evidence. This package cannot check it
// again, because the client keeps no challenge.
type Changes struct {
	Position Position
	Entries  []Entry
	Wait     time.Duration
	Signed   []byte
}

// Changes asks for the entries after a position that the service has applied. highest is the highest verified position
// that it saved, and an answer that cannot contain it is a RestartError. With a nil error, the service is at
// Changes.Position once it has applied the entries. Any error confirms nothing.
func (c *Client) Changes(ctx context.Context, after, highest Position) (Changes, error) {
	if !after.valid() {
		return Changes{}, errors.New("signinclient: the position to ask from is not one that an authority gives")
	}
	if !highest.valid() || !highest.reaches(after) {
		return Changes{}, errors.New("signinclient: the highest position is not one that an authority gives, or is behind")
	}
	reply, err := c.ask(ctx, request{After: &after})
	if err != nil {
		return Changes{}, err
	}
	if reply.Outcome != "changes" {
		return Changes{}, reply.restart(after, highest)
	}
	read, err := c.follow(after, reply)
	if err != nil {
		return Changes{}, err
	}
	if read.reached != reply.Position || reply.More != nil {
		return Changes{}, malformed("the changes do not end at the signed position")
	}
	if err := reply.check(read, highest); err != nil {
		return Changes{}, err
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
//
// Position is where the whole snapshot ends: the service is there only after it has applied every page. Next asks for
// the page after this one. After the last page, Snapshot refuses it. Wait is the signed time to wait before the next
// request. The page itself is applied right away. Signed is the whole signed reply as it was received. It shows one
// page, not that the others were applied.
type Page struct {
	Position Position
	Entries  []Entry
	Next     Cursor
	Last     bool
	Wait     time.Duration
	Signed   []byte
}

// Snapshot asks for one page of a snapshot. No page opens access or extends freshness: after the last one, ask Changes
// from its Position. highest is the highest verified position that the service saved, the same for all pages of one
// snapshot, or Position{} if it has none yet. An answer that cannot contain it is a RestartError.
func (c *Client) Snapshot(ctx context.Context, from Cursor, highest Position) (Page, error) {
	first := from == Cursor{}
	if !first && (!from.At.valid() || from.After <= 0 || from.After >= from.At.Number) {
		return Page{}, errors.New("signinclient: the cursor is not one that an earlier page of the snapshot gives")
	}
	if highest != (Position{}) && (!highest.valid() || (!first && !from.At.reaches(highest))) {
		return Page{}, errors.New("signinclient: the highest position is not one that an authority gives, or is beyond the cursor")
	}
	reply, err := c.ask(ctx, request{Snapshot: &from})
	if err != nil {
		return Page{}, err
	}
	if reply.Outcome != "page" {
		if first {
			return Page{}, malformed("the first page of a snapshot has another outcome")
		}
		return Page{}, reply.restart(from.At, highest)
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
	if err := reply.check(read, highest); err != nil {
		return Page{}, err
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
