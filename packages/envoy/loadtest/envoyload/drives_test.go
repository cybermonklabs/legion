package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

type handbackServer struct {
	addr string
	mu   sync.Mutex
	read []byte
}

func startHandbackServer(t *testing.T) *handbackServer {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy's connection: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &handbackServer{addr: listener.Addr().String()}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.readAll(conn)
		}
	}()
	return s
}

func (s *handbackServer) readAll(conn net.Conn) {
	defer conn.Close()
	buffer := make([]byte, 32<<10)
	for {
		n, err := conn.Read(buffer)
		s.mu.Lock()
		s.read = append(s.read, buffer[:n]...)
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

func (s *handbackServer) taken() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.read)
}

const handbackFirst = "CONNECT {}\r\nPING\r\n"

type handbackClient struct {
	t        *testing.T
	server   *handbackServer
	handBack []byte
	proxy    HandbackProxy
	conn     *net.TCPConn
}

func (c *handbackClient) hold(_ context.Context, proxy HandbackProxy) error {
	through, err := url.Parse(proxy.URL())
	if err != nil {
		return err
	}
	dialed, err := net.Dial("tcp", through.Host)
	if err != nil {
		return err
	}
	c.conn = dialed.(*net.TCPConn)
	c.t.Cleanup(func() { _ = dialed.Close() })
	if _, err := c.conn.Write([]byte(handbackFirst)); err != nil {
		return err
	}
	testwait.Until(c.t, "the server to read the client's first operations", func() ([]byte, bool) {
		read := c.server.taken()
		return read, len(read) >= len(handbackFirst)
	})
	c.proxy = proxy
	return nil
}

func (c *handbackClient) handBackWrite(context.Context) error {
	conn, handBack := c.conn, c.handBack
	go func() { _, _ = conn.Write(handBack) }()
	return nil
}

func (c *handbackClient) socketLine(queued uint64) ([]byte, error) {
	local, err := netip.ParseAddrPort(c.conn.LocalAddr().String())
	if err != nil {
		return nil, err
	}
	remote, err := netip.ParseAddrPort(c.conn.RemoteAddr().String())
	if err != nil {
		return nil, err
	}
	return procNetTCPText(ProcNetTCPEntry{Local: local, Remote: remote, State: TCPEstablished, TxQueue: queued, Inode: 1}), nil
}

func handbackPUB(size int) []byte {
	payload := bytes.Repeat([]byte("0123456789abcdef"), size/16)
	pub := append(fmt.Appendf(nil, "PUB handback.ack %d\r\n", len(payload)), payload...)
	return append(pub, "\r\n"...)
}

func procNetTCPText(entries ...ProcNetTCPEntry) []byte {
	var b strings.Builder
	b.WriteString("  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode\n")
	for i, e := range entries {
		fmt.Fprintf(&b, "%4d: %s %s %02X %08X:%08X 00:00000000 00000000  1000        0 %d 1 0000000000000000 20 4 30 10 -1\n",
			i, procNetTCPAddr(e.Local), procNetTCPAddr(e.Remote), e.State, e.TxQueue, e.RxQueue, e.Inode)
	}
	return []byte(b.String())
}

func procNetTCPAddr(a netip.AddrPort) string {
	ip := a.Addr().Unmap().As4()
	return fmt.Sprintf("%02X%02X%02X%02X:%04X", ip[3], ip[2], ip[1], ip[0], a.Port())
}

func kernelReportsSendQueues(t *testing.T) bool {
	t.Helper()
	config := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var set error
		if err := raw.Control(func(fd uintptr) {
			set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1)
		}); err != nil {
			return err
		}
		return set
	}}
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the send-queue calibration: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := listener.Accept(); err == nil {
			accepted <- conn
		}
	}()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("connect the send-queue calibration: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	peer := testwait.Receive(t, "the send-queue calibration's peer", accepted)
	t.Cleanup(func() { _ = peer.Close() })
	raw, err := conn.(*net.TCPConn).SyscallConn()
	if err != nil {
		t.Fatalf("reach the send-queue calibration's socket: %v", err)
	}
	chunk := make([]byte, 64<<10)
	for {
		var wrote error
		if err := raw.Write(func(fd uintptr) bool {
			_, wrote = syscall.Write(int(fd), chunk)
			return true
		}); err != nil {
			t.Fatalf("fill the send-queue calibration's socket: %v", err)
		}
		if errors.Is(wrote, syscall.EAGAIN) {
			break
		}
		if wrote != nil && !errors.Is(wrote, syscall.EINTR) {
			t.Fatalf("fill the send-queue calibration's socket: %v", wrote)
		}
	}
	data, err := os.ReadFile("/proc/net/tcp")
	if err != nil {
		return false
	}
	queued, found, err := ReadClientSendQueueBytes(data, conn.LocalAddr().String())
	return err == nil && found && queued > 0
}

