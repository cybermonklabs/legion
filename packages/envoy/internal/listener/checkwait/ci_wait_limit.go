package checkwait

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/listener/answer"
	"github.com/sjawhar/envoy/internal/listener/callers"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	checkWaitHubShare        = bus.StreamMaxConsumers / 8
	checkWaitListenersPerHub = 6
	checkWaitMaxPerListener  = checkWaitHubShare / checkWaitListenersPerHub
	checkWaitMaxPerCaller    = checkWaitMaxPerListener / 4
	checkWaitRetryAfter      = 10 * time.Second
)

type checkWaitLimits struct {
	perCaller, perListener int

	mu      sync.Mutex
	callers map[string]int
	open    int
}

func newCheckWaitLimits(perCaller, perListener int) *checkWaitLimits {
	return &checkWaitLimits{perCaller: perCaller, perListener: perListener, callers: map[string]int{}}
}

func (l *checkWaitLimits) admit(caller string) (release func(), status int, refusal listenerwire.APIError) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.callers[caller] >= l.perCaller {
		return nil, http.StatusTooManyRequests, listenerwire.APIError{Code: listenerwire.CodeCheckWaitsCallerFull,
			Error: "this token's person or service already holds the most check waits this listener serves one; ask again after Retry-After"}
	}
	if l.open >= l.perListener {
		return nil, http.StatusServiceUnavailable, listenerwire.APIError{Code: listenerwire.CodeCheckWaitsFull,
			Error: "this listener holds the most check waits it serves; ask again after Retry-After"}
	}
	l.callers[caller]++
	l.open++
	var once sync.Once
	return func() { once.Do(func() { l.release(caller) }) }, 0, listenerwire.APIError{}
}

func (l *checkWaitLimits) release(caller string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.open--
	if l.callers[caller]--; l.callers[caller] == 0 {
		delete(l.callers, caller)
	}
}

func refuseCheckWait(w http.ResponseWriter, status int, refusal listenerwire.APIError) {
	w.Header().Set("Retry-After", strconv.Itoa(int(checkWaitRetryAfter/time.Second)))
	answer.JSON(w, status, refusal)
}

func releaseOnceGone(client *bus.Client, name string, settles time.Time, release func()) {
	time.AfterFunc(max(checkWaitRetryAfter, time.Until(settles)), func() {
		select {
		case <-client.Stopped():
			return
		default:
		}
		if checkWaitConsumerGone(client, name) {
			release()
			return
		}
		releaseOnceGone(client, name, time.Time{}, release)
	})
}

func checkWaitCreateMadeNothing(err error) bool {
	var answer *jetstream.APIError
	if errors.As(err, &answer) {
		return answer.ErrorCode == jetstream.JSErrCodeMaximumConsumersLimit
	}
	return errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, bus.ErrUnsent) || bus.RequestUnsent(err)
}

func checkWaitCreateUnanswered(err error) bool {
	var answer *jetstream.APIError
	if errors.As(err, &answer) {
		return answer.Code >= http.StatusInternalServerError
	}
	return !checkWaitCreateMadeNothing(err)
}

func checkWaitConsumerGone(client *bus.Client, name string) bool {
	deleting, cancelDelete := context.WithTimeout(context.Background(), checkWaitCleanupTimeout)
	defer cancelDelete()
	if client.DeleteNotificationConsumer(deleting, name) == nil {
		return true
	}
	reading, cancelRead := context.WithTimeout(context.Background(), checkWaitCleanupTimeout)
	defer cancelRead()
	missing, err := client.NotificationConsumerMissing(reading, name)
	return err == nil && missing
}

func checkWaitCaller(r *http.Request) string {
	admission := callers.AdmissionOf(r)
	if admission.Broker != nil {
		return checkWaitCallerKey(*admission.Broker)
	}
	if admission.Principal != "" {
		return checkWaitCallerKey(ciphertoken.Caller{Service: admission.Principal})
	}
	return ""
}

func checkWaitCallerKey(caller ciphertoken.Caller) string {
	if caller.Person != "" {
		return "person " + caller.Person
	}
	return "service " + caller.Service
}
