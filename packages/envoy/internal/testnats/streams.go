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
	// An observing copy stands for no term, whether a stopping leader hands it the lead or its own
	// election timer fires (nats-server v2.15.4 server/raft.go:5318, :3173-3175, :6594), so no vote
	// either stopping member grants can elect it.
	node.SetObserver(true)
	for _, member := range []int{stopped[1], stopped[0]} {
		cluster.Servers[member].Stop(t)
	}
	node.SetObserver(false)
	// With both stopped, no running member can vote for the copy, so its candidacy wins nothing
	// (raft.go:6467-6477) and clears the leader it named (:6633-6641). Campaign only arms its
	// election timer (:2582-2586), so the reads firstStreamInfo sends before the copy stands go
	// unanswered. CampaignImmediately would also set maybeLeader, which changes how the group
	// counts votes once Restart brings the stopped members back (:2589-2595, :4567).
	if err := node.Campaign(); err != nil {
		t.Fatalf("member %s, the copy left running, leads Raft group %s once its leader and peer have stopped: %v", cluster.Name(kept), group, err)
	}
	answer := firstStreamInfo(t, cluster.Servers[kept].URL(), stream,
		fmt.Sprintf("a read of %s on member %s, the copy left running, to be answered", stream, cluster.Name(kept)))
	if answer.Cluster == nil || answer.Cluster.Leader != "" {
		t.Fatalf("member %s, the copy left running, which no running member can vote for, answered the read of %s: %s", cluster.Name(kept), stream, describeStream(answer))
	}
	t.Logf("stopped members %v; the copy left running, member %d, names no leader", stopped, kept)
	return &LeaderlessStream{cluster: cluster, Info: answer, Stopped: stopped, Kept: kept}
}

// awaitLeaderNamed waits until member kept names member leader the leader of Raft group group. A
// copy with no leader answers a read of its stream naming none only by nats-server's rule (v2.15.4
// server/jetstream_cluster.go:1578-1592): one that has had a leader (raft.go:4829-4830), once its
// server's JetStream has run startupThreshold, 10 s (:1580-1586); one that never had a leader, only
// once its group is older than lostQuorumInterval, 10 s (:1589-1591, raft.go:333). So the hold
// stops the leader only once the copy it leaves running has heard it.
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

// moveMetaLead moves the lead of the JetStream meta group to a member that stays, when one of the
// members the hold stops leads it: the copy left running is read as leaderless only once the meta
// group has a leader again, so a stopped meta leader would make the hold wait for the meta group's
// next election. The meta leader is asked to step down for that member
// ($JS.API.META.LEADER.STEPDOWN with a preferred placement, nats-server v2.15.4
// server/jetstream_api.go:3542-3596), which only the system account may ask, so the request goes
// as the cluster's system user; the hold then waits until the copy left running names that member
// its meta leader.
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
	conn, err := natsgo.Connect(c.Servers[leader].URL(), natsgo.UserInfo(c.system.name, c.system.password), natsgo.NoReconnect(), endDial(boundOf(t)))
	if err != nil {
		t.Fatalf("connect to member %s, the meta leader, as the system account's user %s: %v", c.Name(leader), c.system.name, err)
	}
	defer conn.Close()
	// The request is built here rather than from natsserver.Placement, whose Preferred field
	// nats-server 2.10.29 lacks, and testnats also builds against that version (forced-order.sh).
	type placement struct {
		Preferred string `json:"preferred"`
	}
	request, err := json.Marshal(struct {
		Placement placement `json:"placement"`
	}{placement{Preferred: c.Name(to)}})
	if err != nil {
		t.Fatalf("encode the meta leader's stepdown request: %v", err)
	}
	msg, err := conn.RequestWithContext(Context(t), natsserver.JSApiLeaderStepDown, request)
	if err != nil {
		t.Fatalf("ask member %s, the meta leader, to step down for member %s: %v", c.Name(leader), c.Name(to), err)
	}
	var answer natsserver.JSApiLeaderStepDownResponse
	if err := json.Unmarshal(msg.Data, &answer); err != nil || answer.Error != nil || !answer.Success {
		t.Fatalf("member %s, the meta leader, did not step down for member %s: %s (%v)", c.Name(leader), c.Name(to), msg.Data, err)
	}
	heard, err := raftNode(c.Servers[kept].natsServer(), metaGroupName)
	if err != nil {
		t.Fatalf("read member %s's JetStream meta group: %v", c.Name(kept), err)
	}
	target, err := raftNode(c.Servers[to].natsServer(), metaGroupName)
	if err != nil {
		t.Fatalf("read member %s's JetStream meta group: %v", c.Name(to), err)
	}
	what := fmt.Sprintf("member %s, the copy left running, to name member %s its JetStream meta leader", c.Name(kept), c.Name(to))
	until(t, boundOf(t), what, func() (string, bool) {
		named := heard.GroupLeader()
		return fmt.Sprintf("member %s names meta leader %q, and member %s is %q", c.Name(kept), named, c.Name(to), target.ID()), named == target.ID()
	})
}

