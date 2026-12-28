//go:build unix

package testnats

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

type HandshakeHold struct {
	*Proxy
	target   string
	listener net.Listener

	mu                      sync.Mutex
	release                 chan struct{}
	held, heldEnded         chan struct{}
	heldOnce, heldEndedOnce *sync.Once
	attempts                atomic.Int64
	dials                   atomic.Int64
	ended                   atomic.Int64
}

func StartHandshakeHold(t testing.TB, target string) *HandshakeHold {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the handshake hold relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the handshake hold: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	h := &HandshakeHold{target: server.Host, listener: listener}
	go h.serve()
	relayed := *server
	relayed.Host = listener.Addr().String()
	h.Proxy = StartProxy(t, relayed.String(), ProxySmallClientWindow())
	return h
}

func (h *HandshakeHold) Hold() <-chan struct{} {
	h.mu.Lock()
	if h.release == nil {
		h.release, h.held, h.heldOnce = make(chan struct{}), make(chan struct{}), new(sync.Once)
		h.heldEnded, h.heldEndedOnce = make(chan struct{}), new(sync.Once)
	}
	held := h.held
	h.mu.Unlock()
	h.Cut()
	h.Restore()
	return held
}

func (h *HandshakeHold) Ended() <-chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.heldEnded
}

func (h *HandshakeHold) HoldReconnect(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	before := h.Attempts()
	h.Hold()
	h.AwaitAttempt(t, conn, before)
}

func (h *HandshakeHold) HoldReconnectUntilEnded(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	OwnConnectTimeout(t, conn)
	h.HoldReconnect(t, conn)
}

func OwnConnectTimeout(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	timeout := left(t)
	lock := ConnLock(t, conn)
	testwait.Until(t, "nats.go to let its connection lock go, so the row can set the connect timeout under it", func() (string, bool) {
		if lock.TryLock() {
			return "the lock taken", true
		}
		return "the lock held", false
	})
	conn.Opts.Timeout = timeout
	lock.Unlock()
}

func AwaitLockHeld(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	lock := ConnLock(t, conn)
	testwait.Until(t, "nats.go to hold its connection lock: a handshake or a write holding it", func() (string, bool) {
		if lockTaken(lock) {
			return "the lock taken", true
		}
		return "the lock free", false
	})
}

func (h *HandshakeHold) AwaitAttempt(t testing.TB, conn *natsgo.Conn, after int64) {
	t.Helper()
	lock := ConnLock(t, conn)
	what := fmt.Sprintf("a handshake attempt after the first %d to reach the hold, with nats.go's connection lock taken", after)
	testwait.Until(t, what, func() (string, bool) {
		attempts := h.Attempts()
		taken := lockTaken(lock)
		return fmt.Sprintf("%d attempt(s) at the hold, lock taken %t", attempts, taken), attempts > after && taken
	})
}

func (h *HandshakeHold) Release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release != nil {
		close(h.release)
		h.release = nil
	}
}

func (h *HandshakeHold) HoldWriteLock(t testing.TB, conn *natsgo.Conn) (release func()) {
	t.Helper()
	h.Freeze()
	t.Cleanup(h.Restore)
	lock, taken := takeConnLock(t, conn)
	if !taken {
		return h.Restore
	}
	release = sync.OnceFunc(func() {
		h.Restore()
		lock.Unlock()
	})
	t.Cleanup(release)
	return release
}