// The drive reads the hand-back's bytes in the client's own kernel send queue: the tx_queue of the
// client's socket in /proc/net/tcp, which ReadClientSendQueueBytes reads as the spike's capture of
// the driver container's file holds it. Behind the stalling proxy (internal/stallrelay) the bytes
// stay there and the drive is made; behind the reading proxy, h-v-drive-events' second control,
// they leave the client, the record says so, and the drive fails.
//
// On a kernel that writes each socket's send queue in /proc/net/tcp (Linux) each row reads the live
// file. gVisor writes 0 for every socket's queues, so there each row reads the client's socket line
// with the bytes of the hand-back the proxy did not read or hold (ReadByProxy) as its tx_queue: a
// client's byte the relay did not take is in its own kernel's send queue, or still in its process.
func TestTheHeldHandBackStaysInTheClientsSendQueue(t *testing.T) {
	t.Parallel()
	captured, err := os.ReadFile("testdata/captured/node/proc-net-tcp")
	if err != nil {
		t.Fatal(err)
	}
	entries, err := ParseProcNetTCP(captured)
	if err != nil {
		t.Fatalf("parse the spike's /proc/net/tcp: %v", err)
	}
	established := 0
	for _, entry := range entries {
		if entry.State != TCPEstablished {
			continue
		}
		established++
		want := entries[slices.IndexFunc(entries, func(e ProcNetTCPEntry) bool { return e.Local == entry.Local && e.State == TCPEstablished })]
		got, found, err := ReadClientSendQueueBytes(captured, entry.Local.String())
		if err != nil || !found || got != want.TxQueue {
			t.Errorf("the captured socket %s: read %d bytes (found %t, %v), want its tx_queue %d", entry.Local, got, found, err, want.TxQueue)
		}
	}
	if established == 0 {
		t.Fatal("the spike's capture holds no established socket")
	}
	client := netip.MustParseAddrPort("127.0.0.1:52336")
	queued := procNetTCPText(
		ProcNetTCPEntry{Local: client, Remote: netip.MustParseAddrPort("127.0.0.1:16221"), State: TCPTimeWait, TxQueue: 7},
		ProcNetTCPEntry{Local: client, Remote: netip.MustParseAddrPort("127.0.0.1:16222"), State: TCPEstablished, TxQueue: 0xA000, Inode: 9},
	)
	if got, found, err := ReadClientSendQueueBytes(queued, client.String()); err != nil || !found || got != 0xA000 {
		t.Errorf("a socket with a queued hand-back: read %d bytes (found %t, %v), want the established socket's 40960", got, found, err)
	}
	if _, found, err := ReadClientSendQueueBytes(captured, "127.0.0.1:1"); found || err != nil {
		t.Errorf("an address no captured socket has was found (%t, %v)", found, err)
	}
	if _, _, err := ReadClientSendQueueBytes(captured, "no address"); err == nil {
		t.Error("an address that does not parse was read")
	}

	if _, err := os.Stat("/proc/net/tcp"); err != nil {
		t.Skipf("no /proc/net/tcp to read a live client's send queue from: %v", err)
	}
	reports := kernelReportsSendQueues(t)
	if !reports {
		t.Log("this kernel writes no socket's send queue in /proc/net/tcp (gVisor writes 0 for each): each row reads the client's socket with the bytes the proxy did not take of the hand-back as its tx_queue")
	}
	for _, row := range []struct {
		proxy string
		held  bool
	}{
		{"stalling", true},
		{"reading", false},
	} {
		t.Run(row.proxy, func(t *testing.T) {
			t.Parallel()
			server := startHandbackServer(t)
			client := &handbackClient{t: t, server: server, handBack: handbackPUB(64 << 10)}
			var taken []byte
			tookOver := false
			hooks := &DriveHooks{
				Build: "test-build",
				Knobs: map[string]any{"handback_proxy": row.proxy},
				ProcNetTCP: func(context.Context) ([]byte, error) {
					live, err := os.ReadFile("/proc/net/tcp")
					if err != nil || reports {
						return live, err
					}
					read, err := client.proxy.ReadByProxy()
					if err != nil {
						return nil, err
					}
					return client.socketLine(uint64(len(client.handBack) - len(read)))
				},
				Handback: HandbackDriveHooks{
					NATSURL:  "nats://" + server.addr,
					Hold:     client.hold,
					HandBack: client.handBackWrite,
					TakeOver: func(context.Context) error {
						tookOver = true
						if row.proxy == "reading" {
							testwait.Until(t, "the reading proxy to take the whole hand-back", func() (int, bool) {
								read, _ := client.proxy.ReadByProxy()
								return len(read), len(read) == len(client.handBack)
							})
						}
						var err error
						taken, err = client.proxy.ReadByProxy()
						return err
					},
					Reads: func(context.Context) (HandbackReads, error) {
						return HandbackReads{Deliveries: []DriveMessage{{EventID: "evt-1", Receiver: "standby"}}}, nil
					},
				},
			}
			maker, ok := LookupEventMaker("takeover_stalled_handback")
			if !ok {
				t.Fatal("takeover_stalled_handback has no maker")
			}
			record, err := maker(WithDriveHooks(context.Background(), hooks), &EventContext{SettleBound: 30 * time.Second}, ScheduledEvent{Name: "takeover_stalled_handback"})
			if !tookOver {
				t.Fatalf("the drive forced no take-over: %v", err)
			}
			if got := server.taken(); string(got) != handbackFirst {
				t.Fatalf("the server read %d bytes past the client's first operations, want none of the hand-back", len(got)-len(handbackFirst))
			}
			if record.Fields["handback_proxy"] != row.proxy {
				t.Errorf("the record names proxy %v, want %s", record.Fields["handback_proxy"], row.proxy)
			}
			queue, _ := record.Fields["client_send_queue"].(uint64)
			held, _ := record.Fields["bytes_held_in_client_send_queue"].(bool)
			if err != nil || record.Outcome != "made" {
				t.Fatalf("behind the %s proxy the drive was not made: %s %v", row.proxy, record.Outcome, err)
			}
			if row.held {
				if !held || queue == 0 {
					t.Fatalf("behind the stalling proxy the record holds %d bytes in the client's send queue (held %t), want the hand-back's", queue, held)
				}
				if len(taken) >= len(client.handBack) || !bytes.Equal(taken, client.handBack[:len(taken)]) {
					t.Fatalf("the stalling proxy read or holds %d bytes of the %d-byte hand-back, want only a start of it", len(taken), len(client.handBack))
				}
			} else {
				if held || queue != 0 {
					t.Fatalf("behind the reading proxy the record holds %d bytes in the client's send queue (held %t), want the bytes gone from it", queue, held)
				}
				if !bytes.Equal(taken, client.handBack) {
					t.Fatalf("the reading proxy holds %d bytes, want the whole %d-byte hand-back", len(taken), len(client.handBack))
				}
			}
			samples := 0
			for _, read := range record.Fields["reads"].([]DriveRead) {
				if read.Name == "client_send_queue" {
					samples++
				}
			}
			if samples != handbackQueueReads+1 {
				t.Errorf("the record holds %d reads of the client's send queue, want %d", samples, handbackQueueReads+1)
			}
			if _, ok := record.Fields["deliveries"]; !ok {
				t.Error("the record holds no deliveries")
			}
			if _, ok := record.Fields["naks"]; !ok {
				t.Error("the record holds no naks")
			}
		})
	}
}