// firstStreamInfo is the first stream info that a read of stream on the server at url draws. It
// sends the read again at each poll without dropping the reads already sent, all answered on one
// inbox: a copy whose stream has no leader stays silent until it finds the group leaderless, then
// answers at once (nats-server v2.15.4 server/jetstream_api.go:2105-2138), so a read is never cut
// off before its answer comes. An error answer is read past. On return the inbox is unsubscribed
// and the connection closed, which drops the answers to the other reads. It dials without
// AwaitJetStream, whose account-info read waits a fixed time for the meta leader's answer and spends
// it whole when a meta handover drops the read; the stream info it waits for shows JetStream
// answering.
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
	return awaitInfo(t, fmt.Sprintf("stream %s to settle", stream),
		func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
		func(info *natsgo.StreamInfo) bool { return settled(info.Cluster, info.Config.Replicas) },
		describeStream)
}

func AwaitStreamCopies(t testing.TB, js natsgo.JetStreamContext, stream string, n int) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("stream %s to hold %d settled copies", stream, n),
		func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
		func(info *natsgo.StreamInfo) bool { return info.Config.Replicas == n && settled(info.Cluster, n) },
		describeStream)
}

func AwaitStreamCopiesWithin(t testing.TB, js natsgo.JetStreamContext, stream string, n int, _ time.Duration) *natsgo.StreamInfo {
	t.Helper()
	return AwaitStreamCopies(t, js, stream, n)
}

func AwaitConsumerCopies(t testing.TB, js natsgo.JetStreamContext, stream, consumer string, n int) *natsgo.ConsumerInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("consumer %s of %s to hold %d settled copies", consumer, stream, n),
		func() (*natsgo.ConsumerInfo, error) {
			return js.ConsumerInfo(stream, consumer, natsgo.MaxWait(readWait))
		},
		func(info *natsgo.ConsumerInfo) bool { return settled(info.Cluster, n) },
		describeConsumer)
}

func AwaitStreamLeader(t testing.TB, js natsgo.JetStreamContext, stream, not string) *natsgo.StreamInfo {
	t.Helper()
	return awaitInfo(t, fmt.Sprintf("stream %s to have a leader other than %q that takes writes", stream, not),
		func() (*natsgo.StreamInfo, error) { return js.StreamInfo(stream, natsgo.MaxWait(readWait)) },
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

func awaitInfo[T any](t testing.TB, what string, read func() (*T, error), done func(*T) bool, describe func(*T) string) *T {
	t.Helper()
	return until(t, boundOf(t), what, func() (infoRead[T], bool) {
		info, err := read()
		return infoRead[T]{info: info, err: err, describe: describe}, err == nil && done(info)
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
