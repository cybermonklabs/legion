package storeaudit_test

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testnats/processhub"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	runAccount     = "STOREAUDIT_RUN"
	machine        = "storeaudit-webhook-listener"
	serviceAccount = "system:serviceaccount:storeaudit:webhook-listener"
	// listenWindow is how long the listener runs before it is stopped: long enough for its start's
	// requests and a few rounds of its wait for the copied buckets an empty account lacks.
	listenWindow = 60 * time.Second
)

// runAccountBlock is the members' accounts and authorization: one account with JetStream, which
// holds the callout service's user and the run's admin, and into which calloutd -account places
// every service it admits.
func runAccountBlock(keys testnats.CalloutKeys, admin string) string {
	return fmt.Sprintf(`accounts {
  %[1]q {
    jetstream: enabled
    users = [
      { nkey: %[2]q, permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } }
      { nkey: %[3]q, permissions: { publish: { allow: [">"] }, subscribe: { allow: [">"] } } }
    ]
  }
}
authorization {
  timeout: %[4]d
  auth_callout {
    issuer: %[5]q
    account: %[1]q
    auth_users: [ %[2]q, %[3]q ]
    xkey: %[6]q
  }
}
`, runAccount, keys.ServicePublic, admin, testnats.CalloutAuthTimeout, keys.IssuerPublic, keys.XKeyPublic)
}

// siteRecord is one line of the recorder's file (internal/siterecord, storeaudit build).
type siteRecord struct {
	Time    int64  `json:"time_unix_nano"`
	Package string `json:"package"`
	Type    string `json:"type"`
	Method  string `json:"method"`
	Subject string `json:"subject"`
	Verb    string `json:"verb"`
	Store   string `json:"store"`
	Frames  []struct {
		Function string `json:"function"`
		File     string `json:"file"`
		Line     int    `json:"line"`
	} `json:"frames"`
}