func takeConnLock(t testing.TB, conn *natsgo.Conn) (ConnectionLock, bool) {
	t.Helper()
	lock, err := connLockOf(conn)
	if err != nil {
		t.Errorf("testnats: %v", err)
		return nil, false
	}
	var guard <-chan time.Time
	if end, bounded := testwait.GiveUpAt(t); bounded {
		bound := time.Until(end)
		if bound <= 0 {
			t.Errorf("testnats: the shared wait's give-up had passed before HoldWriteLock could wait for nats.go's connection lock")
			return nil, false
		}
		timer := time.NewTimer(bound)
		defer timer.Stop()
		guard = timer.C
	}
	handed, abandoned := make(chan struct{}), make(chan struct{})
	go func() {
		lock.Lock()
		select {
		case handed <- struct{}{}:
		case <-abandoned:
			lock.Unlock()
		}
	}()
	select {
	case <-handed:
		return lock, true
	case <-t.Context().Done():
		close(abandoned)
		return nil, false
	case <-guard:
		close(abandoned)
		t.Errorf("another nats.go call still held the connection lock at the shared wait's give-up: nothing let it go")
		return nil, false
	}
}

func (h *HandshakeHold) HoldWriteLockUnfrozen(t testing.TB, conn *natsgo.Conn) (release func()) {
	t.Helper()
	release, err := h.TakeWriteLock(conn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	return release
}

func (h *HandshakeHold) TakeWriteLock(conn *natsgo.Conn) (release func(), err error) {
	lock, err := connLockOf(conn)
	if err != nil {
		return nil, err
	}
	if err := testwait.InHelper("testnats", "nats.go to let its connection lock go, so the fixture can take it as a write does", lock.TryLock); err != nil {
		return nil, err
	}
	var once sync.Once
	return func() { once.Do(lock.Unlock) }, nil
}

func (h *HandshakeHold) HoldStalledWrite(t *testing.T, conn *natsgo.Conn) (release func()) {
	t.Helper()
	publishes, lock, release, ok := h.startStalledPublishes(t, conn, "HoldStalledWrite")
	if !ok {
		return release
	}
	var stalledErr error
	ended := false
	if err := testwait.InHelper("testnats", "a write of nats.go's own to be stalled for good on a socket to the hold's proxy, holding its connection lock", func() bool {
		if publishes.ended() {
			ended = true
			return true
		}
		stalled, err := h.stalledForGood(publishes.id, &publishes.returned)
		if err != nil {
			stalledErr = err
			return true
		}
		return stalled && lockTaken(lock)
	}); err != nil {
		t.Errorf("%v", err)
		return release
	}
	if ended {
		t.Errorf("testnats: the publishes that stall a write ended before a write was read as stalled for good: the last one answered %v after %s, so no write of nats.go's own holds its connection lock", publishes.err, publishes.lasted)
		return release
	}
	if stalledErr != nil {
		t.Errorf("testnats: %v", stalledErr)
	}
	return release
}

// HoldStalledWriteFrom attributes a held socket to action rather than fixture traffic.
// action must start its work and return the exact request child's goroutine ID.
func (h *HandshakeHold) HoldStalledWriteFrom(t *testing.T, conn *natsgo.Conn, action func() uint64) (release func()) {
	t.Helper()
	lock, release, ok := h.freezeWriteReader(t, conn, "HoldStalledWriteFrom")
	if !ok {
		return release
	}
	id := action()
	if id == 0 {
		t.Fatal("testnats: the action identified no request child whose own socket write can be held")
	}
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the action's own request write to stall on the frozen proxy's socket", func() bool {
		stalled, err := h.stalledForGood(id, nil)
		if err != nil {
			t.Fatalf("testnats: %v", err)
		}
		return stalled && lockTaken(lock)
	})
	return release
}

type FrozenWrite struct {
	publishes *stalledPublishes
	thaw      func()
}

func (h *HandshakeHold) FreezeWrite(t *testing.T, conn *natsgo.Conn) *FrozenWrite {
	t.Helper()
	publishes, lock, thaw, ok := h.startStalledPublishes(t, conn, "FreezeWrite")
	if !ok {
		return &FrozenWrite{thaw: thaw}
	}
	if err := testwait.InHelper("testnats", "a write of nats.go's own to park on a socket to the hold's proxy holding its connection lock, or the publishes to end", func() bool {
		return publishes.ended() || writeParked(publishes.id) && lockTaken(lock)
	}); err != nil {
		t.Errorf("%v", err)
	}
	if passed := publishes.returned.Load(); passed > 0 {
		t.Errorf("testnats: %d publishes of 64 KiB passed the frozen proxy before a write parked: the client's send buffer and the proxy's receive buffer took a whole publish, so a publish after the parked write could still return", passed)
	}
	return &FrozenWrite{publishes: publishes, thaw: thaw}
}

