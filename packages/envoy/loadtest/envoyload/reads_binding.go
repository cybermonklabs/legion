package envoyload

// reads_binding.go is the binding reads of H10 (COUNTERS.md, "Binding moves"). In every R7-on run
// that compares receipts and moves, the harness reads each second, for each machine, the consumer
// info of its binding durable (listener-<machine id>: push_bound, created, the delivery subject
// and the answer's own timestamp on the server's clock), and every server's /connz?subs=1 with
// all its pages and /varz now, each read with its send and answer times on the harness's clock.
// A connection that subscribes a durable's delivery subject is a main listener client, which
// connectListenerBus names `envoy-listener <ENVOY_INSTANCE_ID>` before the build and privacy
// suffix internal/bus adds (connectionName); the process is told from that instance alone, never
// from the durable's delivery subject or a session-consumer connection's fixed name. The clock
// margin of the bind checks is 1 s plus the largest offset of a /varz now from the midpoint of its
// read. binding.go judges the bind records against these reads.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// bindingReadInterval is the pace of the binding reads.
const bindingReadInterval = time.Second

// listenerConnectionName is the client name connectListenerBus gives a main listener connection,
// before the instance.
const listenerConnectionName = "envoy-listener"

// connectionBuildName is the build internal/bus names after a connection's client name
// (buildversion.ConnectionBuild).
var connectionBuildName = regexp.MustCompile(`^legion@[0-9a-f]{40}$`)

// BindingDurableAnswer is a binding durable's consumer info as the harness reads it: whether the
// server holds the durable, its push-bound state, creation and delivery subject, and the answer's
// timestamp on the server's clock.
type BindingDurableAnswer struct {
	Found          bool
	PushBound      bool
	Created        time.Time
	DeliverSubject string
	Timestamp      time.Time
}

// BindingDurableRead is one read of a machine's binding durable, with its send and answer times
// on the harness's clock, or the error of a failed read, which has no answer.
type BindingDurableRead struct {
	MachineID       string     `json:"machine_id"`
	Durable         string     `json:"durable"`
	SentAt          time.Time  `json:"sent_at"`
	AnsweredAt      *time.Time `json:"answered_at"`
	Found           bool       `json:"found"`
	PushBound       bool       `json:"push_bound"`
	Created         *time.Time `json:"created"`
	DeliverSubject  string     `json:"deliver_subject"`
	AnswerTimestamp *time.Time `json:"answer_timestamp"`
	Error           *string    `json:"error"`
}

// BindingConnzRead is one read of a server's /connz?subs=1, every page of it.
type BindingConnzRead struct {
	Server     string      `json:"server"`
	SentAt     time.Time   `json:"sent_at"`
	AnsweredAt *time.Time  `json:"answered_at"`
	Pages      []ConnzRead `json:"pages"`
	Error      *string     `json:"error"`
}

// BindingVarzRead is one read of a server's /varz now.
type BindingVarzRead struct {
	Server     string     `json:"server"`
	SentAt     time.Time  `json:"sent_at"`
	AnsweredAt *time.Time `json:"answered_at"`
	Now        *time.Time `json:"now"`
	Error      *string    `json:"error"`
}

// BindingRead is one second's read: every machine's durable and every server's /connz and /varz.
type BindingRead struct {
	StartedAt time.Time            `json:"started_at"`
	Durables  []BindingDurableRead `json:"durables"`
	Connz     []BindingConnzRead   `json:"connz"`
	Varz      []BindingVarzRead    `json:"varz"`
}

// Complete is whether every part of the read was answered.
func (r BindingRead) Complete() bool {
	for _, d := range r.Durables {
		if d.Error != nil {
			return false
		}
	}
	for _, c := range r.Connz {
		if c.Error != nil {
			return false
		}
	}
	for _, v := range r.Varz {
		if v.Error != nil {
			return false
		}
	}
	return true
}

// BindingHolder is a connection one read saw subscribing a delivery subject: its server and
// connection id, its name, and the instance its name gives, "" where it is no main listener
// connection's name.
type BindingHolder struct {
	Server   string `json:"server"`
	CID      uint64 `json:"cid"`
	Name     string `json:"name"`
	Instance string `json:"instance"`
}

// Holders is every connection of r's /connz pages that subscribes deliverSubject.
func (r BindingRead) Holders(deliverSubject string) []BindingHolder {
	var out []BindingHolder
	for _, c := range r.Connz {
		for _, page := range c.Pages {
			for _, conn := range page.Connections {
				if !conn.subscribes(deliverSubject) {
					continue
				}
				instance, _ := ListenerInstanceOfConnection(conn.Name)
				out = append(out, BindingHolder{Server: page.ServerID, CID: conn.CID, Name: conn.Name, Instance: instance})
			}
		}
	}
	return out
}

