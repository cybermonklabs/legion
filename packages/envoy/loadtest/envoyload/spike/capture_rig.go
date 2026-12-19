//go:build ignore

// Command capture_rig is capture.sh's helper for the parts of a capture that need Go: the
// configuration of the capture's own three-server NATS cluster, rendered from the harness's chart
// render and authorization (envoyload.RenderServerConfig, envoyload.WriteAuthDir), and a scripted
// simulated session, which registers with a listener through /v1, takes its relay frames on its
// relay subject and answers each with the word its script names. The build constraint keeps it out
// of every package build; capture.sh builds it by its file name from packages/envoy:
//
//	go build -o "$BIN/capture-rig" ./loadtest/envoyload/spike/capture_rig.go
//
//	capture-rig cluster -spec <spec.json> -template <nats.conf.tmpl> -out <dir>
//	capture-rig session -nats <url> -listener <base url> -token-file <file> -session <id> [-instance <id>]
//	capture-rig broker -bearer-file <file> -template <introspection.json> -project <KEY>
//
// cluster writes <dir>/auth/<ACCOUNT>.conf, <dir>/nats-<n>.conf for each server of the spec and
// <dir>/users.json, each user's name, account, program, instance, machine id and inbox prefix with
// no password: the map from a connection's user to its program.
//
// session reads one command a line on standard input and writes one JSON object a line on standard
// output for each command it ran, each frame it took and each answer it sent, every object with
// its time. Its commands:
//
//	connect               connect to NATS as the session and subscribe its relay subject
//	close                 close that connection, keeping the session's resume point
//	listener <url>        register with the listener at url from now on
//	epoch <value|new>     the delivery epoch the next registration names; new mints one
//	register [resume]     POST /v1/interests/subscribe with consumer delivery, the epoch, and with
//	                      resume the resume point (the stream and the last sequence answered done)
//	answers <word>...     the words for the next frames, in order: received, progress, done, nak,
//	                      or none for a frame left unanswered
//	default <word>        the word for a frame once the answers are spent; none leaves it unanswered
//	reply <index> <word>  send word on the reply subject of the frame numbered index, from 1
//	send <count> <tag>    POST /v1/messages/send to this session, count times, each text naming tag
//	stop                  DELETE /v1/sessions/<id>, the deletion a client's clean stop sends
//	sleep <duration>      wait
//	quit                  close and end
//
// broker runs side A's broker stand-in (envoyload.BrokerStandIn) on a loopback port, with two
// live identities built from a captured introspection answer (envoyload.IdentityAs): a session's
// broker token, and a Legion daemon's own token (session legion-daemon:<KEY>, its one project KEY,
// scope legion-status), each bound to a key of its own. It writes {"event":"listening","url"} and
// then, for each line `publish <listener url> <session|daemon> <role>` on standard input, one role
// publish as that identity with a DPoP proof of its key, and the call whole; `quit` ends it. The
// tokens and keys never leave the process.
//
// A connection probe of the relay subject is answered done and is no frame. The session's resume
// point moves past each frame it answers done, as a client's does.
package main

import (
	"bufio"
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsgrant"
)

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: capture-rig cluster ... | capture-rig session ..."))
	}
	var err error
	switch os.Args[1] {
	case "cluster":
		err = cluster(os.Args[2:])
	case "broker":
		err = broker(os.Args[2:])
	case "session":
		err = session(os.Args[2:])
	default:
		err = fmt.Errorf("no subcommand %q", os.Args[1])
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "capture-rig:", err)
	os.Exit(1)
}

// clusterSpec is the cluster's spec: the servers, the one fixture password of every user, and the
// programs and sessions that get users of their own.
type clusterSpec struct {
	Password    string          `json:"password"`
	ClusterName string          `json:"cluster_name"`
	Servers     []clusterServer `json:"servers"`
	Listeners   []generation    `json:"listeners"`
	Dispatch    []generation    `json:"dispatch"`
	Sessions    []string        `json:"sessions"`
}

type clusterServer struct {
	Name    string `json:"name"`
	Client  int    `json:"client"`
	Cluster int    `json:"cluster"`
	Monitor int    `json:"monitor"`
	Prof    int    `json:"prof"`
}

