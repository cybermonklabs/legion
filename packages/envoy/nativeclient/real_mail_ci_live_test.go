//go:build natslive

package nativeclient_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type aheadClock struct {
	clock.Clock
	ahead atomic.Int64
}

func (c *aheadClock) Now() time.Time { return c.Clock.Now().Add(time.Duration(c.ahead.Load())) }

func (c *aheadClock) NewTimerAt(at time.Time) clock.Timer { return c.NewTimer(at.Sub(c.Now())) }

type realWebhook struct {
	t       *testing.T
	handler http.Handler
}

func (m *realMail) opensTheWebhook() realWebhook {
	m.t.Helper()
	for _, store := range topology.Declared() {
		if name := store.Name(); name == topology.CICopiesStream || name == topology.CIReceiptsStream {
			config := store.Config()
			config.MaxBytes = 64 << 20
			testnats.CreateStreamOn(m.t, m.admin, config)
		}
	}
	publisher, err := bus.Connect(m.urls, bus.WithEnvironment(testnats.SeedOnly(m.adminSeed)))
	if err != nil {
		m.t.Fatalf("connect the webhook's side: %v", err)
	}
	m.t.Cleanup(func() { bustest.Close(m.t, publisher) })
	unknown := func() int64 { return 0 }
	epoch := func(ctx context.Context) (int64, error) {
		present, _, err := bus.StreamEpochFromLeader(ctx, m.admin, topology.CICopiesStream)
		return present, err
	}
	isFollowed := func(context.Context, string) (bool, error) { return true, nil }
	return realWebhook{m.t, webhook.GitHubHandler("s", "", "", publisher, nil, bodybudget.NewBodyBudget(bodybudget.DefaultBodyBudget, nil),
		webhook.WithCICopies(true, unknown, epoch), webhook.WithCISessionFollowers(isFollowed))}
}

func (w realWebhook) hearsOfAJob(number int) (summary, kept string) {
	w.t.Helper()
	kept = fmt.Sprintf(`{"action":"completed","repository":{"full_name":"acme/widgets"},"workflow_job":{"id":%d,"run_id":7,"run_attempt":1,"head_sha":%q,"status":"completed","conclusion":"success"}}`, number, strings.Repeat("6", 40))
	body := strings.Replace(kept, `"run_id"`, fmt.Sprintf(`"name":"job %d","run_id"`, number), 1)
	signature := hmac.New(sha256.New, []byte("s"))
	signature.Write([]byte(body))
	request := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(body))
	request.Header.Set("X-GitHub-Delivery", fmt.Sprint("delivery-", number))
	request.Header.Set("X-GitHub-Event", "workflow_job")
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(signature.Sum(nil)))
	answer := httptest.NewRecorder()
	w.handler.ServeHTTP(answer, request)
	if answer.Code != http.StatusOK {
		w.t.Fatalf("the webhook answers the job %d with %d: %s", number, answer.Code, answer.Body)
	}
	return fmt.Sprintf("workflow_job completed acme/widgets: job %d run 7 completed/success", number), kept
}

func TestRealMailService_BringsACIEventInFullAndItsReferenceWhileItsStoreIsSilent(t *testing.T) {
	t.Parallel()
	m := startRealMail(t, native.TokenMemberFull)
	github := m.opensTheWebhook()
	p := m.program(m.mine)
	now := &aheadClock{Clock: clock.Real()}
	p.config.Clock = now
	p.startsNew("notifications.github.acme.widgets.ci.>")

	var items []string
	for _, number := range []int{51, 52} {
		full, kept := github.hearsOfAJob(number)
		items = append(items, "CI receipt", full)
		p.gets(items...)
		if got := p.item(full).Item.Mail.Message; got.CIEvent != nil || got.Envelope.Payload != kept {
			t.Errorf("the host got the event as %+v with the reason %+v, want the text that the webhook keeps of it: %s", got.Envelope, got.CIEvent, kept)
		}
	}

	silent := m.between.Withhold("$JS.API.STREAM.MSG.GET."+topology.CICopiesStream, "")
	github.hearsOfAJob(53)
	testwait.Receive(t, "the service to ask the silent store for the third event", silent.Held())
	m.writesTo(mySession, "behind the event")
	now.ahead.Store(int64(30 * time.Second))
	p.gets(append(items, "CI receipt", "CI copy reference", "behind the event")...)
	if got, want := p.host.events(), []string{"53 acme/widgets completed unavailable"}; !slices.Equal(got, want) {
		t.Errorf("the host hears %q of the events without their text, want %q", got, want)
	}
}
