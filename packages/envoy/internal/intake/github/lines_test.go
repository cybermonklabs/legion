//go:build unix

package github_test

import (
	"context"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answerFields and liveFields are the fields of each kind of intake grant line, beside the log's
// own time, level and msg.
var (
	answerFields = []string{"code", "correlation", "enrollment", "expires_at", "grant_id", "grant_lifetime_seconds", "instance", "kind", "lifetime_seconds", "max_lifetime_seconds", "profile", "replaces", "target"}
	liveFields   = []string{"correlation", "ended_early", "enrollment", "instance", "kind", "targets"}
)

// fieldsOf is line's fields but the log's own.
func fieldsOf(line map[string]any) []string {
	return slices.DeleteFunc(slices.Sorted(maps.Keys(line)), func(name string) bool {
		return name == "time" || name == "level" || name == "msg" || name == "error"
	})
}

// liveGrants is each grant id a live line lists, by its target's account ("unknown" for the target
// unknown).
func liveGrants(line map[string]any) map[string][]string {
	listed := map[string][]string{}
	targets, _ := line["targets"].([]any)
	for _, entry := range targets {
		target, _ := entry.(map[string]any)
		account := github.Unknown
		if named, ok := target["target"].(map[string]any); ok {
			account, _ = named["account"].(string)
		}
		grants, _ := target["grants"].([]any)
		for _, grant := range grants {
			id, _ := grant.(map[string]any)["grant_id"].(string)
			listed[account] = append(listed[account], id)
		}
	}
	return listed
}

// endedEarly is the grant ids a live line names ended early.
func endedEarly(line map[string]any) []string {
	var ids []string
	named, _ := line["ended_early"].([]any)
	for _, id := range named {
		ids = append(ids, id.(string))
	}
	return ids
}

// grantExpiry is grant's expires_at in the rig's database, as Cipher states it.
func grantExpiry(t *testing.T, rig *ciphertest.Rig, grant string) time.Time {
	t.Helper()
	var expiresAt time.Time
	if err := rig.Store.Pool.QueryRow(t.Context(), "select expires_at from grants where id = $1", grant).Scan(&expiresAt); err != nil {
		t.Fatal(err)
	}
	return expiresAt
}

// Each answer to a grant request is one intake grant line of the kind answer, and each read of the
// live grants one of the kind live (R13), run against Cipher's rig, whose answers have the broker's
// own wire shape. Rows: first grant (every field, the instance, the enrollment, the target with its
// repositories, the correlation ids with each answer's X-Broker-Answer-Id, no lifetime asked, the
// replaces of a first request null, the code, the grant's id, its end and its lifetime as Cipher
// states them, and no credential); a refusal (null for the grant's id, its end and its lifetime);
// live cadence (no more than a minute of the processor's clock between two live reads while a grant
// is held); one read at a time; ended by Cipher and ended early (a grant Cipher revoked is named
// ended early in the first read that no longer lists it, and a new grant is asked for); moved grant
// (a grant moved to another enrollment, the same); unasked grant (a listed grant this process did
// not ask for is named under the target unknown); and skewed clock (with the processor's clock 10
// seconds behind Cipher's, its lines name the same grants ended early). The lines of a refusal
// naming its bound, a successor, a refused successor and the live read after a successor are rows
// of TestTheProcessorsGrantStateTable.
func TestEachGrantAnswerWritesOneGrantLine(t *testing.T) {
	rig := intakeRig(t, true, ciphertest.WithAnswerIDs())
	for _, skew := range []time.Duration{0, -10 * time.Second} {
		name := "clock of the broker's"
		if skew != 0 {
			name = "skewed clock"
		}
		t.Run(name, func(t *testing.T) {
			cipher, wire := processorCipher(t, rig)
			clk := clocktest.New(time.Now().Add(skew))
			log := &lineLog{}
			counts := github.NewMetrics(metrics.New())
			live := github.NewLive(github.LiveConfig{Cipher: cipher, Clock: clk, Logger: log.Logger()})
			target := github.Target{Account: "acme", Repositories: []string{"acme/proofs", "acme/widgets"}}
			keeper := keeperOn(t, cipher, live, readEntry, target, clk, log, counts, nil)
			run(t, live.Run)
			waitServed(t, keeper)
			// A request Cipher refuses, its Keeper stopped once its line is written so its waits
			// do not stand among the live reads'.
			refused, err := github.NewKeeper(github.KeeperConfig{Cipher: cipher, Entry: readEntry, Target: github.Target{Account: "cybermonklabs", Repositories: []string{"cybermonklabs/legion"}}, Clock: clk, Logger: log.Logger(), Metrics: counts})
			if err != nil {
				t.Fatal(err)
			}
			refusing, stop := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				refused.Run(refusing)
			}()
			testwait.Until(t, "the refused request's line", func() (int, bool) {
				n := 0
				for _, line := range log.Lines(t, github.GrantLine, github.KindAnswer) {
					if line["code"] != "granted" {
						n++
					}
				}
				return n, n >= 1
			})
			stop()
			<-stopped

			// first grant
			var first map[string]any
			for _, line := range log.Lines(t, github.GrantLine, github.KindAnswer) {
				if line["code"] == "granted" {
					first = line
					break
				}
			}
			if !slices.Equal(fieldsOf(first), answerFields) {
				t.Fatalf("the answer line holds %v, want %v", fieldsOf(first), answerFields)
			}
			instance, _ := first["instance"].(map[string]any)
			pod, _ := os.Hostname()
			named, _ := first["target"].(map[string]any)
			correlation, _ := first["correlation"].(map[string]any)
			answerIDs, _ := correlation["answer_ids"].([]any)
			grant, _ := first["grant_id"].(string)
			if instance["pod"] != pod || instance["pid"] != float64(os.Getpid()) || first["profile"] != readEntry || first["enrollment"] != cipher.Enrollment ||
				named["account"] != "acme" || !slices.Equal(named["repositories"].([]any), []any{"acme/proofs", "acme/widgets"}) ||
				correlation["request"] == "" || correlation["request_id"] == nil || len(answerIDs) < 2 ||
				first["lifetime_seconds"] != nil || first["replaces"] != nil || first["max_lifetime_seconds"] != nil || grant == "" {
				t.Fatalf("the first grant's line is %v", first)
			}
			stated, err := time.Parse(time.RFC3339Nano, first["expires_at"].(string))
			if err != nil || !stated.Equal(grantExpiry(t, rig, grant)) {
				t.Fatalf("the line gives the end %v, want Cipher's %s", first["expires_at"], grantExpiry(t, rig, grant))
			}
			var lifetime int
			if err := rig.Store.Pool.QueryRow(t.Context(), "select r.lifetime_seconds from grants g join requests r on r.id = g.request_id where g.id = $1", grant).Scan(&lifetime); err != nil || first["grant_lifetime_seconds"] != float64(lifetime) {
				t.Fatalf("the line gives the lifetime %v, want Cipher's %d (%v)", first["grant_lifetime_seconds"], lifetime, err)
			}
			if text := log.Text(); strings.Contains(text, "agent-secrets-placeholder-") || strings.Contains(text, "ghs_") {
				t.Fatal("a line holds a credential or a placeholder of one")
			}

			// a refusal
			for _, line := range log.Lines(t, github.GrantLine, github.KindAnswer) {
				if line["code"] == "granted" {
					continue
				}
				if !slices.Equal(fieldsOf(line), answerFields) || line["code"] != "TARGET_REFUSED" || line["grant_id"] != nil || line["expires_at"] != nil || line["grant_lifetime_seconds"] != nil || line["replaces"] != nil {
					t.Fatalf("the refusal's line is %v, want its code and null for the grant's id, its end, its lifetime and replaces", line)
				}
			}

			// live cadence and one read at a time: the read after the grant served, then one
			// each LiveEvery of the processor's clock while the grant is held.
			testwait.Until(t, "the live read after the grant served", func() (int, bool) {
				n := len(log.Lines(t, github.GrantLine, github.KindLive))
				return n, n >= 1
			})
			for read := 2; read <= 3; read++ {
				clk.AwaitArmedWhere(t, "the next live read", func(armed []time.Time) bool {
					return slices.ContainsFunc(armed, func(at time.Time) bool { return !at.After(clk.Now().Add(github.LiveEvery)) })
				})
				clk.Advance(github.LiveEvery)
				testwait.Until(t, "the next live read", func() (int, bool) {
					n := len(log.Lines(t, github.GrantLine, github.KindLive))
					return n, n >= read
				})
			}
			if most := wire.Most(); most != 1 {
				t.Errorf("%d live reads were in flight at once, want one at a time", most)
			}
			lives := log.Lines(t, github.GrantLine, github.KindLive)
			liveCorrelation, _ := lives[0]["correlation"].(map[string]any)
			if !slices.Equal(fieldsOf(lives[0]), liveFields) || !slices.Contains(liveGrants(lives[0])["acme"], grant) || liveCorrelation["answer_id"] == "" {
				t.Fatalf("the live line is %v, want the served grant under its target and the read's answer id", lives[0])
			}

			// unasked grant: one this process's enrollment holds and did not ask for here.
			unasked, err := cipher.Session.Grant(testwait.Context(t), cipher.Signer, cipherclient.GrantAsk{Entry: readEntry, Targets: []string{"ada/one"}})
			if err != nil {
				t.Fatal(err)
			}
			// ended by Cipher: Cipher revokes the held grant before its end.
			if err := cipher.Session.RevokeGrant(testwait.Context(t), cipher.Signer, grant); err != nil {
				t.Fatal(err)
			}
			clk.Advance(github.LiveEvery)
			ended := testwait.Until(t, "the read that names the revoked grant ended early", func() (map[string]any, bool) {
				for _, line := range log.Lines(t, github.GrantLine, github.KindLive) {
					if slices.Contains(endedEarly(line), grant) {
						return line, true
					}
				}
				return nil, false
			})
			if !slices.Contains(liveGrants(ended)[github.Unknown], unasked.GrantID) || slices.Contains(liveGrants(ended)["acme"], grant) {
				t.Fatalf("the live line is %v, want the unasked grant under the target unknown and the revoked one unlisted", ended)
			}
			testwait.Until(t, "a new grant after the one ended early", func() (string, bool) {
				return "", keeper.Covered() && servedGrant(t, log) != grant
			})

			// moved grant: one moved to another enrollment is named ended early, and a new one asked.
			moved := servedGrant(t, log)
			other, _ := rig.NewSession(t, rig.Operator)
			if _, err := rig.Store.Pool.Exec(t.Context(), "update grants set enrollment_id = $1 where id = $2", other, moved); err != nil {
				t.Fatal(err)
			}
			clk.Advance(github.LiveEvery)
			testwait.Until(t, "the moved grant named ended early and a new one served", func() (string, bool) {
				named := false
				for _, line := range log.Lines(t, github.GrantLine, github.KindLive) {
					named = named || slices.Contains(endedEarly(line), moved)
				}
				return "", named && keeper.Covered() && servedGrant(t, log) != moved
			})
		})
	}
}
