//go:build natslive

package markcheck

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	fanoutready "github.com/sjawhar/envoy/internal/fanout/readiness"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// catchupContextCap is the most contexts one session holds at once in the rig's catch-up, the cap
// fan-out's options name too (FanoutOptions).
const catchupContextCap = 8

// makeCatchupStores makes catch-up's stores beyond fan-out's, after fanouttest.Stores, each in the
// store account the rig's placement names, through internal/topology's applier, since catch-up
// creates no store and starts only once each exists: ENVOY_CATCHUP_REQUESTS with its envoy-catchup
// durable, envoy_sender_budget, and the catchup-retirements durable on ENVOY_NOTIFICATIONS.
func (r *Rig) makeCatchupStores(t *testing.T) {
	t.Helper()
	for _, row := range []topology.Store{topology.CatchupRequestsFixedSettings(2), topology.SenderBudgetFixedSettings()} {
		conn := r.Ops.AccountConn(joinedPlacement.Of(row.Name()))
		if _, err := reconcile.Apply(testnats.Context(t), conn, []topology.Store{row}); err != nil {
			t.Fatalf("make catch-up's %s through the applier: %v", row.Name(), err)
		}
	}
	js, err := r.Ops.Conn(bus.Stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream of %s: %v", bus.Stream, err)
	}
	durable := topology.CatchupRetirementsFixedSettings().Config
	if _, err := js.AddConsumer(bus.Stream, &durable, natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("make catch-up's durable %s on %s: %v", durable.Durable, bus.Stream, err)
	}
}

// Catchup is one running replica of catch-up on the rig, markcheck/catchupmain as a process.
type Catchup struct {
	*cmdtest.Process
	port int
}

// catchupCopyTTLSetting is the copies' TTL catch-up's retention rules read in place of 72 hours, which
// only a catch-up built with the natslive tag reads.
const catchupCopyTTLSetting = "ENVOY_CATCHUP_TEST_COPY_TTL"

const catchupHealthFDSetting = "ENVOY_CATCHUP_TEST_HEALTH_FD"

// catchupReadBound is the rig's catch-up read bound D. A copy's retention rule holds while a
// session's reads come closer together than CopyTTL - D, so D stays well below the scaled TTL; and
// catch-up stops sending frames a fixed reserve of about 5 seconds before D ends, so D stays well
// above that reserve on a loaded runner.
const catchupReadBound = 30 * time.Second

// StartCatchup runs a replica of catch-up as a process, built from source by this go test run
// (cmdtest.BuildCommand), dialling every member of the rig with the rig's catch-up token, once
// for each of its identities (Rig.CatchupTokenFile), and waits until it serves its endpoints. Its
// start check lets it serve only once Dispatch reports the native removal step on and fan-out's
// readiness entry reads owned, so the rig gives it both: Dispatch's /healthz stand-in reporting the
// step on (catchuptest.DispatchStepOn) and the entry (putFanoutReadiness). Its /readyz answering 200
// does not show that it serves: a replica that waits at its start check answers 200 there. It is
// built with the natslive tag, under which catch-up reads catchupCopyTTLSetting: its retention rules
// take a copy to live the rig's CopyTTL, as fan-out's copies do. It first hands catch-up's two kinds
// Cipher's own grants (testnats.UseCatchupKindGrants), which the rig's callout gives each of their
// CONNECTs and without which it refuses them. args go on catchupmain's command line, such as its
// -collection-* flags (catchupmain/main.go).
func (r *Rig) StartCatchup(t *testing.T, args ...string) *Catchup {
	t.Helper()
	testnats.UseCatchupKindGrants(catchuptest.StorageGrant(), catchuptest.AnswerGrant(t))
	binary := cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-catchup-markcheck", Target: "./catchupmain", Flags: []string{"-tags", "natslive"}})
	var urls []string
	for _, s := range r.Servers {
		urls = append(urls, s.URL())
	}
	held := cmdtest.HoldPort(t)
	r.putFanoutReadiness(t)
	cmd := exec.Command(binary, args...)
	cmd.Env = []string{
		catchup.NATSURLsSetting + "=" + strings.Join(urls, ","),
		catchup.IdentitySetting + "=" + testnats.CatchupIdentity,
		catchup.NATSTokenFileSetting + "=" + r.CatchupTokenFile(t),
		catchup.ContextCapSetting + "=" + strconv.Itoa(catchupContextCap),
		catchup.HealthPortSetting + "=" + strconv.Itoa(held.Port),
		catchup.DispatchHealthURLSetting + "=" + catchuptest.DispatchStepOn(t).URL,
		catchupCopyTTLSetting + "=" + r.Settings.CopyTTL.String(),
		catchup.ReadBoundSetting + "=" + catchupReadBound.String(),
	}
	held.Pass(cmd, catchupHealthFDSetting)
	c := &Catchup{Process: cmdtest.Start(t, "catch-up", cmd), port: held.Port}
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	testwait.Until(t, "catch-up's /readyz to answer 200", func() (string, bool) {
		select {
		case <-c.Exited:
			t.Fatalf("catch-up ended before it was ready, logging:\n%s", c.Output.String())
		default:
		}
		resp, err := client.Get("http://127.0.0.1:" + strconv.Itoa(held.Port) + "/readyz")
		if err != nil {
			return err.Error(), false
		}
		_ = resp.Body.Close()
		return resp.Status, resp.StatusCode == http.StatusOK
	})
	c.WaitForOutput(t, `"msg":"catch-up serves its endpoints"`)
	return c
}

