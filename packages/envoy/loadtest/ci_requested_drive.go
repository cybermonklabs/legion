package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type crSchemaRecord struct {
	Helper     string    `json:"helper"`
	MigratedAt time.Time `json:"migrated_at"`
	Applied    int64     `json:"applied_versions"`
	Newest     int64     `json:"newest_version"`
}

func crMigrate(ctx context.Context, dsn string) (crSchemaRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	database, err := store.Open(ctx, dsn)
	if err != nil {
		return crSchemaRecord{}, fmt.Errorf("open the fixture database to migrate it: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return crSchemaRecord{}, fmt.Errorf("migrate the fixture database: %w", err)
	}
	r := crSchemaRecord{Helper: "store.Open and (*store.Store).Migrate, in loadgen, with no Dispatch process", MigratedAt: time.Now().UTC()}
	if err := database.Pool.QueryRow(ctx, `select count(*), coalesce(max(version), 0) from schema_migrations`).Scan(&r.Applied, &r.Newest); err != nil {
		return r, fmt.Errorf("read the fixture database's migrations: %w", err)
	}
	return r, nil
}

func (in crInputs) seededKind(i int) crHeadKind {
	switch {
	case i < in.EmptySeededHeads:
		return crKindEmpty
	case i-in.EmptySeededHeads < in.FailingSeededHeads:
		return crKindFailing
	case i < in.UnreadHeads:
		return crKindUnread
	case i < in.UnreadHeads+in.PreparedHeads:
		return crKindPrepared
	}
	return crKindStamped
}

func crSeedHeads(ctx context.Context, dsn string, fake *crFake, in crInputs) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer conn.Close(context.Background())
	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(context.Background())
	at := time.Now().UTC()
	for i := range in.OpenHeads {
		number := i + 1
		sha := crHeadSHA(number)
		kind := in.seededKind(i)
		var stamp any = sha
		if i < in.UnreadHeads {
			stamp = nil
		}
		if kind != crKindPrepared {
			fake.register(crNewHead(kind, number, sha, in.shape(), at))
		}
		_, err := tx.Exec(ctx, `insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, title, url, event_at, ci_read_sha)
			values ($1, $2, $3, $4, 'main', 'open', 'synthetic CI head', $5, $6, $7)`,
			crOwner+"/"+crRepo, number, sha, "ci-requested/"+strconv.Itoa(number),
			crHTMLBase+"/pull/"+strconv.Itoa(number), at.Add(-24*time.Hour).Add(time.Duration(i)*time.Second), stamp)
		if err != nil {
			return fmt.Errorf("seed head %d: %w", number, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	var open, unread, stamped int
	err = conn.QueryRow(ctx, `select count(*),
		count(*) filter (where ci_read_sha is distinct from head_sha),
		count(*) filter (where ci_read_sha is not distinct from head_sha)
		from pull_request_heads where state='open' and head_sha<>''`).Scan(&open, &unread, &stamped)
	if err != nil {
		return err
	}
	if open != in.OpenHeads || unread != in.UnreadHeads || stamped != in.StampedHeads {
		return fmt.Errorf("seed counts open/unread/stamped = %d/%d/%d, wanted %d/%d/%d", open, unread, stamped, in.OpenHeads, in.UnreadHeads, in.StampedHeads)
	}
	return nil
}

func crHeadSHA(number int) string {
	sum := sha256.Sum256([]byte("ci-requested-fixture:" + strconv.Itoa(number)))
	return hex.EncodeToString(sum[:])[:40]
}

type crArrival struct {
	Scheduled  time.Time `json:"scheduled"`
	Started    time.Time `json:"started"`
	Finished   time.Time `json:"finished"`
	Number     int       `json:"number"`
	SHA        string    `json:"sha"`
	Kind       string    `json:"kind"`
	LatenessMs float64   `json:"lateness_ms"`
	Error      string    `json:"error,omitempty"`
}

type crWebhookLine struct {
	T        time.Time `json:"t"`
	Done     time.Time `json:"done"`
	Delivery string    `json:"delivery"`
	SHA      string    `json:"sha"`
	Event    string    `json:"event"`
	Status   int       `json:"status"`
	Error    string    `json:"error,omitempty"`
}

type crPlannedHead struct {
	at     time.Time
	kind   crHeadKind
	number int
}

const (
	crWarmArrivalBase     = 1_000_000
	crColdPreparationBase = 2_000_000
	crColdArrivalBase     = 3_000_000
)

func crPreparationPlan(t0 time.Time, first, last time.Duration, in crInputs) []crPlannedHead {
	plan := make([]crPlannedHead, in.PreparedHeads)
	var step time.Duration
	if in.PreparedHeads > 1 {
		step = (first - last) / time.Duration(in.PreparedHeads-1)
	}
	for k := range plan {
		plan[k] = crPlannedHead{at: t0.Add(-first + time.Duration(k)*step), kind: crKindPrepared, number: in.UnreadHeads + k + 1}
	}
	return plan
}

func crColdPreparationPlan(from time.Time, step time.Duration, in crInputs) []crPlannedHead {
	plan := make([]crPlannedHead, in.PreparedHeads)
	for k := range plan {
		plan[k] = crPlannedHead{at: from.Add(time.Duration(k) * step), kind: crKindPrepared, number: crColdPreparationBase + k}
	}
	return plan
}

func crArrivalPlan(start, end time.Time, in crInputs, base int) []crPlannedHead {
	var plan []crPlannedHead
	for _, row := range []struct {
		kind crHeadKind
		rate float64
	}{
		{crKindSettled, in.VerifyHeadsPerHour}, {crKindWithheld, in.ReadHeadsPerHour},
		{crKindEmpty, in.EmptyPushedPerHour}, {crKindFailing, in.FailingPushedPerHour},
	} {
		if row.rate <= 0 {
			continue
		}
		interval := crArrivalInterval(row.rate, end.Sub(start))
		for at := start; at.Before(end); at = at.Add(interval) {
			plan = append(plan, crPlannedHead{at: at, kind: row.kind})
		}
	}
	sort.SliceStable(plan, func(i, j int) bool { return plan[i].at.Before(plan[j].at) })
	for i := range plan {
		plan[i].number = base + i
	}
	return plan
}

func crArrivalInterval(rate float64, length time.Duration) time.Duration {
	if interval := float64(time.Hour) / rate; interval < float64(length) {
		return time.Duration(interval)
	}
	return length
}

func crPlanRange(plan []crPlannedHead) [2]int {
	if len(plan) == 0 {
		return [2]int{}
	}
	return [2]int{plan[0].number, plan[len(plan)-1].number}
}

func crDrive(ctx context.Context, fake *crFake, listener, secret string, in crInputs, plan []crPlannedHead,
	concurrency int, maxLate time.Duration, arrivals, webhooks *crJSONL) error {
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	errs := make(chan error, 1)
	note := func(err error) {
		select {
		case errs <- err:
		default:
		}
	}
	for _, item := range plan {
		if !sleepUntil(ctx, item.at) {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func(item crPlannedHead) {
			defer wg.Done()
			defer func() { <-sem }()
			a := crArrival{Scheduled: item.at, Number: item.number, SHA: crHeadSHA(item.number), Kind: string(item.kind)}
			defer func() {
				arrivals.write(func(at time.Time) any {
					a.Finished = at
					return a
				})
			}()
			fake.register(crNewHead(item.kind, item.number, a.SHA, in.shape(), time.Now().UTC()))
			a.Started = time.Now().UTC()
			a.LatenessMs = float64(a.Started.Sub(item.at)) / float64(time.Millisecond)
			if a.Started.Sub(item.at) > maxLate {
				a.Error = fmt.Sprintf("arrival's first webhook started %s late, over -max-arrival-lateness %s", a.Started.Sub(item.at), maxLate)
				note(fmt.Errorf("head %d: %s", item.number, a.Error))
				return
			}
			var answered func(at time.Time)
			if item.kind.withheld() {
				answered = func(at time.Time) {
					wg.Add(1)
					go func() {
						defer wg.Done()
						if !sleepUntil(ctx, at.Add(in.WithheldCompleteAfter)) {
							return
						}
						if err := fake.complete(a.SHA); err != nil {
							note(err)
						}
					}()
				}
			}
			if err := crSendHead(ctx, fake, listener, secret, a.SHA, webhooks, answered); err != nil {
				a.Error = err.Error()
				note(err)
			}
		}(item)
		select {
		case err := <-errs:
			wg.Wait()
			return err
		default:
		}
	}
	wg.Wait()
	select {
	case err := <-errs:
		return err
	default:
		return ctx.Err()
	}
}

func crSendHead(ctx context.Context, fake *crFake, listener, secret, sha string, out *crJSONL, answered func(at time.Time)) error {
	deliveries, err := fake.deliveriesOf(sha)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 20 * time.Second}
	for i, delivery := range deliveries {
		line := crWebhookLine{T: time.Now().UTC(), SHA: sha, Event: delivery.Event, Delivery: fmt.Sprintf("ci-requested-%s-%d", sha, i)}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(delivery.Body)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, listener+"/webhook/github", bytes.NewReader(delivery.Body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-GitHub-Event", delivery.Event)
		req.Header.Set("X-GitHub-Delivery", line.Delivery)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
		req.Header.Set("X-GitHub-Hook-Installation-Target-ID", strconv.Itoa(crAppID))
		resp, err := client.Do(req)
		at, write := out.event()
		if err == nil {
			line.Status = resp.StatusCode
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		} else {
			line.Error = err.Error()
		}
		if err == nil && line.Status == http.StatusOK && i == len(deliveries)-1 && answered != nil {
			answered(at)
		}
		write(func(at time.Time) any {
			line.Done = at
			return line
		})
		if err != nil {
			return fmt.Errorf("webhook %s: %w", line.Delivery, err)
		}
		if line.Status != http.StatusOK {
			return fmt.Errorf("webhook %s: HTTP %d (no retry)", line.Delivery, line.Status)
		}
	}
	return nil
}