// methodVerbs are the $JS.API.STREAM. verbs each recorded nats.go method can send, by package,
// declaring interface and name.
var methodVerbs = map[string][]string{
	"github.com/nats-io/nats.go.JetStreamManager.AddStream":                       {"CREATE"},
	"github.com/nats-io/nats.go.JetStreamManager.UpdateStream":                    {"UPDATE"},
	"github.com/nats-io/nats.go.JetStreamManager.DeleteStream":                    {"DELETE"},
	"github.com/nats-io/nats.go.JetStreamManager.StreamInfo":                      {"INFO"},
	"github.com/nats-io/nats.go.JetStreamManager.PurgeStream":                     {"PURGE"},
	"github.com/nats-io/nats.go.JetStreamManager.StreamsInfo":                     {"LIST"},
	"github.com/nats-io/nats.go.JetStreamManager.Streams":                         {"LIST"},
	"github.com/nats-io/nats.go.JetStreamManager.StreamNames":                     {"NAMES"},
	"github.com/nats-io/nats.go.JetStreamManager.GetMsg":                          {"MSG.GET"},
	"github.com/nats-io/nats.go.JetStreamManager.GetLastMsg":                      {"MSG.GET"},
	"github.com/nats-io/nats.go.JetStreamManager.DeleteMsg":                       {"MSG.DELETE"},
	"github.com/nats-io/nats.go.JetStreamManager.SecureDeleteMsg":                 {"MSG.DELETE"},
	"github.com/nats-io/nats.go.JetStreamManager.StreamNameBySubject":             {"NAMES"},
	"github.com/nats-io/nats.go.KeyValueManager.KeyValue":                         {"INFO"},
	"github.com/nats-io/nats.go.KeyValueManager.CreateKeyValue":                   {"CREATE", "INFO", "UPDATE"},
	"github.com/nats-io/nats.go.KeyValueManager.DeleteKeyValue":                   {"DELETE"},
	"github.com/nats-io/nats.go.KeyValueManager.KeyValueStoreNames":               {"NAMES"},
	"github.com/nats-io/nats.go.KeyValueManager.KeyValueStores":                   {"LIST"},
	"github.com/nats-io/nats.go.KeyValue.Status":                                  {"INFO"},
	"github.com/nats-io/nats.go.KeyValue.PurgeDeletes":                            {"PURGE"},
	"github.com/nats-io/nats.go.JetStream.Subscribe":                              {"NAMES"},
	"github.com/nats-io/nats.go.JetStream.SubscribeSync":                          {"NAMES"},
	"github.com/nats-io/nats.go.JetStream.ChanSubscribe":                          {"NAMES"},
	"github.com/nats-io/nats.go.JetStream.ChanQueueSubscribe":                     {"NAMES"},
	"github.com/nats-io/nats.go.JetStream.QueueSubscribe":                         {"NAMES"},
	"github.com/nats-io/nats.go.JetStream.QueueSubscribeSync":                     {"NAMES"},
	"github.com/nats-io/nats.go.JetStream.PullSubscribe":                          {"NAMES"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.CreateStream":             {"CREATE"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.UpdateStream":             {"UPDATE"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.CreateOrUpdateStream":     {"CREATE", "UPDATE"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.Stream":                   {"INFO"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.StreamNameBySubject":      {"NAMES"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.DeleteStream":             {"DELETE"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.ListStreams":              {"LIST"},
	"github.com/nats-io/nats.go/jetstream.StreamManager.StreamNames":              {"NAMES"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.KeyValue":               {"INFO"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.CreateKeyValue":         {"CREATE", "INFO", "UPDATE"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.UpdateKeyValue":         {"INFO", "UPDATE"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.CreateOrUpdateKeyValue": {"CREATE", "INFO", "UPDATE"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.DeleteKeyValue":         {"DELETE"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.KeyValueStoreNames":     {"LIST", "NAMES"},
	"github.com/nats-io/nats.go/jetstream.KeyValueManager.KeyValueStores":         {"LIST"},
	"github.com/nats-io/nats.go/jetstream.Stream.Info":                            {"INFO"},
	"github.com/nats-io/nats.go/jetstream.Stream.Purge":                           {"PURGE"},
	"github.com/nats-io/nats.go/jetstream.Stream.GetMsg":                          {"MSG.GET"},
	"github.com/nats-io/nats.go/jetstream.Stream.GetLastMsgForSubject":            {"MSG.GET"},
	"github.com/nats-io/nats.go/jetstream.Stream.DeleteMsg":                       {"MSG.DELETE"},
	"github.com/nats-io/nats.go/jetstream.Stream.SecureDeleteMsg":                 {"MSG.DELETE"},
	"github.com/nats-io/nats.go/jetstream.KeyValue.Status":                        {"INFO"},
	"github.com/nats-io/nats.go/jetstream.KeyValue.PurgeDeletes":                  {"PURGE"},
}

// verbs are the verbs r's call can send: its method's, or its raw subject's.
func (r siteRecord) verbs() []string {
	if r.Method == "" {
		return []string{r.Verb}
	}
	return methodVerbs[r.Package+"."+r.Type+"."+r.Method]
}

// caller is the first of r's frames, outward from the callee, of a function of this module outside
// the bus and the recorder, or, where every frame of the module is the bus's, the first of the
// bus's: the function the audit looks a site up in first.
func (r siteRecord) caller() string {
	inBus := ""
	for _, f := range r.Frames {
		module, found := strings.CutPrefix(f.Function, "github.com/sjawhar/envoy/")
		if !found && !strings.HasPrefix(f.Function, "main.") {
			continue
		}
		if strings.HasPrefix(module, "internal/siterecord.") {
			continue
		}
		where := fmt.Sprintf("%s (%s:%d)", f.Function, filepath.Base(f.File), f.Line)
		if !strings.HasPrefix(module, "internal/bus.") {
			return where
		}
		if inBus == "" {
			inBus = "inside the bus: " + where
		}
	}
	return inBus
}

// bounded says r was recorded on a goroutine the bus started for a bounded call (startBounded)
// and holds the frames of the goroutine that started it.
func (r siteRecord) bounded() bool {
	for i, f := range r.Frames {
		if strings.HasPrefix(f.Function, "github.com/sjawhar/envoy/internal/bus.startBounded") && strings.Contains(f.Function, ".func") {
			return slices.ContainsFunc(r.Frames[i+1:], func(outer struct {
				Function string `json:"function"`
				File     string `json:"file"`
				Line     int    `json:"line"`
			}) bool {
				return strings.HasPrefix(outer.Function, "main.")
			})
		}
	}
	return false
}

// streamRequest is the verb and store of a $JS.API.STREAM. subject.
func streamRequest(subject string) (verb, store string, ok bool) {
	rest, ok := strings.CutPrefix(subject, "$JS.API.STREAM.")
	if !ok {
		return "", "", false
	}
	verb, store, _ = strings.Cut(rest, ".")
	if verb == "MSG" || verb == "LEADER" || verb == "PEER" {
		second, stream, _ := strings.Cut(store, ".")
		verb, store = verb+"."+second, stream
	}
	return verb, store, true
}

// TestTheRecorderNamesTheCallersOfEachStreamRequest is the prototype of the store audit's
// attribution (sw-audit-rig, Step 1): the webhook listener's storeaudit build, with
// ENVOY_STREAMS_OPERATOR_MADE unset, runs on an empty account of a three-server hub, admitted by
// calloutd. The account's admin subscribes $JS.EVENT.ADVISORY.API and $JS.API.STREAM.> before the
// listener starts. Each store and verb a server saw requested must have a recorded line of the
// same store whose call can send that verb, and one stream request through Client.JS() inside a
// bounded call must hold the frames of the listener's own caller.
func TestTheRecorderNamesTheCallersOfEachStreamRequest(t *testing.T) {
	began := time.Now()
	module := filepath.Join("..", "..")
	bin := processhub.FindBinaries(t, module)
	listener := cmdtest.BuildCommand(t, cmdtest.Command{Name: "listener", Dir: module, Target: "./cmd/listener", Flags: []string{"-tags", "storeaudit"}})
	built := time.Now()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	hub := processhub.Start(t, processhub.Config{
		Binaries: bin, Name: "storeaudit", Keys: keys, Authorization: runAccountBlock(keys, adminKey), AdminSeed: adminSeed,
	})
	tokens := t.TempDir()
	token := filepath.Join(tokens, serviceAccount)
	require.NoError(t, os.WriteFile(token, []byte(rand.Text()+"\n"), 0o600))
	require.NoError(t, hub.StartCallout(t, "-account", runAccount,
		"-services", "webhook-listener/"+machine+"/*="+serviceAccount, "-service-tokens", tokens))

	admin, err := testnats.ConnectSeed(t, hub.URLs[0], adminSeed, nats.Name("storeaudit admin"))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	var mu sync.Mutex
	var events, requests []*nats.Msg
	for subject, into := range map[string]*[]*nats.Msg{"$JS.EVENT.ADVISORY.API": &events, "$JS.API.STREAM.>": &requests} {
		_, err := admin.Subscribe(subject, func(msg *nats.Msg) {
			mu.Lock()
			defer mu.Unlock()
			*into = append(*into, msg)
		})
		require.NoError(t, err)
	}
	require.NoError(t, admin.Flush())
	testwait.Until(t, "the admin's two subscriptions on every member", func() (string, bool) {
		for i := range hub.Monitors {
			if i == 0 {
				for _, subject := range []string{"$JS.EVENT.ADVISORY.API", "$JS.API.STREAM.INFO.X"} {
					var info struct {
						Total int `json:"total"`
					}
					if err := hub.Monitor(i, "/subsz?subs=1&acc="+url.QueryEscape(runAccount)+"&test="+url.QueryEscape(subject), &info); err != nil || info.Total < 1 {
						return fmt.Sprintf("member n1 interest in %s: %+v, %v", subject, info, err), false
					}
				}
				continue
			}
			routed, err := hub.Routed(i)
			if err != nil || !routed["$JS.EVENT.ADVISORY.API"] || !routed["$JS.API.STREAM.>"] {
				return fmt.Sprintf("member n%d routed interest: %v", i+1, err), false
			}
		}
		return "", true
	})

	sites := filepath.Join(t.TempDir(), "sites.jsonl")
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(listener)
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machine,
		"NATS_URLS=" + strings.Join(hub.URLs, ","),
		"ENVOY_ALLOW_REMOTE_NATS=1",
		"NATS_SERVICE_TOKEN_FILE=" + token,
		"ENVOY_API_TOKEN=" + rand.Text(),
		"ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1",
		"ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET=" + rand.Text(),
		"ENVOY_REVIEWER_APP_ID=1",
		"ENVOY_CI_LANE=on",
		"ENVOY_SESSION_MAX_AGE=2h",
		"ENVOY_SENDER_MESSAGES_PER_MINUTE=4",
		"ENVOY_SENDER_MESSAGE_BURST=8",
		"ENVOY_STOREAUDIT_SITES=" + sites,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	t.Logf("$ %s with %s", cmd.Path, strings.Join(cmd.Env, " "))
	started := time.Now()
	process := cmdtest.Start(t, "the webhook listener", cmd)
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	end := time.NewTimer(listenWindow)
	defer end.Stop()
	poll := time.NewTicker(5 * time.Second)
	defer poll.Stop()
	for running := true; running; {
		select {
		case <-end.C:
			running = false
		case <-process.Exited:
			t.Fatalf("the webhook listener exited before its window ended:\n%s", process.Output.String())
		case <-poll.C:
			response, err := client.Get("http://127.0.0.1:" + strconv.Itoa(held.Port) + "/healthz")
			if err != nil {
				t.Logf("/healthz after %s: %v", time.Since(started).Round(time.Second), err)
				continue
			}
			response.Body.Close()
			t.Logf("/healthz after %s: %s", time.Since(started).Round(time.Second), response.Status)
		}
	}
	process.Terminate(t)
	process.WaitExit(t, "SIGTERM at the end of its window")
	stopped := time.Now()
	t.Logf("the webhook listener's whole output:\n%s", process.Output.String())
	// The requests a server answered last are on their way to the admin: they are read once the
	// admin's flush and a pause after the stop have let them arrive.
	require.NoError(t, admin.Flush())
	time.Sleep(2 * time.Second)

	type key struct{ store, verb string }
	seen := map[key][]string{}
	mu.Lock()
	for _, msg := range events {
		var event struct {
			Type      string `json:"type"`
			Server    string `json:"server"`
			Subject   string `json:"subject"`
			Timestamp string `json:"timestamp"`
			Client    struct {
				Name    string `json:"name"`
				Account string `json:"acc"`
			} `json:"client"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &event), "%s", msg.Data)
		// The hub's own admin, whose placement probe's answers can still be on their way when the
		// subscription is made, and the run's admin are the target's own users.
		ours := event.Client.Name == "storeaudit admin" || strings.HasSuffix(event.Client.Name, "/hub admin")
		if verb, store, ok := streamRequest(event.Subject); ok && !ours {
			seen[key{store, verb}] = append(seen[key{store, verb}], fmt.Sprintf("audit event from %s on %s at %s (%s)", event.Client.Name, event.Server, event.Timestamp, event.Client.Account))
		}
	}
	for _, msg := range requests {
		if verb, store, ok := streamRequest(msg.Subject); ok {
			seen[key{store, verb}] = append(seen[key{store, verb}], "request subscriber")
		}
	}
	eventCount, requestCount := len(events), len(requests)
	mu.Unlock()
	for i, member := range hub.Members {
		for line := range strings.Lines(member.Output.String()) {
			if strings.Contains(line, "Permissions Violation") {
				t.Logf("member n%d: %s", i+1, strings.TrimSpace(line))
			}
		}
	}

	file, err := os.Open(sites)
	require.NoError(t, err, "the recorder wrote no file")
	defer file.Close()
	var records []siteRecord
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<24)
	for scanner.Scan() {
		var r siteRecord
		require.NoError(t, json.Unmarshal(scanner.Bytes(), &r), "%s", scanner.Bytes())
		records = append(records, r)
	}
	require.NoError(t, scanner.Err())
	t.Logf("%d audit events, %d requests on $JS.API.STREAM.>, %d recorded lines, %d stores and verbs the servers saw",
		eventCount, requestCount, len(records), len(seen))

	keys2 := slices.SortedFunc(func(yield func(key) bool) {
		for k := range seen {
			if !yield(k) {
				return
			}
		}
	}, func(a, b key) int { return strings.Compare(a.store+" "+a.verb, b.store+" "+b.verb) })
	for _, k := range keys2 {
		var matched []siteRecord
		for _, r := range records {
			if r.Store == k.store && slices.Contains(r.verbs(), k.verb) {
				matched = append(matched, r)
			}
		}
		if len(matched) == 0 {
			t.Errorf("store %q, verb %s: the servers saw %d requests (%s), and no recorded line holds a call on that store that can send that verb",
				k.store, k.verb, len(seen[k]), seen[k][0])
			continue
		}
		callers := map[string]bool{}
		for _, r := range matched {
			callers[r.callee()+" from "+r.caller()] = true
		}
		t.Logf("store %q, verb %s: %d seen, %d recorded lines; callers: %s", k.store, k.verb, len(seen[k]), len(matched),
			strings.Join(slices.Sorted(func(yield func(string) bool) {
				for c := range callers {
					if !yield(c) {
						return
					}
				}
			}), "; "))
	}
	var bounded []siteRecord
	for _, r := range records {
		if r.Package == "github.com/nats-io/nats.go" && r.bounded() {
			bounded = append(bounded, r)
		}
	}
	if len(bounded) == 0 {
		t.Error("no recorded call of the legacy JetStream context made inside a bounded call holds a frame of the listener's own package outside its goroutine")
		for _, r := range records {
			if r.Package == "github.com/nats-io/nats.go" && slices.ContainsFunc(r.Frames, func(f struct {
				Function string `json:"function"`
				File     string `json:"file"`
				Line     int    `json:"line"`
			}) bool {
				return strings.Contains(f.Function, "internal/bus.startBounded")
			}) {
				frames, err := json.MarshalIndent(r.Frames, "", "  ")
				require.NoError(t, err)
				t.Logf("the first such call on a bounded call's goroutine, %s on %q, holds these frames:\n%s", r.callee(), r.Store, frames)
				break
			}
		}
	} else {
		frames, err := json.MarshalIndent(bounded[0].Frames, "", "  ")
		require.NoError(t, err)
		t.Logf("%d recorded calls through the client's JetStream context inside a bounded call hold their caller's frames; the first, %s on %q from %s:\n%s",
			len(bounded), bounded[0].callee(), bounded[0].Store, bounded[0].caller(), frames)
	}
	t.Logf("time: build %s, hub and calloutd %s, listener window %s, whole run %s",
		built.Sub(began).Round(time.Second), started.Sub(built).Round(time.Second), stopped.Sub(started).Round(time.Second), time.Since(began).Round(time.Second))
}

// callee names r's call: its nats.go method, or its raw subject.
func (r siteRecord) callee() string {
	if r.Method == "" {
		return "raw " + r.Subject
	}
	return r.Type + "." + r.Method
}