// generation is one process generation's user: its instance and machine id, and the publishes its
// grant denies beyond the program's own (envoyload.DenyPublishSubjects), for a generation whose
// denials a capture needs.
type generation struct {
	Instance    string   `json:"instance"`
	Machine     string   `json:"machine"`
	DenyPublish []string `json:"deny_publish,omitempty"`
}

// The capture's own fixture users in ENVOY, as the spike's: capture-accepted makes the raw API
// requests and publishes, capture-denied is refused the publishes a denial capture needs, and
// capture-observer subscribes to everything and publishes nothing a capture reads.
var captureUsers = []envoyload.AuthUserSpec{
	{Name: "capture-accepted", Account: envoyload.AccountENVOY, Program: envoyload.ProgramHarness, InboxPrefix: "_INBOX.capture",
		Permissions: natsgrant.Permissions{Publish: []string{"$JS.API.>", "$JS.ACK.>", "notifications.capture.>", "capture.>"}, Subscribe: []string{"_INBOX.capture.>"}}},
	{Name: "capture-denied", Account: envoyload.AccountENVOY, Program: envoyload.ProgramHarness, InboxPrefix: "_INBOX.capture",
		Permissions: natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "capture.stream", "$JS.API.CONSUMER.MSG.NEXT.>"}, Subscribe: []string{"_INBOX.capture.>"}}},
	{Name: "capture-observer", Account: envoyload.AccountENVOY, Program: envoyload.ProgramHarness, InboxPrefix: "_INBOX.capture",
		Permissions: natsgrant.Permissions{Publish: []string{"capture.observer.publishes-nothing"}, Subscribe: []string{">"}}},
}

func cluster(args []string) error {
	fs := flag.NewFlagSet("cluster", flag.ContinueOnError)
	specPath := fs.String("spec", "", "the cluster's spec, JSON")
	templatePath := fs.String("template", "", "the chart's render, loadtest/envoyload/nats/nats.conf.tmpl")
	out := fs.String("out", "", "the directory the configs go into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *specPath == "" || *templatePath == "" || *out == "" {
		return errors.New("cluster: -spec, -template and -out are required")
	}
	data, err := os.ReadFile(*specPath)
	if err != nil {
		return err
	}
	var spec clusterSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("cluster: the spec: %w", err)
	}
	template, err := os.ReadFile(*templatePath)
	if err != nil {
		return err
	}
	auth := envoyload.AuthClusterSpec{Users: envoyload.NewHarnessUsers(spec.Password, false)}
	for _, u := range captureUsers {
		u.Password = spec.Password
		auth.Users = append(auth.Users, u)
	}
	for _, g := range spec.Listeners {
		u, err := envoyload.NewListenerGenerationUser(g.Instance, g.Machine, spec.Password)
		if err != nil {
			return err
		}
		auth.Users = append(auth.Users, u)
		if len(g.DenyPublish) > 0 {
			if auth, err = envoyload.DenyPublishSubjects(auth, u.Name, g.DenyPublish...); err != nil {
				return err
			}
		}
	}
	for _, g := range spec.Dispatch {
		u, err := envoyload.NewDispatchGenerationUser(g.Instance, g.Machine, spec.Password)
		if err != nil {
			return err
		}
		auth.Users = append(auth.Users, u)
	}
	for _, id := range spec.Sessions {
		u, err := envoyload.NewSessionUser(id, spec.Password)
		if err != nil {
			return err
		}
		auth.Users = append(auth.Users, u)
	}
	if err := envoyload.WriteAuthDir(filepath.Join(*out, "auth"), auth); err != nil {
		return err
	}
	for i, server := range spec.Servers {
		var routes []string
		for _, peer := range spec.Servers {
			if peer.Name != server.Name {
				routes = append(routes, "nats://127.0.0.1:"+strconv.Itoa(peer.Cluster))
			}
		}
		config, err := envoyload.RenderServerConfig(string(template), auth.ServerOptions(envoyload.ServerConfigOptions{
			ServerName: server.Name, ClusterName: spec.ClusterName,
			ClientPort: server.Client, ClusterPort: server.Cluster, MonitorPort: server.Monitor, ProfPort: server.Prof,
			StoreDir: filepath.Join(*out, "store-"+strconv.Itoa(i)), Routes: routes,
		}, "auth"))
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(*out, "nats-"+strconv.Itoa(i)+".conf"), []byte(config), 0o600); err != nil {
			return err
		}
	}
	type userRow struct {
		Name        string `json:"name"`
		Account     string `json:"account"`
		Program     string `json:"program"`
		Instance    string `json:"instance,omitempty"`
		Machine     string `json:"machine,omitempty"`
		InboxPrefix string `json:"inbox_prefix,omitempty"`
		Measured    bool   `json:"measured"`
	}
	rows := make([]userRow, 0, len(auth.Users))
	for _, u := range auth.Users {
		rows = append(rows, userRow{u.Name, u.Account, u.Program, u.InstanceID, u.MachineID, u.InboxPrefix, u.Measured})
	}
	users, err := json.MarshalIndent(rows, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(*out, "users.json"), append(users, '\n'), 0o644)
}

