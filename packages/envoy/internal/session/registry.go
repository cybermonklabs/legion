package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

var ErrEntryUnbound = errors.New("the session record is not the registration of its key")

// SessionEntry is a session's registration, as its bucket holds it.
type SessionEntry struct {
	SessionID           string           `json:"session_id,omitempty"`
	Port                int              `json:"port"`
	MachineID           string           `json:"machine_id"`
	Dir                 string           `json:"dir"`
	Title               string           `json:"title"`
	Capabilities        []string         `json:"capabilities"`
	UpdatedAt           int64            `json:"updated_at"`
	SelfSubscribed      bool             `json:"self_subscribed,omitempty"`
	AdmissionToken      string           `json:"admission_token,omitempty"`
	Host                string           `json:"host,omitempty"`
	MachineLabel        string           `json:"machine_label,omitempty"`
	TmuxPlace           *TmuxPlace       `json:"tmux_place,omitempty"`
	Delivery            string           `json:"delivery,omitempty"`
	Epoch               string           `json:"epoch,omitempty"`
	ConsumerStart       uint64           `json:"consumer_start,omitempty"`
	ConsumerCreatedAt   time.Time        `json:"consumer_created_at,omitzero"`
	ConsumerStay        uint64           `json:"consumer_stay,omitempty"`
	ConsumerUnconfirmed string           `json:"consumer_unconfirmed,omitempty"`
	Plugin              string           `json:"plugin,omitempty"`
	PluginVersion       string           `json:"plugin_version,omitempty"`
	ClientInstanceID    string           `json:"client_instance_id,omitempty"`
	Projects            []string         `json:"projects"`
	BrokerToken         bool             `json:"broker_token,omitempty"`
	CredentialAt        int64            `json:"credential_at,omitempty"`
	NarrowedUntil       int64            `json:"narrowed_until,omitempty"`
	ClaimedAt           int64            `json:"claimed_at,omitempty"`
	KeylessAdmission    string           `json:"keyless_admission,omitempty"`
	ElsewhereAdmission  string           `json:"elsewhere_admission,omitempty"`
	RepositoryGap       string           `json:"repository_gap,omitempty"`
	ToldResumeGap       *ToldResumePoint `json:"told_resume_gap,omitempty"`
	ConfirmsGap         bool             `json:"confirms_gap,omitempty"`
	EndDoubt            string           `json:"end_doubt,omitempty"`
	RefusedProjects     []string         `json:"refused_projects,omitempty"`
	ProjectsCheckedAt   int64            `json:"projects_checked_at,omitempty"`
}

// ToldResumePoint names a session's resume point whose gap a registration's answer told
// (SessionEntry.ToldResumeGap): the identity of the stream the point names, and the stream
// sequence the session said it had taken.
type ToldResumePoint struct {
	StreamID string `json:"stream_id"`
	Seq      uint64 `json:"seq"`
}

type storedEntry struct {
	SessionEntry
	SessionID json.RawMessage `json:"session_id"`
	Projects  json.RawMessage `json:"projects"`
}

func DecodeEntry(key string, value []byte) (SessionEntry, error) {
	var stored storedEntry
	if err := json.Unmarshal(value, &stored); err != nil {
		return SessionEntry{}, err
	}
	entry := stored.SessionEntry
	if stored.Projects != nil {
		if err := json.Unmarshal(stored.Projects, &entry.Projects); err != nil {
			return SessionEntry{}, err
		}
	}
	if stored.SessionID == nil {
		return entry, nil
	}
	switch {
	case json.Unmarshal(stored.SessionID, &entry.SessionID) != nil || entry.SessionID != key:
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names session %s", ErrEntryUnbound, key, stored.SessionID)
	case entry.MachineID == "":
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names no machine", ErrEntryUnbound, key)
	case entry.UpdatedAt <= 0:
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names no registration time", ErrEntryUnbound, key)
	case stored.Projects == nil:
		return SessionEntry{}, fmt.Errorf("%w: stored under %s, it names no projects", ErrEntryUnbound, key)
	}
	return entry, nil
}

type TmuxPlace = listenerwire.TmuxPlace

const DeliveryConsumer = "consumer"

// SessionRegistryOption sets how OpenSessionRegistry opens the bucket and what dates its records.
type SessionRegistryOption func(*sessionRegistryOpts)

type sessionRegistryOpts struct {
	maxAge      time.Duration
	requestWait time.Duration
	now         func() time.Time
}

const sessionBucketRequestWait = 10 * time.Second

func WithSessionMaxAge(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.maxAge = d }
}

func WithSessionClock(now func() time.Time) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.now = now }
}

func WithSessionRequestWait(d time.Duration) SessionRegistryOption {
	return func(o *sessionRegistryOpts) {
		if d > 0 {
			o.requestWait = d
		}
	}
}

// SessionRegistry writes and reads the records of the session bucket for the tests of code that still
// reads them. No program opens one.
type SessionRegistry struct {
	sessions bus.KeyValue
	now      func() time.Time
}

// OpenSessionRegistry opens the session bucket, and makes it where it is missing.
func OpenSessionRegistry(ctx context.Context, conn *nats.Conn, options ...SessionRegistryOption) (*SessionRegistry, error) {
	opts := sessionRegistryOpts{maxAge: bus.SessionBucketMaxAge, requestWait: sessionBucketRequestWait, now: time.Now}
	for _, option := range options {
		option(&opts)
	}
	js, err := bus.JetStreamOn(conn, nats.MaxWait(opts.requestWait))
	if err != nil {
		return nil, err
	}
	sessions, err := bus.EnsureKeyValue(ctx, conn, js, &nats.KeyValueConfig{Bucket: bus.SessionBucket, TTL: opts.maxAge, Replicas: 1, Storage: nats.FileStorage})
	if err != nil {
		return nil, err
	}
	return &SessionRegistry{sessions: sessions, now: opts.now}, nil
}

// Put writes entry as sessionID's registration of this moment.
func (r *SessionRegistry) Put(sessionID string, entry SessionEntry) error {
	if entry.MachineID == "" {
		return fmt.Errorf("%w: the entry of %s names no machine", ErrEntryUnbound, sessionID)
	}
	entry.SessionID, entry.UpdatedAt = sessionID, r.now().UnixMilli()
	value, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	_, err = r.sessions.PutWithin(context.Background(), sessionID, value)
	return err
}

// Refresh reads sessionID's registration from the bucket.
func (r *SessionRegistry) Refresh(ctx context.Context, sessionID string) (SessionEntry, error) {
	stored, err := r.sessions.GetWithin(ctx, sessionID)
	if err != nil {
		return SessionEntry{}, fmt.Errorf("read session %s from the bucket: %w", sessionID, err)
	}
	return DecodeEntry(sessionID, stored.Value())
}