// The reading proxy stalls no connection whose client's side ended before the stall, as no byte of
// that client can come after it: AwaitParked returns once the live client's bytes after the stall
// are read, rather than wait its whole bound on the ended connection, and Clients names the live
// client alone.
func TestTheReadingProxyStallsNoConnectionThatEndedBeforeTheStall(t *testing.T) {
	t.Parallel()
	server := startHandbackServer(t)
	proxy, err := startReadingProxy("nats://" + server.addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	through, err := url.Parse(proxy.URL())
	if err != nil {
		t.Fatal(err)
	}
	ended, err := net.Dial("tcp", through.Host)
	if err != nil {
		t.Fatal(err)
	}
	live, err := net.Dial("tcp", through.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = live.Close() })
	testwait.Until(t, "the proxy to relay both clients", func() (int, bool) {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		return len(proxy.conns), len(proxy.conns) == 2
	})
	_ = ended.Close()
	testwait.Until(t, "the proxy to read the end of the ended client's side", func() (bool, bool) {
		proxy.mu.Lock()
		defer proxy.mu.Unlock()
		for _, c := range proxy.conns {
			if c.client.RemoteAddr().String() == ended.LocalAddr().String() {
				return c.ended, c.ended
			}
		}
		return false, false
	})
	proxy.Stall()
	if _, err := live.Write([]byte("PING\r\n")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := proxy.AwaitParked(ctx); err != nil {
		t.Fatalf("AwaitParked did not return once the live client's bytes were read: %v", err)
	}
	if got, want := proxy.Clients(), []string{live.LocalAddr().String()}; !slices.Equal(got, want) {
		t.Fatalf("the stalled clients are %q, want the live client %q alone", got, want)
	}
}

func listenerLines(write func(*slog.Logger)) []byte {
	var b bytes.Buffer
	write(slog.New(slog.NewJSONHandler(&b, nil)).With(slog.String("machine_id", "m0")))
	return b.Bytes()
}

func dispatchLines(write func(*slog.Logger)) []byte {
	var b bytes.Buffer
	write(slog.New(slog.NewTextHandler(&b, nil)))
	return b.Bytes()
}

func webhookLines(lines ...string) []byte {
	var b bytes.Buffer
	logger := log.New(&b, "", log.LstdFlags)
	for _, line := range lines {
		logger.Print(line)
	}
	return b.Bytes()
}

func refusedPublishLines(times ...string) []byte {
	var b bytes.Buffer
	for _, at := range times {
		fmt.Fprintf(&b, "time=%s level=ERROR msg=%q event_id=41 error=\"publish denied\"\n", at, outboxPublishFailed)
	}
	return b.Bytes()
}

// Each drive's parser finds its pass read in lines written in the programs' own formats and in the
// lines of a real run (testdata/captured/drive-logs/<drive>.txt), and does not find it in its control's
// lines.
func TestEachDriveParsesItsCapturedLogLines(t *testing.T) {
	t.Parallel()
	inactive := slog.String("error", roleLaneInactive)
	longError := "the message's role cannot be read: json: cannot unmarshal array into Go struct field of type string: " + strings.Repeat(`"notifications.load.drive",`, 200)
	rows := []struct {
		name    string
		drive   string
		log     []byte
		shown   bool
		lines   map[string]int
		refused int
		check   func(*testing.T, DriveLogMatch)
	}{
		{name: "a reaper pass that collects none", drive: "interest_registration", shown: true, lines: map[string]int{"chunks_collected": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Info("reaper cycle", slog.Int("reaped", 1), slog.Int("stopped", 0), slog.Int("chunks_collected", 0), slog.Int64("elapsed_ms", 4))
			})},
		{name: "no reaper pass", drive: "interest_registration", lines: map[string]int{},
			log: listenerLines(func(l *slog.Logger) { l.Info("listener unsubscribe", slog.String("session_id", "ses-a")) })},
		{name: "a reaper pass, and one that failed", drive: "interest_registration", lines: map[string]int{"chunks_collected": 1}, refused: 1,
			log: listenerLines(func(l *slog.Logger) {
				l.Info("reaper cycle", slog.Int("reaped", 0), slog.Int("stopped", 0), slog.Int("chunks_collected", 0), slog.Int64("elapsed_ms", 4))
				l.Error("reaper cycle failed", slog.String("error", "nats: timeout"), slog.Int("chunks_collected", 0))
			})},
		{name: "a mention's send held a minute, text", drive: "held_first_delivery_mention", shown: true, lines: map[string]int{"held_send": 1},
			log: dispatchLines(func(l *slog.Logger) {
				l.Warn(heldMentionLine, "owner", "ACME-1", "comment", "c-1", "target", "ses-a", "session", "ses-a", "event_id", "evt-1",
					"publish_error", `the "bus" did not answer`, "held_for", 61*time.Second)
			}),
			check: func(t *testing.T, m DriveLogMatch) {
				line := m.Lines["held_send"][0]
				if line.Level != "WARN" || line.Attrs["publish_error"] != `the "bus" did not answer` || line.Attrs["held_for"] != "1m1s" {
					t.Errorf("the text line read as %+v", line)
				}
			}},
		{name: "a mention's send held a minute, JSON", drive: "held_first_delivery_mention", shown: true, lines: map[string]int{"held_send": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Warn(heldMentionLine, "owner", "ACME-1", "held_for", 90*time.Second)
			})},
		{name: "a fallback copy of a mention held a minute", drive: "held_first_delivery_mention", shown: true, lines: map[string]int{"held_send": 1},
			log: dispatchLines(func(l *slog.Logger) {
				l.Warn(heldFallbackLine, "owner", "ACME-1", "comment_id", "c-1", "destination", "notifications.agent.ses-a", "event_id", 41, "publish_error", "", "held_for", 60*time.Second)
			})},
		{name: "a mention's send held less than a minute", drive: "held_first_delivery_mention", lines: map[string]int{"held_send": 1},
			log: dispatchLines(func(l *slog.Logger) {
				l.Warn(heldMentionLine, "owner", "ACME-1", "held_for", 20*time.Second)
			})},
		{name: "the held event's publish refused for a minute", drive: "held_first_delivery_mention", shown: true, lines: map[string]int{"held_event": 3},
			log: refusedPublishLines("2026-12-25T13:00:00.250Z", "2026-12-25T13:00:01.300Z", "2026-12-25T13:01:03.300Z")},
		{name: "the held event's publish refused for less than a minute", drive: "held_first_delivery_mention", lines: map[string]int{"held_event": 2},
			log: refusedPublishLines("2026-12-25T13:00:00.250Z", "2026-12-25T13:00:59.300Z")},
		{name: "a take-over copy pass that copied", drive: "role_holder_kill", shown: true, lines: map[string]int{"takeover_copy": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Info(takeoverCopyLine, slog.String("role", "reviewer"), slog.String("previous_session_id", "ses-a"), slog.Int("copied", 2))
			})},
		{name: "a take-over copy pass that copied nothing", drive: "role_holder_kill", lines: map[string]int{"takeover_copy": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Info(takeoverCopyLine, slog.String("role", "reviewer"), slog.String("previous_session_id", "ses-a"), slog.Int("copied", 0))
			})},
		{name: "the lane refused at each probe, then recovered", drive: "role_lane_refused_revoked", shown: true, lines: map[string]int{"self_health_probe": 2, "rebind": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Warn(probeFailedLine, slog.Int("consecutive", 1), slog.Int("threshold", 3), inactive)
				l.Warn(probeFailedLine, slog.Int("consecutive", 2), slog.Int("threshold", 3), inactive)
				l.Info(recoveredLine, slog.Int("prior_consecutive_failures", 2))
			})},
		{name: "one probe failure of the lane, and a recovery before it", drive: "role_lane_refused_revoked", lines: map[string]int{"self_health_probe": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Warn(probeFailedLine, slog.Int("consecutive", 1), slog.String("error", "durable unavailable"))
				l.Info(recoveredLine, slog.Int("prior_consecutive_failures", 1))
				l.Warn(probeFailedLine, slog.Int("consecutive", 1), inactive)
			})},
		{name: "a replay and an exception in process", drive: "webhook_replay_in_process", shown: true, lines: map[string]int{"in_process_lines": 2},
			log: bytes.Join([][]byte{
				webhookLines("github publish in process: a publish under the same message id is still in process"),
				listenerLines(func(l *slog.Logger) {
					l.Warn(exceptionInProcessLine, slog.String("topic", "notifications.load.drive"), slog.String("error", "a publish under the same message id is still in process"))
				}),
			}, nil),
			check: func(t *testing.T, m DriveLogMatch) {
				if line := m.Lines["in_process_lines"][0]; !strings.HasPrefix(line.Msg, "github publish in process: ") || line.Level != "" {
					t.Errorf("the standard log package's line read as %+v", line)
				}
			}},
		{name: "a replay and an exception that failed", drive: "webhook_replay_in_process", lines: map[string]int{}, refused: 2,
			log: bytes.Join([][]byte{
				webhookLines("github publish failed: nats: no response from stream"),
				listenerLines(func(l *slog.Logger) {
					l.Error(exceptionFailedLine, slog.String("error", "nats: no response from stream"), slog.String("topic", "notifications.load.drive"))
				}),
			}, nil)},
		{name: "the session relay's copy to the kept lane", drive: "undecodable_role_envelope", shown: true, lines: map[string]int{"kept_lane_copy_line": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Info(sessionRelayCopyLine+": another session holds the role, or none does", slog.String("session_id", "ses-b"), slog.String("role", "reviewer"), slog.String("holder", "ses-a"))
			})},
		{name: "no copy to the kept lane", drive: "undecodable_role_envelope", lines: map[string]int{},
			log: listenerLines(func(l *slog.Logger) { l.Info("role lane subscribed") })},
		{name: "a kept frame's error names its field", drive: "unreadable_role_frame_kept", shown: true, lines: map[string]int{"kept_lane_error_line": 1},
			log: listenerLines(func(l *slog.Logger) {
				l.Error(keptUndecodableLine, slog.String("role", "reviewer"), slog.Uint64("sequence", 7), slog.String("error", "the message's role cannot be read: its topic is a JSON array, not a string"))
			})},
		{name: "a kept frame's error as long as its value", drive: "unreadable_role_frame_kept", lines: map[string]int{"kept_lane_error_line": 1}, refused: 1,
			log: listenerLines(func(l *slog.Logger) {
				l.Error(keptUndecodableLine, slog.String("role", "reviewer"), slog.Uint64("sequence", 7), slog.String("error", longError))
			}),
			check: func(t *testing.T, m DriveLogMatch) {
				line := m.Lines["kept_lane_error_line"][0]
				if line.Cut["error"] != len(longError) || len(line.Attrs["error"]) != driveLogAttrCap {
					t.Errorf("the %d-byte error is kept as %d bytes, cut %v", len(longError), len(line.Attrs["error"]), line.Cut)
				}
			}},
		{name: "a kept frame's error just past 256 bytes", drive: "unreadable_role_frame_kept", lines: map[string]int{"kept_lane_error_line": 1}, refused: 1,
			log: listenerLines(func(l *slog.Logger) {
				l.Error(keptUndecodableLine, slog.String("error", "its topic is a JSON array, not a string: "+strings.Repeat("x", 230)))
			})},
	}
	parsed := map[string]bool{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			m, err := ParseDriveLog(row.drive, row.log)
			if err != nil {
				t.Fatal(err)
			}
			if m.Shown != row.shown || len(m.Refused) != row.refused {
				t.Fatalf("shown %t with %d refused lines, want %t and %d: missing %q, refused %+v", m.Shown, len(m.Refused), row.shown, row.refused, m.Missing, m.Refused)
			}
			for read, lines := range m.Lines {
				if len(lines) != row.lines[read] {
					t.Errorf("read %s holds %d lines, want %d", read, len(lines), row.lines[read])
				}
			}
			for read, want := range row.lines {
				if len(m.Lines[read]) != want {
					t.Errorf("read %s holds %d lines, want %d", read, len(m.Lines[read]), want)
				}
			}
			if row.check != nil {
				row.check(t, m)
			}
		})
		if row.shown {
			parsed[row.drive] = true
		}
	}
	for drive := range driveLogRules {
		if !parsed[drive] {
			t.Errorf("no row shows the pass read of %s", drive)
		}
		data, err := os.ReadFile(filepath.Join("testdata", "captured", "drive-logs", drive+".txt"))
		if err != nil {
			t.Errorf("%s: no captured lines of a real run: %v", drive, err)
			continue
		}
		m, err := ParseDriveLog(drive, data)
		if err != nil || !m.Shown {
			t.Errorf("%s: its captured lines show no pass read (%v): missing %q, refused %+v", drive, err, m.Missing, m.Refused)
		}
	}
	for _, drive := range []string{"two_failed_requests", "takeover_stalled_handback", "no_such_drive"} {
		if _, err := ParseDriveLog(drive, nil); err == nil {
			t.Errorf("%s parses a log", drive)
		}
	}
}

