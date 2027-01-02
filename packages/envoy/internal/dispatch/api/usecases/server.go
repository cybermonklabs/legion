package usecases

import (
	"cmp"
	"context"

	"errors"

	"net/http"

	"time"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"

	"github.com/sjawhar/envoy/internal/dispatch/duty"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/poolguard"
)

func (s *Server) WriteSocketRefusal(w http.ResponseWriter, r *http.Request, err error) {
	if (&apiaccess.Server{Server: s.Server}).RefusedBySocketCheck(w, r) {
		return
	}
	s.WriteAuthenticationError(w, r, err)
}

// WhileCallerResolves serves a connection that outlives its request, a websocket, only while the
// credential it was admitted with resolves: a CredentialCheck after the connection opens, and
// after each check that found the caller still resolving, a CredentialCheck after that check
// started, it asks stillResolves of the request again, and once that refuses (a logout, a
// membership the sign-in issuer no longer confirms, a revoked token) it cancels the connection's
// context, on which the document server and the live socket close the socket. stillResolves is the
// mount's own admission asked again, never a wider one: the live socket's is callerStillResolves,
// which resolves whichever credential admitted it, and the document socket's is
// documentSocketStillResolves, which checks only the selected credential: a broker-issued token, a
// personal bearer, a cookie, or an Identity-Aware Proxy assertion. A different credential cannot
// keep the socket open once the selected one ends. The check runs beside the handler, which holds
// pooled connections of its own while it admits and serves the socket, so it takes a mark of its
// own for the pool (poolguard.ForConcurrentWorker), never the request's, which the handler may
// hold: on the document socket it runs inside TrackTransactions (poolguard.ErrNestedAcquire). It
// resolves on a context detached from the access-log line, which names the caller the socket was
// admitted as (accesslog.Detached). It reads on the live pages' pool and joins no identity read that a
// request began (store.OnLivePool), so requests that hold every connection of theirs close no open
// socket. It shares one thing with requests, the renewal of a sign-in (identity.Membership.Confirm).
//
// The check is apart from the live socket's ping, which it sends every defaultStreamHeartbeat,
// fifteen seconds, so a check each second (defaultCredentialCheck) costs the page no frame. It
// reads the process's identity cache and a broker token's kept answer, so it costs no statement
// and no introspection while the entry it reads stands. The document socket's read of its
// credential's project (readsRoom), which is a statement, runs on a timer of its own, once each
// roomReadInterval from the admission's hand-off (seenDocumentSocket, roomReadsFrom), so none waits
// beside the upgrade's own read of the project, on the same tables, and refuses a sound upgrade at
// its bound. It runs on a goroutine of its own and at most one at a time. The
// checks go on each second while it runs, and the wake at a broker token's kept answer's end too,
// and a check that is held delays neither its start nor its answer, which closes the socket as a
// check's refusal would. One check runs at a time: while a check's answer is pending the loop takes
// no check tick.
//
// A check, and a project read, that has not answered within socketCheckBound on the real clock
// closes the socket for a reopen (errCheckPastBound), whatever it waits on: a joined identity
// read, an identity issuer, the broker, the live pages' pool. The bound is on the real clock, not the
// server's, as the identity cache's own read bound is, so a test that moves a fake for the checks
// fires no bound (DefaultSocketCheckBound says why three seconds). A check whose identity reads
// both answered too late to hand on (identity.ErrStaleAnswer) closes the socket for a reopen too.
//
// From the cancel on, whatever its cause - the refusal's, which has none, or the expiry's below - a
// document socket carries no room update, only the remaining payload of a frame already admitted
// and, when the cause sends one, the close. No message its page completes reaches the room,
// whenever it began: the document service reads this request's context itself, as well as the
// socket's own, each time it decides a frame either way (docs/socket_end.go).
//
// Under DISPATCH_IDENTITY=iap a websocket is the one request whose assertion ages. IAP signs a
// fresh assertion for every request it passes. Google gives an assertion at most ten minutes.
// The verifier also allows oidc.IAPClockSkew past its expiry. A check returns
// identity.ErrCredentialExpired only for an expired assertion whose other checks still pass:
// IAP's key set verifies it and its person is still admitted. The first check that observes this
// error cancels the context with errCredentialExpired to rotate the socket.
//
// The live socket closes with contracts.LiveSocketMaxAgeClose (4001, reason "credential expired",
// liveSocket.write), on which the page reopens it at once and shows nothing. The document socket
// closes with the frame ygo sends for that cause: contracts.DocumentAdmissionRevokedCloseCode
// (4412, DOC_ADMISSION_REVOKED), on which the provider reconnects. The reopened socket's upgrade
// carries a fresh assertion, judged again as any upgrade is. An expired assertion cannot admit
// the reopened socket, and the rotation does not treat its person as no longer admitted.
// An IAP user's sockets each reopen about every ten minutes.
//
// Any other refusal at a check closes the live socket with 1008 and the document socket with
// no close frame, which its peer reads as 1006. This includes an expired assertion that IAP's keys
// no longer verify (a key IAP withdrew) or whose person is no longer admitted.
//
// A broker-issued token's check that reaches its own deadline or cannot reach the broker closes
// its socket for a reopen too; the reopened upgrade asks the broker afresh.
//
// Where a check had no answer, the live socket closes with 1013 (core.ErrSocketCheckUnanswered) and not
// with 4001: the page then waits a random time of up to two seconds, which grows while new sockets fail,
// so a stall that leaves every check unanswered does not bring every page back at once. The document
// socket closes as for an expired assertion.
//
// No check of a socket is armed before its upgrade has resolved its caller, a broker-issued
// token's verification included: a check armed at the request's arrival would join the read the
// upgrade waits on - an identity read, a sign-in's membership renewal, a wait for the pool, the
// broker's introspection - and, past socketCheckBound or at a broker check's deadline, cancel
// this context, the parent of the upgrade's own, so it would refuse the upgrade it was there to
// keep. That verification waits for the broker as long as the introspection's own bound allows
// (ciphertoken's introspectTimeout). A live socket's first check is armed CredentialCheck after
// that resolution has returned (LiveUpgradeResolvedKey). The resolution is the caller gate's
// (socketGate), and liveSocketViewer signals it before it reads the caller's viewer, so the checks run
// beside that read, and beside serveLiveSocket's read of the page's build (retiredBuild) after it.
// A document socket's checks start once its caller gate has resolved its caller
// (refuseDocumentSocketCredential) and decideDocumentSocketCaller has decided who the socket is,
// before it reads what its caller may see (documentSocketViewer) and its room's
// project (seenDocumentSocket), so they run beside those reads. A check that closes the socket
// while any of these reads waits cancels it, and the upgrade is refused with what the check
// found, its refusal as a request is refused, or 500 where it had no answer in time
// (socketCheckEnd, socketCheckRefusal); serveLiveSocket and seenDocumentSocket give that answer,
// before they upgrade, for any check that closed the socket by the time their reads returned. No
// read's wait so adds anything to how long a revoked credential's socket outlives it. A broker
// token's socket's first check falls at the end of the kept answer its upgrade's verification
// read (brokerTokenActor) where that end comes first, and at once where that end has passed by
// the time the checks start (wakeAtKeptEnd).
//
// For a live socket whose upgrade spans a revocation, the ten seconds a revoked credential's
// socket may outlive it rest on the identity cache, not on the socket's own clock: the upgrade's
// resolution may take an answer read before the revocation, and no caller takes an admitting
// answer read IdentityCacheTTL or more after its read began (identity.Cache's joinOnce,
// identity.ErrStaleAnswer), so the checks from that resolution on read afresh within the bound
// DefaultSocketCheckBound states. A live mount whose chain never sends the resolution's signal
// (liveUpgradeResolved, which liveSocketViewer sends) leaves its socket unchecked for its whole
// life, since its first check waits for that signal.
func (s *Server) WhileCallerResolves(stillResolves, readsRoom func(*http.Request) error, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.SocketHandlers.Begin(1) {
			s.WriteHandlerError(w, r, core.ErrShuttingDown)
			return
		}
		defer s.SocketHandlers.Done()
		var checking duty.Work
		defer checking.Wait()
		ctx, closeConnection := context.WithCancelCause(r.Context())
		defer closeConnection(nil)
		end := &apiaccess.SocketCheckEnd{}
		check := r.WithContext(store.OnLivePool(WithHeldCaller(poolguard.ForConcurrentWorker(accesslog.EndsWithItsClient(accesslog.Detached(ctx))), nil)))
		closeFor := func(err error) {
			// Only a close the loop decides is held: a check the client's own close cut answers
			// as one with no answer in time would, which is no answer to give that client.
			if ctx.Err() == nil {
				end.Hold(err)
			}
			switch {
			case errors.Is(err, identity.ErrCredentialExpired):
				closeConnection(core.ErrCredentialExpired)
			case errors.Is(err, apiaccess.ErrCheckPastBound), errors.Is(err, identity.ErrStaleAnswer), errors.Is(err, ciphertoken.ErrBrokerUnreachable):
				closeConnection(core.ErrSocketCheckUnanswered)
			default:
				closeConnection(nil)
			}
		}
		checking.Go(func() {
			check = check.WithContext(core.WithoutAuthTime(check.Context()))
			// The check runs on the server's clock, so a test that drives a fake decides when
			// the caller is resolved again rather than shortening the interval.
			kept, _ := check.Context().Value(core.BrokerSocketKeptKey{}).(*core.BrokerSocketKept)
			if resolved, ok := check.Context().Value(requestkit.LiveUpgradeResolvedKey{}).(chan struct{}); ok {
				s.Hooks.RunBeforeUpgradeWait()
				select {
				case <-ctx.Done():
					return
				case <-resolved:
				}
			}
			var next, checkedFrom time.Time
			if kept != nil {
				next = s.Clock().Now().Add(s.Deps.CredentialCheck)
			}
			var handedOn <-chan time.Time
			if readsRoom != nil {
				handedOn = documents.RoomReadsFrom(check)
			}
			var readAt time.Time
			var reads clock.Timer
			var readDue <-chan time.Time
			defer func() {
				if reads != nil {
					reads.Stop()
				}
			}()
			checks := s.Clock().NewTimer(s.Deps.CredentialCheck)
			defer checks.Stop()
			wakeAtKeptEnd := func() {
				if kept == nil {
					return
				}
				// Without waking at the kept answer's end, the check that finds it ended starts
				// anywhere inside the CredentialCheck second before its deadline, so a sound
				// socket would close for a reopen whenever the broker's answer took longer than
				// what remained of that second. An end that has already passed is checked at
				// once when no check has begun since it: the check after one that began before
				// the end and returned after it, and a first check whose end passed before the
				// checks started. An end at or before the last check's start is one that check
				// took and did not refresh, as where a test replaces brokerTokenCheck, and it
				// waits for the next check rather than re-arm the timer at once on every pass.
				until := kept.Get()
				if until.IsZero() || !until.Before(next) {
					return
				}
				switch now := s.Clock().Now(); {
				case until.After(now):
					next = until
					checks.ResetAt(until)
				case until.After(checkedFrom):
					next = now
					checks.ResetAt(now)
				}
			}
			wakeAtKeptEnd()
			// roomRead is the answer of the project read in flight, nil while none is. The loop
			// takes the read's timer only while no read is in flight, as it takes a check's tick
			// only while no check is, so a timer that fires during a read starts the next read as
			// soon as that one has answered.
			var roomRead <-chan error
			takeHandOff := func(at time.Time) {
				handedOn = nil
				readAt = at.Add(requestkit.RoomReadInterval)
				reads = s.Clock().NewTimerAt(readAt)
				readDue = reads.C()
			}
			readIsDue := func() {
				readAt = s.Clock().Now().Add(requestkit.RoomReadInterval)
				reads.ResetAt(readAt)
				s.Hooks.RunAfterRoomReadStart()
				// A mark of its own for the pool, since the checks go on beside it.
				roomRead = s.StartBoundedCheck(check.WithContext(poolguard.ForConcurrentWorker(check.Context())), readsRoom)
			}
			// A read due by a check's moment starts before that check where no read is in flight,
			// whatever order their timers fired in.
			startDueRoomRead := func() {
				select {
				case at := <-handedOn:
					takeHandOff(at)
				default:
				}
				if roomRead == nil && !readAt.IsZero() && !s.Clock().Now().Before(readAt) {
					readIsDue()
				}
			}
			// checked is the answer of the check in flight, nil while none is.
			var checked <-chan error
			for {
				var tick <-chan time.Time
				if checked == nil {
					tick = checks.C()
				}
				var due <-chan time.Time
				if roomRead == nil {
					due = readDue
				}
				select {
				case <-ctx.Done():
					return
				case at := <-handedOn:
					takeHandOff(at)
				case <-due:
					readIsDue()
				case err := <-roomRead:
					roomRead = nil
					s.Hooks.RunAfterRoomReadAnswer()
					if err != nil {
						closeFor(err)
						return
					}
				case <-tick:
					startDueRoomRead()
					checkedFrom = s.Clock().Now()
					next = checkedFrom.Add(s.Deps.CredentialCheck)
					// The check resolves the admission's credential from a detached copy of
					// the request, which for a broker-issued token asks the broker's answer
					// alone rather than the proof the upgrade already spent
					// (brokerTokenCheck). Its context is the socket's child, so a close the
					// project read decides ends it.
					checked = s.StartBoundedCheck(check, stillResolves)
				case err := <-checked:
					checked = nil
					if err == nil {
						checks.ResetAt(next)
						wakeAtKeptEnd()
					}
					// Counted once the check after it is armed, and before a refusal closes the
					// socket, so a test that waits on the count reads where that check falls.
					s.Hooks.RunAfterHeartbeatCheck()
					if err != nil {
						closeFor(err)
						return
					}
				}
			}
		})
		handler(w, r.WithContext(context.WithValue(ctx, apiaccess.SocketCheckEndKey{}, end)))
	}
}

