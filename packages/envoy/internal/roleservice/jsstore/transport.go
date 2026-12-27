// Package jsstore binds rolelease storage to one non-reconnecting physical NATS connection.
package jsstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type connection struct {
	attempt  context.Context
	conn     *nats.Conn
	requests func(context.Context, *nats.Msg) (*nats.Msg, error)
}

func capture(attempt context.Context, conn *nats.Conn) (*connection, error) {
	if attempt == nil || conn == nil {
		return nil, errors.New("jsstore: an attempt context and physical connection are required")
	}
	if conn.Opts.AllowReconnect || conn.Opts.ReconnectBufSize >= 0 {
		return nil, errors.New("jsstore: the physical connection requires NoReconnect and ReconnectBufSize(-1)")
	}
	return &connection{attempt: attempt, conn: conn, requests: func(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
		return bus.RequestConfirmedMsgOnConn(ctx, conn, msg)
	}}, nil
}

func (c *connection) begin(ctx context.Context) (context.Context, func(), error) {
	if err := c.attempt.Err(); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if !c.conn.IsConnected() {
		return nil, nil, nats.ErrConnectionClosed
	}
	bound, cancel := context.WithCancel(ctx)
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		cancel()
		bound, cancel = context.WithTimeout(ctx, bus.RequestTimeout)
	}
	stop := context.AfterFunc(c.attempt, cancel)
	if err := c.attempt.Err(); err != nil {
		stop()
		cancel()
		return nil, nil, err
	}
	return bound, func() { stop(); cancel() }, nil
}

func (c *connection) request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	if err := c.attempt.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !c.conn.IsConnected() {
		return nil, nats.ErrConnectionClosed
	}
	answer, err := c.requests(ctx, msg)
	if err != nil {
		return nil, err
	}
	if answer == nil {
		return nil, errors.New("jsstore: the request returned no answer")
	}
	if answer.Header.Get("Status") == "503" {
		return nil, nats.ErrNoResponders
	}
	return answer, nil
}

const readTryFloor = 300 * time.Millisecond

func oneTry(ctx context.Context) (context.Context, context.CancelFunc) {
	limit := rolelease.ReadTryLimit
	if deadline, bounded := ctx.Deadline(); bounded {
		half := time.Until(deadline) / 2
		if half < readTryFloor {
			return context.WithCancel(ctx)
		}
		limit = min(limit, half)
	}
	return context.WithTimeout(ctx, limit)
}

var errSilent = errors.New("jsstore: no answer within one try")

func silence(ctx, try context.Context, err error) error {
	if err != nil && try.Err() != nil && ctx.Err() == nil {
		return fmt.Errorf("%w: %w", errSilent, err)
	}
	return err
}

func (c *connection) try(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	try, cancel := oneTry(ctx)
	defer cancel()
	answer, err := c.request(try, msg)
	return answer, silence(ctx, try, err)
}

func (c *connection) read(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	for {
		answer, err := c.try(ctx, msg)
		if !errors.Is(err, errSilent) {
			return answer, err
		}
	}
}

func (c *connection) next(ctx context.Context, replies *nats.Subscription) (*nats.Msg, error) {
	try, cancel := oneTry(ctx)
	defer cancel()
	msg, err := replies.NextMsgWithContext(try)
	return msg, silence(ctx, try, err)
}