// A drive waiting for a line parses only the complete lines its program's log gained since its last
// read, and a last line with no newline yet again with what follows it: each read of a growing log
// answers the lines a parse of the whole log answers, numbered alike, a blank line counted.
func TestADriveReadsItsGrowingLogAsAWholeParseReadsIt(t *testing.T) {
	t.Parallel()
	written := append([]byte("\n"), listenerLines(func(l *slog.Logger) {
		l.Info(takeoverCopyLine, slog.Int("copied", 1))
		l.Info("between", slog.String("note", "a line between"))
		l.Info(takeoverCopyLine, slog.Int("copied", 2))
	})...)
	var lines driveLogLines
	for end := range len(written) + 1 {
		if got, want := lines.read(written[:end]), parseDriveLogLines(written[:end]); !reflect.DeepEqual(got, want) {
			t.Fatalf("the read of the log's first %d bytes answers %+v, want %+v", end, got, want)
		}
	}
}

func driveCatalogueReads(t *testing.T) map[string][]string {
	t.Helper()
	data, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	begin, end := strings.Index(text, "<!-- envoyload:catalogue:begin -->"), strings.Index(text, "<!-- envoyload:catalogue:end -->")
	if begin < 0 || end < begin {
		t.Fatal("README.md has no catalogue between its two markers")
	}
	named := regexp.MustCompile("`([a-z_]+)`")
	reads := map[string][]string{}
	for line := range strings.Lines(text[begin:end]) {
		cells := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(cells) != 6 || strings.TrimSpace(cells[1]) != "drive" {
			continue
		}
		drive := strings.Trim(strings.TrimSpace(cells[0]), "`")
		_, evidence, ok := strings.Cut(cells[4], "reads ")
		if !ok {
			t.Errorf("the catalogue's drive %s names no reads", drive)
			continue
		}
		if cut := strings.IndexAny(evidence, ":("); cut >= 0 {
			evidence = evidence[:cut]
		}
		for _, match := range named.FindAllStringSubmatch(evidence, -1) {
			reads[drive] = append(reads[drive], match[1])
		}
		if len(reads[drive]) == 0 {
			t.Errorf("the catalogue's drive %s names no reads", drive)
		}
	}
	return reads
}

