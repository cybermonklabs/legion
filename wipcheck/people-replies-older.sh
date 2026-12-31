#!/usr/bin/env bash
# people-replies-older.sh COMMIT: the listener and Dispatch of COMMIT and of the tree on one server, one after the other and back, with messages stored all the time
set -uo pipefail
export GOMAXPROCS=8
x=$(mktemp -d)
git worktree add -q --detach "$x/older" "$1" || exit 1
go -C "$x/older/packages/envoy" build -tags testhooks -o "$x/older-listener" ./cmd/listener && go -C "$x/older/packages/envoy" build -tags testhooks -o "$x/older-dispatch" ./cmd/dispatch; rc=$?
printf 'REPLIES_OLDER_BUILD_EXIT %d of %s\n' "$rc" "$(git -C "$x/older" rev-parse HEAD)"; [ "$rc" = 0 ] || exit 1
export OLDER_LISTENER="$x/older-listener" OLDER_DISPATCH="$x/older-dispatch"
cat > packages/envoy/cmd/listener/zz_replies_older_test.go <<'GO'
package main

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOlderListenerBesideThisOne(t *testing.T) {
	const machine = "older-beside"
	uri := testnats.URL(t)
	listenertest.Provision(t, uri, nil)
	publisher := connectStreamOwner(t, uri)
	this, older := cmdtest.Build(t, "envoy-listener"), os.Getenv("OLDER_LISTENER")
	durable := bus.ListenerDurable(machine)
	read := func() *natsgo.ConsumerInfo {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
		if err != nil {
			t.Fatalf("read the durable: %v", err)
		}
		return info
	}
	start := func(who, binary string) *listenerProcess {
		p := startListenerProcessAsIs(t, binary, uri, machine)
		t.Logf("started %s", who)
		return p
	}
	first := start("the older release", older)
	first.waitHealthy(t)
	stop, stored, last := make(chan struct{}), 0, uint64(0)
	var storing sync.WaitGroup
	var mu sync.Mutex
	storing.Go(func() {
		for n := 0; ; n++ {
			subject := contracts.LegacyAgentSubject(fmt.Sprintf("ses_older_%d", n))
			ack, err := publisher.JS().Publish(subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, fmt.Sprintf("older-%d", n))))
			if err != nil {
				t.Errorf("store message %d: %v", n, err)
				return
			}
			mu.Lock()
			stored, last = n+1, ack.Sequence
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	})
	reached := func(what, prefix string) {
		mu.Lock()
		want := last
		mu.Unlock()
		info := testwait.Until(t, what+" to acknowledge what was stored", func() (*natsgo.ConsumerInfo, bool) {
			info := read()
			return info, info.PushBound && info.AckFloor.Stream > want && strings.HasPrefix(info.Config.DeliverSubject, prefix)
		})
		t.Logf("REPLIES_OLDER listener, %s: the durable delivers to %s, acknowledged up to %d, made %s", what, info.Config.DeliverSubject, info.AckFloor.Stream, info.Created.Format(time.RFC3339Nano))
	}
	const named = "_INBOX_envoy.listener." + machine + ".notifications."
	reached("the older release alone", "_INBOX.")
	next := start("this release beside it", this)
	reached("the older release beside this one", "_INBOX.")
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	reached("this release after the older one ended", named)
	next.waitHealthy(t)
	back := start("the older release again", older)
	reached("this release beside the older one", named)
	next.Terminate(t)
	next.WaitExit(t, "SIGTERM")
	reached("the older release after the way back", "_INBOX")
	back.waitHealthy(t)
	close(stop)
	storing.Wait()
	info := testwait.Until(t, "every stored message to be acknowledged", func() (*natsgo.ConsumerInfo, bool) {
		info := read()
		return info, info.AckFloor.Stream >= last && info.NumPending == 0 && info.NumAckPending == 0
	})
	t.Logf("REPLIES_OLDER listener: %d messages stored, the last at %d; acknowledged up to %d, %d deliveries, %d waiting, at %s", stored, last, info.AckFloor.Stream, info.Delivered.Consumer, info.NumPending+uint64(info.NumAckPending), info.Config.DeliverSubject)
}
GO
cat > packages/envoy/cmd/dispatch/zz_replies_older_test.go <<'GO'
package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheOlderDispatchBesideThisOne(t *testing.T) {
	database := storetest.Open(t)
	seedDeliverySettings(t, database)
	_, natsURL := multiprocessNATS(t)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		at := time.Now().UTC().Format(time.RFC3339)
		switch {
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token":"ghs_older","expires_at":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case strings.HasSuffix(r.URL.Path, "/installation"):
			_, _ = io.WriteString(w, `{"id":1,"app_slug":"multiprocess","account":{"login":"acme"}}`)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/deploy/pulls/") && strings.Count(r.URL.Path, "/") == 5:
			n := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			_, _ = fmt.Fprintf(w, `{"number":%[1]s,"state":"open","title":"t","body":"","user":{"login":"octocat"},"head":{"ref":"b%[1]s","sha":"%040[1]s","repo":{"full_name":"acme/deploy"}},"base":{"ref":"main","repo":{"full_name":"acme/deploy"}},"created_at":%[2]q,"updated_at":%[2]q}`, n, at)
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			_, _ = io.WriteString(w, `{"total_count":0,"jobs":[]}`)
		default:
			_, _ = io.WriteString(w, "[]")
		}
	}))
	t.Cleanup(github.Close)
	app := githubAppEnv(t, github.URL)
	start := func(binary string) *dispatchProcess {
		return startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{NATSURL: natsURL, SigningKey: multiprocessSigningKey, Env: app, Binary: binary})
	}
	publisher := connectEventPublisher(t, natsURL)
	durables := []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable}
	older := os.Getenv("OLDER_DISPATCH")
	first := start(older)
	first.waitHealthy(t)
	bound := func(what, prefix string, tokens int) {
		for _, durable := range durables {
			info := testwait.Until(t, what+" to hold "+durable, func() (*natsgo.ConsumerInfo, bool) {
				info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
				if err != nil {
					return nil, false
				}
				return info, info.PushBound && strings.HasPrefix(info.Config.DeliverSubject, prefix) && strings.Count(info.Config.DeliverSubject, ".") == tokens
			})
			t.Logf("REPLIES_OLDER dispatch, %s: %s delivers to %s, acknowledged up to %d", what, durable, info.Config.DeliverSubject, info.AckFloor.Stream)
		}
	}
	bound("the older release alone", "_INBOX.", 1)
	stop := make(chan struct{})
	var storing sync.WaitGroup
	stored := 0
	storing.Go(func() {
		for {
			stored++
			n := fmt.Sprint(1000 + stored)
			publishGitHubEvent(t, publisher, contracts.GithubResourceSubject("acme", "deploy", "pr", n), map[string]string{
				"kind": "pr", "action": "opened", "repo": "acme/deploy", "number": n, "author": "octocat", "head_repo": "acme/deploy", "head_ref": "b" + n, "head_sha": fmt.Sprintf("%040d", stored),
			})
			publishGitHubEvent(t, publisher, "notifications.github.acme.deploy.job."+n+".completed", map[string]string{
				"kind": "job", "repo": "acme/deploy", "run_id": n, "job_id": "1", "name": "production", "status": "completed", "conclusion": "success",
			})
			select {
			case <-stop:
				return
			case <-time.After(200 * time.Millisecond):
			}
		}
	})
	next := start("")
	next.waitHealthy(t)
	bound("the older release beside this one", "_INBOX.", 1)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	bound("this release after the older one ended", "_INBOX.notifications.", 2)
	back := start(older)
	back.waitHealthy(t)
	bound("this release beside the older one", "_INBOX.notifications.", 2)
	next.Terminate(t)
	next.WaitExit(t, "SIGTERM")
	bound("the older release after the way back", "_INBOX.", 1)
	close(stop)
	storing.Wait()
	for _, durable := range durables {
		waitForDurableDrained(t, back.Output.String, publisher.JS(), durable, "after the way back")
	}
	var known int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from delivery_pull_requests where number > 1000`).Scan(&known); err != nil {
		t.Logf("REPLIES_OLDER dispatch: count the pull requests: %v", err)
	}
	t.Logf("REPLIES_OLDER dispatch: %d pull request and %d job messages stored, none waiting; %d pull requests recorded", stored, stored, known)
}
GO
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 20m -run '^TestTheOlderListenerBesideThisOne$' ./cmd/listener/ > "$x/l.log" 2>&1; l=$?
go -C packages/envoy test -tags testhooks -count=1 -v -timeout 20m -run '^TestTheOlderDispatchBesideThisOne$' ./cmd/dispatch/ > "$x/d.log" 2>&1; d=$?
grep -hE 'REPLIES_OLDER|^ *--- |^(ok|FAIL|panic)|zz_replies_older_test\.go:[0-9]+:|^#|\.go:[0-9]+:[0-9]+:' "$x/l.log" "$x/d.log" | cut -c1-420
echo "REPLIES_OLDER_EXIT listener $l dispatch $d"; [ "$l$d" = 00 ]