// sessionRig is one scripted session.
type sessionRig struct {
	id, natsURL, instance, token string
	http                         *http.Client

	outMu sync.Mutex
	out   *json.Encoder

	mu       sync.Mutex
	conn     *nats.Conn
	listener string
	epoch    string
	streamID string
	written  uint64
	answers  []string
	fallback string
	frames   []*nats.Msg
}

func session(args []string) error {
	fs := flag.NewFlagSet("session", flag.ContinueOnError)
	r := &sessionRig{http: &http.Client{Timeout: 30 * time.Second}, fallback: bus.RelayReplyDone, out: json.NewEncoder(os.Stdout)}
	tokenFile := fs.String("token-file", "", "the file holding the listener's /v1 bearer")
	fs.StringVar(&r.natsURL, "nats", "", "the NATS URL with the session user's credentials")
	fs.StringVar(&r.listener, "listener", "", "the listener's base URL")
	fs.StringVar(&r.id, "session", "", "the session id")
	fs.StringVar(&r.instance, "instance", "", "the client instance id; empty mints one")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if r.id == "" || r.natsURL == "" || r.listener == "" || *tokenFile == "" {
		return errors.New("session: -session, -nats, -listener and -token-file are required")
	}
	token, err := os.ReadFile(*tokenFile)
	if err != nil {
		return err
	}
	r.token = strings.TrimSpace(string(token))
	if r.instance == "" {
		r.instance = r.id + "-" + mint()
	}
	r.epoch = r.id + "-" + mint()
	r.emit(map[string]any{"event": "started", "session": r.id, "instance": r.instance, "epoch": r.epoch, "relay_subject": bus.DeliverSubject(r.id)})
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 0 {
			continue
		}
		started := time.Now().UTC()
		result, err := r.run(fields)
		event := map[string]any{"event": "command", "command": strings.Join(fields, " "), "started_at": started, "ended_at": time.Now().UTC()}
		if result != nil {
			event["result"] = result
		}
		if err != nil {
			event["error"] = err.Error()
		}
		r.emit(event)
		if fields[0] == "quit" {
			return nil
		}
	}
	r.close()
	return lines.Err()
}

func mint() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (r *sessionRig) emit(event map[string]any) {
	r.outMu.Lock()
	defer r.outMu.Unlock()
	if _, ok := event["at"]; !ok {
		event["at"] = time.Now().UTC()
	}
	_ = r.out.Encode(event)
}

