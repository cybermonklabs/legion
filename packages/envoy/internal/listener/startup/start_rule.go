package startup

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const startRetry = 2 * time.Second

const (
	refusedRetryFirst = time.Second
	refusedRetryCap   = 30 * time.Second
)

type refusedBackoff struct{ next time.Duration }

func newRefusedBackoff(first time.Duration) refusedBackoff { return refusedBackoff{next: first} }

func (b *refusedBackoff) take() time.Duration {
	wait := b.next
	b.next = min(2*wait, refusedRetryCap)
	return wait
}

type startClass int

const (
	classCredentialRefused startClass = iota
	classClusterState
	classGrantRefused
	classConnectionLimit
	classUnreachable
	classAccountState
	classSubjectsOverlap
	classOther

	classCount
)

// Line is a log line of a step, with what it names beside the error and the wait.
type Line struct {
	Msg   string
	Attrs []slog.Attr
}

// Hook sees each failure of a step before the step's rule does. Where stop is true the step ends with no
// line and no wait, and Run returns the zero value.
type Hook func(err error) (stop bool)

// Step is one thing that a start opens, and how its log tells the kinds of failure apart. The first kind
// that fits a failure decides its line and its wait. A kind whose field is nil or empty fits nothing.
// What names in each line what the step opens. ClusterState finds the answer of a cluster that has no
// leader or no room now, which may pass, and Copies says in its line how many copies the step asks for
// and who says so. GrantRefusal finds the server's refusal of a subject by the user's grant, with what
// GrantLine names. Unreachable is the line of a try that NATS did not answer. Other is the line of a
// failure of no other kind, which then waits too; where its Msg is empty, such a failure ends the
// process. Clock times the waits between the tries, and nil is the real clock.
type Step struct {
	Clock             clock.Clock
	Logger            *logging.Logger
	What              []slog.Attr
	ClusterState      func(err error) (code int, ok bool)
	Copies            slog.Attr
	credentialRefused func(err error) bool
	GrantRefusal      func(err error) (violation error, refused []slog.Attr)
	GrantLine         string
	limit             Line
	Unreachable       Line
	accountState      func(err error) (code int, ok bool)
	accountLine       string
	overlap           Line
	Other             Line
	answered          func()
	ends              func(err error)
	Hooks             []Hook
}

func replicasSetting(replicas int) slog.Attr {
	return slog.String("setting", fmt.Sprintf("%s=%d", bus.ReplicasEnvVar, replicas))
}

type startBackoff struct {
	waits            [classCount]refusedBackoff
	unavailableSince time.Time
	clock            clock.Clock
}

func newStartBackoff(c clock.Clock) *startBackoff {
	b := &startBackoff{clock: c}
	for class := range b.waits {
		b.waits[class] = newRefusedBackoff(refusedRetryFirst)
	}
	return b
}

func (b *startBackoff) take(class startClass) time.Duration { return b.waits[class].take() }

func (b *startBackoff) wait(d time.Duration) { _ = b.clock.Sleep(context.Background(), d) }

func (b *startBackoff) log(logger *logging.Logger, class startClass, level slog.Level, line string, err error, attrs ...slog.Attr) time.Duration {
	wait := b.take(class)
	logger.LogEvent(level, line, slices.Concat(attrs, []slog.Attr{slog.String("error", err.Error()), slog.String("retry_in", wait.String())})...)
	return wait
}

func (b *startBackoff) clusterLevel(code int) slog.Level {
	if code != int(nats.JSErrCodeJetStreamNotAvailable) && code != int(nats.JSErrCodeInsufficientResourcesErr) {
		return slog.LevelError
	}
	now := b.clock.Now()
	if b.unavailableSince.IsZero() {
		b.unavailableSince = now
	}
	if now.Sub(b.unavailableSince) < clusterUnavailableWarnFor {
		return slog.LevelWarn
	}
	return slog.LevelError
}

type startFailure struct {
	class     startClass
	code      int
	violation error
	refused   []slog.Attr
}

