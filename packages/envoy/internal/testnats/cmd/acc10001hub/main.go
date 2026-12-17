// Command acc10001hub is the acceptance worker's harness for cybermonklabs/legion#10001
// (INFRA-3663 W1-A): a three-server nats-server hub admitted through the auth callout, as
// production's is, and the reads the load and switch-off scenarios record. It is scratch: it is
// staged into a build Job's checkout and never committed.
//
//	acc10001hub setup -dir D [-n 3] [-max-file-store 1433Gi]   keys, admin seed, nats-<i>.conf
//	acc10001hub callout -dir D -machine M                    the auth service (natscallout), the token file
//	acc10001hub provision -dir D                             the buckets a listener copies, at 3 copies
//	acc10001hub sample -dir D -out F -listener-pid P -nats-pids a,b,c [-every 5s]
//	acc10001hub verify -dir D -sent a.jsonl[,b.jsonl] -completed F [-from-seq N] -out F
//	acc10001hub apiwatch -dir D -out F
//	acc10001hub post -url U -secret S -fixtures DIR -out F
//	acc10001hub dumpnotif -dir D -out F
//	acc10001hub streams -dir D
//	acc10001hub stats -sent a.jsonl[,b.jsonl] [-from-ms T] [-to-ms T]
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/topology"
)

const (
	// Off the pod's own NATS sidecar (4222, 8222): the hub's three servers listen on 14222-14224,
	// route on 16222-16224 and serve monitoring on 18222-18224.
	clientPort  = 14222
	routePort   = 16222
	monitorPort = 18222
	account     = "system:serviceaccount:envoy:acc10001-webhook-listener"
)

func main() {
	if len(os.Args) < 2 {
		fail(errors.New("usage: acc10001hub <command> [flags]"))
	}
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "setup":
		err = setup(args)
	case "callout":
		err = callout(args)
	case "provision":
		err = provision(args)
	case "sample":
		err = sample(args)
	case "verify":
		err = verifyCmd(args)
	case "apiwatch":
		err = apiwatch(args)
	case "post":
		err = post(args)
	case "dumpnotif":
		err = dumpnotif(args)
	case "streams":
		err = streams(args)
	case "stats":
		err = stats(args)
	case "delstream":
		err = delstream(args)
	case "post1":
		err = post1(args)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		fail(err)
	}
}

func fail(err error) {
	fmt.Fprintf(os.Stderr, "acc10001hub: %v\n", err)
	os.Exit(1)
}

func urls(n int) []string {
	out := make([]string, n)
	for i := range n {
		out[i] = fmt.Sprintf("nats://127.0.0.1:%d", clientPort+i)
	}
	return out
}

