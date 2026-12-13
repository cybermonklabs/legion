// Package privatebucket is the one Go shape of the KV bucket envoy_private_projects (Bucket),
// which Dispatch writes and every listener reads to decide which sessions a closing or private
// project's messages reach. KeyList identifies missing keys; Reconciled establishes that
// Dispatch finished writing the current bucket generation.
//
// It is also the one way Dispatch reaches the bucket on Envoy's bus (client.go): a Client, which
// cmd/dispatch wraps around its bus client, answers its Connection, whose opens answer a Handle
// on the bucket, through which internal/dispatch/access reads, writes, deletes and scans keys. Each
// call is bounded by WriteTimeout, and none of them hands out a NATS connection, a JetStream
// context or a bus handle. The listener reads the bucket through a watch of its own
// (cmd/listener/private_projects.go) and takes only the values and their rules from here.
//
// The package links no database code, neither pgx nor internal/dispatch/store, because the
// listener links neither (TestEdgeListenerLinksNoDispatchStore in cmd/listener).
package privatebucket

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fold"
)

// Bucket is the bucket's name, written once as bus.PrivateProjectsBucket.
const Bucket = bus.PrivateProjectsBucket

// No project key (contracts.ProjectKeyPattern) can name this record.
const LimitedMembersKey = "limited-members"

const ReconciledKey = "reconciled"
const KeyListKey = "key-list"

const (
	// FailClosedAfter is how old the listener's last confirmation of its copy of the bucket may
	// be before the listener fails closed (cmd/listener/private_projects.go) until the next one.
	// It is half of the API's developerBoxSettle (internal/dispatch/api/project_closing.go), 60
	// seconds, the least time a project's closing
	// state lasts after Dispatch writes the project's key and before its switch to private
	// completes, so a listener that has not applied the key has failed closed before the switch:
	// the worst case from a key's write to a listener's fail-closed is FailClosedAfter +
	// ProbeEvery, 32 seconds.
	FailClosedAfter = 30 * time.Second
	// ProbeEvery is the period of the listener's probe of the bucket
	// (cmd/listener/private_projects.go): a STREAM.INFO of the bucket's stream, whose answer
	// confirms the listener's copy current when the stream's last sequence is at most the newest
	// revision the copy has applied, and the period at which a listener that found no bucket asks
	// again. nats.go consumes the watch's own idle heartbeat (internal/kvwatch/stream.go), so this
	// probe is what tells a quiet bucket from a stalled watch. At 2 seconds it adds 2 seconds to
	// FailClosedAfter's bound, and a new bucket's first key reaches a listener at most 2 seconds
	// after Dispatch creates the bucket.
	ProbeEvery = 2 * time.Second
	// A cold all-public process must also restore an empty, complete bucket after storage loss.
	ReconcileEvery = 15 * time.Second
	// WriteTimeout bounds each call Dispatch makes on the bucket (internal/dispatch/access,
	// through Connection and Handle): its create or open, a read of the stream state, a read
	// of one or every key, and a put or delete. Dispatch makes them holding the
	// bucket's advisory lock, inside the transaction of the access write that fails when they
	// fail, so a hub that does not answer fails that write rather than holding the lock every
	// other access write waits on. 5 seconds is the wait nats.go gives one JetStream API request
	// by default, which a healthy hub answers in milliseconds.
	WriteTimeout = 5 * time.Second
)

var (
	// ErrNotARecord is a value Decode refuses: anything but an exact record of the key it was
	// read at. A reader takes nothing else because a client with a JetStream API grant can make
	// the server store a JetStream answer on a key subject of the bucket by naming that subject
	// as its request's reply, and such an answer,
	// {"type":"io.nats.jetstream.api.v1.consumer_create_response","error":{"code":400}}, is no
	// record. The error Decode answers names the key and the rule the value breaks, never a
	// person, channel or project the value holds.
	ErrNotARecord = errors.New("privatebucket: not a record")
	// ErrValueTooLarge is Encode's refusal of a value larger than the max payload of the
	// connection that would write it (nats.Conn.MaxPayload), which the hub refuses as one
	// message, and Handle.Put's of a value the bus refuses for its size. The error Encode answers
	// names the key, the value's size and the limit, and the error Put answers wraps the bus's,
	// which names them too.
	ErrValueTooLarge = errors.New("privatebucket: value larger than the connection's max payload")
)