// startBoundedCheck runs check of r on a goroutine of its own and answers the channel its answer
// comes on, so the socket's loop takes other answers while it waits. The answer is check's, or
// errCheckPastBound once socketCheckBound (zero: DefaultSocketCheckBound) has passed on the real
// clock with no answer, or with an answer the bound's end caused. The context check runs on ends at
// the bound, so a read it waits on stops then; a check that does not read it still leaves its
// socket's loop at the bound.
func (s *Server) StartBoundedCheck(r *http.Request, check func(*http.Request) error) <-chan error {
	answered := make(chan error, 1)
	s.SocketHandlers.GoHeld(func() {
		ctx, cancel := context.WithTimeoutCause(r.Context(), cmp.Or(s.SocketCheckBound, requestkit.DefaultSocketCheckBound), apiaccess.ErrCheckPastBound)
		defer cancel()
		answer := make(chan error, 1)
		s.SocketHandlers.GoHeld(func() { answer <- check(r.WithContext(ctx)) })
		select {
		case err := <-answer:
			if err != nil && errors.Is(context.Cause(ctx), apiaccess.ErrCheckPastBound) {
				err = apiaccess.ErrCheckPastBound
			}
			answered <- err
		case <-ctx.Done():
			answered <- context.Cause(ctx)
		}
	})
	return answered
}