func setup(args []string) error {
	fs := flag.NewFlagSet("setup", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	n := fs.Int("n", 3, "")
	maxFile := fs.String("max-file-store", "1433Gi", "")
	data := fs.String("data", "", "store directory root")
	_ = fs.Parse(args)
	keys, err := testnats.MakeCalloutKeys()
	if err != nil {
		return err
	}
	if err := keys.WriteSeeds(*dir); err != nil {
		return err
	}
	admin, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	seed, _ := admin.Seed()
	public, _ := admin.PublicKey()
	if err := os.WriteFile(filepath.Join(*dir, "admin.seed"), seed, 0o600); err != nil {
		return err
	}
	auth := testnats.CalloutAuthorization(keys, testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
	var routes []string
	for i := range *n {
		routes = append(routes, fmt.Sprintf("%q", fmt.Sprintf("nats-route://127.0.0.1:%d", routePort+i)))
	}
	for i := range *n {
		conf := fmt.Sprintf(`server_name: "hub-%d"
listen: "127.0.0.1:%d"
http: "127.0.0.1:%d"
ping_interval: "20s"
ping_max: 2
jetstream {
  store_dir: %q
  max_file_store: %s
}
cluster {
  name: "envoy-hub"
  listen: "127.0.0.1:%d"
  routes: [ %s ]
  no_advertise: true
  ping_interval: "30s"
  ping_max: 2
}
%s`, i, clientPort+i, monitorPort+i, filepath.Join(*data, fmt.Sprintf("js-%d", i)), *maxFile, routePort+i, strings.Join(routes, ", "), auth)
		if err := os.WriteFile(filepath.Join(*dir, fmt.Sprintf("nats-%d.conf", i)), []byte(conf), 0o600); err != nil {
			return err
		}
	}
	fmt.Println("setup: wrote", *n, "server configurations; admin", public)
	return nil
}

func adminConn(dir string) (*natsgo.Conn, error) {
	opt, err := natsgo.NkeyOptionFromSeed(filepath.Join(dir, "admin.seed"))
	if err != nil {
		return nil, err
	}
	return natsgo.Connect(strings.Join(urls(3), ","), opt, natsgo.Name("acc10001-admin"), natsgo.MaxReconnects(-1))
}

// unsignedServiceToken is a platform token naming account, issued now and lapsing in 55 minutes,
// which this harness's auth service reads unverified, as the listener tests' does.
func unsignedServiceToken() string {
	encode := func(v any) string {
		raw, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	now := time.Now()
	return encode(map[string]string{"alg": "none"}) + "." +
		encode(map[string]any{"sub": account, "iat": now.Unix(), "exp": now.Add(55 * time.Minute).Unix()}) + ".unsigned"
}

func writeToken(path string) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(unsignedServiceToken()), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func callout(args []string) error {
	fs := flag.NewFlagSet("callout", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	machine := fs.String("machine", "", "")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	services, err := config.ParseNATSServices(string(config.NATSWebhookListener)+"/"+*machine+"/*="+account, boot.Settings{})
	if err != nil {
		return err
	}
	service, err := natscallout.Start(ctx, natscallout.Settings{
		URLs: urls(3), SeedFile: filepath.Join(*dir, "service.seed"),
		IssuerSeedFile: filepath.Join(*dir, "issuer.seed"), XKeySeedFile: filepath.Join(*dir, "xkey.seed"), Services: services,
	}, natscallout.Deps{
		ServiceToken: func(_ context.Context, raw string) (identity.Caller, error) {
			parts := strings.Split(raw, ".")
			if len(parts) != 3 {
				return identity.Caller{}, errors.New("not a token")
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				return identity.Caller{}, err
			}
			var claims struct {
				Sub      string
				Iat, Exp int64
			}
			if err := json.Unmarshal(payload, &claims); err != nil {
				return identity.Caller{}, err
			}
			return identity.Caller{Account: identity.Account{Kind: services[0].Account.Kind, Address: claims.Sub},
				IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
		},
		Log: slog.New(slog.NewTextHandler(os.Stderr, nil)),
	})
	if err != nil {
		return fmt.Errorf("start the auth service: %w", err)
	}
	defer service.Close()
	ready, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := service.Ready(ready); err != nil {
		return fmt.Errorf("the auth service is not ready: %w", err)
	}
	token := filepath.Join(*dir, "token")
	if err := writeToken(token); err != nil {
		return err
	}
	fmt.Println("callout: ready")
	tick := time.NewTicker(10 * time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if err := writeToken(token); err != nil {
				fmt.Fprintln(os.Stderr, "callout: token rewrite:", err)
			}
		}
	}
}

func provision(args []string) error {
	fs := flag.NewFlagSet("provision", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	replicas := fs.Int("replicas", 3, "")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		err = bustest.Provision(conn, *replicas)
		if err == nil || time.Now().After(deadline) {
			break
		}
		fmt.Fprintln(os.Stderr, "provision: again after:", err)
		time.Sleep(3 * time.Second)
	}
	if err != nil {
		return err
	}
	fmt.Println("provision: the buckets a listener copies, at", *replicas, "copies")
	return nil
}

func procCPU(pid int) (float64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	s := string(raw)
	fields := strings.Fields(s[strings.LastIndexByte(s, ')')+2:])
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	return (utime + stime) / 100, nil
}

func procMem(pid int) (rss, hwm int64) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return -1, -1
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		name, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(value), " kB"), 10, 64)
		switch name {
		case "VmRSS":
			rss = kb * 1024
		case "VmHWM":
			hwm = kb * 1024
		}
	}
	return rss, hwm
}