func (w *FrozenWrite) Thaw() {
	if w.thaw != nil {
		w.thaw()
	}
}

func (w *FrozenWrite) Ended(t *testing.T) (err error, lasted time.Duration) {
	t.Helper()
	if w.publishes == nil {
		t.Fatal("testnats: FreezeWrite froze no write, so there is no write's end to read")
	}
	testwait.Receive(t, "the frozen write's publish to answer", w.publishes.done)
	return w.publishes.err, w.publishes.lasted
}

func (h *HandshakeHold) freezeWriteReader(t *testing.T, conn *natsgo.Conn, helper string) (ConnectionLock, func(), bool) {
	t.Helper()
	h.Freeze()
	release := sync.OnceFunc(h.Restore)
	t.Cleanup(release)
	lock, err := connLockOf(conn)
	if err != nil {
		t.Errorf("testnats: %v", err)
		return nil, release, false
	}
	reader := conn.LocalAddr()
	if reader == "" {
		t.Errorf("testnats: conn is not connected, so its reader at the hold's proxy has no address to go by: %s takes a connection that stays connected", helper)
		return nil, release, false
	}
	if err := conn.Publish(stalledWriteSubject, []byte{0}); err != nil {
		t.Errorf("testnats: publish one byte to wake the hold's proxy's reader of the client's socket at %s: %v", reader, err)
		return nil, release, false
	}
	if err := testwait.InHelper("testnats", fmt.Sprintf("the hold's proxy's reader of the client's socket at %s to wait at the freeze's gate, before the publishes that stall a write begin", reader), func() bool {
		return h.gatedReaders()[reader]
	}); err != nil {
		t.Errorf("%v", err)
		return nil, release, false
	}
	if err := setSmallSendBuffer(lock, conn); err != nil {
		t.Errorf("testnats: give the client's socket at %s a %d-byte send buffer, so no publish fits past the frozen proxy: %v", reader, smallBuffer, err)
		return nil, release, false
	}
	return lock, release, true
}

func (h *HandshakeHold) startStalledPublishes(t *testing.T, conn *natsgo.Conn, helper string) (*stalledPublishes, ConnectionLock, func(), bool) {
	t.Helper()
	lock, thaw, ok := h.freezeWriteReader(t, conn, helper)
	if !ok {
		return nil, nil, thaw, false
	}
	stop := make(chan struct{})
	release := sync.OnceFunc(func() {
		close(stop)
		thaw()
	})
	t.Cleanup(release)
	publishes := &stalledPublishes{started: make(chan struct{}), done: make(chan struct{})}
	go publishUntil(conn, stop, publishes)
	<-publishes.started
	return publishes, lock, release, true
}

func (h *HandshakeHold) stalledForGood(id uint64, returned *atomic.Int64) (bool, error) {
	var before int64
	if returned != nil {
		before = returned.Load()
	}
	if !writeParked(id) {
		return false, nil
	}
	gated := h.gatedReaders()
	server, ok := h.Proxy.listener.Addr().(*net.TCPAddr)
	if !ok {
		return false, fmt.Errorf("the hold's proxy listens on %s, not a TCP address", h.Proxy.listener.Addr())
	}
	sockets, err := clientSockets(server)
	if err != nil {
		return false, fmt.Errorf("read the sockets to the hold's proxy at %s: %w", server, err)
	}
	if !writeParked(id) || returned != nil && returned.Load() != before {
		return false, nil
	}
	loaded := 0
	for _, socket := range sockets {
		if socket.sendQueue == 0 {
			continue
		}
		loaded++
		if !socket.zeroWindowProbe || !gated[socket.local] {
			return false, nil
		}
	}
	if loaded == 0 {
		return false, fmt.Errorf("a write of nats.go's stayed parked on its socket while /proc/net/tcp showed no bytes to send on any of the %d established socket(s) to the hold's proxy at %s: the connection does not go through the hold, or this kernel reports no socket queues there and the row did not call RequireSocketQueues first, so HoldStalledWrite cannot read that the write is stalled for good", len(sockets), server)
	}
	return true, nil
}

