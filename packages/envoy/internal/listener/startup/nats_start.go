// Package startup carries a listener from its first connect to NATS until its stores are open. Each step
// waits out what a later try can get past, names in the log what it waits for, and ends the process on
// anything else. The gates answer the routes until the listener can serve them.
package startup

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

// Config is what a start needs of its listener. Replicas is the copies that the settings ask of each
// store, which the line of a refusal by the cluster's state names. CredentialWait bounds, by Clock and
// from the first ConnectOptions on, how long a refused credential is tried again. A RequestWait above
// zero replaces the bus's own bound of each request. Options are the connection's options beside those
// that the start sets itself. LookupEnv finds the NATS credential that the last line names after a
// refusal. Exit ends the process after a line that says why, and Fatal writes the last line and ends it.
// Neither returns.
type Config struct {
	Logger         *logging.Logger
	Replicas       int
	CredentialWait time.Duration
	RequestWait    time.Duration
	Options        []bus.ConnectOption
	LookupEnv      func(string) (string, bool)
	Clock          clock.Clock
	Exit           func(code int)
	Fatal          func(v ...any)
}

// Start is one start of a listener. It remembers the last refusal of the NATS credential.
type Start struct {
	config  Config
	once    sync.Once
	began   time.Time
	refusal atomic.Pointer[string]
}

// New only keeps config: the time of CredentialWait begins at the first ConnectOptions.
func New(config Config) *Start { return &Start{config: config} }

// ConnectOptions returns the options of one try, which has what is left of CredentialWait, so each try
// takes them anew.
func (s *Start) ConnectOptions() []bus.ConnectOption {
	return append([]bus.ConnectOption{
		bus.WithCredentialWait(s.waitLeft(), s.refused, s.admitted), bus.WithRequestWait(s.config.RequestWait),
		bus.WithStartHangGuard(s.config.RequestWait), bus.WithBucketReadTimeout(s.config.RequestWait),
	}, s.config.Options...)
}

func (s *Start) waitLeft() time.Duration {
	s.once.Do(func() { s.began = s.config.Clock.Now() })
	return s.config.CredentialWait - s.config.Clock.Now().Sub(s.began)
}

func (s *Start) refused(err error) {
	text := err.Error()
	s.refusal.Store(&text)
}

func (s *Start) admitted() { s.refusal.Store(nil) }

// CredentialRefusal returns the server's text while the last answer to the credential was a refusal.
func (s *Start) CredentialRefusal() (text string, refused bool) {
	if refusal := s.refusal.Load(); refusal != nil {
		return *refusal, true
	}
	return "", false
}

func (s *Start) failureLine(err error) string {
	line := fmt.Sprintf("connect to NATS and reconcile the %s stream: %v", bus.Stream, err)
	if _, refused := s.CredentialRefusal(); refused {
		line += "; the NATS credential: " + bus.CredentialName(s.config.LookupEnv)
	}
	return line
}