// projectKey is a whole project key, the one rule Dispatch creates keys by.
var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

// Value excludes types whose records Dispatch does not write.
type Value interface {
	// Key is the bucket key the value is stored at, which the value names.
	Key() string
	// check answers why the value is no record Decode takes at Key, or nil.
	check() error
	// record is the value as the JSON object the bucket stores.
	record() any
}

// Project is the value of a closing or private project's key: the project's key, its Slack
// channel ids (projects.slack_channels), the people who see it, each person in the form
// ciphertoken.Caller.Person takes (fold.Login, which model.CanonicalLogin reads), and the time
// from which the project's messages are stored in the private form (private_since, which Dispatch
// keeps in projects.private_since). Each list is sorted in byte order and holds each entry once,
// and the time is in UTC at microsecond precision. As JSON:
//
//	{"key":"PRIV","slack_channels":["C0123ABC"],"people":["a@example.com","b@example.com"],"private_since":"2026-11-29T14:49:17.123456Z"}
//
// A Project comes from NewProject or Decode.
type Project struct {
	key           string
	slackChannels []string
	people        []string
	privateSince  time.Time
}

// NewProject is the Project of key with slackChannels and people in any order, private since
// privateSince: it copies both lists, puts each person in the form ciphertoken.Caller.Person takes
// (fold.Login), sorts both lists and keeps each entry once, and holds privateSince in UTC with
// every digit below the microsecond, which Postgres does not store, cut off, so the value Dispatch
// writes from its tables is the one Decode encodes again. It checks nothing else, so Encode
// refuses a key that is no project key, an empty entry and the zero time.
func NewProject(key string, slackChannels, people []string, privateSince time.Time) Project {
	canonical := append([]string{}, people...)
	for i, person := range canonical {
		canonical[i] = fold.Login(person)
	}
	slackChannels = sortedSet(append([]string{}, slackChannels...))
	return Project{key: key, slackChannels: slackChannels, people: sortedSet(canonical),
		privateSince: privateSince.UTC().Truncate(time.Microsecond)}
}

// Key is the project's key, the bucket key its value is stored at.
func (p Project) Key() string {
	return p.key
}

// SlackChannels is the project's Slack channel ids, sorted. The list is the value's own: a reader
// reads it and never changes it.
func (p Project) SlackChannels() []string {
	return p.slackChannels
}

// People is the people who see the project, each in the form ciphertoken.Caller.Person takes,
// sorted. The list is the value's own: a reader reads it and never changes it.
func (p Project) People() []string {
	return p.people
}

// PrivateSince is the time from which the project's messages are stored in the private form: the
// time of the key's first put, which Dispatch writes unchanged at each later put of the key.
func (p Project) PrivateSince() time.Time {
	return p.privateSince
}

// Sees reports whether person, in the form ciphertoken.Caller.Person takes, sees the project. No
// value holds the empty person, so a token that names no person sees no project here; whether it
// passes the person check is its reader's rule.
func (p Project) Sees(person string) bool {
	_, found := slices.BinarySearch(p.people, person)
	return found
}

func (p Project) check() error {
	if !projectKey.MatchString(p.key) {
		return errors.New("the key is not " + projectKeyRule)
	}
	if err := checkSet("slack_channels", p.slackChannels, isChannel, "a channel id"); err != nil {
		return err
	}
	if err := checkSet("people", p.people, isPerson, personForm); err != nil {
		return err
	}
	switch {
	case p.privateSince.IsZero():
		return errors.New("private_since is the zero time")
	case p.privateSince.Location() != time.UTC:
		return errors.New("private_since is not in UTC")
	case p.privateSince.Nanosecond()%int(time.Microsecond) != 0:
		return errors.New("private_since is finer than a microsecond")
	}
	return nil
}

func (p Project) record() any {
	return projectRecord{Key: p.key, SlackChannels: p.slackChannels, People: p.people, PrivateSince: &p.privateSince}
}

// projectRecord is a Project as the bucket stores it.
type projectRecord struct {
	Key           string     `json:"key"`
	SlackChannels []string   `json:"slack_channels"`
	People        []string   `json:"people"`
	PrivateSince  *time.Time `json:"private_since"`
}