func (s *Step) classify(err error) startFailure {
	if s.credentialRefused != nil && s.credentialRefused(err) {
		return startFailure{class: classCredentialRefused}
	}
	last := bus.LastTryError(err)
	if s.ClusterState != nil {
		if code, ok := s.ClusterState(last); ok {
			return startFailure{class: classClusterState, code: code}
		}
	}
	if s.GrantRefusal != nil {
		if violation, refused := s.GrantRefusal(err); violation != nil {
			return startFailure{class: classGrantRefused, violation: violation, refused: refused}
		}
	}
	if s.limit.Msg != "" && connectionLimitRefusal(last) {
		return startFailure{class: classConnectionLimit}
	}
	if natsConnectionError(last) {
		return startFailure{class: classUnreachable}
	}
	if s.accountState != nil {
		if code, ok := s.accountState(last); ok {
			return startFailure{class: classAccountState, code: code}
		}
	}
	if s.overlap.Msg != "" && overlapRefusal(last) {
		return startFailure{class: classSubjectsOverlap}
	}
	return startFailure{class: classOther}
}

func (s *Step) waitOut(backoff *startBackoff, err error) (stop bool) {
	for _, hook := range s.Hooks {
		if hook(err) {
			return true
		}
	}
	backoff.wait(s.logFailure(backoff, err))
	return false
}

func (s *Step) logFailure(backoff *startBackoff, err error) time.Duration {
	failure := s.classify(err)
	switch failure.class {
	case classClusterState:
		attrs := slices.Concat(s.What, []slog.Attr{s.Copies, slog.Int("code", failure.code)})
		return backoff.log(s.Logger, classClusterState, backoff.clusterLevel(failure.code), clusterStateLine, err, attrs...)
	case classGrantRefused:
		s.admit()
		attrs := slices.Concat(failure.refused, []slog.Attr{slog.String("subject", refusedSubject(failure.violation))})
		return backoff.log(s.Logger, classGrantRefused, slog.LevelError, s.GrantLine, failure.violation, attrs...)
	case classConnectionLimit:
		return backoff.log(s.Logger, classConnectionLimit, slog.LevelError, s.limit.Msg, err, s.limit.Attrs...)
	case classAccountState:
		s.admit()
		attrs := slices.Concat(s.What, []slog.Attr{slog.Int("code", failure.code)})
		return backoff.log(s.Logger, classAccountState, slog.LevelError, s.accountLine, err, attrs...)
	case classSubjectsOverlap:
		s.admit()
		return backoff.log(s.Logger, classSubjectsOverlap, slog.LevelError, s.overlap.Msg, err, s.overlap.Attrs...)
	case classOther:
		if s.Other.Msg != "" {
			return backoff.log(s.Logger, classOther, slog.LevelError, s.Other.Msg, err, s.Other.Attrs...)
		}
		fallthrough
	case classCredentialRefused:
		if s.ends != nil {
			s.ends(err)
		}
	}
	s.Logger.Warn(s.Unreachable.Msg, slices.Concat(s.Unreachable.Attrs,
		[]slog.Attr{slog.String("error", err.Error()), slog.String("retry_in", startRetry.String())})...)
	return startRetry
}

func (s *Step) admit() {
	if s.answered != nil {
		s.answered()
	}
}

// Run tries until try succeeds, and waits after each failure as step tells. It has no bound of its own:
// a listener whose NATS is away stays up and says so.
func Run[T any](step Step, try func() (T, error)) T {
	backoff := newStartBackoff(cmp.Or(step.Clock, clock.Real()))
	for {
		opened, err := try()
		if err == nil {
			return opened
		}
		if step.waitOut(backoff, err) {
			var none T
			return none
		}
	}
}

const clusterStateLine = "start refused by the NATS cluster's state; retrying"

const clusterUnavailableWarnFor = 30 * time.Second

const (
	storeBucketRefusedLine      = "KV bucket refused by the NATS grant; retrying"
	spentProofBucketRefusedLine = "spent-proof bucket refused by the NATS grant; retrying"
	streamRefusedLine           = "notification stream refused by the NATS grant; retrying"
)

const (
	streamAccountStateLine           = "notification stream refused by the NATS account's limits or the server's state; retrying"
	storeBucketAccountStateLine      = "KV bucket refused by the NATS account's limits or the server's state; retrying"
	spentProofBucketAccountStateLine = "spent-proof bucket refused by the NATS account's limits or the server's state; retrying"
)

const connectionLimitLine = "NATS connect refused by a connection limit; retrying"

const streamOverlapLine = "notification stream refused because another stream holds its subjects; retrying"