func (r *sessionRig) run(fields []string) (any, error) {
	arg := func(i int) string {
		if i < len(fields) {
			return fields[i]
		}
		return ""
	}
	switch fields[0] {
	case "connect":
		return nil, r.connect()
	case "close":
		r.close()
		return nil, nil
	case "listener":
		r.mu.Lock()
		r.listener = arg(1)
		r.mu.Unlock()
		return nil, nil
	case "epoch":
		r.mu.Lock()
		defer r.mu.Unlock()
		r.epoch = arg(1)
		if r.epoch == "new" || r.epoch == "" {
			r.epoch = r.id + "-" + mint()
		}
		return map[string]string{"epoch": r.epoch}, nil
	case "register":
		return r.register(arg(1) == "resume")
	case "answers":
		r.mu.Lock()
		r.answers = append(r.answers, fields[1:]...)
		r.mu.Unlock()
		return nil, nil
	case "default":
		r.mu.Lock()
		r.fallback = arg(1)
		r.mu.Unlock()
		return nil, nil
	case "reply":
		index, err := strconv.Atoi(arg(1))
		if err != nil {
			return nil, err
		}
		r.mu.Lock()
		var m *nats.Msg
		if index >= 1 && index <= len(r.frames) {
			m = r.frames[index-1]
		}
		r.mu.Unlock()
		if m == nil {
			return nil, fmt.Errorf("no frame %d", index)
		}
		return nil, r.answer(index, m, arg(2))
	case "send":
		count, err := strconv.Atoi(arg(1))
		if err != nil {
			return nil, err
		}
		var answers []any
		for i := range count {
			answer, err := r.call(http.MethodPost, "/v1/messages/send", listenerwire.SendRequest{
				MessageBody:   listenerwire.MessageBody{SourceSession: r.id + "-sender", Message: fmt.Sprintf("capture %s %d of %d", arg(2), i+1, count)},
				TargetSession: r.id,
			})
			answers = append(answers, answer)
			if err != nil {
				return answers, err
			}
		}
		return answers, nil
	case "stop":
		r.mu.Lock()
		path := listenerclient.SessionsRoute + "/" + url.PathEscape(r.id) + "?" + url.Values{"client_instance_id": {r.instance}}.Encode()
		r.mu.Unlock()
		return r.call(http.MethodDelete, path, nil)
	case "sleep":
		d, err := time.ParseDuration(arg(1))
		if err != nil {
			return nil, err
		}
		time.Sleep(d)
		return nil, nil
	case "quit":
		r.close()
		return nil, nil
	}
	return nil, fmt.Errorf("no command %q", fields[0])
}

func (r *sessionRig) connect() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.conn != nil && !r.conn.IsClosed() {
		return errors.New("already connected")
	}
	conn, err := nats.Connect(r.natsURL, nats.Name("capture session "+r.id), nats.NoReconnect())
	if err != nil {
		return err
	}
	subject := bus.DeliverSubject(r.id)
	if _, err := conn.Subscribe(subject, r.frame); err != nil {
		conn.Close()
		return err
	}
	if err := conn.Flush(); err != nil {
		conn.Close()
		return err
	}
	r.conn = conn
	return nil
}

func (r *sessionRig) close() {
	r.mu.Lock()
	conn := r.conn
	r.conn = nil
	r.mu.Unlock()
	if conn != nil {
		conn.Close()
	}
}

// frame takes one message of the relay subject: a connection probe is answered done; every other
// message is a frame, recorded with its headers whole and answered with the script's next word.
func (r *sessionRig) frame(m *nats.Msg) {
	if listenerclient.IsConnectionProbe(m) {
		err := listenerclient.Reply(m, bus.RelayReplyDone)
		event := map[string]any{"event": "connection_probe", "reply": m.Reply, "headers": m.Header}
		if err != nil {
			event["error"] = err.Error()
		}
		r.emit(event)
		return
	}
	frame := listenerclient.ReadRelayFrame(m)
	r.mu.Lock()
	r.frames = append(r.frames, m)
	index := len(r.frames)
	word := r.fallback
	if len(r.answers) > 0 {
		word, r.answers = r.answers[0], r.answers[1:]
	}
	r.mu.Unlock()
	r.emit(map[string]any{"event": "frame", "index": index, "subject": m.Subject, "reply": m.Reply, "headers": m.Header,
		"stored_subject": frame.Subject, "stream_id": frame.StreamID, "stream_seq": frame.StreamSeq, "delivered": frame.Delivered,
		"stored_at": frame.StoredAt, "gap": frame.Gap, "data": string(frame.Data)})
	if word != "" && word != "none" {
		_ = r.answer(index, m, word)
	}
}

