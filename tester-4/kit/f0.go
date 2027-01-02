//go:build testhooks

// journaldriver runs the merge window's evaluator of the build it is compiled from.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotgithub"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func must[T any](v T, err error) T {
	if err != nil {
		fmt.Println("FATAL", err)
		os.Exit(1)
	}
	return v
}

type granted struct{}

func (granted) Grant(_ context.Context, profile string) (brokertokens.Grant, error) {
	return brokertokens.Grant{Profile: profile, Placeholder: "agent-secrets-placeholder-" + profile}, nil
}

var errRefused = errors.New("the guard refused")

// cancel has the merge bot reserve a check write and refuse to send it, once the file named by until
// exists. A build whose merge bot has no guard answers that.
func cancel(ctx context.Context, client *githubapp.Client, pool *store.Pool, head, until string) string {
	post := githubapp.CheckRunPost{Name: "merge-bot", HeadSHA: head, Conclusion: "success"}
	guarded, ok := any(mergebotgithub.NewLandWrites(client, pool, granted{})).(interface {
		PostCheck(context.Context, string, githubapp.CheckRunPost, func(context.Context) error) (int64, error)
	})
	if !ok {
		return "no guard"
	}
	id, err := guarded.PostCheck(ctx, "o/r", post, func(context.Context) error {
		for range 20000 {
			if until == "" {
				break
			}
			if _, err := os.Stat(until); err == nil {
				break
			}
			time.Sleep(time.Millisecond)
		}
		return errRefused
	})
	if id == 0 && err == errRefused {
		return "cancelled"
	}
	return fmt.Sprintf("id %d err %v", id, err)
}

// Each line of stdin is one command; each answer is one line that starts with "=".
func main() {
	dsn := flag.String("dsn", "", "")
	github := flag.String("github", "", "")
	worker := flag.String("worker", "", "")
	flag.Parse()
	ctx := context.Background()
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	db := must(store.Open(ctx, *dsn))
	raw := must(pgxpool.New(ctx, *dsn))
	key := must(rsa.GenerateKey(rand.Reader, 2048))
	text := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	appID := int64(1)
	if os.Getenv("PROOF_APP_ID") == "0" {
		appID = 0
	}
	client := must(githubapp.New(&auth.AppConfig{ID: appID, ClientID: "Iv1.mergewindow", PEM: text}, *github))
	clk := clocktest.Held()
	attributor := newAttributor()
	fresh := func() *mergewindow.Evaluator {
		e := &mergewindow.Evaluator{Pool: db.Pool, GitHub: client, Worker: conflicts.NewClient(*worker, http.DefaultClient), Repos: []string{"o/r"}, Clock: clk,
			Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				if err := readReviews(ctx, db.Pool); err != nil {
					return mergewindow.Snapshot{}, err
				}
				s, err := attributor.LoadWindowSnapshot(ctx, db.Pool, repo, now)
				produced(&s)
				return s, err
			}}
		configure(e, client)
		return e
	}
	pass := func(e *mergewindow.Evaluator) {
		switch p := any(e).(type) {
		case interface {
			Pass(context.Context) time.Time
		}:
			p.Pass(ctx)
		case interface {
			PassUnder(context.Context, duty.Leases, time.Duration) time.Time
		}:
			p.PassUnder(ctx, db.Pool, 2*time.Second)
		default:
			panic("no pass")
		}
	}
	e := fresh()
	publishers := map[string]*mergewindow.CheckPublisher{}
	var background sync.WaitGroup
	var mu sync.Mutex
	var ended []string
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		f := strings.Split(in.Text(), "\t")
		switch f[0] {
		case "pass":
			pass(e)
			fmt.Println("= passed")
		case "bg":
			background.Go(func() {
				answer := "passed"
				if f[1] == "reserve" {
					id, _, err := mergewindow.ReserveCheckWrite(ctx, db.Pool, f[2])
					answer = fmt.Sprintf("reserved %t err %v", id != 0, err)
				} else {
					pass(e)
				}
				mu.Lock()
				defer mu.Unlock()
				ended = append(ended, strings.ReplaceAll(answer, "\n", " "))
			})
			fmt.Println("= started")
		case "join":
			background.Wait()
			fmt.Println("= " + strings.Join(ended, " | "))
			ended = nil
		case "restart":
			e = fresh()
			fmt.Println("= restarted")
		case "advance":
			clk.Advance(must(time.ParseDuration(f[1])))
			fmt.Println("= advanced")
		case "loop":
			until, n, slow := time.Now().Add(must(time.ParseDuration(f[1]))), 0, time.Duration(0)
			for time.Now().Before(until) {
				at := time.Now()
				pass(e)
				slow = max(slow, time.Since(at))
				n++
			}
			fmt.Printf("= %d passes, slowest %s\n", n, slow)
		case "reserve":
			var tries, granted int
			fmt.Sscan(f[2], &tries)
			var due time.Time
			var slow time.Duration
			for range tries {
				at := time.Now()
				id, next, err := mergewindow.ReserveCheckWrite(ctx, db.Pool, f[1])
				slow = max(slow, time.Since(at))
				if err != nil {
					fmt.Println("FATAL reserve", err)
					os.Exit(1)
				}
				if id != 0 {
					granted++
				} else {
					due = next
				}
			}
			fmt.Printf("= granted %d due %s slowest %s\n", granted, due.UTC().Format(time.RFC3339Nano), slow)
		case "cancel":
			fmt.Println("= " + cancel(ctx, client, db.Pool, f[1], f[2]))
		case "publish":
			p := publishers[f[1]]
			if p == nil {
				p = &mergewindow.CheckPublisher{Pool: db.Pool, GitHub: client, CheckName: f[1], Tables: mergewindow.CheckRunTables, LogPrefix: "proof:", Clock: clk}
				publishers[f[1]] = p
			}
			lease := must(raw.Acquire(ctx))
			out, err := p.Publish(ctx, lease, "o/r", []mergewindow.HeadPost{{Head: f[2], Conclusion: "failure", Title: f[3], Summary: f[3], Revision: 1}})
			lease.Release()
			fmt.Printf("= created %d updated %d patched %d kept %d complete %t err %v\n", out.Created, out.Updated, out.Patched, out.Kept, out.Complete, err)
		default:
			fmt.Println("FATAL unknown", f[0])
			os.Exit(1)
		}
	}
}