// ListenerInstanceOfConnection is the instance a main listener connection's name gives:
// `envoy-listener <instance>`, then the build `legion@<commit>` where the binary names one, then
// internal/bus's privacy suffix where the client asked for it. Any other name gives none.
func ListenerInstanceOfConnection(name string) (string, bool) {
	fields := strings.Split(strings.TrimSuffix(name, bus.PrivacyRequiredSuffix), " ")
	if len(fields) < 2 || len(fields) > 3 || fields[0] != listenerConnectionName || !authInstanceID.MatchString(fields[1]) {
		return "", false
	}
	if len(fields) == 3 && !connectionBuildName.MatchString(fields[2]) {
		return "", false
	}
	return fields[1], true
}

// BindingReader reads the binding each second: Durable for each of Machines, then Connz and Varz
// for each of Servers, on the clock Now and Sleep.
type BindingReader struct {
	Machines []string
	Servers  []string
	Durable  func(ctx context.Context, machineID string) (BindingDurableAnswer, error)
	Connz    func(ctx context.Context, server string) ([]ConnzRead, error)
	Varz     func(ctx context.Context, server string) (time.Time, error)
	Now      func() time.Time
	Sleep    func(context.Context, time.Duration) error

	mu        sync.Mutex
	reads     BindingReads
	instances map[string]string
}

// RegisterInstance records the process id of the process generation instance, refusing an
// instance that is not one whitespace-free word or that another generation already has.
func (b *BindingReader) RegisterInstance(instance, processID string) error {
	if !authInstanceID.MatchString(instance) {
		return fmt.Errorf("binding reads: the instance %q is not one whitespace-free word", instance)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.instances == nil {
		b.instances = map[string]string{}
	}
	if held, ok := b.instances[instance]; ok {
		return fmt.Errorf("binding reads: the instance %q is already the process %s's", instance, held)
	}
	b.instances[instance] = processID
	return nil
}

// Instances is each registered instance with its process id.
func (b *BindingReader) Instances() map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make(map[string]string, len(b.instances))
	for k, v := range b.instances {
		out[k] = v
	}
	return out
}

// ReadOnce takes and records one read.
func (b *BindingReader) ReadOnce(ctx context.Context) BindingRead {
	read := BindingRead{StartedAt: b.Now(), Durables: []BindingDurableRead{}, Connz: []BindingConnzRead{}, Varz: []BindingVarzRead{}}
	for _, machine := range b.Machines {
		d := BindingDurableRead{MachineID: machine, Durable: bus.ListenerDurable(machine), SentAt: b.Now()}
		answer, err := b.Durable(ctx, machine)
		if err != nil {
			d.Error = new(err.Error())
		} else {
			d.AnsweredAt, d.Found = new(b.Now()), answer.Found
			if answer.Found {
				d.PushBound, d.Created, d.DeliverSubject = answer.PushBound, new(answer.Created), answer.DeliverSubject
			}
			if !answer.Timestamp.IsZero() {
				d.AnswerTimestamp = new(answer.Timestamp)
			}
		}
		read.Durables = append(read.Durables, d)
	}
	for _, server := range b.Servers {
		c := BindingConnzRead{Server: server, SentAt: b.Now()}
		pages, err := b.Connz(ctx, server)
		if err != nil {
			c.Error = new(err.Error())
		} else {
			c.AnsweredAt, c.Pages = new(b.Now()), pages
		}
		read.Connz = append(read.Connz, c)
	}
	for _, server := range b.Servers {
		v := BindingVarzRead{Server: server, SentAt: b.Now()}
		now, err := b.Varz(ctx, server)
		if err != nil {
			v.Error = new(err.Error())
		} else {
			v.AnsweredAt, v.Now = new(b.Now()), new(now)
		}
		read.Varz = append(read.Varz, v)
	}
	b.mu.Lock()
	b.reads = append(b.reads, read)
	b.mu.Unlock()
	return read
}

// Run reads each second, each read starting a second after the one before or at once where that
// read took longer, until ctx ends, and then answers nil.
func (b *BindingReader) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		started := b.ReadOnce(ctx).StartedAt
		if err := b.Sleep(ctx, started.Add(bindingReadInterval).Sub(b.Now())); err != nil && ctx.Err() == nil {
			return fmt.Errorf("binding reads: %w", err)
		}
	}
	return nil
}

// Reads is every read so far, in order.
func (b *BindingReader) Reads() BindingReads {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append(BindingReads(nil), b.reads...)
}

// BindingReads are a reader's reads.
type BindingReads []BindingRead

// Complete is whether every read was answered whole.
func (rs BindingReads) Complete() bool {
	for _, r := range rs {
		if !r.Complete() {
			return false
		}
	}
	return true
}

// BindingClock is comparison-v1's binding.clock: the largest offset the run measured between a
// server's clock and the harness's, and the margin of the bind checks, 1 s more.
type BindingClock struct {
	LargestOffsetS float64 `json:"largest_offset_s"`
	MarginS        float64 `json:"margin_s"`
}