// LimitedMembers is the value of LimitedMembersKey: each limited member, in the form
// ciphertoken.Caller.Person takes, with the keys of every project, public or private, that the
// person sees, sorted with each key once. As JSON:
//
//	{"key":"limited-members","members":{"a@example.com":["PRIV","PUB"]}}
//
// The zero LimitedMembers names no limited member, {"key":"limited-members","members":{}}.
// A LimitedMembers comes from NewLimitedMembers or Decode.
type LimitedMembers struct {
	members map[string][]string
}

// NewLimitedMembers is the LimitedMembers of members, each limited member with the keys of the
// projects the person sees, in any order: it copies members, puts each person in the form
// ciphertoken.Caller.Person takes (fold.Login), joins the lists of two spellings of one person,
// sorts each list and keeps each key once. It checks nothing else, so Encode refuses an empty
// person and a key that is no project key. A nil or empty members names no limited member.
func NewLimitedMembers(members map[string][]string) LimitedMembers {
	canonical := make(map[string][]string, len(members))
	for person, projects := range members {
		person = fold.Login(person)
		seen, found := canonical[person]
		if !found {
			seen = []string{}
		}
		canonical[person] = append(seen, projects...)
	}
	for person, projects := range canonical {
		canonical[person] = sortedSet(projects)
	}
	return LimitedMembers{members: canonical}
}

// Key is LimitedMembersKey, the bucket key the value is stored at.
func (LimitedMembers) Key() string {
	return LimitedMembersKey
}

// Projects is the keys of every project person, in the form ciphertoken.Caller.Person takes,
// sees, sorted, and limited reports whether person is a limited member at all: a person the value
// does not name is none. The list is the value's own: a reader reads it and never changes it.
func (m LimitedMembers) Projects(person string) (projects []string, limited bool) {
	projects, limited = m.members[person]
	return projects, limited
}

// NamesAnyone reports whether the value names at least one limited member. The zero
// LimitedMembers names none.
func (m LimitedMembers) NamesAnyone() bool {
	return len(m.members) > 0
}

func (m LimitedMembers) check() error {
	for person, projects := range m.members {
		if !isPerson(person) {
			return errors.New("a member is not " + personForm)
		}
		if err := checkSet("a member's projects", projects, projectKey.MatchString, projectKeyRule); err != nil {
			return err
		}
	}
	return nil
}

func (m LimitedMembers) record() any {
	members := m.members
	if members == nil {
		members = map[string][]string{}
	}
	return limitedMembersRecord{Key: LimitedMembersKey, Members: members}
}

// limitedMembersRecord is a LimitedMembers as the bucket stores it.
type limitedMembersRecord struct {
	Key     string              `json:"key"`
	Members map[string][]string `json:"members"`
}

// Reconciled binds a completed database snapshot to the stream that received its writes.
type Reconciled struct {
	ReconciledAt time.Time `json:"reconciled_at"`
	Generation   time.Time `json:"generation"`
}

func (Reconciled) Key() string { return ReconciledKey }

func (r Reconciled) check() error {
	if r.ReconciledAt.IsZero() || r.Generation.IsZero() {
		return errors.New("reconciled_at or generation is absent, null or the zero time")
	}
	if r.ReconciledAt.Location() != time.UTC || r.Generation.Location() != time.UTC {
		return errors.New("reconciled_at or generation is not in UTC")
	}
	return nil
}

func (r Reconciled) record() any { return r }

// A watch needs no age bound because later writes arrive through the same generation's watch.
func (r Reconciled) Complete(info StreamState, now time.Time, bound time.Duration) bool {
	return r.check() == nil && r.Generation.Equal(info.Created) &&
		(bound == 0 || now.Sub(r.ReconciledAt) <= bound)
}

// A missing bucket's zero StreamState cannot match a valid marker's generation.
func Complete(info StreamState, value []byte, now time.Time, bound time.Duration) bool {
	decoded, err := Decode(ReconciledKey, value)
	if err != nil {
		return false
	}
	return decoded.(Reconciled).Complete(info, now, bound)
}

