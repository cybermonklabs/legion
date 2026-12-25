package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func cpu() time.Duration {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// The stub: every request answers after 50 ms. It runs as a process of its own.
func TestZZStubServer(t *testing.T) {
	if os.Getenv("ZZ_STUB") == "" {
		t.Skip()
	}
	var conns atomic.Int64
	srv := &http.Server{Addr: "127.0.0.1:18999", ConnState: func(_ net.Conn, s http.ConnState) {
		if s == http.StateNew {
			conns.Add(1)
		}
	}, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stats" {
			fmt.Fprintf(w, "new connections %d, stub cpu %s", conns.Load(), cpu().Round(time.Millisecond))
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})}
	t.Log(srv.ListenAndServe())
}

func TestZZTenTimesAgainstTheStub(t *testing.T) {
	if os.Getenv("ZZ_CLIENT") == "" {
		t.Skip()
	}
	pf, err := CommittedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	p, err := ResolveProfile(pf, "provisional-measure-2026-12-01", "10", nil)
	if err != nil {
		t.Fatal(err)
	}
	const length = 3 * time.Minute
	s, err := BuildSchedule(p, 20261201, length)
	if err != nil {
		t.Fatal(err)
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if os.Getenv("ZZ_IDLE") != "default" {
		transport.MaxIdleConns, transport.MaxIdleConnsPerHost = 0, maxOutstandingActions
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: transport}
	var out, peak atomic.Int64
	var mu sync.Mutex
	fromDue := map[string][]time.Duration{}
	request := func(ctx context.Context, path string, body []byte) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:18999"+path, bytes.NewReader(body))
		if err != nil {
			return err
		}
		sum := hmac.New(sha256.New, []byte("stub"))
		sum.Write(body)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(sum.Sum(nil)))
		res, err := client.Do(req)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		_, err = io.Copy(io.Discard, res.Body)
		return err
	}
	add := func(actions []loadAction, at time.Duration, kind, session string, run func(context.Context) error) []loadAction {
		return append(actions, loadAction{at: at, kind: kind, session: session, run: func(ctx context.Context) error {
			for n := out.Add(1); ; {
				old := peak.Load()
				if n <= old || peak.CompareAndSwap(old, n) {
					break
				}
			}
			err := run(ctx)
			out.Add(-1)
			took := time.Since(ctx.Value(scheduledAtKey{}).(time.Time))
			mu.Lock()
			fromDue[kind] = append(fromDue[kind], took)
			mu.Unlock()
			return err
		}})
	}
	var actions []loadAction
	for _, r := range s.Registrations {
		topics := scheduleTopics(r.Topics)
		id := scheduleSessionID(r.Session)
		actions = add(actions, r.At, "registration", id, func(ctx context.Context) error {
			body, _ := json.Marshal(map[string]any{"session_id": id, "topics": topics, "dir": "/work/" + id, "title": "load " + id})
			return request(ctx, "/v1/interests/subscribe", body)
		})
	}
	requests := 0
	for i, m := range s.Messages {
		n := 1
		for _, g := range m.Recipients {
			if g.Kind != "service_durable" {
				n += len(g.IDs)
			}
		}
		requests += n
		actions = add(actions, m.At, "message", "", func(ctx context.Context) error {
			for j := range n {
				body, _ := json.Marshal(map[string]any{"message": "Load workload", "id": i, "part": j})
				if err := request(ctx, "/v1/messages/send", body); err != nil {
					return err
				}
			}
			return nil
		})
	}
	for _, r := range s.RoleSends {
		actions = add(actions, r.At, "role_send", "", func(ctx context.Context) error {
			return request(ctx, "/v1/messages/publish", []byte(`{"message":"scheduled role send"}`))
		})
	}
	for i, w := range s.Webhooks {
		actions = add(actions, w.At, "webhook", "", func(ctx context.Context) error {
			raw, err := webhookPayload(w, fmt.Sprint(i), uint64(i), time.Now())
			if err != nil {
				return err
			}
			return request(ctx, "/webhook/"+w.Route, raw)
		})
	}
	for _, at := range s.QuestionMaps {
		actions = add(actions, at, "question_map", "", func(ctx context.Context) error { return request(ctx, "/api/v1/references/questions", nil) })
	}
	slices.SortStableFunc(actions, func(a, b loadAction) int { return cmp.Compare(a.at, b.at) })
	sleep := func(ctx context.Context, d time.Duration) error {
		if d <= 0 {
			return ctx.Err()
		}
		return sleepContext(ctx, d)
	}
	lane := newLoadLane(time.Now, sleep, maxOutstandingActions)
	before, start := cpu(), time.Now()
	runErr := lane.run(context.Background(), start, length, actions)
	used, took := cpu()-before, time.Since(start)
	planned, started := make([]int, int(length/(10*time.Second))+2), make([]int, int(length/(10*time.Second))+2)
	var lags []time.Duration
	for _, x := range lane.timings {
		planned[int(x.at/(10*time.Second))]++
		if !x.startedAt.IsZero() {
			started[min(int(x.startedAt.Sub(start)/(10*time.Second)), len(started)-1)]++
			lags = append(lags, x.lag)
		}
	}
	slices.Sort(lags)
	q := func(d []time.Duration, p float64) time.Duration {
		return d[min(len(d)-1, int(float64(len(d))*p))].Round(10 * time.Microsecond)
	}
	fmt.Printf("RESULT err=%v actions=%d (%.0f a second) took=%s\n", runErr, len(actions), float64(len(actions))/length.Seconds(), took.Round(time.Millisecond))
	fmt.Printf("RESULT planned per 10 s %v\nRESULT started per 10 s %v\n", planned, started)
	fmt.Printf("RESULT lag p50=%s p99=%s p99.9=%s max=%s peak outstanding=%d harness cpu=%.2f cores\n", q(lags, .5), q(lags, .99), q(lags, .999), q(lags, 1), peak.Load(), used.Seconds()/took.Seconds())
	for k, d := range fromDue {
		slices.Sort(d)
		fmt.Printf("RESULT %-13s n=%d answer from its scheduled time p50=%s p99=%s max=%s\n", k, len(d), q(d, .5), q(d, .99), q(d, 1))
	}
	if res, err := client.Get("http://127.0.0.1:18999/stats"); err == nil {
		b, _ := io.ReadAll(res.Body)
		fmt.Printf("RESULT %s\n", b)
	}
}