func (c *connection) send(ctx context.Context, msg *nats.Msg) error {
	if err := c.attempt.Err(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !c.conn.IsConnected() {
		return nats.ErrConnectionClosed
	}
	if err := c.conn.PublishMsg(msg); err != nil {
		return err
	}
	if err := c.conn.FlushWithContext(ctx); err != nil {
		return err
	}
	if !c.conn.IsConnected() {
		return nats.ErrConnectionClosed
	}
	return nil
}

type streamPage struct {
	Created time.Time           `json:"created"`
	Error   *jetstream.APIError `json:"error"`
	Total   int                 `json:"total"`
	Offset  int                 `json:"offset"`
	Limit   int                 `json:"limit"`
	Config  struct {
		Name       string            `json:"name"`
		Metadata   map[string]string `json:"metadata"`
		MaxBytes   *int64            `json:"max_bytes"`
		MaxMsgSize *int64            `json:"max_msg_size"`
	} `json:"config"`
	State struct {
		FirstSeq uint64            `json:"first_seq"`
		LastSeq  uint64            `json:"last_seq"`
		Messages *uint64           `json:"messages"`
		Subjects map[string]uint64 `json:"subjects"`
		Bytes    *uint64           `json:"bytes"`
	} `json:"state"`
	Cluster *jetstream.ClusterInfo `json:"cluster"`
}

func (c *connection) info(ctx context.Context, stream, filter string, offset int) (streamPage, error) {
	body, err := json.Marshal(struct {
		Filter string `json:"subjects_filter,omitempty"`
		Offset int    `json:"offset,omitempty"`
	}{filter, offset})
	if err != nil {
		return streamPage{}, err
	}
	msg, err := c.read(ctx, &nats.Msg{Subject: "$JS.API.STREAM.INFO." + stream, Data: body})
	if err != nil {
		return streamPage{}, err
	}
	var page streamPage
	if err := json.Unmarshal(msg.Data, &page); err != nil {
		return streamPage{}, fmt.Errorf("jsstore: decode stream %s info: %w", stream, err)
	}
	if err := c.checkInfo(stream, page); err != nil {
		return streamPage{}, err
	}
	return page, nil
}

func (c *connection) checkInfo(stream string, page streamPage) error {
	if page.Error != nil {
		return page.Error
	}
	if page.Config.Name != stream {
		return fmt.Errorf("jsstore: stream info names %q, not %q", page.Config.Name, stream)
	}
	return leader(page.Cluster, c.conn.ConnectedClusterName() == "")
}

func leader(cluster *jetstream.ClusterInfo, unclustered bool) error {
	if cluster == nil && unclustered {
		return nil
	}
	if cluster == nil || cluster.Leader == "" {
		return errors.New("jsstore: stream answer names no leader")
	}
	if slices.ContainsFunc(cluster.Replicas, func(peer *jetstream.PeerInfo) bool {
		return peer != nil && peer.Name == cluster.Leader
	}) {
		return errors.New("jsstore: stream answer lists its leader as another replica")
	}
	return nil
}

type guardRequests struct {
	connection *connection
	minimum    uint64
	last       uint64
}

func (g *guardRequests) ConnectedClusterName() string {
	return g.connection.conn.ConnectedClusterName()
}

func (g *guardRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	msg, err := g.connection.read(ctx, &nats.Msg{Subject: subject, Data: data})
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
		var page streamPage
		if err := json.Unmarshal(msg.Data, &page); err != nil {
			return nil, err
		}
		if page.Error == nil && page.State.LastSeq < g.minimum {
			return nil, fmt.Errorf("jsstore: absence read through %d is below fence %d", page.State.LastSeq, g.minimum)
		}
		g.last = page.State.LastSeq
	}
	return msg, nil
}

func (c *connection) readSubject(ctx context.Context, stream, subject string, minimum uint64) (bus.SubjectRead, uint64, error) {
	requests := &guardRequests{connection: c, minimum: minimum}
	read, err := bus.ReadSubject(ctx, bus.JetStreamAPI{Requests: requests}, stream, subject, "role_service")
	if errors.Is(err, bus.ErrUnreadableSubject) {
		err = fmt.Errorf("%w: %w", rolelease.ErrUnreadableSubject, err)
	}
	return read, requests.last, err
}

type storedMessage struct {
	Subject  string    `json:"subject"`
	Sequence uint64    `json:"seq"`
	Data     []byte    `json:"data"`
	Header   []byte    `json:"hdrs"`
	Time     time.Time `json:"time"`
}

type getRequest struct {
	Sequence uint64 `json:"seq,omitempty"`
	Last     string `json:"last_by_subj,omitempty"`
	Next     string `json:"next_by_subj,omitempty"`
}

