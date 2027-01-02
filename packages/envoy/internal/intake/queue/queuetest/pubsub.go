package queuetest

import (
	"context"
	"net"
	"strings"
	"sync/atomic"
	"testing"

	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/v2/pstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

const pubsubProject = "intake-test"
const pubsubEmulatorHost = "PUBSUB_EMULATOR_HOST="

// NewPubSub serves Google's in-process test backend on a larger gRPC listener.
func NewPubSub(t testing.TB, hook Hook) *Fixture {
	t.Helper()
	return newPubSub(t, hook, 0)
}

// NewPubSubLosingFirstPublishReply stores the first publish and returns a lost-reply error.
func NewPubSubLosingFirstPublishReply(t testing.TB, hook Hook) *Fixture {
	t.Helper()
	var lost atomic.Bool
	return newPubSub(t, hook, 0, func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (any, error) {
		reply, err := handle(ctx, req)
		if _, publishing := req.(*pubsubpb.PublishRequest); publishing && err == nil && lost.CompareAndSwap(false, true) {
			return nil, status.Error(codes.Unavailable, "publish stored but reply lost")
		}
		return reply, err
	})
}

func newPubSub(t testing.TB, hook Hook, maxStreams uint32, interceptors ...grpc.UnaryServerInterceptor) *Fixture {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fake := pstest.NewServer()
	f := &Fixture{
		queues: make(map[string][2]string),
		env:    []string{pubsubEmulatorHost + listener.Addr().String()},
		hook:   hook,
		pubsub: fake,
	}
	server := grpc.NewServer(grpc.MaxRecvMsgSize(10<<20), grpc.MaxConcurrentStreams(maxStreams),
		grpc.ChainUnaryInterceptor(append([]grpc.UnaryServerInterceptor{f.pubsubRequest}, interceptors...)...))
	pubsubpb.RegisterPublisherServer(server, &fake.GServer)
	pubsubpb.RegisterSubscriberServer(server, &fake.GServer)
	t.Cleanup(func() {
		server.Stop()
		if err := fake.Close(); err != nil {
			t.Error(err)
		}
	})
	go func() {
		if err := server.Serve(listener); err != nil && err != grpc.ErrServerStopped {
			t.Error(err)
		}
	}()
	f.create = func(t testing.TB, name string) [2]string {
		t.Helper()
		topic := "projects/" + pubsubProject + "/topics/" + name
		subscription := "projects/" + pubsubProject + "/subscriptions/" + name + "-pull"
		if _, err := fake.GServer.CreateTopic(context.Background(), &pubsubpb.Topic{Name: topic}); err != nil {
			t.Fatalf("create fixture topic: %v", err)
		}
		if _, err := fake.GServer.CreateSubscription(context.Background(), &pubsubpb.Subscription{
			Name: subscription, Topic: topic, AckDeadlineSeconds: 10,
		}); err != nil {
			t.Fatalf("create fixture subscription: %v", err)
		}
		address := "pubsub://" + pubsubProject + "/" + name
		return [2]string{address, address + "-pull"}
	}
	f.open = func(t testing.TB, address string) queue.Queue {
		t.Helper()
		resource := strings.TrimPrefix(address, "pubsub://"+pubsubProject+"/")
		q, err := queue.OpenPubSub(context.Background(), pubsubProject, resource,
			option.WithEndpoint(listener.Addr().String()), option.WithoutAuthentication(),
			option.WithGRPCDialOption(grpc.WithTransportCredentials(insecure.NewCredentials())))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := q.(interface{ Close() error }).Close(); err != nil {
				t.Error(err)
			}
		})
		return q
	}
	return f
}

// PubSubAckCount returns the emulator's completed acknowledgments for a delivery.
func (f *Fixture) PubSubAckCount(t testing.TB, deliveryID string) int {
	t.Helper()
	if f.pubsub == nil {
		t.Fatal("PubSubAckCount requires a Pub/Sub fixture")
	}
	count := 0
	for _, message := range f.pubsub.Messages() {
		if message.Attributes["id"] == deliveryID {
			count += message.Acks
		}
	}
	return count
}

// RequirePubSubSubscriptionCreationDenied checks that a client cannot create a subscription on a provisioned topic.
func (f *Fixture) RequirePubSubSubscriptionCreationDenied(t testing.TB, ctx context.Context, topic string) {
	t.Helper()
	endpoint := strings.TrimPrefix(f.env[0], pubsubEmulatorHost)
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})
	project := "projects/" + pubsubProject
	_, err = pubsubpb.NewSubscriberClient(conn).CreateSubscription(ctx, &pubsubpb.Subscription{
		Name:               project + "/subscriptions/" + topic + "-unexpected",
		Topic:              project + "/topics/" + topic,
		AckDeadlineSeconds: 10,
	})
	if status.Code(err) != codes.PermissionDenied {
		t.Fatalf("CreateSubscription returned %v, want PermissionDenied", err)
	}
}

func (f *Fixture) pubsubRequest(ctx context.Context, req any, info *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (any, error) {
	_, name, _ := strings.Cut(info.FullMethod[1:], "/")
	call := callRecord{operation: name}
	allowed := true
	switch req := req.(type) {
	case *pubsubpb.PublishRequest:
		call.resource = req.GetTopic()
	case *pubsubpb.PullRequest:
		call.resource = req.GetSubscription()
		call.maximum = req.GetMaxMessages()
	case *pubsubpb.AcknowledgeRequest:
		call.resource = req.GetSubscription()
	case *pubsubpb.ModifyAckDeadlineRequest:
		call.resource = req.GetSubscription()
		call.visibilitySeconds = req.GetAckDeadlineSeconds()
	default:
		allowed = false
		if subscription, ok := req.(*pubsubpb.Subscription); ok {
			call.resource = subscription.GetName()
		}
	}
	err := f.record(ctx, call)
	if !allowed {
		return nil, status.Error(codes.PermissionDenied, "fixture only allows message operations")
	}
	if err != nil {
		return nil, err
	}
	return handle(ctx, req)
}