const listenerGrant = "infra/core ListenerPermissions"

// WebhookListenerGrant names, for the operator who reads the log, the grant that the webhook routes'
// streams need.
const WebhookListenerGrant = "infra/core WebhookListenerPermissions"

func natsConnectionError(err error) bool {
	for _, transient := range []error{
		io.EOF, io.ErrUnexpectedEOF, syscall.ECONNREFUSED, syscall.ECONNRESET, context.DeadlineExceeded,
		nats.ErrNoServers, nats.ErrTimeout, nats.ErrNoResponders, nats.ErrNoStreamResponse,
		nats.ErrConnectionClosed, nats.ErrDisconnected, nats.ErrConnectionReconnecting, nats.ErrStaleConnection,
		bus.ErrReconnecting, bus.ErrRequestLostWithConnection, bus.ErrNotFromLeader, bus.ErrOtherAnswer, errAuthenticationTimeout,
	} {
		if errors.Is(err, transient) {
			return true
		}
	}
	if netErr := net.Error(nil); errors.As(err, &netErr) {
		return true
	}
	var jsErr nats.JetStreamError
	if errors.As(err, &jsErr) {
		api := jsErr.APIError()
		return api != nil && api.Code == http.StatusServiceUnavailable
	}
	return false
}

var errAuthenticationTimeout = errors.New("nats: authentication timeout")

func connectionLimitRefusal(err error) bool {
	return errors.Is(err, errServerConnectionLimit) || errors.Is(err, nats.ErrMaxConnectionsExceeded) ||
		errors.Is(err, nats.ErrMaxAccountConnectionsExceeded)
}

var errServerConnectionLimit = errors.New("nats: maximum connections exceeded")

const streamSubjectsOverlapCode nats.ErrorCode = 10065

func overlapRefusal(err error) bool {
	var answer *nats.APIError
	return errors.As(err, &answer) && answer.ErrorCode == streamSubjectsOverlapCode
}

// ConnectStep is the main connection, which reconciles the notification stream.
func (s *Start) ConnectStep() Step {
	stream := slog.String("stream", bus.Stream)
	return Step{
		Logger:            s.config.Logger,
		What:              []slog.Attr{stream},
		ClusterState:      bus.ClusterStateAnswer,
		Copies:            replicasSetting(s.config.Replicas),
		credentialRefused: bus.FinalTryRefused,
		GrantRefusal: func(err error) (error, []slog.Attr) {
			last := bus.LastTryError(err)
			if !errors.Is(last, bus.ErrPublishDenied) && !errors.Is(last, nats.ErrPermissionViolation) {
				return nil, nil
			}
			return err, []slog.Attr{stream, slog.String("grant", listenerGrant)}
		},
		GrantLine:    streamRefusedLine,
		limit:        Line{Msg: connectionLimitLine},
		Unreachable:  Line{Msg: "NATS connect failed; retrying"},
		accountState: bus.AccountStateAnswer,
		accountLine:  streamAccountStateLine,
		overlap:      Line{Msg: streamOverlapLine, Attrs: []slog.Attr{stream}},
		answered:     s.admitted,
		ends: func(err error) {
			if bus.AuthorizationRefused(err) {
				s.refused(err)
			}
			s.config.Fatal(s.failureLine(err))
		},
	}
}

type stepConn struct{ conn *nats.Conn }

func (c *stepConn) close() {
	if c.conn != nil {
		c.conn.Close()
	}
}

type storeTry struct {
	stepConn
	before, after error
}

// OpenStore opens a store on the client's current connection, again at each try, since a try can
// outlive the connection that it began on. buckets are the store's own, and a refusal of one is named.
func OpenStore[T any](start *Start, client *bus.Client, what string, buckets []string, open func(*nats.Conn) (T, error)) T {
	try := &storeTry{}
	return Run(start.storeStep(what, buckets, try), func() (T, error) {
		try.conn = client.Connection()
		try.before = try.conn.LastError()
		store, err := open(try.conn)
		try.after = try.conn.LastError()
		return store, err
	})
}

