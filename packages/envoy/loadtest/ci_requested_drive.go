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
)

// Seed only real head rows. In-memory reconcile retry maps cannot be seeded through an external
// interface: reading these unmarked heads makes the real reconcile hold them on its own schedule.
// The historical heads_held range is a reference, never a listener waiting-record count.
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
		kind := crKindStamped
		var stamp any = sha
		if i < in.UnreadHeads {
			kind, stamp = crKindUnread, nil
		}
		fake.register(crNewHead(kind, number, sha, in.shape(), at), at)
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

// A deterministic open-loop schedule, identical between arms. Driving begins before measured T0:
// real unfinished webhooks need ten real quiet minutes before the listener asks for read requests.
func crArrivalPlan(start, end time.Time, in crInputs) []crPlannedHead {
	var plan []crPlannedHead
	for _, row := range []struct {
		kind crHeadKind
		rate float64
	}{
		{crKindSettled, in.VerifyHeadsPerHour}, {crKindWithheld, in.ReadHeadsPerHour},
	} {
		interval := time.Duration(float64(time.Hour) / row.rate)
		for at := start; at.Before(end); at = at.Add(interval) {
			plan = append(plan, crPlannedHead{at: at, kind: row.kind})
		}
	}
	sort.SliceStable(plan, func(i, j int) bool { return plan[i].at.Before(plan[j].at) })
	for i := range plan {
		plan[i].number = 1_000_000 + i
	}
	return plan
}

func crDrive(ctx context.Context, fake *crFake, listener, secret string, in crInputs, start, end time.Time,
	concurrency int, maxLate time.Duration, arrivals, webhooks *crJSONL) error {
	plan := crArrivalPlan(start, end, in)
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
			a := crArrival{Scheduled: item.at, Started: time.Now().UTC(), Number: item.number, SHA: crHeadSHA(item.number), Kind: string(item.kind)}
			a.LatenessMs = float64(a.Started.Sub(item.at)) / float64(time.Millisecond)
			defer func() { a.Finished = time.Now().UTC(); arrivals.write(a) }()
			if a.Started.Sub(item.at) > maxLate {
				a.Error = fmt.Sprintf("arrival started %s late, over -max-arrival-lateness %s", a.Started.Sub(item.at), maxLate)
				note(fmt.Errorf("head %d: %s", item.number, a.Error))
				return
			}
			fake.register(crNewHead(item.kind, item.number, a.SHA, in.shape(), a.Started), a.Started)
			if err := crSendHead(ctx, fake, listener, secret, a.SHA, webhooks); err != nil {
				a.Error = err.Error()
				note(err)
				return
			}
			if item.kind == crKindWithheld {
				// From the actual last delivery, not the plan time. No production timestamp or
				// quiet/episode constant is changed, and no read request is written by this driver.
				if !sleepUntil(ctx, time.Now().Add(in.WithheldCompleteAfter)) {
					return
				}
				if err := fake.complete(a.SHA, time.Now().UTC()); err != nil {
					note(err)
				}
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

// Same signature and headers as scripts/e2e-local.sh post_github; payload objects are the same
// ones the fake's REST listings return. A failed delivery is recorded, not retried or replaced.
func crSendHead(ctx context.Context, fake *crFake, listener, secret, sha string, out *crJSONL) error {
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
		if err == nil {
			line.Status = resp.StatusCode
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		} else {
			line.Error = err.Error()
		}
		line.Done = time.Now().UTC()
		out.write(line)
		if err != nil {
			return fmt.Errorf("webhook %s: %w", line.Delivery, err)
		}
		if line.Status != http.StatusOK {
			return fmt.Errorf("webhook %s: HTTP %d (no retry)", line.Delivery, line.Status)
		}
	}
	return nil
}