// Clock is the largest offset of an answered /varz read's now from the midpoint of its send and
// answer, and the margin it gives.
func (rs BindingReads) Clock() BindingClock {
	var largest time.Duration
	for _, r := range rs {
		for _, v := range r.Varz {
			if v.Error != nil || v.AnsweredAt == nil || v.Now == nil {
				continue
			}
			mid := v.SentAt.Add(v.AnsweredAt.Sub(v.SentAt) / 2)
			largest = max(largest, v.Now.Sub(mid), mid.Sub(*v.Now))
		}
	}
	offset := largest.Seconds()
	return BindingClock{LargestOffsetS: offset, MarginS: 1 + offset}
}

// NATSBindingDurable reads a machine's binding durable by one $JS.API.CONSUMER.INFO request of
// the notification stream on nc, one of the harness's own connections, which connects as the
// harness's admin user (HarnessAdminUser) and belongs to no measured program.
func NATSBindingDurable(nc *nats.Conn) func(context.Context, string) (BindingDurableAnswer, error) {
	return func(ctx context.Context, machine string) (BindingDurableAnswer, error) {
		subject := apiSubjectPrefix + "CONSUMER.INFO." + bus.Stream + "." + bus.ListenerDurable(machine)
		answer, err := nc.RequestWithContext(ctx, subject, nil)
		if err != nil {
			return BindingDurableAnswer{}, fmt.Errorf("%s: %w", subject, err)
		}
		read, err := ParseBindingDurable(answer.Data)
		if err != nil {
			return BindingDurableAnswer{}, fmt.Errorf("%s: %w", subject, err)
		}
		return read, nil
	}
}

// jsConsumerNotFound is the JetStream API's error code for a consumer it does not hold.
const jsConsumerNotFound = 10014

// ParseBindingDurable reads a CONSUMER.INFO answer: a durable the server does not hold is Found
// false, any other JSON error an error.
func ParseBindingDurable(payload []byte) (BindingDurableAnswer, error) {
	var answer struct {
		Error *struct {
			Code        int    `json:"code"`
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
		Created   time.Time `json:"created"`
		PushBound bool      `json:"push_bound"`
		Timestamp time.Time `json:"ts"`
		Config    struct {
			DeliverSubject string `json:"deliver_subject"`
		} `json:"config"`
	}
	if err := json.Unmarshal(payload, &answer); err != nil {
		return BindingDurableAnswer{}, fmt.Errorf("the consumer info answer does not parse: %w", err)
	}
	if e := answer.Error; e != nil {
		if e.ErrCode == jsConsumerNotFound {
			return BindingDurableAnswer{Timestamp: answer.Timestamp}, nil
		}
		return BindingDurableAnswer{}, fmt.Errorf("the consumer info answer is the error %d (%d): %s", e.Code, e.ErrCode, e.Description)
	}
	return BindingDurableAnswer{Found: true, PushBound: answer.PushBound, Created: answer.Created, DeliverSubject: answer.Config.DeliverSubject, Timestamp: answer.Timestamp}, nil
}

// connzPageLimit is the page size of the harness's /connz reads.
const connzPageLimit = 1024

// MonitorConnz reads a server's /connz?subs=1&auth=true, every page of it, from its monitor in
// monitors, with client.
func MonitorConnz(client *http.Client, monitors map[string]string) func(context.Context, string) ([]ConnzRead, error) {
	return func(ctx context.Context, server string) ([]ConnzRead, error) {
		base, ok := monitors[server]
		if !ok {
			return nil, fmt.Errorf("no monitor of the server %s", server)
		}
		var pages []ConnzRead
		for offset := 0; ; {
			query := url.Values{"subs": {"1"}, "auth": {"true"}, "offset": {strconv.Itoa(offset)}, "limit": {strconv.Itoa(connzPageLimit)}}
			raw, err := monitorGet(ctx, client, base, "/connz?"+query.Encode())
			if err != nil {
				return nil, err
			}
			var page struct {
				ConnzRead
				Count  int `json:"num_connections"`
				Total  int `json:"total"`
				Offset int `json:"offset"`
			}
			if err := json.Unmarshal(raw, &page); err != nil {
				return nil, fmt.Errorf("%s's /connz page at %d: %w", server, offset, err)
			}
			if page.Offset != offset || page.Count != len(page.Connections) {
				return nil, fmt.Errorf("%s's /connz page at %d answered offset %d with %d of %d connections", server, offset, page.Offset, len(page.Connections), page.Count)
			}
			pages = append(pages, page.ConnzRead)
			offset += page.Count
			if page.Count == 0 || offset >= page.Total {
				return pages, nil
			}
		}
	}
}

// MonitorVarzNow reads a server's /varz now from its monitor in monitors, with client.
func MonitorVarzNow(client *http.Client, monitors map[string]string) func(context.Context, string) (time.Time, error) {
	return func(ctx context.Context, server string) (time.Time, error) {
		base, ok := monitors[server]
		if !ok {
			return time.Time{}, fmt.Errorf("no monitor of the server %s", server)
		}
		raw, err := monitorGet(ctx, client, base, "/varz")
		if err != nil {
			return time.Time{}, err
		}
		varz, err := ParseVarz(raw)
		if err != nil {
			return time.Time{}, err
		}
		return varz.Now, nil
	}
}
