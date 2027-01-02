package testnats

import (
	"encoding/json"
	"math"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// PastServerClocks is more than the clocks of two NATS servers are taken to differ by.
const PastServerClocks = 10 * time.Second

// ChangeAnswersOn returns a URL of the server at target through which each request on subject gets the
// server's own answer after change.
func ChangeAnswersOn(t testing.TB, target, subject string, change func(request []byte, answer map[string]any) error) (url string) {
	t.Helper()
	return changeAnswersOn(t, target, subject, change).URL()
}

func changeAnswersOn(t testing.TB, target, subject string, change func(request []byte, answer map[string]any) error) *UnansweredRelay {
	t.Helper()
	conn, ctx := Connect(t, target), Context(t)
	t.Cleanup(conn.Close)
	asked := natsgo.NewInbox()
	if _, err := conn.Subscribe(asked, func(request *natsgo.Msg) {
		reply, err := conn.RequestWithContext(ctx, subject, request.Data)
		if err != nil {
			return
		}
		var answer map[string]any
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			t.Errorf("read the server's answer on %s: %v", subject, err)
			return
		}
		if err := change(request.Data, answer); err != nil {
			t.Errorf("change the server's answer on %s: %v", subject, err)
			return
		}
		data, err := json.Marshal(answer)
		if err != nil {
			t.Errorf("encode the answer on %s: %v", subject, err)
			return
		}
		_ = request.Respond(data)
	}); err != nil {
		t.Fatalf("subscribe the stand-in for %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the stand-in for %s: %v", subject, err)
	}
	relay := StartUnansweredRelayOn(t, target, subject)
	relay.Misdirect(0, math.MaxInt, asked)
	return relay
}

// ThreeCopies answers about a stream of a one-copy server as a stream of three copies would, whose
// leader can hold an old state of it.
type ThreeCopies struct {
	url   string
	front *UnansweredRelay

	mu         sync.Mutex
	replicas   int
	last       uint64
	answeredIn time.Duration
	step       time.Duration
	laterFrom  uint64
	laterAt    time.Time
	reading    func()
}

// StartThreeCopies stands in for stream at target. A client reaches it through URL.
func StartThreeCopies(t testing.TB, target, stream string) *ThreeCopies {
	t.Helper()
	c := &ThreeCopies{replicas: 3, laterFrom: math.MaxUint64}
	c.url = ChangeAnswersOn(t, target, "$JS.API.STREAM.INFO."+stream, c.state)
	c.front = changeAnswersOn(t, c.url, "$JS.API.STREAM.MSG.GET."+stream, c.message)
	c.url = c.front.URL()
	return c
}

// URL is where a client meets the stream of three copies.
func (c *ThreeCopies) URL() string { return c.url }

// CountOneCopy answers from now on about a stream of one copy, whose end is the only one there is.
func (c *ThreeCopies) CountOneCopy() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.replicas = 1
}

// NameEnd names last as the stream's last sequence, in answers dated answeredIn from now.
func (c *ThreeCopies) NameEnd(last uint64, answeredIn time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last, c.answeredIn, c.step = last, answeredIn, 0
}

// NameEndLaterEachTime names last as NameEnd does, each answer dated step later than the one before it.
func (c *ThreeCopies) NameEndLaterEachTime(last uint64, step time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.last, c.answeredIn, c.step = last, 0, step
}

// NameTrueEnd names the server's own end, in answers later than those of a NameEnd with no delay.
func (c *ThreeCopies) NameTrueEnd() { c.NameEnd(0, PastServerClocks) }

// StoreLaterFrom dates the messages at seq and above PastServerClocks from now.
func (c *ThreeCopies) StoreLaterFrom(seq uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.laterFrom, c.laterAt = seq, time.Now().Add(PastServerClocks)
}

// StoreLaterFromEverywhere dates the messages at seq and above as StoreLaterFrom does, in the copies the server
// delivers as well as in its answers: the stream lost them and stored new messages at their sequences.
func (c *ThreeCopies) StoreLaterFromEverywhere(seq uint64) {
	c.StoreLaterFrom(seq)
	c.mu.Lock()
	later := c.laterAt
	c.mu.Unlock()
	c.front.ShiftDeliveredTimes(func(delivered uint64, stored time.Time) time.Time {
		if delivered < seq {
			return stored
		}
		return later
	})
}

// BeforeEachMessageRead runs hook before each answer about one message.
func (c *ThreeCopies) BeforeEachMessageRead(hook func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reading = hook
}

func (c *ThreeCopies) state(_ []byte, answer map[string]any) error {
	config, named := answer["config"].(map[string]any)
	state, held := answer["state"].(map[string]any)
	cluster, led := answer["cluster"].(map[string]any)
	if !named || !held || !led {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	config["num_replicas"] = c.replicas
	cluster["leader_since"] = answer["ts"]
	if c.last != 0 {
		state["last_seq"] = c.last
	}
	text, _ := answer["ts"].(string)
	at, err := time.Parse(time.RFC3339Nano, text)
	answer["ts"] = at.Add(c.answeredIn).Format(time.RFC3339Nano)
	c.answeredIn += c.step
	return err
}

func (c *ThreeCopies) message(request []byte, answer map[string]any) error {
	message, held := answer["message"].(map[string]any)
	var asked struct {
		Seq uint64 `json:"seq"`
	}
	if !held || json.Unmarshal(request, &asked) != nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reading != nil {
		c.reading()
	}
	if stored, _ := message["seq"].(float64); asked.Seq != 0 && uint64(stored) >= c.laterFrom {
		message["time"] = c.laterAt.Format(time.RFC3339Nano)
	}
	return nil
}
