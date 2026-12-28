package envoyload

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	mathrand "math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SignGitHubDelivery signs the exact body with GitHub's SHA-256 header format.
func SignGitHubDelivery(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// SignSlackDelivery signs v0:<Unix seconds>:<body>, as the Slack handler verifies it.
func SignSlackDelivery(secret string, ts time.Time, body []byte) (timestampHeader, signatureHeader string) {
	timestampHeader = strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = io.WriteString(mac, "v0:"+timestampHeader+":")
	_, _ = mac.Write(body)
	return timestampHeader, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// ReplayConfig supplies the listener, this run's secrets and its offered schedule.
// Now and Sleep must use the same clock and permit concurrent calls to Now.
// Nil uses the real clock and a cancellable timer.
// The seed determines the fixture order and which deliveries use the foreign secret.
type ReplayConfig struct {
	BaseURL            string
	GitHubSecret       string
	SlackSecret        string
	ForeignSecret      string
	ForeignSecretCount int
	RatePerSec         float64
	Duration           time.Duration
	Seed               int64
	Client             *http.Client
	Now                func() time.Time
	Sleep              func(context.Context, time.Duration) error
}

// ReplayDeliveryRecord is the answer to one attempted delivery. A transport failure, an answer
// that broke off before its end among them, has Status zero and Err set; HTTP failures retain
// their actual status. ScheduledAt is when the replay's schedule had the delivery due, SentAt the
// time just before its request, from which LatencyMs counts, and SignedAt the time a Slack
// delivery's signature names, zero for a GitHub delivery, whose signature names none.
type ReplayDeliveryRecord struct {
	Route         string    `json:"route"`
	Event         string    `json:"event"`
	Action        string    `json:"action,omitempty"`
	DeliveryID    string    `json:"delivery_id"`
	ForeignSecret bool      `json:"foreign_secret"`
	ScheduledAt   time.Time `json:"scheduled_at"`
	SignedAt      time.Time `json:"signed_at,omitzero"`
	SentAt        time.Time `json:"sent_at"`
	LatencyMs     float64   `json:"latency_ms"`
	Status        int       `json:"status"`
	Err           string    `json:"err,omitempty"`
}

// ReplayResult retains every answer, including the planted invalid signatures.
// AchievedRatePerSec is the rate of the sends alone: those after the first, over the time from the
// first send to the last. It is zero for fewer than two sends, which show no rate.
type ReplayResult struct {
	CorpusName            string                 `json:"corpus_name"`
	RatePerSec            float64                `json:"rate_per_s"`
	Sent                  int                    `json:"sent"`
	ForeignSecretSent     int                    `json:"foreign_secret_sent"`
	Deliveries            []ReplayDeliveryRecord `json:"deliveries"`
	ByStatus              map[int]int            `json:"by_status"`
	ByRoute               map[string]int         `json:"by_route"`
	ForeignSecret401Count int                    `json:"foreign_secret_401_count"`
	AchievedRatePerSec    float64                `json:"achieved_rate_per_s"`
	LatencySummary        LatencySummary         `json:"latency_summary"`
}

// ReplayCorpus verifies the complete corpus before making any request. It cycles
// through a seeded fixture permutation at offsets i/rate in [0, Duration), never
// adding request latency to the next scheduled offset. Requests run concurrently
// so a slow response does not stop the pacer. All answers are collected before return.
func ReplayCorpus(ctx context.Context, corpusDir string, cfg ReplayConfig) (ReplayResult, error) {
	manifest, files, err := LoadAndVerifyCorpus(corpusDir)
	if err != nil {
		return ReplayResult{}, err
	}
	base, err := url.Parse(cfg.BaseURL)
	if err != nil || base.Host == "" || (base.Scheme != "http" && base.Scheme != "https") || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return ReplayResult{}, errors.New("replay: BaseURL must be an HTTP(S) listener URL without credentials, query or fragment")
	}
	if math.IsNaN(cfg.RatePerSec) || math.IsInf(cfg.RatePerSec, 0) || cfg.RatePerSec <= 0 || cfg.RatePerSec > float64(time.Second) || cfg.Duration <= 0 {
		return ReplayResult{}, errors.New("replay: RatePerSec must be positive and at most 1e9, and Duration must be positive")
	}
	total := math.Ceil(cfg.RatePerSec * cfg.Duration.Seconds())
	if total >= float64(int(^uint(0)>>1)) {
		return ReplayResult{}, errors.New("replay: delivery count exceeds the integer range")
	}
	count := int(total)
	if cfg.ForeignSecretCount < 0 || cfg.ForeignSecretCount > count {
		return ReplayResult{}, fmt.Errorf("replay: ForeignSecretCount must be between 0 and %d", count)
	}
	for _, delivery := range manifest.Deliveries {
		switch delivery.Route {
		case "/webhook/github":
			if cfg.GitHubSecret == "" {
				return ReplayResult{}, errors.New("replay: GitHubSecret is required for GitHub deliveries")
			}
		case "/webhook/slack":
			if cfg.SlackSecret == "" {
				return ReplayResult{}, errors.New("replay: SlackSecret is required for Slack deliveries")
			}
		default:
			return ReplayResult{}, fmt.Errorf("replay: unsupported route %q", delivery.Route)
		}
	}
	if cfg.ForeignSecretCount > 0 && (cfg.ForeignSecret == "" || cfg.ForeignSecret == cfg.GitHubSecret || cfg.ForeignSecret == cfg.SlackSecret) {
		return ReplayResult{}, errors.New("replay: ForeignSecret must be nonempty and different from this run's secrets")
	}
	bodies := make([][]byte, len(manifest.Deliveries))
	for i, delivery := range manifest.Deliveries {
		bodies[i] = files[delivery.BodyFile]
	}
	files = nil
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepContext
	}
	client := *httpClientOr(cfg.Client)
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	rng := mathrand.New(mathrand.NewPCG(uint64(cfg.Seed), 0))
	order := rng.Perm(len(manifest.Deliveries))
	result := ReplayResult{
		CorpusName: manifest.Name, RatePerSec: cfg.RatePerSec,
		Deliveries: make([]ReplayDeliveryRecord, count),
		ByStatus:   make(map[int]int), ByRoute: make(map[string]int),
	}
	var workers sync.WaitGroup
	start := cfg.Now()
	finish := func(err error) (ReplayResult, error) {
		workers.Wait()
		result.Deliveries = result.Deliveries[:result.Sent]
		latencies := make([]float64, 0, result.Sent)
		var first, last time.Time
		for _, record := range result.Deliveries {
			if first.IsZero() || record.SentAt.Before(first) {
				first = record.SentAt
			}
			if record.SentAt.After(last) {
				last = record.SentAt
			}
			result.ByStatus[record.Status]++
			result.ByRoute[record.Route]++
			latencies = append(latencies, record.LatencyMs)
			if record.ForeignSecret && record.Status == http.StatusUnauthorized {
				result.ForeignSecret401Count++
			}
		}
		if elapsed := last.Sub(first).Seconds(); elapsed > 0 {
			result.AchievedRatePerSec = float64(result.Sent-1) / elapsed
		}
		result.LatencySummary = latencySummary(latencies)
		return result, err
	}
	foreignLeft := cfg.ForeignSecretCount
	for i := range count {
		due := start.Add(time.Duration(float64(i) / cfg.RatePerSec * float64(time.Second)))
		if err := cfg.Sleep(ctx, max(time.Duration(0), due.Sub(cfg.Now()))); err != nil {
			return finish(err)
		}
		if err := ctx.Err(); err != nil {
			return finish(err)
		}
		deliveryIndex := order[i%len(order)]
		delivery := manifest.Deliveries[deliveryIndex]
		foreign := rng.IntN(count-i) < foreignLeft
		if foreign {
			foreignLeft--
		}
		record := ReplayDeliveryRecord{
			Route: delivery.Route, Event: delivery.Event, Action: delivery.Action,
			DeliveryID: rand.Text(), ForeignSecret: foreign, ScheduledAt: due,
		}
		body := bodies[deliveryIndex]
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(cfg.BaseURL, "/")+delivery.Route, bytes.NewReader(body))
		if err != nil {
			return finish(err)
		}
		for key, value := range delivery.Headers {
			req.Header.Set(key, value)
		}
		for _, header := range []string{"X-Hub-Signature-256", "X-GitHub-Delivery", "X-Slack-Request-Timestamp", "X-Slack-Signature"} {
			req.Header.Del(header)
		}
		secret := cfg.GitHubSecret
		if delivery.Route == "/webhook/slack" {
			secret = cfg.SlackSecret
		}
		if foreign {
			secret = cfg.ForeignSecret
			result.ForeignSecretSent++
		}
		if delivery.Route == "/webhook/github" {
			req.Header.Set("X-GitHub-Delivery", record.DeliveryID)
			if delivery.Event != "" {
				req.Header.Set("X-GitHub-Event", delivery.Event)
			}
			req.Header.Set("X-Hub-Signature-256", SignGitHubDelivery(secret, body))
		} else {
			record.SignedAt = cfg.Now()
			ts, signature := SignSlackDelivery(secret, record.SignedAt, body)
			req.Header.Set("X-Slack-Request-Timestamp", ts)
			req.Header.Set("X-Slack-Signature", signature)
		}
		workers.Add(1)
		result.Sent++
		go func(index int, record ReplayDeliveryRecord, req *http.Request) {
			defer workers.Done()
			record.SentAt = cfg.Now()
			response, err := client.Do(req)
			if err == nil {
				_, readErr := io.Copy(io.Discard, response.Body)
				if err = errors.Join(readErr, response.Body.Close()); err == nil {
					record.Status = response.StatusCode
				} else {
					err = fmt.Errorf("the answer %d broke off: %w", response.StatusCode, err)
				}
			}
			record.LatencyMs = float64(cfg.Now().Sub(record.SentAt)) / float64(time.Millisecond)
			if err != nil {
				record.Err = err.Error()
			}
			result.Deliveries[index] = record
		}(i, record, req)
	}
	if err := cfg.Sleep(ctx, max(time.Duration(0), start.Add(cfg.Duration).Sub(cfg.Now()))); err != nil {
		return finish(err)
	}
	return finish(nil)
}

func sleepContext(ctx context.Context, wait time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if wait <= 0 {
		return nil
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