// putFanoutReadiness stores fan-out's readiness entry in envoy_fanout as the operator, naming each
// partition of the rig with an active owner, which fanoutready.Read answers owned while it is
// fresh: a stand-in for the put of partition 0's owner, which the built fan-out does not make.
func (r *Rig) putFanoutReadiness(t *testing.T) {
	t.Helper()
	body := listenerwire.Health{Service: listenerwire.FanoutReadinessService, Status: listenerwire.HealthHealthy, Partitions: int(r.partitions)}
	for p := range r.partitions {
		body.OwnerPhases = append(body.OwnerPhases, listenerwire.FanoutOwnerPhase{Slot: strconv.FormatUint(uint64(p), 10), Phase: listenerwire.FanoutReadinessActive})
	}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode fan-out's readiness entry: %v", err)
	}
	stream := "KV_" + fanoutready.Bucket
	if _, err := r.Ops.JetStream(stream).Publish(testnats.Context(t), "$KV."+fanoutready.Bucket+"."+fanoutready.Key, data); err != nil {
		t.Fatalf("store fan-out's readiness entry in %s: %v", stream, err)
	}
}

// catchupAnswerWait bounds one catch-up request: catch-up answers within its read bound D.
const catchupAnswerWait = 30 * time.Second

// CatchupRead is c's own-mailbox read after mailbox sequence after, as c's session's library asks
// catch-up for it on member 2, as the session's user of RigOptions.Sessions: a catchup request on
// c's session subject under a fresh request id, asked again under another while catch-up answers
// it refused; it answers the frames catch-up sent on c's live subject, decoded, in the order sent,
// and the answer's result.
func (r *Rig) CatchupRead(t *testing.T, c *fanouttest.HeadContext, after uint64) ([]native.Frame, listenerwire.CatchupFramesResult) {
	t.Helper()
	user, ok := r.Sessions[c.SID]
	if !ok {
		t.Fatalf("the rig holds no user of session %s: name it in RigOptions.Sessions", c.SID)
	}
	conn := r.Connect(t, 2, user)
	defer conn.Close()
	live, err := native.SessionLiveSubject(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the live subject of %s/%s: %v", c.SID, c.Ctx, err)
	}
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbCatchup), c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the catchup subject of %s/%s: %v", c.SID, c.Ctx, err)
	}
	sent := make(chan *natsgo.Msg, 4096)
	sub, err := conn.ChanSubscribe(live, sent)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", live, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription to %s: %v", live, err)
	}
	type attempt struct {
		id     string
		answer listenerwire.CatchupCatchupAnswer
		err    string
	}
	got := testwait.Until(t, "catch-up's answer to "+c.SID+"/"+c.Ctx+"'s read after "+strconv.FormatUint(after, 10), func() (attempt, bool) {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			t.Fatalf("draw a request id: %v", err)
		}
		a := attempt{id: hex.EncodeToString(b[:])}
		body, err := listenerwire.EncodeCatchup(listenerwire.CatchupCatchupRequest{RequestID: a.id, MailboxSeq: &after})
		if err != nil {
			t.Fatalf("encode the catchup request: %v", err)
		}
		reply, err := conn.Request(subject, body, catchupAnswerWait)
		if err != nil {
			a.err = err.Error()
			return a, false
		}
		if a.answer, err = listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](reply.Data); err != nil {
			a.err = err.Error()
			return a, false
		}
		return a, a.answer.RequestID == a.id && a.answer.Result != nil
	})
	result := *got.answer.Result
	var frames []native.Frame
	testwait.Until(t, "the frames of "+c.SID+"/"+c.Ctx+"'s read through its last, "+strconv.FormatUint(result.LastFrameSeq, 10), func() ([]native.Frame, bool) {
		for {
			select {
			case msg := <-sent:
				frame, err := native.DecodeFrame(msg.Header, msg.Data)
				if err != nil {
					t.Fatalf("a frame on %s does not decode: %v", live, err)
				}
				if frame.CatchupRequestID == got.id {
					frames = append(frames, frame)
				}
				continue
			default:
			}
			return frames, result.LastFrameSeq == after || len(frames) > 0 && frames[len(frames)-1].Sequence == result.LastFrameSeq
		}
	})
	return frames, result
}