const (
	driveTestBuild        = "0123456789abcdef0123456789abcdef01234567"
	driveTestRole         = "acme.reviewer"
	driveTestOtherSubject = "notifications.agent.ses-other"
)

type driveTestPrograms struct {
	logs      map[string]*bytes.Buffer
	listener  *slog.Logger
	second    *slog.Logger
	dispatch  *slog.Logger
	webhook   *log.Logger
	published map[string][]byte
	keys      []string
	left      []string
	onPass    func(pass int) int
	calls     []string
}

func (p *driveTestPrograms) reaped(collected int) {
	p.listener.Info("reaper cycle", slog.Int("reaped", 0), slog.Int("stopped", 0), slog.Int("chunks_collected", collected), slog.Int64("elapsed_ms", 1))
}

func (p *driveTestPrograms) eventContext() *EventContext {
	clock := &eventTestClock{at: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	started, passes := clock.Now(), 0
	return &EventContext{Now: clock.Now, SettleBound: time.Minute, Sleep: func(ctx context.Context, d time.Duration) error {
		err := clock.Sleep(ctx, d)
		for clock.Now().Sub(started) >= time.Duration(passes+1)*5*time.Minute {
			passes++
			collected := 0
			if p.onPass != nil {
				collected = p.onPass(passes)
			}
			p.reaped(collected)
		}
		return err
	}}
}

func newDriveTestHooks(t *testing.T) (*driveTestPrograms, *DriveHooks) {
	t.Helper()
	p := &driveTestPrograms{logs: map[string]*bytes.Buffer{"m0": {}, "m1": {}, "dispatch": {}}, published: map[string][]byte{}}
	p.listener = slog.New(slog.NewJSONHandler(p.logs["m0"], nil)).With(slog.String("machine_id", "m0"))
	p.second = slog.New(slog.NewJSONHandler(p.logs["m1"], nil)).With(slog.String("machine_id", "m1"))
	p.dispatch = slog.New(slog.NewTextHandler(p.logs["dispatch"], nil))
	p.webhook = log.New(p.logs["m0"], "", log.LstdFlags)
	inactive := slog.String("error", roleLaneInactive)
	takeover := func(l *slog.Logger, role string, copied int) {
		l.Info(takeoverCopyLine, slog.String("role", role), slog.String("previous_session_id", "ses-holder"), slog.Int("copied", copied))
	}
	refusedPublish := func(event int, subject string) {
		p.dispatch.Error(outboxPublishFailed, "event_id", event, "error", `route "ses": publish denied: Permissions Violation for Publish to "`+subject+`"`)
	}
	p.reaped(5)
	p.listener.Warn(probeFailedLine, slog.Int("consecutive", 1), inactive)
	takeover(p.second, driveTestRole, 9)
	p.webhook.Print("slack publish in process: a publish under the same message id is still in process")
	p.dispatch.Warn(heldMentionLine, "owner", "ACME-0", "held_for", 2*time.Minute)
	refusedPublish(40, driveTestOtherSubject)

	server := startHandbackServer(t)
	client := &handbackClient{t: t, server: server, handBack: handbackPUB(4 << 10)}
	revision := uint64(7)
	hooks := &DriveHooks{
		Build: driveTestBuild,
		Logs: func(_ context.Context, program string) ([]ProgramLog, error) {
			instances := map[string][]string{"listener": {"m0", "m1"}, "dispatch": {"dispatch"}}[program]
			var logs []ProgramLog
			for _, instance := range instances {
				logs = append(logs, ProgramLog{InstanceID: instance, Data: bytes.Clone(p.logs[instance].Bytes())})
			}
			return logs, nil
		},
		ProcNetTCP: func(context.Context) ([]byte, error) { return client.socketLine(4096) },
		Publish: func(_ context.Context, subject, mark string, data []byte) (uint64, error) {
			if !bytes.Contains(data, []byte(mark)) {
				return 0, fmt.Errorf("the frame on %s holds no mark %q", subject, mark)
			}
			p.published[subject] = data
			unreadable := slog.String("error", "the message's role cannot be read: its topic is a JSON array, not a string")
			switch subject {
			case bus.KeptRoleSubject(driveTestRole):
				p.listener.Error(keptUndecodableLine, slog.String("role", driveTestRole), slog.Uint64("sequence", 6), unreadable)
				p.second.Error(keptUndecodableLine, slog.String("role", driveTestRole), slog.Uint64("sequence", 7), unreadable)
			case driveTestOtherSubject:
				for i, l := range []*slog.Logger{p.listener, p.second} {
					l.Info(sessionRelayCopyLine+": another session holds the role, or none does", slog.String("session_id", "ses-other"), slog.String("role", driveTestRole), slog.String("holder", "ses-holder"), slog.Int("stream_seq", 6+i))
				}
			}
			return 7, nil
		},
		Role: func(context.Context) (DriveRole, func(), error) {
			return DriveRole{Key: driveTestRole, Holder: "ses-holder", OtherSession: "ses-other"}, func() { p.calls = append(p.calls, "release") }, nil
		},
		Interest: InterestDriveHooks{
			Register: func(_ context.Context, topics, totalBytes int) (DriveAnswer, error) {
				p.calls = append(p.calls, fmt.Sprintf("register %d %d", topics, totalBytes))
				p.keys = []string{"=chunk.A.0", "=chunk.A.1", "ses-interest"}
				return DriveAnswer{Request: "register", Subject: "/v1/interests/subscribe", Status: 200}, nil
			},
			Claim: func(context.Context) error {
				p.calls = append(p.calls, "claim")
				return nil
			},
			ClaimRevision: func(context.Context) (uint64, error) { return revision, nil },
			Heartbeat: func(context.Context) (DriveAnswer, error) {
				p.calls = append(p.calls, "heartbeat")
				revision++
				return DriveAnswer{Request: "heartbeat", Subject: "/v1/interests/subscribe", Status: 200}, nil
			},
			RemoveInterest: func(context.Context) (DriveAnswer, error) {
				p.calls = append(p.calls, "deregister")
				p.keys = p.left
				return DriveAnswer{Request: "deregister", Status: 200}, nil
			},
			Record: func(context.Context) (InterestRecordRead, error) {
				return InterestRecordRead{Topics: 302, TopicsBytes: 1182682, RecordBytes: 1183000, Generation: "A", Chunks: 2}, nil
			},
			RowAfterDeregister: func(context.Context) (InterestRowRead, error) {
				if slices.Contains(p.keys, driveInterestSession) || slices.Contains(p.keys, "ses-interest") {
					return InterestRowRead{Found: true, Topics: 0}, nil
				}
				return InterestRowRead{Found: false, Topics: 0}, nil
			},
			Keys: func(context.Context) ([]string, error) {
				if len(p.keys) == 0 {
					return nil, nil
				}
				return slices.Clone(p.keys), nil
			},
			SecondCopy: func(context.Context) (InterestCopyRead, error) {
				return InterestCopyRead{Listener: "m1", Topics: 302}, nil
			},
		},
		HeldMention: func(ctx context.Context, refused AwaitRefusedPublish) (HeldMentionReads, error) {
			refusedPublish(41, "notifications.agent.ses-a")
			line, err := refused(ctx, "notifications.agent.ses-a")
			if err != nil {
				return HeldMentionReads{}, err
			}
			refusedPublish(42, "notifications.agent.ses-b")
			p.dispatch.Warn(heldMentionLine, "owner", "ACME-2", "held_for", 80*time.Second)
			p.dispatch.Warn(heldMentionLine, "owner", "ACME-1", "comment", "c-1", "target", "ses-a", "session", "ses-a", "event_id", 41, "publish_error", "", "held_for", 70*time.Second)
			return HeldMentionReads{
				Issue: "ACME-1", HeldEvent: line.Attrs["event_id"],
				Order:         []HeldMentionMoment{{Step: heldEventStored, At: time.Unix(1, 0)}},
				HeldDelivery:  []DriveMessage{{EventID: "dispatch-41", Receiver: "ses-a"}},
				StoredMention: []DriveMessage{{EventID: "evt-2", Receiver: "ses-a", Path: "mention_send"}},
			}, nil
		},
		RoleHolderKill: func(context.Context) (RoleHolderKillReads, error) {
			takeover(p.listener, "acme.other", 1)
			takeover(p.second, driveTestRole, 2)
			return RoleHolderKillReads{Role: driveTestRole, FormerHolder: "ses-holder", Owed: []string{"evt-1", "evt-2"},
				Received: []DriveMessage{{EventID: "evt-1", Receiver: "ses-next"}, {EventID: "evt-2", Receiver: "ses-next"}}}, nil
		},
		Handback: HandbackDriveHooks{
			NATSURL:  "nats://" + server.addr,
			Hold:     client.hold,
			HandBack: client.handBackWrite,
			TakeOver: func(context.Context) error {
				p.calls = append(p.calls, "take-over")
				return nil
			},
			Reads: func(context.Context) (HandbackReads, error) {
				return HandbackReads{Deliveries: []DriveMessage{{EventID: "evt-1", Receiver: "standby"}}}, nil
			},
		},
		RoleLane: RoleLaneDriveHooks{
			Refuse: func(context.Context) error {
				p.listener.Warn(probeFailedLine, slog.Int("consecutive", 1), slog.Int("threshold", 3), inactive)
				p.listener.Warn(probeFailedLine, slog.Int("consecutive", 2), slog.Int("threshold", 3), inactive)
				return nil
			},
			Revoke: func(context.Context) error {
				p.listener.Warn(probeFailedLine, slog.Int("consecutive", 3), slog.Int("threshold", 3), inactive)
				return nil
			},
			Restore: func(context.Context) error {
				p.listener.Info(recoveredLine, slog.Int("prior_consecutive_failures", 3))
				p.second.Info(recoveredLine, slog.Int("prior_consecutive_failures", 1))
				return nil
			},
		},
		TwoFailedRequests: func(context.Context) ([]DriveAnswer, error) {
			return []DriveAnswer{
				{Request: "key_read", Subject: "$JS.API.DIRECT.GET.KV_envoy_interests", Error: "nats: permissions violation for publish to \"$JS.API.DIRECT.GET.KV_envoy_interests\""},
				{Request: "consumer_create", Subject: "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS", Unanswered: true},
			}, nil
		},
		ResendInProcess: func(context.Context) ([]DriveAnswer, error) {
			return []DriveAnswer{
				{Request: "team_publish", Status: 200}, {Request: "captured_publish", Status: 200},
				{Request: "team_publish_resend", Status: 200}, {Request: "captured_publish_resend", Status: 503, Code: "maybe_stored", RetryAfter: "1"},
			}, nil
		},
		WebhookReplayInProcess: func(context.Context) (InProcessReads, error) {
			p.webhook.Print("github publish failed: nats: timeout delivery=\"load-7\" event=\"push\"")
			p.webhook.Print("github publish in process: a publish under the same message id is still in process delivery=\"load-drive\" event=\"push\"")
			p.listener.Warn(exceptionInProcessLine, slog.String("topic", "notifications.load.drive"), slog.String("error", "a publish under the same message id is still in process"))
			return InProcessReads{
				Answers: []DriveAnswer{{Request: "webhook_replay", Subject: "/webhooks/github", Status: 503}},
				Own:     func(l DriveLogLine) bool { return !strings.Contains(l.Msg, `delivery="load-7"`) },
			}, nil
		},
		RoleCopies: func(_ context.Context, role DriveRole, mark string) (RoleCopies, error) {
			p.calls = append(p.calls, "copies "+role.Holder+" "+mark)
			return RoleCopies{KeptLane: []DriveMessage{{EventID: mark, Receiver: role.Holder, Path: "kept_lane"}}}, nil
		},
	}
	return p, hooks
}

// Each of the ten drives of the README's catalogue has a registered drive maker, which, on hooks
// over programs, records the build and each read the catalogue names for it, in reads with its time
// and under its own name, and reads only the lines of its own requests, whichever listener wrote
// them, among those its program logged while it ran.
func TestAllTenDriveMakersRunAndRecordTheirFields(t *testing.T) {
	t.Parallel()
	catalogue := driveCatalogueReads(t)
	if len(catalogue) != 10 {
		t.Fatalf("the README's catalogue names %d drives, want the ten of R8", len(catalogue))
	}
	for drive, reads := range catalogue {
		t.Run(drive, func(t *testing.T) {
			t.Parallel()
			if kind := RegisteredEventMakers()[drive]; kind != "drive" {
				t.Fatalf("%s is registered as %q, want a drive", drive, kind)
			}
			maker, _ := LookupEventMaker(drive)
			p, hooks := newDriveTestHooks(t)
			record, err := maker(WithDriveHooks(context.Background(), hooks), p.eventContext(), ScheduledEvent{Name: drive, Phase: "drives", At: time.Minute})
			if err != nil || record.Outcome != "made" || record.EndedAt == nil {
				t.Fatalf("the drive was %s (%v): %+v", record.Outcome, err, record.Fields)
			}
			if record.Fields["build"] != driveTestBuild {
				t.Errorf("the record's build is %v, want %s", record.Fields["build"], driveTestBuild)
			}
			recorded, _ := record.Fields["reads"].([]DriveRead)
			for _, name := range reads {
				if _, ok := record.Fields[name]; !ok {
					t.Errorf("the record holds no field %s", name)
				}
				if !slices.ContainsFunc(recorded, func(r DriveRead) bool { return r.Name == name && !r.At.IsZero() }) {
					t.Errorf("the record's reads hold no timed read %s", name)
				}
			}
			data, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			var written map[string]any
			if err := json.Unmarshal(data, &written); err != nil {
				t.Fatal(err)
			}
			for _, key := range append([]string{"phase", "at_s", "started_at", "ended_at", "params", "outcome", "not_run_route", "error", "evidence", "build", "reads"}, reads...) {
				if _, ok := written[key]; !ok {
					t.Errorf("the written record holds no %s", key)
				}
			}
			writtenReads, _ := written["reads"].([]any)
			for _, read := range writtenReads {
				entry, _ := read.(map[string]any)
				for _, key := range []string{"name", "at", "value", "object"} {
					if _, ok := entry[key]; !ok {
						t.Errorf("a written read holds no %s: %v", key, entry)
					}
				}
			}
			checkDriveRecord(t, drive, p, record)
		})
	}
	t.Run("a run with no hooks", func(t *testing.T) {
		t.Parallel()
		record, err := RunEvent(context.Background(), &EventContext{}, ScheduledEvent{Name: "role_holder_kill"})
		if err == nil || record.Outcome != "failed" {
			t.Fatalf("a drive with no hooks was %s (%v)", record.Outcome, err)
		}
	})
	t.Run("a hook the drive needs is absent", func(t *testing.T) {
		t.Parallel()
		_, hooks := newDriveTestHooks(t)
		hooks.RoleHolderKill = nil
		if record, err := RunEvent(WithDriveHooks(context.Background(), hooks), &EventContext{}, ScheduledEvent{Name: "role_holder_kill"}); err == nil || record.Outcome != "failed" {
			t.Fatalf("a drive with no hook was %s (%v)", record.Outcome, err)
		}
	})
	t.Run("a handback_proxy of neither kind", func(t *testing.T) {
		t.Parallel()
		_, hooks := newDriveTestHooks(t)
		hooks.Knobs = map[string]any{"handback_proxy": "dropping"}
		record, err := RunEvent(WithDriveHooks(context.Background(), hooks), &EventContext{}, ScheduledEvent{Name: "takeover_stalled_handback"})
		if err == nil || !strings.Contains(err.Error(), "handback_proxy") || record.Outcome != "failed" {
			t.Fatalf("a proxy of neither kind was %s (%v)", record.Outcome, err)
		}
	})
	for _, row := range []struct {
		proxy  string
		queued uint64
	}{{"stalling", 0}, {"reading", 4096}} {
		t.Run(fmt.Sprintf("a %s proxy with %d bytes queued", row.proxy, row.queued), func(t *testing.T) {
			t.Parallel()
			p, hooks := newDriveTestHooks(t)
			hooks.Knobs = map[string]any{"handback_proxy": row.proxy}
			reports := hooks.ProcNetTCP
			hooks.ProcNetTCP = func(ctx context.Context) ([]byte, error) {
				table, err := reports(ctx)
				return bytes.ReplaceAll(table, []byte(" 00001000:"), fmt.Appendf(nil, " %08X:", row.queued)), err
			}
			record, err := RunEvent(WithDriveHooks(context.Background(), hooks), p.eventContext(), ScheduledEvent{Name: "takeover_stalled_handback"})
			if err == nil || !strings.Contains(err.Error(), "send queue") || record.Outcome != "failed" {
				t.Fatalf("the drive was %s (%v), want it failed: its proxy did not do what it is for", record.Outcome, err)
			}
		})
	}
}

func TestTheInterestDriveWaitsForTheCollectionOfAChunkLeftBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		takenAt   int
		left      []string
		want      []string
		least     time.Duration
		wantLines int
	}{
		{"the third pass takes it", 3, []string{"=chunk.A.1"}, []string{}, 15 * time.Minute, 3},
		{"no pass takes it", 0, []string{"=chunk.A.1"}, []string{"=chunk.A.1"}, 15 * time.Minute, 3},
		{"only the empty session row remains", 0, []string{driveInterestSession}, []string{driveInterestSession}, 5 * time.Minute, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p, hooks := newDriveTestHooks(t)
			p.left = row.left
			p.onPass = func(pass int) int {
				if pass != row.takenAt {
					return 0
				}
				p.keys = nil
				return 1
			}
			event := ScheduledEvent{Name: "interest_registration", Phase: "drives"}
			record, err := RunEvent(WithDriveHooks(context.Background(), hooks), p.eventContext(), event)
			if err != nil {
				t.Fatal(err)
			}
			if left := record.Fields["interest_keys_after_deregister"].([]string); !slices.Equal(left, row.want) {
				t.Errorf("the drive read the keys %q after the deregistration, want %q", left, row.want)
			}
			if after, ok := record.Fields["interest_record_after_deregister"].(InterestRowRead); !ok || after.Found != slices.Contains(row.want, driveInterestSession) || after.Topics != 0 {
				t.Errorf("the post-removal row is %#v, want presence %t and no topics", record.Fields["interest_record_after_deregister"], slices.Contains(row.want, driveInterestSession))
			}
			took, declared := record.EndedAt.Sub(record.StartedAt), eventWaitTime(event, EventRun{Settle: time.Minute})
			if took < row.least || took > declared {
				t.Errorf("the drive took %s, want at least %s and at most the %s it declares", took, row.least, declared)
			}
			if lines := record.Fields["log"].(DriveLogMatch).Lines[reaperChunksAttr]; len(lines) != row.wantLines {
				t.Errorf("the record holds %d reaper passes, want %d", len(lines), row.wantLines)
			}
		})
	}
}