func (s *Start) storeStep(what string, buckets []string, try *storeTry) Step {
	named := slog.String("buckets", strings.Join(buckets, ","))
	failed := Line{Msg: what + " open failed; retrying", Attrs: []slog.Attr{named}}
	return Step{
		Logger:       s.config.Logger,
		What:         []slog.Attr{named},
		ClusterState: bus.ClusterStateAnswer,
		Copies:       replicasSetting(s.config.Replicas),
		GrantRefusal: func(err error) (error, []slog.Attr) {
			bucket, violation := bucketRefusal(buckets, err, try.before, try.after)
			if violation == nil {
				return nil, nil
			}
			return violation, []slog.Attr{slog.String("bucket", bucket), slog.String("grant", listenerGrant)}
		},
		GrantLine:    storeBucketRefusedLine,
		Unreachable:  failed,
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  storeBucketAccountStateLine,
		overlap:      failed,
		ends: func(err error) {
			s.config.Logger.Error(what+" open failed", named, slog.String("error", err.Error()))
			try.close()
			s.config.Exit(1)
		},
	}
}

// OpenSpentProofs is OpenStore for the bucket of spent DPoP proofs. It returns the connection that the
// bucket opened on, which FollowOpenedStore takes.
func (s *Start) OpenSpentProofs(client *bus.Client, open func(*nats.Conn) error) *nats.Conn {
	opened := &stepConn{}
	return Run(s.spentProofStep(opened), func() (*nats.Conn, error) {
		opened.conn = client.Connection()
		return opened.conn, open(opened.conn)
	})
}

func (s *Start) spentProofStep(opened *stepConn) Step {
	bucket := slog.String("bucket", bus.DPoPProofBucket)
	failed := Line{Msg: "spent-proof bucket open failed; retrying", Attrs: []slog.Attr{bucket}}
	return Step{
		Logger:       s.config.Logger,
		What:         []slog.Attr{bucket},
		ClusterState: bus.ClusterStateAnswer,
		Copies:       replicasSetting(s.config.Replicas),
		GrantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{bucket, slog.String("grant", listenerGrant)}
		},
		GrantLine:    spentProofBucketRefusedLine,
		Unreachable:  failed,
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  spentProofBucketAccountStateLine,
		overlap:      failed,
		ends: func(err error) {
			s.config.Logger.Error("spent-proof bucket open failed", bucket, slog.String("error", err.Error()))
			opened.close()
			s.config.Exit(1)
		},
	}
}

// ReadStep is a read of a stream that another program makes. what begins each of its lines, and
// endedLine the last one of a process that the read ends.
func (s *Start) ReadStep(grant, what, stream, endedLine string) Step {
	named := slog.String("stream", stream)
	return Step{
		Logger:       s.config.Logger,
		What:         []slog.Attr{named},
		ClusterState: bus.ClusterStateAnswer,
		GrantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{named, slog.String("grant", grant)}
		},
		GrantLine:    what + " refused by the NATS grant; retrying",
		Unreachable:  Line{Msg: what + " read failed; retrying", Attrs: []slog.Attr{named}},
		accountState: bus.AccountStateAnswer,
		accountLine:  what + " refused by the NATS account's limits or the server's state; retrying",
		ends:         func(err error) { s.config.Fatal(fmt.Sprintf("%s: %v", endedLine, err)) },
	}
}

var grantViolation = regexp.MustCompile(`(Publish|Subscription) to "([^"]*)"`)

func refusedSubject(err error) string {
	if match := grantViolation.FindStringSubmatch(err.Error()); match != nil {
		return match[2]
	}
	return ""
}

func bucketRefusal(buckets []string, err, before, after error) (string, error) {
	for _, bucket := range buckets {
		if refusesBucket(err, bucket) {
			return bucket, err
		}
		if !bus.SameError(before, after) && refusesBucket(after, bucket) {
			return bucket, after
		}
	}
	return "", nil
}

func refusesBucket(err error, bucket string) bool {
	if err == nil || !errors.Is(err, nats.ErrPermissionViolation) {
		return false
	}
	for _, match := range grantViolation.FindAllStringSubmatch(err.Error(), -1) {
		if match[1] == "Publish" {
			return bucketSubject(match[2], bucket)
		}
	}
	return false
}

func bucketSubject(subject, bucket string) bool {
	stream := ".KV_" + bucket
	return strings.HasSuffix(subject, stream) || strings.Contains(subject, stream+".") ||
		strings.HasPrefix(subject, "$KV."+bucket+".")
}