type streamState struct {
	Msgs     uint64 `json:"msgs"`
	Bytes    uint64 `json:"bytes"`
	FirstSeq uint64 `json:"first_seq"`
	LastSeq  uint64 `json:"last_seq"`
	MaxBytes int64  `json:"max_bytes"`
	Replicas int    `json:"replicas"`
	Err      string `json:"err,omitempty"`
}

func readStream(js natsgo.JetStreamContext, name string) streamState {
	info, err := js.StreamInfo(name, natsgo.MaxWait(5*time.Second))
	if err != nil {
		return streamState{Err: err.Error()}
	}
	return streamState{Msgs: info.State.Msgs, Bytes: info.State.Bytes, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, MaxBytes: info.Config.MaxBytes, Replicas: info.Config.Replicas}
}

func sample(args []string) error {
	fs := flag.NewFlagSet("sample", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	out := fs.String("out", "", "")
	listenerPid := fs.Int("listener-pid", 0, "")
	natsPids := fs.String("nats-pids", "", "")
	every := fs.Duration("every", 5*time.Second, "")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var pids []int
	for p := range strings.SplitSeq(*natsPids, ",") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return err
		}
		pids = append(pids, n)
	}
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	client := &http.Client{Timeout: 5 * time.Second}
	tick := time.NewTicker(*every)
	defer tick.Stop()
	for {
		row := map[string]any{"t": time.Now().UnixMilli()}
		cpu, err := procCPU(*listenerPid)
		rss, hwm := procMem(*listenerPid)
		row["listener"] = map[string]any{"cpu_s": cpu, "rss": rss, "hwm": hwm, "alive": err == nil}
		var servers []map[string]any
		for i, pid := range pids {
			cpu, _ := procCPU(pid)
			rss, hwm := procMem(pid)
			server := map[string]any{"cpu_s": cpu, "rss": rss, "hwm": hwm}
			if resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/varz", monitorPort+i)); err == nil {
				var varz struct {
					Mem           int64   `json:"mem"`
					CPU           float64 `json:"cpu"`
					SlowConsumers int64   `json:"slow_consumers"`
					InMsgs        int64   `json:"in_msgs"`
					OutMsgs       int64   `json:"out_msgs"`
					JetStream     struct {
						Stats struct {
							Storage int64 `json:"storage"`
							Memory  int64 `json:"memory"`
						} `json:"stats"`
					} `json:"jetstream"`
				}
				_ = json.NewDecoder(resp.Body).Decode(&varz)
				_ = resp.Body.Close()
				server["varz_mem"], server["varz_cpu"], server["slow"], server["js_storage"] = varz.Mem, varz.CPU, varz.SlowConsumers, varz.JetStream.Stats.Storage
			}
			servers = append(servers, server)
		}
		row["nats"] = servers
		row["ci_events"] = readStream(js, topology.CIEventsStream)
		row["notifications"] = readStream(js, bus.Stream)
		row["ci_state"] = readStream(js, "KV_"+bus.CIStateBucket)
		line, _ := json.Marshal(row)
		_, _ = f.Write(append(line, '\n'))
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

type sentLine struct {
	C   string  `json:"c"`
	E   string  `json:"e"`
	A   string  `json:"a"`
	ID  string  `json:"id"`
	T   int64   `json:"t"`
	S   int     `json:"s"`
	MS  float64 `json:"ms"`
	Err string  `json:"err"`
}

func readSent(paths string, each func(sentLine)) error {
	for path := range strings.SplitSeq(paths, ",") {
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		lines := bufio.NewScanner(f)
		lines.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for lines.Scan() {
			var l sentLine
			if err := json.Unmarshal(lines.Bytes(), &l); err != nil {
				_ = f.Close()
				return fmt.Errorf("%s: %w", path, err)
			}
			each(l)
		}
		_ = f.Close()
		if err := lines.Err(); err != nil {
			return err
		}
	}
	return nil
}