const stalledWriteSubject = "testnats.stalled-write"

type stalledPublishes struct {
	id       uint64
	started  chan struct{}
	returned atomic.Int64
	done     chan struct{}
	err      error
	lasted   time.Duration
}

func (p *stalledPublishes) ended() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func publishUntil(conn *natsgo.Conn, stop <-chan struct{}, p *stalledPublishes) {
	defer close(p.done)
	p.id = goroutineID()
	close(p.started)
	payload := make([]byte, 64<<10)
	for {
		select {
		case <-stop:
			return
		default:
		}
		began := time.Now()
		err := conn.Publish(stalledWriteSubject, payload)
		lasted := time.Since(began)
		if err != nil {
			p.err, p.lasted = err, lasted
			return
		}
		p.returned.Add(1)
	}
}

func goroutineID() uint64 {
	buf := make([]byte, 64)
	buf = buf[:runtime.Stack(buf, false)]
	var id uint64
	_, _ = fmt.Sscanf(string(buf), "goroutine %d ", &id)
	return id
}

func writeParked(id uint64) bool {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			buf = buf[:n]
			break
		}
		buf = make([]byte, 2*len(buf))
	}
	header := fmt.Sprintf("goroutine %d [", id)
	for _, stack := range strings.Split(string(buf), "\n\n") {
		if strings.HasPrefix(stack, header) {
			return strings.HasPrefix(stack[len(header):], "IO wait") && strings.Contains(stack, "internal/poll.(*FD).Write(")
		}
	}
	return false
}

func RequireLockHeld(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	if !lockTaken(ConnLock(t, conn)) {
		t.Fatal("nats.go's connection lock was free once the calls had answered: neither a handshake nor a write held it then")
	}
}

func lockTaken(lock ConnectionLock) bool {
	if lock.TryRLock() {
		lock.RUnlock()
		return false
	}
	return true
}

func lockLetGo(conn *natsgo.Conn) <-chan struct{} {
	letGo := make(chan struct{})
	go func() {
		conn.Status()
		close(letGo)
	}()
	return letGo
}

// ConnectionLock preserves the connection mutex's own unlock handoff during fixture holds.
type ConnectionLock interface {
	Lock()
	Unlock()
	TryLock() bool
	RLock()
	RUnlock()
	TryRLock() bool
}