func (c *connection) get(ctx context.Context, stream string, req getRequest) (storedMessage, error) {
	body, err := json.Marshal(req)
	if err != nil {
		return storedMessage{}, err
	}
	msg, err := c.read(ctx, &nats.Msg{Subject: "$JS.API.STREAM.MSG.GET." + stream, Data: body})
	if err != nil {
		return storedMessage{}, err
	}
	var answer struct {
		Error   *jetstream.APIError `json:"error"`
		Message *storedMessage      `json:"message"`
	}
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return storedMessage{}, err
	}
	if answer.Error != nil {
		if answer.Error.ErrorCode == jetstream.JSErrCodeMessageNotFound {
			return storedMessage{}, fmt.Errorf("%w: %w", rolelease.ErrNotFound, answer.Error)
		}
		return storedMessage{}, answer.Error
	}
	if answer.Message == nil || answer.Message.Sequence == 0 || answer.Message.Subject == "" || answer.Message.Time.IsZero() {
		return storedMessage{}, errors.New("jsstore: leader message answer is incomplete")
	}
	return *answer.Message, nil
}

func (c *connection) nextStored(ctx context.Context, stream, subject string, from uint64) (storedMessage, error) {
	req := getRequest{Sequence: from, Next: subject}
	msg, err := c.get(ctx, stream, req)
	if errors.Is(err, rolelease.ErrNotFound) {
		msg, err = c.get(ctx, stream, req)
	}
	return msg, err
}

type publishAck struct {
	Error     *jetstream.APIError `json:"error"`
	Stream    string              `json:"stream"`
	Sequence  uint64              `json:"seq"`
	Duplicate bool                `json:"duplicate"`
	Batch     string              `json:"batch"`
	Count     uint64              `json:"count"`
}

func decodeAck(data []byte) (publishAck, error) {
	var ack publishAck
	if err := json.Unmarshal(data, &ack); err != nil {
		return publishAck{}, fmt.Errorf("%w: decode publication answer: %w", rolelease.ErrAnswerLost, err)
	}
	if ack.Error != nil {
		return ack, writeError(ack.Error)
	}
	return ack, nil
}

func writeError(err *jetstream.APIError) error {
	switch err.ErrorCode {
	case 10071, 10164:
		return fmt.Errorf("%w: %w", rolelease.ErrConditionFailed, err)
	case 10002, 10023, 10028, 10047:
		return fmt.Errorf("%w: %w", rolelease.ErrStoreFull, err)
	case 10077:
		switch err.Description {
		case "maximum bytes exceeded", "maximum messages exceeded", "maximum messages per subject exceeded":
			return fmt.Errorf("%w: %w", rolelease.ErrStoreFull, err)
		}
		return err
	case 10158, 10201:
		return fmt.Errorf("%w: %w", rolelease.ErrAnswerLost, err)
	default:
		return err
	}
}

func literal(subject string) error {
	if err := bus.CheckFilterSubject(subject); err != nil {
		return err
	}
	if strings.ContainsAny(subject, "*>") {
		return fmt.Errorf("jsstore: %q is not a literal subject", subject)
	}
	return nil
}

func header(headers native.Headers, name string) string {
	for _, field := range headers {
		if strings.EqualFold(field.Name, name) {
			return field.Value
		}
	}
	return ""
}

func decodeHeaders(block []byte) (native.Headers, error) {
	if len(block) == 0 {
		return nil, nil
	}
	if _, err := nats.DecodeHeadersMsg(block); err != nil {
		return nil, err
	}
	lines := bytes.Split(block, []byte("\r\n"))
	var headers native.Headers
	for _, line := range lines[1:] {
		if len(line) == 0 {
			break
		}
		name, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			return nil, errors.New("jsstore: malformed stored header")
		}
		headers = append(headers, native.HeaderField{Name: string(name), Value: strings.TrimLeft(string(value), " \t")})
	}
	return headers, nil
}

func uintHeader(msg *nats.Msg, name string) (uint64, error) {
	values := msg.Header.Values(name)
	if len(values) != 1 || values[0] == "" {
		return 0, fmt.Errorf("jsstore: direct answer requires one %s", name)
	}
	value, err := strconv.ParseUint(values[0], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("jsstore: invalid %s: %w", name, err)
	}
	return value, nil
}

func pause(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