// KeyList is the value of KeyListKey: the key of each closing or private project Dispatch holds
// in the bucket, and LimitedMembersKey where Dispatch holds that key, sorted in byte order with
// each key once. Dispatch writes it from its first write of the bucket on, before a transaction
// commits only adding to it, so a key that a transaction takes out stays named until it commits
// (internal/dispatch/access). A listener answers unknown for a key the list names and its copy
// lacks, and for every project while the bucket's stream has stored a message and its copy holds
// no valid KeyList (cmd/listener/private_projects.go). As JSON:
//
//	{"key":"key-list","keys":["PRIV","limited-members"]}
//
// The zero KeyList names no key, {"key":"key-list","keys":[]}: the list of a bucket Dispatch holds
// no key in. A KeyList comes from NewKeyList or Decode.
type KeyList struct {
	keys []string
}

// NewKeyList is the KeyList of keys in any order: it copies keys, sorts them and keeps each key
// once. It checks nothing else, so Encode refuses a key that is neither a project key nor
// LimitedMembersKey.
func NewKeyList(keys []string) KeyList {
	return KeyList{keys: sortedSet(append([]string{}, keys...))}
}

// Key is KeyListKey, the bucket key the value is stored at.
func (KeyList) Key() string {
	return KeyListKey
}

// Keys is every key the list names, sorted. The list is the value's own: a reader reads it and
// never changes it.
func (l KeyList) Keys() []string {
	return l.keys
}

// Names reports whether the list names key.
func (l KeyList) Names(key string) bool {
	_, found := slices.BinarySearch(l.keys, key)
	return found
}

func (l KeyList) check() error {
	return checkSet("keys", l.keys, isHeldKey, heldKeyRule)
}

func (l KeyList) record() any {
	keys := l.keys
	if keys == nil {
		keys = []string{}
	}
	return keyListRecord{Key: KeyListKey, Keys: keys}
}

// keyListRecord is a KeyList as the bucket stores it.
type keyListRecord struct {
	Key  string   `json:"key"`
	Keys []string `json:"keys"`
}

// The rules each entry of a value keeps, as the refusals of Encode and Decode name them.
const (
	personForm     = "a person in the form ciphertoken.Caller.Person takes (fold.Login)"
	projectKeyRule = "a project key (contracts.ProjectKeyPattern)"
	heldKeyRule    = projectKeyRule + " or " + LimitedMembersKey
)

func isChannel(channel string) bool {
	return channel != ""
}

func isPerson(person string) bool {
	return person != "" && fold.Login(person) == person
}

// isHeldKey reports whether key is one a KeyList names: a project key or LimitedMembersKey.
func isHeldKey(key string) bool {
	return key == LimitedMembersKey || projectKey.MatchString(key)
}

// sortedSet sorts list in byte order and keeps each entry once, in list's own array.
func sortedSet(list []string) []string {
	slices.Sort(list)
	return slices.Compact(list)
}

// checkSet answers why list, the field name of a value, is no list a value holds: an entry that
// is not valid (what rule says), or one that does not sort after the entry before it in byte
// order. It names the entry's place, never the entry.
func checkSet(name string, list []string, valid func(string) bool, rule string) error {
	for i, entry := range list {
		switch {
		case !valid(entry):
			return fmt.Errorf("entry %d of %s is not %s", i, name, rule)
		case i == 0:
		case entry == list[i-1]:
			return fmt.Errorf("entry %d of %s repeats the entry before it", i, name)
		case entry < list[i-1]:
			return fmt.Errorf("entry %d of %s sorts before the entry before it (byte order)", i, name)
		}
	}
	return nil
}

// Encode is value as the bucket stores it, the one encoder of a value: Dispatch writes each value
// through it, and so does each test that puts one. It changes nothing in value: it refuses a value
// Decode would refuse at value.Key() (a key that is no project key, a list not sorted with each
// entry once, an empty entry, a person not in the form ciphertoken.Caller.Person takes, a key
// list's key that is neither a project key nor LimitedMembersKey, a private_since that is the zero
// time, not in UTC or finer than a microsecond), and it refuses a value larger than maxPayload, the
// max payload of the connection that writes it (nats.Conn.MaxPayload), with ErrValueTooLarge.
// NewProject, NewLimitedMembers and NewKeyList build a value Encode takes from lists in any order.
func Encode(value Value, maxPayload int64) ([]byte, error) {
	key := value.Key()
	if err := value.check(); err != nil {
		return nil, fmt.Errorf("privatebucket: refusing the value of key %q: %w", key, err)
	}
	data, err := json.Marshal(value.record())
	if err != nil {
		return nil, fmt.Errorf("privatebucket: encode the value of key %q: %w", key, err)
	}
	if int64(len(data)) > maxPayload {
		return nil, fmt.Errorf("%w: the value of key %q is %d bytes and the limit is %d bytes",
			ErrValueTooLarge, key, len(data), maxPayload)
	}
	return data, nil
}