// ConnLock refuses dependency mutex shapes the held-transport fixtures do not support.
func ConnLock(t testing.TB, conn *natsgo.Conn) ConnectionLock {
	t.Helper()
	lock, err := connLockOf(conn)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

func connLockOf(conn *natsgo.Conn) (ConnectionLock, error) {
	field := reflect.ValueOf(conn).Elem().FieldByName("mu")
	if !field.IsValid() {
		return nil, errors.New("nats.go's Conn holds no connection mutex")
	}
	kind := field.Type()
	if kind != reflect.TypeFor[sync.RWMutex]() &&
		(kind.PkgPath() != "github.com/nats-io/nats.go" || kind.Name() != "connMutex") {
		return nil, fmt.Errorf("nats.go's connection mutex has unsupported type %s", kind)
	}
	lock, supported := reflect.NewAt(kind, unsafe.Pointer(field.UnsafeAddr())).Interface().(ConnectionLock)
	if !supported {
		return nil, fmt.Errorf("nats.go's connection mutex %s lacks the fixture lock operations", kind)
	}
	return lock, nil
}

func Answers(t testing.TB, what string, calls ...func() error) []error {
	t.Helper()
	answers := make([]chan error, len(calls))
	for i, call := range calls {
		answers[i] = make(chan error, 1)
		go func() { answers[i] <- call() }()
	}
	got := make([]error, len(calls))
	for i, answer := range answers {
		got[i] = testwait.Receive(t, fmt.Sprintf("%s %d of %d to answer", what, i+1, len(calls)), answer)
	}
	return got
}

func AnswersWithin(t testing.TB, within time.Duration, what string, calls ...func() error) []error {
	t.Helper()
	answers := make([]chan error, len(calls))
	for i, call := range calls {
		answers[i] = make(chan error, 1)
		go func() { answers[i] <- call() }()
	}
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	got := make([]error, len(calls))
	for i, answer := range answers {
		select {
		case got[i] = <-answer:
		case <-deadline.C:
			t.Fatalf("%s %d of %d gave no answer within %s while nats.go's lock was held: it waited for the lock", what, i+1, len(calls), within)
		}
	}
	return got
}

func AwaitLockFree(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	receive(t, boundOf(t), "nats.go to let its connection lock go: the held attempt to end", lockLetGo(conn))
}

func (h *HandshakeHold) Attempts() int64 { return h.attempts.Load() }

func (h *HandshakeHold) Dials() int64 { return h.dials.Load() }

func (h *HandshakeHold) AnswersWithinAttempt(t testing.TB, conn *natsgo.Conn, what string, calls ...func() error) []error {
	t.Helper()
	began, dialed := h.Attempts(), h.Dials()
	letGo := lockLetGo(conn)
	answers := Answers(t, what, calls...)
	RequireLockHeld(t, conn)
	select {
	case <-letGo:
		t.Fatalf("%s answered only after nats.go had let its connection lock go: it waited out the attempt held when it began", what)
	default:
	}
	if ended, dials := h.Attempts(), h.Dials(); ended != began || dials != dialed {
		t.Fatalf("%s answered only after %d more handshake attempt(s) had dialed the hold (%d more had reached it with a CONNECT): it waited out the attempt held when it began", what, dials-dialed, ended-began)
	}
	return answers
}

func (h *HandshakeHold) serve() {
	for {
		client, err := h.listener.Accept()
		if err != nil {
			return
		}
		go h.join(client)
	}
}

func (h *HandshakeHold) join(client net.Conn) {
	defer h.ended.Add(1)
	var endHeld func()
	defer func() {
		if endHeld != nil {
			endHeld()
		}
	}()
	h.mu.Lock()
	release, held, heldOnce, heldEnded, heldEndedOnce := h.release, h.held, h.heldOnce, h.heldEnded, h.heldEndedOnce
	h.mu.Unlock()
	if release != nil {
		h.dials.Add(1)
	}
	server, err := net.Dial("tcp", h.target)
	if err != nil {
		_ = client.Close()
		return
	}
	gone, relayed := make(chan struct{}), make(chan struct{})
	defer func() {
		close(gone)
		_ = server.Close()
		_ = client.Close()
		<-relayed
	}()
	go func() {
		defer close(relayed)
		defer func() {
			_ = server.Close()
			_ = client.Close()
		}()
		answers := bufio.NewReader(server)
		if release != nil {
			info, err := answers.ReadBytes('\n')
			if err != nil {
				return
			}
			if _, err := client.Write(info); err != nil {
				return
			}
			select {
			case <-release:
			case <-gone:
				return
			}
		}
		_, _ = io.Copy(client, answers)
	}()
	var stream protocolStream
	buffer := make([]byte, 32<<10)
	for {
		read, err := client.Read(buffer)
		if read > 0 {
			if _, err := server.Write(buffer[:read]); err != nil {
				return
			}
			if release != nil && !stream.connected {
				stream.wrote(buffer[:read])
				if stream.connected {
					h.attempts.Add(1)
					heldOnce.Do(func() { close(held) })
					endHeld = func() { heldEndedOnce.Do(func() { close(heldEnded) }) }
				}
			}
		}
		if err != nil {
			return
		}
	}
}