func verifyCmd(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	sentFiles := fs.String("sent", "", "")
	fixturesDir := fs.String("fixtures", "", "the recorded workflow_job-<action>.json bodies")
	fromSeq := fs.Uint64("from-seq", 1, "")
	out := fs.String("out", "", "")
	_ = fs.Parse(args)
	bodies := map[string]string{}
	for _, action := range []string{"queued", "waiting", "in_progress", "completed"} {
		raw, err := os.ReadFile(filepath.Join(*fixturesDir, "workflow_job-"+action+".json"))
		if err != nil {
			return err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return err
		}
		bodies[action] = compact.String()
	}
	storedAction := map[string]string{}
	type sent struct {
		action     string
		ok, failed int
	}
	byID := map[string]*sent{}
	if err := readSent(*sentFiles, func(l sentLine) {
		if l.C != "workflow_job" {
			return
		}
		s := byID[l.ID]
		if s == nil {
			s = &sent{action: l.A}
			byID[l.ID] = s
		}
		if l.Err == "" && l.S >= 200 && l.S <= 299 {
			s.ok++
		} else {
			s.failed++
		}
	}); err != nil {
		return err
	}
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()
	stream, err := js.Stream(ctx, topology.CIEventsStream)
	if err != nil {
		return err
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return err
	}
	stored := map[string]int{}
	result := map[string]int{}
	var read uint64
	if info.State.LastSeq >= *fromSeq && info.State.Msgs > 0 {
		cons, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: max(*fromSeq, info.State.FirstSeq)})
		if err != nil {
			return err
		}
		iter, err := cons.Messages()
		if err != nil {
			return err
		}
		for {
			msg, err := iter.Next()
			if err != nil {
				return fmt.Errorf("read %s after %d messages: %w", topology.CIEventsStream, read, err)
			}
			meta, _ := msg.Metadata()
			read++
			id := msg.Headers().Get(natsgo.MsgIdHdr)
			stored[id]++
			var item contracts.Envelope
			if err := json.Unmarshal(msg.Data(), &item); err != nil {
				result["envelope_undecodable"]++
			} else {
				var payload struct {
					Action      string `json:"action"`
					BodyOmitted string `json:"body_omitted"`
				}
				_ = json.Unmarshal([]byte(item.Payload), &payload)
				storedAction[id] = payload.Action
				switch {
				case payload.BodyOmitted != "":
					result["markers"]++
				case bodies[payload.Action] == "":
					result["stored_action_unknown"]++
				case item.Payload != bodies[payload.Action]:
					result["payload_not_byte_for_byte"]++
				default:
					result["payload_byte_for_byte_"+payload.Action]++
				}
				if !strings.HasPrefix(msg.Subject(), "notifications.ci.") || !strings.HasSuffix(msg.Subject(), ".workflow_job") || item.SourceEventID != id {
					result["subject_or_delivery_mismatch"]++
				}
			}
			if meta != nil && meta.Sequence.Stream >= info.State.LastSeq {
				break
			}
		}
		iter.Stop()
	}
	for id, n := range stored {
		s := byID[id]
		switch {
		case s == nil:
			result["stored_id_not_sent"] += n
		case s.action != storedAction[id]:
			result["stored_payload_action_differs_from_sent"] += n
		}
		if n > 1 {
			result["ids_stored_more_than_once"]++
		}
	}
	for id, s := range byID {
		result["sent_ids_"+s.action]++
		action := s.action
		n := stored[id]
		switch {
		case s.ok > 0 && n == 1:
			result[action+"_2xx_stored_once"]++
		case s.ok > 0 && n == 0:
			result[action+"_2xx_not_stored"]++
		case s.ok > 0:
			result[action+"_2xx_stored_more"]++
		case n > 0:
			result[action+"_never_2xx_but_stored"]++
		default:
			result[action+"_never_2xx_not_stored"]++
		}
	}
	report := map[string]any{"from_seq": *fromSeq, "stream_last_seq": info.State.LastSeq, "stream_msgs": info.State.Msgs, "stream_bytes": info.State.Bytes, "read": read, "distinct_stored_ids": len(stored), "counts": result}
	b, _ := json.MarshalIndent(report, "", "  ")
	fmt.Println(string(b))
	return os.WriteFile(*out, b, 0o644)
}

