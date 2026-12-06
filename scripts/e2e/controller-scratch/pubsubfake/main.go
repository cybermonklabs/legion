// Command pubsubfake is the scratch Pub/Sub that controller-scratch.sh runs between the daemon's
// alert route and the scratch alert sink, so the daemon's alert reaches the sink through Pub/Sub's
// own wire and no Google project. It is three parts in one process:
//
//   - Google's in-process Pub/Sub fake (cloud.google.com/go/pubsub/v2/pstest), which holds the
//     scratch topic and one subscription of it;
//   - an HTTPS proxy the daemon is told as HTTPS_PROXY. The daemon's alert route is the REST client
//     google.golang.org/api/pubsub/v1, which reads no PUBSUB_EMULATOR_HOST and always calls
//     https://pubsub.googleapis.com. The proxy answers CONNECT for pubsub.googleapis.com and
//     oauth2.googleapis.com alone, ends TLS there with a certificate of a CA it makes for the run
//     (the daemon trusts it through SSL_CERT_FILE), and serves the one REST call the route makes,
//     projects.topics.publish, by publishing to pstest over gRPC. Any other host is refused, so
//     nothing of the run reaches Google;
//   - a push relay that pulls the subscription and posts each message to the sink as a push
//     subscription with no wrapper and write_metadata posts it (the production sink's push,
//     envoy-cluster's pushSubscription): the message's data as the body, its id and publish time
//     as X-Goog-Pubsub-Message-Id and X-Goog-Pubsub-Publish-Time, and each attribute as a header
//     of its name. A 2xx acks the message; anything else nacks it, and it is pulled and pushed
//     again, as Pub/Sub delivers a push again.
//
// It writes into -dir: ca.pem, the CA; certs.pem, the system roots and the CA, for SSL_CERT_FILE;
// credentials.json, a service account of the run's own whose key the run made, for
// GOOGLE_APPLICATION_CREDENTIALS, so the client signs its own token and reads no credential of the
// pod; events.jsonl, one line per proxied request, publish and push (never a header's value); and,
// last, ready.json, with the proxy's address and the topic's full name, which the script waits for.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	pb "cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"cloud.google.com/go/pubsub/v2/pstest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
)

// The hosts the proxy serves. Every other CONNECT is refused.
var served = map[string]bool{"pubsub.googleapis.com:443": true, "oauth2.googleapis.com:443": true}

type fake struct {
	dir          string
	topic        string
	subscription string
	sink         string
	publisher    pb.PublisherClient
	subscriber   pb.SubscriberClient
	ca           *x509.Certificate
	caKey        *ecdsa.PrivateKey

	mu     sync.Mutex
	leaves map[string]*tls.Certificate
	events *os.File
}

