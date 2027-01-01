//go:build unix

package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

func testerErrorLines(p *testerProc) map[string]int {
	lines := map[string]int{}
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		var entry map[string]any
		if at := strings.Index(line, "{"); at < 0 || json.Unmarshal([]byte(line[at:]), &entry) != nil || entry["level"] != "ERROR" {
			continue
		}
		text := fmt.Sprint(entry["msg"])
		if subject, ok := entry["deliver_subject"]; ok {
			text += fmt.Sprintf(" (deliver_subject %v)", subject)
		}
		lines[text]++
	}
	return lines
}

func (h *testerHub) words(p *testerProc) {
	h.t.Helper()
	last, count := "", 0
	flush := func() {
		if count > 0 {
			h.seen("%s said %d times: %s", p.name, count, last)
		}
	}
	for line := range strings.SplitSeq(p.Output.String(), "\n") {
		var entry map[string]any
		if at := strings.Index(line, "{"); at < 0 || json.Unmarshal([]byte(line[at:]), &entry) != nil {
			if strings.TrimSpace(line) != "" {
				h.seen("%s printed: %.300s", p.name, line)
			}
			continue
		}
		text := fmt.Sprintf("%v %v", entry["level"], entry["msg"])
		if entry["msg"] == "envoy.durable_ack" || entry["level"] == nil {
			continue
		}
		if entry["level"] == "INFO" && !strings.Contains(line, "durable") && !strings.Contains(line, "lease") {
			continue
		}
		if text == last {
			count++
			continue
		}
		flush()
		at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(entry["time"]))
		last, count = text, 0
		h.seen("%s at %s: %s | subject %v deliver %v error %v", p.name, at.Format("15:04:05.0"), text, entry["subject"], entry["deliver_subject"], entry["error"])
	}
	flush()
}

func (h *testerHub) gone(p *testerProc) bool {
	response, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", p.port))
	if err != nil {
		return strings.Contains(err.Error(), "refused")
	}
	_ = response.Body.Close()
	return false
}