// answer sends word on m's reply subject and records it; a done moves the resume point.
func (r *sessionRig) answer(index int, m *nats.Msg, word string) error {
	err := listenerclient.Reply(m, word)
	event := map[string]any{"event": "answer", "index": index, "word": word, "reply": m.Reply}
	if err != nil {
		event["error"] = err.Error()
	} else if word == bus.RelayReplyDone {
		frame := listenerclient.ReadRelayFrame(m)
		r.mu.Lock()
		if frame.StreamID != "" && frame.StreamID != r.streamID {
			r.streamID, r.written = frame.StreamID, 0
		}
		r.written = max(r.written, frame.StreamSeq)
		r.mu.Unlock()
	}
	r.emit(event)
	return err
}

// register sends the session's registration, its own agent subject its one topic, and takes the
// answer's stream and consumer start into its resume point, as a client does.
func (r *sessionRig) register(resume bool) (any, error) {
	r.mu.Lock()
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: r.epoch}
	if resume && r.streamID != "" && r.written > 0 {
		seq := r.written
		delivery.Resume = &listenerwire.SubscribeResume{StreamID: r.streamID, Seq: &seq}
	}
	body := listenerwire.SubscribeRequest{
		SessionID: r.id, Dir: "/work/" + r.id, Title: "capture " + r.id,
		Topics: []string{contracts.LegacyAgentSubject(r.id)}, SelfSubscribed: true, Capabilities: []string{},
		Delivery: delivery, ClientInstanceID: r.instance,
	}
	r.mu.Unlock()
	answer, err := r.call(http.MethodPost, "/v1/interests/subscribe", body)
	if err != nil {
		return answer, err
	}
	var decoded listenerwire.SubscribeResponse
	if json.Unmarshal([]byte(answer.Body), &decoded) == nil && decoded.Delivery != nil {
		d := decoded.Delivery
		r.mu.Lock()
		if d.StreamID != "" && d.StreamID != r.streamID {
			r.streamID, r.written = d.StreamID, 0
		}
		if d.ConsumerStart > 0 && d.ConsumerStart-1 > r.written {
			r.written = d.ConsumerStart - 1
		}
		r.mu.Unlock()
	}
	return answer, nil
}

