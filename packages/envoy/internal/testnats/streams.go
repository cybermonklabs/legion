//go:build unix

package testnats

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testwait"
)

const jetStreamWait = 10 * time.Second

func (c *Cluster) JetStream(t testing.TB) natsgo.JetStreamContext {
	t.Helper()
	conn := Connect(t, c.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(jetStreamWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return js
}

func (c *Cluster) MemberJetStream(t testing.TB, i int) natsgo.JetStreamContext {
	t.Helper()
	conn := Connect(t, c.Servers[i].URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(jetStreamWait))
	if err != nil {
		t.Fatalf("open JetStream on member %s: %v", c.Name(i), err)
	}
	return js
}

var createConnectOptions = []natsgo.Option{
	natsgo.Timeout(time.Second), natsgo.RetryOnFailedConnect(true), natsgo.MaxReconnects(-1),
	natsgo.ReconnectWait(100 * time.Millisecond),
}

func (c *Cluster) CreateStream(t testing.TB, config natsgo.StreamConfig) {
	t.Helper()
	conn, err := natsgo.Connect(c.URL(), createConnectOptions...)
	if err != nil {
		t.Fatalf("connect to the cluster to create stream %s: %v", config.Name, err)
	}
	defer conn.Close()
	CreateStreamOn(t, conn, config)
}

func CreateStreamOn(t testing.TB, conn *natsgo.Conn, config natsgo.StreamConfig) {
	t.Helper()
	js, err := conn.JetStream(natsgo.MaxWait(createSendWait))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	err = sendCreate(t, conn, "create stream "+config.Name, createSendWait, []string{"$JS.API.STREAM.CREATE." + config.Name}, func() error {
		_, err := js.AddStream(&config)
		return err
	})
	if errors.Is(err, natsgo.ErrStreamNameAlreadyInUse) {
		info, readErr := js.StreamInfo(config.Name)
		if readErr != nil {
			t.Fatalf("create stream %s: the cluster holds a stream of that name with another configuration, and its read failed: %v", config.Name, readErr)
		}
		t.Fatalf("create stream %s: the cluster holds a stream of that name with another configuration: %s", config.Name, streamDifference(config, info.Config))
	}
	if err != nil {
		t.Fatalf("create stream %s: %v", config.Name, err)
	}
}

// CreateConsumerOn makes a named consumer of stream as config says, also one that no client library asks for,
// such as a direct one.
func CreateConsumerOn(t testing.TB, conn *natsgo.Conn, stream string, config natsserver.ConsumerConfig) {
	t.Helper()
	request, err := json.Marshal(natsserver.CreateConsumerRequest{Stream: stream, Config: config})
	if err != nil {
		t.Fatalf("encode the consumer %s: %v", config.Name, err)
	}
	what := "create consumer " + config.Name
	err = AwaitReply(t, what, func(wait time.Duration) error {
		reply, err := conn.Request("$JS.API.CONSUMER.CREATE."+stream+"."+config.Name, request, wait)
		if err != nil {
			return err
		}
		var answer struct {
			Error *natsgo.APIError `json:"error"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil {
			return err
		}
		if answer.Error != nil {
			return answer.Error
		}
		return nil
	})
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

const firstUpdateReadWait = 500 * time.Millisecond

const readAgainFloor = 10 * time.Second

type ReadLimit struct{ limit time.Duration }

func NewReadLimit() *ReadLimit { return &ReadLimit{limit: firstUpdateReadWait} }

func (r *ReadLimit) lost(took time.Duration) { r.limit = max(r.limit, 2*took) }

func (r *ReadLimit) answered(took time.Duration) { r.limit = max(firstUpdateReadWait, 3*took) }

func ReadWithin[T any](ctx context.Context, limit *ReadLimit, read func(context.Context) (T, error)) (T, error) {
	return readFor(ctx, limit, windowWait(ctx, limit, 0), read)
}

func readFor[T any](ctx context.Context, limit *ReadLimit, wait time.Duration, read func(context.Context) (T, error)) (T, error) {
	send, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	sent := time.Now()
	value, err := read(send)
	if readLost(err) {
		limit.lost(time.Since(sent))
	} else {
		limit.answered(time.Since(sent))
	}
	return value, err
}

func windowWait(ctx context.Context, limit *ReadLimit, floor time.Duration) time.Duration {
	wait := limit.limit
	if deadline, bounded := ctx.Deadline(); bounded {
		wait = min(wait, max(floor, time.Until(deadline)/2))
	}
	return wait
}

func ReadAgain[T any](ctx context.Context, limit *ReadLimit, read func(context.Context) (T, error)) (T, error) {
	for {
		wait := windowWait(ctx, limit, readAgainFloor)
		next := time.Now().Add(wait)
		value, err := readFor(ctx, limit, wait, read)
		if !readLost(err) || ctx.Err() != nil {
			return value, err
		}
		pace := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			pace.Stop()
			return value, err
		case <-pace.C:
		}
	}
}

const clusterNotAvailable natsgo.ErrorCode = 10008

func leaderUnknown(err error) bool {
	var legacy natsgo.JetStreamError
	if errors.As(err, &legacy) && legacy.APIError() != nil && legacy.APIError().ErrorCode == clusterNotAvailable {
		return true
	}
	var modern jetstream.JetStreamError
	return errors.As(err, &modern) && modern.APIError() != nil && modern.APIError().ErrorCode == jetstream.ErrorCode(clusterNotAvailable)
}

func readLost(err error) bool {
	return errors.Is(err, natsgo.ErrTimeout) || errors.Is(err, context.DeadlineExceeded) || leaderUnknown(err)
}

type LeaderlessStream struct {
	cluster *Cluster
	Info    *natsgo.StreamInfo
	Stopped []int
	Kept    int
}

func (h *LeaderlessStream) Restart(t testing.TB) {
	t.Helper()
	for _, member := range h.Stopped {
		h.cluster.Servers[member].Start(t)
	}
}

func HoldStreamWithoutLeader(t testing.TB, cluster *Cluster, stream string) *LeaderlessStream {
	t.Helper()
	read := AwaitStreamCopies(t, cluster.JetStream(t), stream, 3)
	members := []int{cluster.Member(read.Cluster.Leader)}
	for _, peer := range read.Cluster.Replicas {
		members = append(members, cluster.Member(peer.Name))
	}
	if slices.Contains(members, -1) || len(slices.Compact(slices.Sorted(slices.Values(members)))) != 3 {
		t.Fatalf("the read of %s names members %v, not three distinct members of the cluster", stream, members)
	}
	stopped, kept, group := members[:2], members[2], read.Cluster.RaftGroup
	cluster.awaitLeaderNamed(t, kept, members[0], group)
	cluster.moveMetaLead(t, stopped, kept)
	node, err := raftNode(cluster.Servers[kept].natsServer(), group)
	if err != nil {
		t.Fatalf("read member %s's Raft group %s: %v", cluster.Name(kept), group, err)
	}
	node.SetObserver(true)
	for _, member := range []int{stopped[1], stopped[0]} {
		cluster.Servers[member].Stop(t)
	}
	node.SetObserver(false)
	var asked time.Time
	what := fmt.Sprintf("member %s, the copy left running, to stand for Raft group %s naming no leader", cluster.Name(kept), group)
	until(t, boundOf(t), what, func() (string, bool) {
		state, named := node.State(), node.GroupLeader()
		switch {
		case state == natsserver.Candidate && named == "":
			return "it stands and names no leader", true
		case state != natsserver.Leader && time.Since(asked) < campaignAgainAfter:
			return fmt.Sprintf("its state is %s, naming leader %q", state, named), false
		}
		if err := node.Campaign(); err != nil || state == natsserver.Leader {
			t.Fatalf("member %s, the copy left running, leads Raft group %s once its leader and peer have stopped: %v", cluster.Name(kept), group, err)
		}
		asked = time.Now()
		return fmt.Sprintf("its state is %s, naming leader %q; asked to campaign", state, named), false
	})
	answer := firstStreamInfo(t, cluster.Servers[kept].URL(), stream,
		fmt.Sprintf("a read of %s on member %s, the copy left running, to be answered", stream, cluster.Name(kept)))
	if answer.Cluster == nil || answer.Cluster.Leader != "" {
		t.Fatalf("member %s, the copy left running, which no running member can vote for, answered the read of %s: %s", cluster.Name(kept), stream, describeStream(answer))
	}
	t.Logf("stopped members %v; the copy left running, member %d, names no leader", stopped, kept)
	return &LeaderlessStream{cluster: cluster, Info: answer, Stopped: stopped, Kept: kept}
}

func (c *Cluster) awaitLeaderNamed(t testing.TB, kept, leader int, group string) {
	t.Helper()
	what := fmt.Sprintf("member %s, the copy of Raft group %s to be left running, to name member %s its leader", c.Name(kept), group, c.Name(leader))
	until(t, boundOf(t), what, func() (string, bool) {
		led, heard := c.raftGroup(leader, group), c.raftGroup(kept, group)
		switch {
		case led == nil:
			return fmt.Sprintf("member %s lists no group %s", c.Name(leader), group), false
		case heard == nil:
			return fmt.Sprintf("member %s lists no group %s", c.Name(kept), group), false
		}
		return fmt.Sprintf("member %s names leader %q, and member %s is %q", c.Name(kept), heard.Leader, c.Name(leader), led.ID), heard.Leader == led.ID
	})
}

const campaignAgainAfter = time.Second

const stepDownAnswerWait = time.Second

func (c *Cluster) moveMetaLead(t testing.TB, stopped []int, kept int) {
	t.Helper()
	leader := c.MetaLeader()
	if !slices.Contains(stopped, leader) {
		return
	}
	if c.system == nil {
		t.Fatalf("member %s leads the JetStream meta group and is to stop, and the cluster has no system user to move that lead", c.Name(leader))
	}
	to := kept
	for i, server := range c.Servers {
		if i != kept && !slices.Contains(stopped, i) && server.natsServer() != nil {
			to = i
			break
		}
	}
	heard, err := raftNode(c.Servers[kept].natsServer(), metaGroupName)
	if err != nil {
		t.Fatalf("read member %s's JetStream meta group: %v", c.Name(kept), err)
	}
	what := fmt.Sprintf("member %s, the copy left running, to name a member that stays its JetStream meta leader", c.Name(kept))
	until(t, boundOf(t), what, func() (string, bool) {
		leader := c.MetaLeader()
		if leader < 0 {
			return "no running member leads the meta group", false
		}
		if slices.Contains(stopped, leader) {
			if err := c.stepDownMeta(t, leader, to); err != nil {
				return fmt.Sprintf("member %s, which is to stop, leads the meta group and did not step down for member %s: %v", c.Name(leader), c.Name(to), err), false
			}
			return fmt.Sprintf("member %s, which is to stop, leads the meta group and stepped down for member %s", c.Name(leader), c.Name(to)), false
		}
		srv := c.Servers[leader].natsServer()
		if srv == nil {
			return fmt.Sprintf("member %s, the meta leader, stopped", c.Name(leader)), false
		}
		led, err := raftNode(srv, metaGroupName)
		if err != nil {
			return fmt.Sprintf("read member %s's JetStream meta group: %v", c.Name(leader), err), false
		}
		named := heard.GroupLeader()
		return fmt.Sprintf("member %s leads the meta group as %q, and member %s names %q", c.Name(leader), led.ID(), c.Name(kept), named), named == led.ID()
	})
}

func (c *Cluster) stepDownMeta(t testing.TB, leader, to int) error {
	t.Helper()
	conn := c.system.dial(t, c.Servers[leader].URL())
	defer conn.Close()
	type placement struct {
		Preferred string `json:"preferred"`
	}
	request, err := json.Marshal(struct {
		Placement placement `json:"placement"`
	}{placement{Preferred: c.Name(to)}})
	if err != nil {
		return fmt.Errorf("encode the stepdown request: %w", err)
	}
	msg, err := conn.Request(natsserver.JSApiLeaderStepDown, request, stepDownAnswerWait)
	if err != nil {
		return err
	}
	var answer natsserver.JSApiLeaderStepDownResponse
	if err := json.Unmarshal(msg.Data, &answer); err != nil {
		return fmt.Errorf("decode the answer %q: %w", msg.Data, err)
	}
	if answer.Error != nil || !answer.Success {
		return fmt.Errorf("the answer %s", msg.Data)
	}
	return nil
}

func firstStreamInfo(t testing.TB, url, stream, what string) *natsgo.StreamInfo {
	t.Helper()
	conn := dialAs(t, url, "")
	defer conn.Close()
	answers := make(chan *natsgo.Msg, 64)
	inbox := conn.NewInbox()
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		t.Fatalf("listen for the answers to the reads of %s: %v", stream, err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	subject := "$JS.API.STREAM.INFO." + stream
	return until(t, boundOf(t), what, func() (infoRead[natsgo.StreamInfo], bool) {
		read := infoRead[natsgo.StreamInfo]{describe: describeStream}
		for {
			select {
			case msg := <-answers:
				var answer struct {
					natsgo.StreamInfo
					Error *natsgo.APIError `json:"error"`
				}
				switch err := json.Unmarshal(msg.Data, &answer); {
				case err != nil:
					read.err = fmt.Errorf("decode the answer %q: %w", msg.Data, err)
				case answer.Error != nil:
					read.err = answer.Error
				default:
					read.info, read.err = &answer.StreamInfo, nil
					return read, true
				}
			default:
				if err := conn.PublishRequest(subject, inbox, nil); err != nil {
					read.err = fmt.Errorf("send a read of %s: %w", stream, err)
				}
				return read, false
			}
		}
	}).info
}

func UpdateStream(t testing.TB, js natsgo.JetStreamContext, config natsgo.StreamConfig) *natsgo.StreamInfo {
	t.Helper()
	limit := NewReadLimit()
	ctx := testwait.Context(t)
	read := updateRead{config: config, heldBefore: heldBeforeUpdate(t, ctx, js, config, limit)}
	type answer struct {
		info *natsgo.StreamInfo
		err  error
	}
	answered := make(chan answer, 1)
	send := func() {
		sent := config
		go func() {
			info, err := js.UpdateStream(&sent)
			answered <- answer{info, err}
		}()
	}
	send()
	var sendAgainAt time.Time
	what := fmt.Sprintf("the update of stream %s to be answered, or a read of the stream to hold it", config.Name)
	if read.heldBefore {
		what = fmt.Sprintf("the update of stream %s to be answered", config.Name)
	}
	return testwait.Until(t, what, func() (updateRead, bool) {
		select {
		case got := <-answered:
			switch {
			case got.err == nil:
				read.info = got.info
				return read, true
			case leaderUnknown(got.err):
				t.Logf("the update of stream %s drew %v: no member applied it; it is sent again", config.Name, got.err)
				sendAgainAt = time.Now().Add(limit.limit)
			default:
				var refusal natsgo.JetStreamError
				if errors.As(got.err, &refusal) && refusal.APIError() != nil {
					t.Fatalf("the server refused the update of stream %s: %v", config.Name, got.err)
				}
				if read.heldBefore {
					t.Fatalf("the update of stream %s drew %v, and may still reach the server: the stream held every setting of it before the send, so no read can show whether it did, and a second send could write over a change made after the first landed", config.Name, got.err)
				}
			}
			read.unanswered = got.err
		default:
		}
		if !sendAgainAt.IsZero() && !time.Now().Before(sendAgainAt) {
			sendAgainAt = time.Time{}
			send()
		}
		if read.heldBefore {
			return read, false
		}
		info, err := readStream(ctx, js, config.Name, limit)
		switch {
		case err != nil:
			read.lost = err
		case len(settingsNotHeld(config, info.Config)) == 0:
			read.info = info
			return read, true
		default:
			read.last, read.lost = info, nil
		}
		return read, false
	}).info
}

func SealStream(ctx context.Context, js jetstream.JetStream, name string) error {
	stream, err := js.Stream(ctx, name)
	if err != nil {
		return fmt.Errorf("read stream %s before sealing it: %w", name, err)
	}
	config := stream.CachedInfo().Config
	config.Sealed = true
	if _, err := js.UpdateStream(ctx, config); err != nil {
		return fmt.Errorf("seal stream %s: %w", name, err)
	}
	return nil
}

type updateRead struct {
	config     natsgo.StreamConfig
	heldBefore bool
	unanswered error
	last       *natsgo.StreamInfo
	lost       error
	info       *natsgo.StreamInfo
}

func (r updateRead) String() string {
	sent := "no answer yet"
	if r.unanswered != nil {
		sent = fmt.Sprintf("no answer: %v", r.unanswered)
	}
	if r.heldBefore {
		return fmt.Sprintf("the update of stream %s drew %s, and the stream held every setting of it before the send, so no read can end the wait", r.config.Name, sent)
	}
	if r.last == nil {
		return fmt.Sprintf("the update of stream %s drew %s, and no read of the stream was answered; the last read drew %v", r.config.Name, sent, r.lost)
	}
	held := fmt.Sprintf("the update of stream %s drew %s, and the last read answered held it otherwise: %s",
		r.config.Name, sent, strings.Join(settingsNotHeld(r.config, r.last.Config), "; "))
	if r.lost != nil {
		held += fmt.Sprintf("; the read after it drew %v", r.lost)
	}
	return held
}

func heldBeforeUpdate(t testing.TB, ctx context.Context, js natsgo.JetStreamContext, config natsgo.StreamConfig, limit *ReadLimit) bool {
	t.Helper()
	what := fmt.Sprintf("a read of stream %s, before its update is sent, to be answered with its info or \"stream not found\"", config.Name)
	describe := func(*natsgo.StreamInfo) string { return "the read of stream " + config.Name }
	read := testwait.Until(t, what, func() (infoRead[natsgo.StreamInfo], bool) {
		info, err := readStream(ctx, js, config.Name, limit)
		return infoRead[natsgo.StreamInfo]{info: info, err: err, describe: describe}, err == nil || errors.Is(err, natsgo.ErrStreamNotFound)
	})
	return read.err == nil && len(settingsNotHeld(config, read.info.Config)) == 0
}

func readStream(ctx context.Context, js natsgo.JetStreamContext, stream string, limit *ReadLimit) (*natsgo.StreamInfo, error) {
	return readFor(ctx, limit, limit.limit, func(ctx context.Context) (*natsgo.StreamInfo, error) {
		return js.StreamInfo(stream, natsgo.Context(ctx))
	})
}

func settingsNotHeld(sent, held natsgo.StreamConfig) []string {
	sent.Metadata, held.Metadata = withoutServerMetadata(sent.Metadata), withoutServerMetadata(held.Metadata)
	sentValue, heldValue := reflect.ValueOf(sent), reflect.ValueOf(held)
	var notHeld []string
	for i := range sentValue.NumField() {
		field := sentValue.Type().Field(i)
		if !field.IsExported() {
			continue
		}
		want, got := sentValue.Field(i), heldValue.Field(i)
		if emptySetting(want) && emptySetting(got) || reflect.DeepEqual(want.Interface(), got.Interface()) {
			continue
		}
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		notHeld = append(notHeld, fmt.Sprintf("%s: sent %s, the stream holds %s", name, settingValue(want), settingValue(got)))
	}
	return notHeld
}

const serverMetadata = "_nats."

func withoutServerMetadata(metadata map[string]string) map[string]string {
	own := maps.Clone(metadata)
	maps.DeleteFunc(own, func(key, _ string) bool { return strings.HasPrefix(key, serverMetadata) })
	return own
}

func emptySetting(value reflect.Value) bool {
	switch value.Kind() {
	case reflect.Slice, reflect.Map:
		return value.Len() == 0
	default:
		return value.IsZero()
	}
}

func settingValue(value reflect.Value) string {
	if value.Kind() == reflect.Pointer && !value.IsNil() {
		return fmt.Sprintf("%+v", value.Elem().Interface())
	}
	return fmt.Sprintf("%v", value.Interface())
}

func streamDifference(asked, held natsgo.StreamConfig) string {
	askedFields, heldFields := apiFields(asStored(asked)), apiFields(held)
	if len(asked.Metadata) > 0 {
		kept := make(map[string]string, len(asked.Metadata))
		for key := range asked.Metadata {
			if value, ok := held.Metadata[key]; ok {
				kept[key] = value
			}
		}
		heldFields["metadata"], _ = json.Marshal(kept)
	}
	var differences []string
	for _, field := range slices.Sorted(maps.Keys(askedFields)) {
		if heldValue, ok := heldFields[field]; !ok || !bytes.Equal(heldValue, askedFields[field]) {
			if !ok {
				heldValue = []byte("unset")
			}
			differences = append(differences, fmt.Sprintf("%s holds %s, asked %s", field, heldValue, askedFields[field]))
		}
	}
	if len(differences) == 0 {
		whole, _ := json.Marshal(held)
		return "every field the create sets matches the stream held, which is " + string(whole)
	}
	return strings.Join(differences, "; ")
}

func asStored(config natsgo.StreamConfig) natsgo.StreamConfig {
	if config.Replicas == 0 {
		config.Replicas = 1
	}
	if config.MaxConsumers == 0 {
		config.MaxConsumers = -1
	}
	for _, limit := range []*int64{&config.MaxMsgs, &config.MaxBytes, &config.MaxMsgsPerSubject} {
		if *limit == 0 {
			*limit = -1
		}
	}
	return config
}

func apiFields(config natsgo.StreamConfig) map[string]json.RawMessage {
	encoded, _ := json.Marshal(config)
	fields := map[string]json.RawMessage{}
	_ = json.Unmarshal(encoded, &fields)
	return fields
}

func heldStream(js natsgo.JetStreamContext, stream string) string {
	info, err := js.StreamInfo(stream)
	if err != nil {
		return fmt.Sprintf("a stream %s whose read failed: %v", stream, err)
	}
	encoded, _ := json.Marshal(info.Config)
	return string(encoded)
}

func Copies(cluster *natsgo.ClusterInfo) int {
	if cluster == nil {
		return 0
	}
	return 1 + len(cluster.Replicas)
}

func leaderServes(cluster *natsgo.ClusterInfo, copies int) bool {
	return cluster != nil && cluster.Leader != "" && (copies <= 1 || cluster.LeaderSince != nil)
}

func settled(cluster *natsgo.ClusterInfo, n int) bool {
	return leaderServes(cluster, n) && len(cluster.Replicas) == n-1 &&
		!slices.ContainsFunc(cluster.Replicas, func(peer *natsgo.PeerInfo) bool { return !peer.Current || peer.Offline })
}

func AwaitSettledStream(t testing.TB, js natsgo.JetStreamContext, stream string) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfoWithin(t, fmt.Sprintf("stream %s to settle", stream),
		func(ctx context.Context) (*natsgo.StreamInfo, error) {
			return js.StreamInfo(stream, natsgo.Context(ctx))
		},
		func(info *natsgo.StreamInfo) bool { return settled(info.Cluster, info.Config.Replicas) },
		describeStream)
}

func AwaitStreamCopies(t testing.TB, js natsgo.JetStreamContext, stream string, n int) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfoWithin(t, fmt.Sprintf("stream %s to hold %d settled copies", stream, n),
		func(ctx context.Context) (*natsgo.StreamInfo, error) {
			return js.StreamInfo(stream, natsgo.Context(ctx))
		},
		func(info *natsgo.StreamInfo) bool { return info.Config.Replicas == n && settled(info.Cluster, n) },
		describeStream)
}

func AwaitStreamCopiesWithin(t testing.TB, js natsgo.JetStreamContext, stream string, n int, _ time.Duration) *natsgo.StreamInfo {
	t.Helper()
	return AwaitStreamCopies(t, js, stream, n)
}

func AwaitConsumerCopies(t testing.TB, js natsgo.JetStreamContext, stream, consumer string, n int) *natsgo.ConsumerInfo {
	t.Helper()
	return awaitInfoWithin(t, fmt.Sprintf("consumer %s of %s to hold %d settled copies", consumer, stream, n),
		func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(stream, consumer, natsgo.Context(ctx))
		},
		func(info *natsgo.ConsumerInfo) bool { return settled(info.Cluster, n) },
		describeConsumer)
}

func AwaitStreamLeader(t testing.TB, js natsgo.JetStreamContext, stream, not string) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfoWithin(t, fmt.Sprintf("stream %s to have a leader other than %q that takes writes", stream, not),
		func(ctx context.Context) (*natsgo.StreamInfo, error) {
			return js.StreamInfo(stream, natsgo.Context(ctx))
		},
		func(info *natsgo.StreamInfo) bool {
			return leaderServes(info.Cluster, info.Config.Replicas) && info.Cluster.Leader != not
		},
		describeStream)
}

func describeStream(info *natsgo.StreamInfo) string {
	if info == nil {
		return "no stream info was read"
	}
	return describeCopies(info.Config.Replicas, info.Cluster)
}

func describeConsumer(info *natsgo.ConsumerInfo) string {
	if info == nil {
		return "no consumer info was read"
	}
	return describeCopies(info.Config.Replicas, info.Cluster)
}

func describeCopies(configured int, cluster *natsgo.ClusterInfo) string {
	return fmt.Sprintf("%d copies configured, %s", configured, describeCluster(cluster))
}

func describeCluster(cluster *natsgo.ClusterInfo) string {
	if cluster == nil {
		return "the server reported no cluster for it"
	}
	peers := make([]string, 0, len(cluster.Replicas))
	for _, peer := range cluster.Replicas {
		if peer == nil {
			peers = append(peers, "a nil peer")
			continue
		}
		peers = append(peers, fmt.Sprintf("%s current=%t offline=%t active=%s lag=%d",
			peer.Name, peer.Current, peer.Offline, peer.Active, peer.Lag))
	}
	since := "none"
	if cluster.LeaderSince != nil {
		since = cluster.LeaderSince.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%d copies reported, leader %q since %s, replicas [%s]",
		Copies(cluster), cluster.Leader, since, strings.Join(peers, "; "))
}

type infoRead[T any] struct {
	info     *T
	err      error
	describe func(*T) string
}

func (r infoRead[T]) String() string { return fmt.Sprintf("%s (%v)", r.describe(r.info), r.err) }

func AwaitReply(t testing.TB, what string, send func(time.Duration) error) error {
	t.Helper()
	return until(t, boundOf(t), what+" to be answered", func() (error, bool) {
		err := send(readWait)
		return err, !readLost(err)
	})
}

const infoReadPace = 500 * time.Millisecond

func awaitInfoWithin[T any](t testing.TB, what string, read func(context.Context) (*T, error), done func(*T) bool, describe func(*T) string) *T {
	t.Helper()
	ctx, end := context.WithCancel(context.Background())
	var open sync.WaitGroup
	defer func() {
		end()
		open.Wait()
	}()
	send := func(answers chan<- infoRead[T]) {
		open.Go(func() {
			bounded, release := context.WithTimeout(ctx, readWait)
			defer release()
			info, err := read(bounded)
			select {
			case answers <- infoRead[T]{info: info, err: err, describe: describe}:
			case <-ctx.Done():
			}
		})
	}
	shows := func(answer infoRead[T]) bool { return answer.err == nil && done(answer.info) }
	extra := make(chan infoRead[T])
	var seen *T
	return until(t, boundOf(t), what, func() (infoRead[T], bool) {
		turn := make(chan infoRead[T])
		send(turn)
		pace := time.NewTicker(infoReadPace)
		defer pace.Stop()
		for {
			select {
			case answer := <-turn:
				if answer.err != nil {
					answer.info = seen
				}
				seen = answer.info
				return answer, shows(answer)
			case answer := <-extra:
				if shows(answer) {
					return answer, true
				}
				if answer.err == nil {
					seen = answer.info
				}
			case <-pace.C:
				send(extra)
			}
		}
	}).info
}

type StreamWrites struct {
	conn  *natsgo.Conn
	sub   *natsgo.Subscription
	verbs []string
}

func WatchStreamWrites(t testing.TB, uri string, also ...string) *StreamWrites {
	t.Helper()
	conn := Connect(t, uri)
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync("$JS.API.STREAM.*.*")
	if err != nil {
		t.Fatalf("watch stream writes: %v", err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("watch stream writes: %v", err)
	}
	return &StreamWrites{conn: conn, sub: sub, verbs: append([]string{"CREATE", "UPDATE", "DELETE"}, also...)}
}

func (w *StreamWrites) Take(t testing.TB) []string {
	t.Helper()
	if err := w.conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the stream-write watch: %v", err)
	}
	var subjects []string
	for {
		msg, err := w.sub.NextMsg(50 * time.Millisecond)
		if err != nil {
			return subjects
		}
		if slices.ContainsFunc(w.verbs, func(verb string) bool { return strings.HasPrefix(msg.Subject, "$JS.API.STREAM."+verb+".") }) {
			subjects = append(subjects, msg.Subject)
		}
	}
}