func apiwatch(args []string) error {
	fs := flag.NewFlagSet("apiwatch", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	out := fs.String("out", "", "")
	_ = fs.Parse(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	lines := make(chan string, 4096)
	for _, subject := range []string{"$JS.API.>", "notifications.ci.>"} {
		if _, err := conn.Subscribe(subject, func(m *natsgo.Msg) {
			lines <- fmt.Sprintf("%d\t%s\t%d", time.Now().UnixMilli(), m.Subject, len(m.Data))
		}); err != nil {
			return err
		}
	}
	if err := conn.Flush(); err != nil {
		return err
	}
	fmt.Println("apiwatch: ready")
	for {
		select {
		case <-ctx.Done():
			return nil
		case line := <-lines:
			_, _ = f.WriteString(line + "\n")
		}
	}
}

// post sends every recorded GitHub example of -fixtures, and a status built from the check run
// example as the listener tests build one, each once under a delivery GUID of its name, and the
// completed workflow_job twice, signed with -secret, and writes each answer.
func post(args []string) error {
	fs := flag.NewFlagSet("post", flag.ExitOnError)
	url := fs.String("url", "", "")
	secret := fs.String("secret", "", "")
	fixtures := fs.String("fixtures", "", "")
	out := fs.String("out", "", "")
	_ = fs.Parse(args)
	paths, err := filepath.Glob(filepath.Join(*fixtures, "*.json"))
	if err != nil {
		return err
	}
	slices.Sort(paths)
	type item struct{ name, event string; body []byte }
	var items []item
	var checkRun map[string]any
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, raw); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		event, _, _ := strings.Cut(name, "-")
		items = append(items, item{name, event, compact.Bytes()})
		if name == "check_run-completed" {
			_ = json.Unmarshal(compact.Bytes(), &checkRun)
		}
		if name == "workflow_job-completed" {
			items = append(items, item{name, event, compact.Bytes()})
		}
	}
	head, _ := checkRun["check_run"].(map[string]any)["head_sha"].(string)
	status, _ := json.Marshal(map[string]any{"id": 1, "sha": head, "name": "example-org/example-repo", "state": "success", "context": "ci", "repository": checkRun["repository"], "sender": checkRun["sender"]})
	items = append(items, item{"status", "status", status})
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	for _, it := range items {
		guid := uuid.NewSHA1(uuid.NameSpaceURL, []byte("acc10001/"+it.name)).String()
		req, _ := http.NewRequest(http.MethodPost, *url, bytes.NewReader(it.body))
		req.Header.Set("X-GitHub-Delivery", guid)
		req.Header.Set("X-GitHub-Event", it.event)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(*secret, it.body))
		resp, err := http.DefaultClient.Do(req)
		line := map[string]any{"name": it.name, "event": it.event, "delivery": guid}
		if err != nil {
			line["err"] = err.Error()
		} else {
			body, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			line["status"], line["body"] = resp.StatusCode, strings.TrimSpace(string(body))
		}
		b, _ := json.Marshal(line)
		_, _ = f.Write(append(b, '\n'))
	}
	fmt.Println("post: sent", len(items))
	return nil
}

func dumpnotif(args []string) error {
	fs := flag.NewFlagSet("dumpnotif", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	out := fs.String("out", "", "")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		return err
	}
	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		var envelope map[string]any
		_ = json.Unmarshal(msg.Data, &envelope)
		for _, volatile := range []string{"event_id", "trace_id", "issued_at", "expires_at", "kept_at"} {
			delete(envelope, volatile)
		}
		b, _ := json.Marshal(map[string]any{"subject": msg.Subject, "msg_id": msg.Header.Get(natsgo.MsgIdHdr), "envelope": envelope})
		_, _ = f.Write(append(b, '\n'))
	}
	fmt.Println("dumpnotif:", info.State.Msgs, "messages")
	return nil
}