// httpAnswer is one call of the listener: what was sent and what came back, whole.
type httpAnswer struct {
	Method    string          `json:"method"`
	URL       string          `json:"url"`
	Request   json.RawMessage `json:"request,omitempty"`
	Status    int             `json:"status"`
	Body      string          `json:"body"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   time.Time       `json:"ended_at"`
}

// call sends one request to the listener with the bearer and answers it whole; an answer outside
// 2xx is an error beside the answer.
func (r *sessionRig) call(method, path string, body any) (httpAnswer, error) {
	r.mu.Lock()
	base := r.listener
	r.mu.Unlock()
	answer := httpAnswer{Method: method, URL: base + path}
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return answer, err
		}
		answer.Request, reader = data, bytes.NewReader(data)
	}
	request, err := http.NewRequest(method, base+path, reader)
	if err != nil {
		return answer, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+r.token)
	answer.StartedAt = time.Now().UTC()
	response, err := r.http.Do(request)
	if err != nil {
		answer.EndedAt = time.Now().UTC()
		return answer, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	answer.EndedAt, answer.Status, answer.Body = time.Now().UTC(), response.StatusCode, string(data)
	if err != nil {
		return answer, err
	}
	if response.StatusCode/100 != 2 {
		return answer, fmt.Errorf("%s %s answered %d", method, path, response.StatusCode)
	}
	return answer, nil
}

// brokerIdentity is one token the stand-in answers live: its session and the key its proofs are
// signed with.
type brokerIdentity struct {
	token, session string
	key            *ecdsa.PrivateKey
}

func broker(args []string) error {
	fs := flag.NewFlagSet("broker", flag.ContinueOnError)
	bearerFile := fs.String("bearer-file", "", "the account bearer the listener presents to the broker")
	templatePath := fs.String("template", "", "a captured live introspection answer")
	project := fs.String("project", "CAPTURE", "the daemon token's one project")
	if err := fs.Parse(args); err != nil {
		return err
	}
	bearer, err := os.ReadFile(*bearerFile)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(*templatePath)
	if err != nil {
		return err
	}
	var template oauthwire.Introspection
	if err := json.Unmarshal(data, &template); err != nil {
		return err
	}
	cfg := envoyload.BrokerStandInConfig{BearerToken: strings.TrimSpace(string(bearer)), Identities: map[string]oauthwire.Introspection{}}
	identities := map[string]brokerIdentity{}
	for _, class := range []string{"session", "daemon"} {
		key, err := proof.NewKey()
		if err != nil {
			return err
		}
		thumbprint, err := proof.Thumbprint(&key.PublicKey)
		if err != nil {
			return err
		}
		session := "cap-broker-session"
		if class == "daemon" {
			session = oauthwire.LegionDaemonSessionPrefix + *project
		}
		answer, err := envoyload.IdentityAs(template, session, thumbprint, time.Now().Add(6*time.Hour))
		if err != nil {
			return err
		}
		if class == "daemon" {
			// A daemon's own token names its Kubernetes service account, never a person.
			answer.Person, answer.Service = "", "system:serviceaccount:legion:legion-daemon-"+strings.ToLower(*project)
			answer.ProjectScope, answer.Projects, answer.Scope = "named", []string{*project}, oauthwire.ScopeLegionStatus
		}
		token := "capture-" + class + "-token-" + mint()
		cfg.Identities[token] = answer
		identities[class] = brokerIdentity{token: token, session: session, key: key}
	}
	standIn, err := envoyload.NewBrokerStandIn(cfg)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	server := &http.Server{Handler: standIn, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(ln) }()
	defer server.Close()
	out := json.NewEncoder(os.Stdout)
	answers := map[string]any{}
	for class, id := range identities {
		answer, _ := standIn.Answer(id.token)
		answer.ExpiresAt = 0
		answers[class] = answer
	}
	_ = out.Encode(map[string]any{"event": "listening", "url": "http://" + ln.Addr().String(), "identities": answers, "at": time.Now().UTC()})
	client := &http.Client{Timeout: 30 * time.Second}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) == 0 {
			continue
		}
		if fields[0] == "quit" {
			return nil
		}
		if fields[0] != "publish" || len(fields) != 4 {
			_ = out.Encode(map[string]any{"event": "command", "command": lines.Text(), "error": "want publish <listener url> <session|daemon> <role>"})
			continue
		}
		id, ok := identities[fields[2]]
		if !ok {
			_ = out.Encode(map[string]any{"event": "command", "command": lines.Text(), "error": "no identity " + fields[2]})
			continue
		}
		body := listenerwire.PublishRequest{Topic: "notifications.role." + fields[3],
			MessageBody: listenerwire.MessageBody{Message: "capture role send as the " + fields[2] + "'s broker token"}}
		if fields[2] == "session" {
			body.SourceSession = id.session
		}
		answer := httpAnswer{Method: http.MethodPost, URL: fields[1] + "/v1/messages/publish"}
		data, err := json.Marshal(body)
		if err == nil {
			answer.Request = data
			var request *http.Request
			if request, err = http.NewRequest(http.MethodPost, answer.URL, bytes.NewReader(data)); err == nil {
				var signed string
				if signed, err = dpopproof.Sign(id.key, http.MethodPost, answer.URL, "", dpopproof.TokenHash(id.token)); err == nil {
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("Authorization", "DPoP "+id.token)
					request.Header.Set("DPoP", signed)
					answer.StartedAt = time.Now().UTC()
					var response *http.Response
					if response, err = client.Do(request); err == nil {
						reply, _ := io.ReadAll(response.Body)
						_ = response.Body.Close()
						answer.Status, answer.Body = response.StatusCode, string(reply)
					}
					answer.EndedAt = time.Now().UTC()
				}
			}
		}
		event := map[string]any{"event": "command", "command": lines.Text(), "class": fields[2], "session": id.session, "result": answer, "at": time.Now().UTC()}
		if err != nil {
			event["error"] = err.Error()
		}
		_ = out.Encode(event)
	}
	return lines.Err()
}