// Decode reads data, the value stored at key of the bucket, and answers it only when it is an
// exact record of key: one JSON object with nothing after it, holding every field of key's value
// and no other, no list and no time null, the key it names equal to key, each list sorted in byte
// order with each entry once and no entry empty, each person in the form
// ciphertoken.Caller.Person takes, each project key a project key (contracts.ProjectKeyPattern), a
// key list's keys each a project key or LimitedMembersKey, a project's private_since a time in UTC
// at microsecond precision that is not the zero time, and data byte for byte the one encoding
// Encode writes for that value, so a field name in another letter case, a repeated field or added
// whitespace, which encoding/json reads past, is no record either. ReconciledKey, LimitedMembersKey
// and KeyListKey each accept only their own record type.
func Decode(key string, data []byte) (Value, error) {
	value, err := decode(key, data)
	if err == nil {
		err = value.check()
	}
	if err == nil {
		var canonical []byte
		if canonical, err = json.Marshal(value.record()); err == nil && !bytes.Equal(canonical, data) {
			err = errors.New("not the one encoding of the record Encode writes")
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: key %q: %w", ErrNotARecord, key, err)
	}
	return value, nil
}

// decode reads data as the record of key's kind, holding every field of it and naming key, and
// checks nothing else.
func decode(key string, data []byte) (Value, error) {
	switch {
	case key == ReconciledKey:
		var record Reconciled
		if err := decodeExact(data, &record); err != nil {
			return nil, err
		}
		return record, nil
	case key == LimitedMembersKey:
		var record limitedMembersRecord
		if err := decodeExact(data, &record); err != nil {
			return nil, err
		}
		if record.Key != key {
			return nil, errors.New("the value names another key")
		}
		if record.Members == nil {
			return nil, errors.New("members is absent or null")
		}
		for _, projects := range record.Members {
			if projects == nil {
				return nil, errors.New("a member's projects are null")
			}
		}
		return LimitedMembers{members: record.Members}, nil
	case key == KeyListKey:
		var record keyListRecord
		if err := decodeExact(data, &record); err != nil {
			return nil, err
		}
		switch {
		case record.Key != key:
			return nil, errors.New("the value names another key")
		case record.Keys == nil:
			return nil, errors.New("keys is absent or null")
		}
		return KeyList{keys: record.Keys}, nil
	case projectKey.MatchString(key):
		var record projectRecord
		if err := decodeExact(data, &record); err != nil {
			return nil, err
		}
		switch {
		case record.Key != key:
			return nil, errors.New("the value names another key")
		case record.SlackChannels == nil:
			return nil, errors.New("slack_channels is absent or null")
		case record.People == nil:
			return nil, errors.New("people is absent or null")
		case record.PrivateSince == nil:
			return nil, errors.New("private_since is absent or null")
		}
		return Project{key: record.Key, slackChannels: record.SlackChannels, people: record.People,
			privateSince: *record.PrivateSince}, nil
	default:
		return nil, errors.New("the key is neither " + ReconciledKey + ", " + LimitedMembersKey + ", " + KeyListKey + " nor a project key")
	}
}

// decodeExact decodes data into record, refusing a field record does not have, a value of another
// type and anything after the one JSON value.
func decodeExact(data []byte, record any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(record); err != nil {
		return fmt.Errorf("not one JSON object of the record's fields: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errors.New("data after the record")
	}
	return nil
}

// KeyValueConfig is the bucket's configuration for Dispatch's create of it (Connection.Ensure),
// which Dispatch makes before its first key write and a listener never makes: Bucket; one value
// per key (History 1), since a reader takes only a key's latest value; no age (TTL), since a key
// lives exactly as long as what it says does; file storage; and replicas copies, the count of the
// notification stream's own (bus.WithReplicas).
func KeyValueConfig(replicas int) *nats.KeyValueConfig {
	return &nats.KeyValueConfig{
		Bucket:   Bucket,
		History:  1,
		Storage:  nats.FileStorage,
		Replicas: replicas,
	}
}