func TestTheInterestDriveReadsTheStoredTopicsAfterRemoval(t *testing.T) {
	t.Parallel()
	rig := newProfileServicesRig(t)
	kv, err := rig.work.legacy.CreateKeyValue(&nats.KeyValueConfig{Bucket: bus.InterestBucket})
	if err != nil {
		t.Fatal(err)
	}
	read := rig.work.interestHooks(&EventContext{}).RowAfterDeregister
	for _, row := range []struct {
		name string
		data []byte
		want InterestRowRead
	}{
		{"one remaining topic", []byte(`{"topics":["notifications.team.remaining"]}`), InterestRowRead{Found: true, Topics: 1}},
		{"no remaining topic", []byte(`{"topics":[]}`), InterestRowRead{Found: true}},
		{"the older build deletes the row", nil, InterestRowRead{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.data == nil {
				err = kv.Delete(driveInterestSession)
			} else {
				_, err = kv.Put(driveInterestSession, row.data)
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := read(rig.ctx)
			if err != nil || got != row.want {
				t.Fatalf("post-removal row = %+v, %v; want %+v", got, err, row.want)
			}
		})
	}
}

func checkDriveRecord(t *testing.T, drive string, p *driveTestPrograms, record EventRecord) {
	t.Helper()
	logged := func(read string) []DriveLogLine {
		match, ok := record.Fields["log"].(DriveLogMatch)
		if !ok || !match.Shown {
			t.Fatalf("the record holds no log that shows the pass read: %+v", record.Fields["log"])
		}
		return match.Lines[read]
	}
	switch drive {
	case "interest_registration":
		if !slices.Equal(p.calls, []string{"register 302 1182682", "claim", "heartbeat", "deregister"}) {
			t.Errorf("the hooks were asked %q", p.calls)
		}
		if after := record.Fields["interest_keys_after_deregister"].([]string); after == nil || len(after) != 0 {
			t.Errorf("the keys after the deregistration are %q, want none", after)
		}
		if row, ok := record.Fields["interest_record_after_deregister"].(InterestRowRead); !ok || row.Found || row.Topics != 0 {
			t.Errorf("the row after deregistration is %#v, want absent with 0 topics", record.Fields["interest_record_after_deregister"])
		}
		if lines := logged("chunks_collected"); len(lines) != 1 || lines[0].Attrs["chunks_collected"] != "0" {
			t.Errorf("the drive read reaper lines %+v, want only the pass after its deregistration", lines)
		}
	case "held_first_delivery_mention":
		if lines := logged("held_send"); len(lines) != 1 || lines[0].Attrs["owner"] != "ACME-1" {
			t.Errorf("the drive read held-send lines %+v, want only the drive's", lines)
		}
		if lines := logged("held_event"); len(lines) != 1 || lines[0].Attrs["event_id"] != "41" {
			t.Errorf("the drive read refused publishes %+v, want only the held event's", lines)
		}
	case "role_holder_kill":
		if reads := record.Fields["deliveries_to_next_holder"].(RoleHolderKillReads); len(reads.Owed) != 2 || len(reads.Received) != 2 {
			t.Errorf("deliveries_to_next_holder is %+v", reads)
		}
		if lines := logged("takeover_copy"); len(lines) != 1 || lines[0].Attrs["copied"] != "2" || lines[0].Log != "m1" {
			t.Errorf("the drive read take-over lines %+v, want only the drive's, of the second listener", lines)
		}
	case "takeover_stalled_handback":
		if record.Fields["handback_proxy"] != "stalling" || record.Fields["client_send_queue"] != uint64(4096) || record.Fields["bytes_held_in_client_send_queue"] != true {
			t.Errorf("the hand-back's record is %+v", record.Fields)
		}
		if !slices.Contains(p.calls, "take-over") {
			t.Errorf("the drive forced no take-over: %q", p.calls)
		}
	case "role_lane_refused_revoked":
		if probes := record.Fields["self_health_probe"].([]DriveLogLine); len(probes) != 3 {
			t.Errorf("the drive read %d probe failures, want the drive's 3", len(probes))
		}
		if rebind := record.Fields["rebind"].([]DriveLogLine); len(rebind) != 1 {
			t.Errorf("the drive read %d recoveries, want 1", len(rebind))
		}
	case "two_failed_requests":
		if answers := record.Fields["answers"].([]DriveAnswer); len(answers) != 2 {
			t.Errorf("the drive read %d answers, want 2", len(answers))
		}
	case "resend_in_process":
		if answers := record.Fields["answers"].([]DriveAnswer); len(answers) != 4 {
			t.Errorf("the drive read %d answers, want the 2 publishes' and their 2 resends'", len(answers))
		}
	case "webhook_replay_in_process":
		if lines := record.Fields["in_process_lines"].([]DriveLogLine); len(lines) != 2 {
			t.Errorf("the drive read %d in-process lines, want the drive's 2", len(lines))
		}
	case "undecodable_role_envelope":
		var frame map[string]any
		decoder := json.NewDecoder(bytes.NewReader(p.published[driveTestOtherSubject]))
		decoder.UseNumber()
		if err := decoder.Decode(&frame); err != nil {
			t.Fatalf("the frame on the other session's subject: %v", err)
		}
		eventID, isNumber := frame["event_id"].(json.Number)
		if frame["topic"] != contracts.RoleTopicPrefix+driveTestRole || !isNumber {
			t.Errorf("the frame is %v, want the role's topic and an event id written as a number", frame)
		}
		if !slices.Contains(p.calls, "copies ses-holder envoyload-drive-"+eventID.String()) || !strings.Contains(string(p.published[driveTestOtherSubject]), `"source_event_id":"envoyload-drive-`+eventID.String()+`"`) {
			t.Errorf("the drive read the copies of no frame it published: %q", p.calls)
		}
		if session := record.Fields["session_copies"].([]DriveMessage); session == nil || len(session) != 0 {
			t.Errorf("session_copies is %+v", session)
		}
		if kept := record.Fields["kept_lane_copy"].([]DriveMessage); len(kept) != 1 {
			t.Errorf("kept_lane_copy is %+v", kept)
		}
		if lines := logged("kept_lane_copy_line"); len(lines) != 1 || lines[0].Log != "m1" {
			t.Errorf("the drive read relay lines %+v, want the second listener's line of the drive's frame", lines)
		}
	case "unreadable_role_frame_kept":
		published := p.published[bus.KeptRoleSubject(driveTestRole)]
		var frame map[string]any
		if err := json.Unmarshal(published, &frame); err != nil {
			t.Fatalf("the frame on the kept lane: %v", err)
		}
		if topic, _ := frame["topic"].([]any); len(topic) != unreadableTopicItems || len(published) >= 1<<20 {
			t.Errorf("the kept frame is %d bytes with a topic of %d items, want a JSON array under 1 MiB", len(published), len(topic))
		}
		if lines := record.Fields["kept_lane_error_line"].([]DriveLogLine); len(lines) != 1 || lines[0].Log != "m1" {
			t.Errorf("kept_lane_error_line is %+v, want the second listener's line of the drive's frame", lines)
		}
	default:
		t.Errorf("no check of drive %s", drive)
	}
}