func main() {
	dir := flag.String("dir", "", "the directory the fake writes its files into")
	project := flag.String("project", "legion-scratch-alerts", "the Google project of the scratch topic")
	topic := flag.String("topic", "scratch-alerts", "the scratch topic's short name")
	sink := flag.String("sink", "", "the URL the push relay posts each message to")
	flag.Parse()
	if *dir == "" || *sink == "" {
		log.Fatal("pubsubfake: -dir and -sink are required")
	}
	if err := os.MkdirAll(*dir, 0o700); err != nil {
		log.Fatal(err)
	}
	events, err := os.OpenFile(filepath.Join(*dir, "events.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		log.Fatal(err)
	}
	f := &fake{dir: *dir, topic: "projects/" + *project + "/topics/" + *topic,
		subscription: "projects/" + *project + "/subscriptions/" + *topic + "-push", sink: *sink,
		leaves: map[string]*tls.Certificate{}, events: events}

	srv := pstest.NewServer()
	defer srv.Close()
	conn, err := grpc.NewClient(srv.Addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		log.Fatal(err)
	}
	defer conn.Close()
	f.publisher, f.subscriber = pb.NewPublisherClient(conn), pb.NewSubscriberClient(conn)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	if _, err := f.publisher.CreateTopic(ctx, &pb.Topic{Name: f.topic}); err != nil {
		log.Fatalf("create %s: %v", f.topic, err)
	}
	if _, err := f.subscriber.CreateSubscription(ctx, &pb.Subscription{Name: f.subscription, Topic: f.topic,
		AckDeadlineSeconds: 60}); err != nil {
		log.Fatalf("create %s: %v", f.subscription, err)
	}
	if err := f.writeTrust(*project); err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	proxy := &http.Server{Handler: http.HandlerFunc(f.proxy), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = proxy.Serve(listener) }()
	go f.relay(ctx)
	ready, _ := json.Marshal(map[string]string{"proxy": "http://" + listener.Addr().String(), "topic": f.topic,
		"subscription": f.subscription, "pstest": srv.Addr, "sink": f.sink})
	if err := os.WriteFile(filepath.Join(*dir, "ready.json"), ready, 0o600); err != nil {
		log.Fatal(err)
	}
	f.event(map[string]any{"event": "ready", "proxy": listener.Addr().String(), "topic": f.topic, "subscription": f.subscription})
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = proxy.Shutdown(shutdown)
}

// event writes one line of events.jsonl.
func (f *fake) event(fields map[string]any) {
	fields["at"] = time.Now().UTC().Format(time.RFC3339Nano)
	line, _ := json.Marshal(fields)
	f.mu.Lock()
	defer f.mu.Unlock()
	_, _ = f.events.Write(append(line, '\n'))
}

// writeTrust makes the run's CA, the bundle the daemon trusts it through, and the service account
// the daemon's client signs its own requests as.
func (f *fake) writeTrust(project string) error {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "controller-scratch pubsubfake CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour), IsCA: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return err
	}
	if f.ca, err = x509.ParseCertificate(der); err != nil {
		return err
	}
	f.caKey = key
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(filepath.Join(f.dir, "ca.pem"), caPEM, 0o600); err != nil {
		return err
	}
	roots, err := os.ReadFile("/etc/ssl/certs/ca-certificates.crt")
	if err != nil {
		return fmt.Errorf("read the system roots for the bundle: %w", err)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "certs.pem"), append(append(roots, '\n'), caPEM...), 0o600); err != nil {
		return err
	}
	account, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(account)
	if err != nil {
		return err
	}
	credentials, _ := json.MarshalIndent(map[string]string{
		"type": "service_account", "project_id": project, "private_key_id": "controller-scratch",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})),
		"client_email": "controller-scratch@" + project + ".iam.gserviceaccount.com", "client_id": "1",
		"token_uri": "https://oauth2.googleapis.com/token",
	}, "", "  ")
	return os.WriteFile(filepath.Join(f.dir, "credentials.json"), credentials, 0o600)
}

// leaf is a certificate for host signed by the run's CA.
func (f *fake) leaf(host string) (*tls.Certificate, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cert, ok := f.leaves[host]; ok {
		return cert, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	template := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, f.ca, &key.PublicKey, f.caKey)
	if err != nil {
		return nil, err
	}
	cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	f.leaves[host] = cert
	return cert, nil
}

// proxy answers CONNECT for the served hosts with a TLS server of its own, and refuses every other
// request.
func (f *fake) proxy(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodConnect || !served[r.Host] {
		f.event(map[string]any{"event": "refused", "method": r.Method, "host": r.Host})
		http.Error(w, "pubsubfake serves CONNECT to pubsub.googleapis.com and oauth2.googleapis.com alone", http.StatusForbidden)
		return
	}
	host := strings.TrimSuffix(r.Host, ":443")
	cert, err := f.leaf(host)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "no hijack", http.StatusInternalServerError)
		return
	}
	raw, _, err := hijacker.Hijack()
	if err != nil {
		return
	}
	if _, err := raw.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		raw.Close()
		return
	}
	conn := tls.Server(raw, &tls.Config{Certificates: []tls.Certificate{*cert}, NextProtos: []string{"http/1.1"}})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.serve(host, w, r) }),
		ReadHeaderTimeout: 10 * time.Second}
	_ = server.Serve(&oneConn{conn: conn, done: make(chan struct{})})
}

// oneConn is a listener that hands out one connection and then waits until that connection closes.
type oneConn struct {
	conn net.Conn
	once sync.Once
	done chan struct{}
	took bool
}

func (l *oneConn) Accept() (net.Conn, error) {
	if !l.took {
		l.took = true
		return &closeNotify{Conn: l.conn, closed: func() { l.once.Do(func() { close(l.done) }) }}, nil
	}
	<-l.done
	return nil, errors.New("pubsubfake: the tunnel closed")
}
func (l *oneConn) Close() error   { return nil }
func (l *oneConn) Addr() net.Addr { return l.conn.LocalAddr() }

type closeNotify struct {
	net.Conn
	closed func()
}

func (c *closeNotify) Close() error { c.closed(); return c.Conn.Close() }

// scratchStandIn is the access token the fake gives every client's token request: a fixed stand-in
// the fake never checks, which reaches no Google service.
const scratchStandIn = "controller-scratch-stand-in"

// tokenAnswer is the OAuth token answer the fake gives.
type tokenAnswer struct {
	AccessToken string `json:"access_token"`
	TokenType   string `json:"token_type"`
	ExpiresIn   int    `json:"expires_in"`
}