func TestTesterAListenerWithItsOwnAccountBesideAWatcher(t *testing.T) {
	h := testerHubOf(t, "WATCHER own account", "watched-own", true)
	first := h.start("1-older", "older", h.stores)
	h.role(first, "active")
	h.storeAlways()
	time.Sleep(time.Second)
	h.receives(first, first.name+" alone", time.Minute, false)
	watcher, err := natsgo.Connect(h.stores)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(watcher.Close)
	if _, err := watcher.Subscribe(">", func(*natsgo.Msg) {}); err != nil {
		t.Fatal(err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatal(err)
	}
	next := h.start("2-this", "this", h.clients)
	h.role(next, "standby")
	h.endProc(first)
	ended := time.Now()
	h.seen("1-older ended at %s", ended.UTC().Format("15:04:05.0"))
	time.Sleep(45 * time.Second)
	watcher.Close()
	left := time.Now()
	h.seen("the watcher left at %s", left.UTC().Format("15:04:05.0"))
	for starts := 3; ; {
		if info, err := h.durable(); err == nil && h.named(info.Config.DeliverSubject) {
			h.seen("the durable moved %s after the watcher left", time.Since(left).Round(10*time.Millisecond))
			break
		}
		if time.Since(left) > 10*time.Minute {
			h.unmet("the durable did not move within 10 minutes after the watcher left")
			break
		}
		if h.gone(next) {
			h.unmet("%s ended by itself %s after 1-older, %s after the watcher left, and heard nothing until then", next.name, time.Since(ended).Round(time.Second), time.Since(left).Round(time.Second))
			h.words(next)
			next = h.start(fmt.Sprintf("%d-this", starts), "this", h.clients)
			h.seen("%s started, as an orchestrator does", next.name)
			starts++
		}
		time.Sleep(200 * time.Millisecond)
	}
	h.receives(next, next.name+" at the end", 2*time.Minute, true)
	h.words(next)
	h.end(12 * time.Minute)
}

func TestTesterAWatcherOfEverythingLeavesLater(t *testing.T) {
	for _, row := range []struct {
		name     string
		to       string
		accounts bool
	}{{"mainAlone", "older", false}, {"hubOfToday", "this", false}, {"accounts", "this", true}} {
		t.Run(row.name, func(t *testing.T) {
			h := testerHubOf(t, "WATCHER "+row.name, "watched-"+strings.ToLower(row.name), row.accounts)
			first := h.start("1-older", "older", h.stores)
			h.role(first, "active")
			h.follow(first)
			h.storeAlways()
			time.Sleep(time.Second)
			h.receives(first, first.name+" alone", time.Minute, false)
			watcher, err := natsgo.Connect(h.stores)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(watcher.Close)
			if _, err := watcher.Subscribe(">", func(*natsgo.Msg) {}); err != nil {
				t.Fatal(err)
			}
			if err := watcher.Flush(); err != nil {
				t.Fatal(err)
			}
			place := h.stores
			if row.accounts {
				place = h.clients
			}
			next := h.start("2-"+row.to, row.to, place)
			h.role(next, "standby")
			h.endProc(first)
			if row.accounts {
				time.Sleep(45 * time.Second)
				own := 0
				for _, acks := range h.acksOf(next) {
					own += len(acks)
				}
				h.seen("the watcher is there for 45 s, in the stores' account: %s acknowledged %d messages, its ERROR lines %v", next.name, own, testerErrorLines(next))
			} else {
				h.receives(next, next.name+" while the watcher is there", time.Minute, false)
				time.Sleep(30 * time.Second)
				h.receives(next, next.name+" 30 s later, the watcher still there", 30*time.Second, false)
				h.seen("%s: its ERROR lines %v", next.name, testerErrorLines(next))
			}
			info, err := h.durable()
			if err != nil {
				t.Fatalf("UNKNOWN: %v", err)
			}
			if row.to == "this" {
				if h.named(info.Config.DeliverSubject) {
					t.Fatalf("UNKNOWN: the durable moved to %s beside the watcher, so this row shows nothing", info.Config.DeliverSubject)
				}
				says := false
				for text := range testerErrorLines(next) {
					says = says || strings.Contains(text, "deliver")
				}
				if !says {
					h.unmet("no ERROR line says that the durable delivers to %s, an address that names no account", info.Config.DeliverSubject)
				}
			}
			watcher.Close()
			left := time.Now()
			if row.to == "this" {
				if _, ok := h.until("after the watcher left the durable moves to an address that names its account, with no restart", 3*time.Minute, func() (string, bool) {
					info, err := h.durable()
					if err != nil {
						return err.Error(), false
					}
					return info.Config.DeliverSubject, h.named(info.Config.DeliverSubject)
				}); ok {
					h.seen("the durable moved %s after the watcher left", time.Since(left).Round(10*time.Millisecond))
				}
			}
			h.receives(next, next.name+" after the watcher left", time.Minute, row.to == "this")
			h.seen("%s: its ERROR lines at the end %v", next.name, testerErrorLines(next))
			h.role(next, "active")
			h.end(6 * time.Minute)
		})
	}
}

func TestTesterTheLongestSubjectIsStored(t *testing.T) {
	const secret = "s"
	for _, side := range []string{"older", "this"} {
		for _, length := range []int{3, 25, 246} {
			t.Run(fmt.Sprintf("%s-%d", side, length), func(t *testing.T) {
				h := &testerHub{t: t, tag: fmt.Sprintf("LONG %s, machine id of %d bytes", side, length), machine: strings.Repeat("m", length)}
				if err := bus.CheckListenerMachineID(h.machine); err != nil {
					t.Fatalf("UNKNOWN: this id is not allowed: %v", err)
				}
				uri := testnats.URL(t)
				bustest.ProvisionURL(t, uri, 1)
				conn := testnats.Connect(t, uri)
				js, err := conn.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				h.js = js
				p := testerSingle(h, side, uri, "ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET="+secret, "ENVOY_REVIEWER_APP_ID=1")
				if !h.role(p, "active") {
					t.Fatalf("UNKNOWN: the listener is not active\n%.2000s", p.Output.String())
				}
				body, err := json.Marshal(map[string]any{
					"ref": "refs/heads/" + strings.Repeat("a", 5000), "before": strings.Repeat("0", 40), "after": strings.Repeat("1", 40),
					"pusher": map[string]any{"name": "octocat"}, "commits": []any{},
					"repository": map[string]any{"name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}},
				})
				if err != nil {
					t.Fatal(err)
				}
				mac := hmac.New(sha256.New, []byte(secret))
				mac.Write(body)
				request, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/webhook/github", p.port), strings.NewReader(string(body)))
				if err != nil {
					t.Fatal(err)
				}
				request.Header.Set("X-GitHub-Delivery", "delivery-long-ref")
				request.Header.Set("X-GitHub-Event", "push")
				request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
				status, answer := do(t, request)
				h.seen("a push with a ref of 5,000 bytes: status %d %.160q", status, answer)
				if status != http.StatusOK {
					_, found := testerStoredEvent(t, js, "notifications.github.acme.widgets.push.branch.>", "delivery-long-ref")
					h.unmet("the push is refused: %d, stored %t", status, found)
				} else if subject, found := testerStoredEvent(t, js, "notifications.github.acme.widgets.push.branch.>", "delivery-long-ref"); !found {
					h.unmet("the push was accepted and is not stored")
				} else {
					h.seen("the push is stored on a subject of %d bytes", len(subject))
				}
				for _, bytes := range []int{contracts.SubjectMaxBytes, contracts.SubjectMaxBytes - 20, 3600} {
					topic := "notifications.team." + strings.Repeat("t", bytes-len("notifications.team."))
					status, answer := callListener(t, p.port, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"hello"}`, topic))
					last, err := js.GetLastMsg(bus.Stream, topic)
					h.seen("a send to a topic of %d bytes: status %d %.200q, stored %t", bytes, status, strings.ReplaceAll(answer, topic, "TOPIC"), err == nil && last != nil)
					if status != http.StatusOK || err != nil {
						h.unmet("the send to a topic of %d bytes is not stored: status %d, %v", bytes, status, err)
					}
				}
			})
		}
	}
}

func testerSingle(h *testerHub, side, uri string, env ...string) *testerProc {
	h.t.Helper()
	p := &testerProc{listenerProcess: startListenerProcessAsIs(h.t, testerProgram(h.t, side), uri, h.machine, append(env, bus.ReplicasEnvVar+"=1")...), name: side}
	h.procs = append(h.procs, p)
	return p
}

func testerStoredEvent(t *testing.T, js natsgo.JetStreamContext, filter, event string) (string, bool) {
	t.Helper()
	sub, err := js.SubscribeSync(filter, natsgo.BindStream(bus.Stream), natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("UNKNOWN: %v", err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	seen := []string{}
	for {
		msg, err := sub.NextMsg(5 * time.Second)
		if err != nil {
			return "", false
		}
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil {
			seen = append(seen, item.SourceEventID)
		}
		if slices.Contains(seen, event) {
			return msg.Subject, true
		}
	}
}