func streams(args []string) error {
	fs := flag.NewFlagSet("streams", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	for info := range js.StreamsInfo() {
		fmt.Printf("stream %s subjects=%v replicas=%d max_bytes=%d max_age=%s discard=%s dupes=%s storage=%s retention=%s msgs=%d bytes=%d\n",
			info.Config.Name, info.Config.Subjects, info.Config.Replicas, info.Config.MaxBytes, info.Config.MaxAge, info.Config.Discard, info.Config.Duplicates, info.Config.Storage, info.Config.Retention, info.State.Msgs, info.State.Bytes)
	}
	return nil
}

func stats(args []string) error {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	sentFiles := fs.String("sent", "", "")
	_ = fs.Parse(args)
	type key struct{ class, event, action string }
	took := map[key][]float64{}
	statuses := map[string]int{}
	var all, jobs []float64
	if err := readSent(*sentFiles, func(l sentLine) {
		k := key{l.C, l.E, l.A}
		took[k] = append(took[k], l.MS)
		s := strconv.Itoa(l.S)
		if l.Err != "" {
			s = "error"
		}
		statuses[l.C+" "+l.E+" "+s]++
		all = append(all, l.MS)
		if l.C == "workflow_job" {
			jobs = append(jobs, l.MS)
		}
	}); err != nil {
		return err
	}
	q := func(v []float64, p float64) float64 {
		if len(v) == 0 {
			return 0
		}
		slices.Sort(v)
		rank := int(p*float64(len(v)) + 0.999999)
		return v[max(rank, 1)-1]
	}
	fmt.Printf("all answers: n=%d p50=%.1fms p99=%.1fms max=%.1fms\n", len(all), q(all, 0.5), q(all, 0.99), q(all, 1))
	fmt.Printf("workflow_job answers: n=%d p50=%.1fms p99=%.1fms max=%.1fms\n", len(jobs), q(jobs, 0.5), q(jobs, 0.99), q(jobs, 1))
	keys := slices.SortedFunc(func(yield func(key) bool) {
		for k := range took {
			if !yield(k) {
				return
			}
		}
	}, func(a, b key) int { return strings.Compare(a.class+a.event+a.action, b.class+b.event+b.action) })
	for _, k := range keys {
		v := took[k]
		fmt.Printf("by kind: %s %s %s n=%d p50=%.1fms p99=%.1fms max=%.1fms\n", k.class, k.event, k.action, len(v), q(v, 0.5), q(v, 0.99), q(v, 1))
	}
	names := slices.Sorted(func(yield func(string) bool) {
		for k := range statuses {
			if !yield(k) {
				return
			}
		}
	})
	for _, k := range names {
		fmt.Printf("status: %s %d\n", k, statuses[k])
	}
	return nil
}

// delstream deletes the stream -name as the admin, the refused stream of the failure-line check.
func delstream(args []string) error {
	fs := flag.NewFlagSet("delstream", flag.ExitOnError)
	dir := fs.String("dir", "", "")
	name := fs.String("name", "", "")
	_ = fs.Parse(args)
	conn, err := adminConn(*dir)
	if err != nil {
		return err
	}
	defer conn.Close()
	js, err := conn.JetStream()
	if err != nil {
		return err
	}
	if err := js.DeleteStream(*name); err != nil {
		return err
	}
	fmt.Println("delstream: deleted", *name)
	return nil
}

// post1 posts the compacted body of -file as -event under -delivery, signed with -secret, and
// prints the answer's status and body.
func post1(args []string) error {
	fs := flag.NewFlagSet("post1", flag.ExitOnError)
	url := fs.String("url", "", "")
	secret := fs.String("secret", "", "")
	file := fs.String("file", "", "")
	event := fs.String("event", "", "")
	delivery := fs.String("delivery", "", "")
	_ = fs.Parse(args)
	raw, err := os.ReadFile(*file)
	if err != nil {
		return err
	}
	var body bytes.Buffer
	if err := json.Compact(&body, raw); err != nil {
		return err
	}
	req, _ := http.NewRequest(http.MethodPost, *url, bytes.NewReader(body.Bytes()))
	req.Header.Set("X-GitHub-Delivery", *delivery)
	req.Header.Set("X-GitHub-Event", *event)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(*secret, body.Bytes()))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	answer, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	fmt.Printf("post1: delivery=%s status=%d body=%q\n", *delivery, resp.StatusCode, strings.TrimSpace(string(answer)))
	return nil
}