// serve is one request inside a tunnel: the token endpoint's answer, or the topic's publish.
func (f *fake) serve(host string, w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 10<<20))
	fields := map[string]any{"event": "request", "host": host, "method": r.Method, "path": r.URL.Path,
		"authorization": r.Header.Get("Authorization") != ""}
	if host == "oauth2.googleapis.com" {
		fields["status"] = http.StatusOK
		f.event(fields)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tokenAnswer{AccessToken: scratchStandIn, TokenType: "Bearer", ExpiresIn: 3600})
		return
	}
	prefix, suffix := "/v1/"+f.topic, ":publish"
	if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/v1/projects/") || !strings.HasSuffix(r.URL.Path, suffix) {
		fields["status"] = http.StatusNotFound
		f.event(fields)
		http.Error(w, `{"error":{"code":404,"message":"pubsubfake serves projects.topics.publish alone","status":"NOT_FOUND"}}`, http.StatusNotFound)
		return
	}
	var request struct {
		Messages []struct {
			Data       string            `json:"data"`
			Attributes map[string]string `json:"attributes"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		fields["status"] = http.StatusBadRequest
		f.event(fields)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	messages := make([]*pb.PubsubMessage, 0, len(request.Messages))
	for _, m := range request.Messages {
		data, err := base64.StdEncoding.DecodeString(m.Data)
		if err != nil {
			fields["status"] = http.StatusBadRequest
			f.event(fields)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		messages = append(messages, &pb.PubsubMessage{Data: data, Attributes: m.Attributes})
	}
	topic := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/"), suffix)
	published, err := f.publisher.Publish(r.Context(), &pb.PublishRequest{Topic: topic, Messages: messages})
	if err != nil {
		code := http.StatusInternalServerError
		if status.Code(err) == codes.NotFound {
			code = http.StatusNotFound
		}
		fields["status"], fields["topic"], fields["error"] = code, topic, err.Error()
		f.event(fields)
		http.Error(w, fmt.Sprintf(`{"error":{"code":%d,"message":%q}}`, code, err.Error()), code)
		return
	}
	data := make([]string, 0, len(messages))
	for _, m := range messages {
		data = append(data, string(m.Data))
	}
	fields["status"], fields["topic"], fields["message_ids"], fields["data"] = http.StatusOK, topic, published.MessageIds, data
	fields["served_topic"] = strings.HasPrefix(r.URL.Path, prefix)
	f.event(fields)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"messageIds": published.MessageIds})
}

// relay pulls the subscription and pushes each message to the sink until ctx ends.
func (f *fake) relay(ctx context.Context) {
	client := &http.Client{Timeout: 2 * time.Minute}
	for ctx.Err() == nil {
		pulled, err := f.subscriber.Pull(ctx, &pb.PullRequest{Subscription: f.subscription, MaxMessages: 10})
		if err != nil {
			if ctx.Err() == nil {
				f.event(map[string]any{"event": "pull-failed", "error": err.Error()})
				time.Sleep(time.Second)
			}
			continue
		}
		if len(pulled.ReceivedMessages) == 0 {
			time.Sleep(500 * time.Millisecond)
			continue
		}
		for _, received := range pulled.ReceivedMessages {
			f.push(ctx, client, received)
		}
	}
}

// push posts one message to the sink and acks it on a 2xx, or nacks it so it is pulled again.
func (f *fake) push(ctx context.Context, client *http.Client, received *pb.ReceivedMessage) {
	m := received.Message
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, f.sink, bytes.NewReader(m.Data))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Goog-Pubsub-Message-Id", m.MessageId)
	request.Header.Set("X-Goog-Pubsub-Publish-Time", m.PublishTime.AsTime().UTC().Format(time.RFC3339Nano))
	request.Header.Set("X-Goog-Pubsub-Subscription-Name", f.subscription)
	for name, value := range m.Attributes {
		request.Header.Set(name, value)
	}
	fields := map[string]any{"event": "push", "message_id": m.MessageId, "attempt": received.DeliveryAttempt}
	response, err := client.Do(request)
	if err == nil {
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		fields["status"] = response.StatusCode
	} else {
		fields["error"] = err.Error()
	}
	f.event(fields)
	if err == nil && response.StatusCode >= 200 && response.StatusCode < 300 {
		_, _ = f.subscriber.Acknowledge(ctx, &pb.AcknowledgeRequest{Subscription: f.subscription, AckIds: []string{received.AckId}})
		return
	}
	_, _ = f.subscriber.ModifyAckDeadline(ctx, &pb.ModifyAckDeadlineRequest{Subscription: f.subscription,
		AckIds: []string{received.AckId}, AckDeadlineSeconds: 0})
	time.Sleep(5 * time.Second)
}
