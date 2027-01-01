//go:build testhooks

// journaldriver runs the merge window's evaluator of the build it is compiled from.
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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
	client := must(githubapp.New(&auth.AppConfig{ID: 1, ClientID: "Iv1.mergewindow", PEM: text}, *github))
	clk := clocktest.Held()
	attributor := delivery.NewAttributor().WithApprovalCheck(mergewindow.ApprovalCheck{})
	fresh := func() *mergewindow.Evaluator {
		return &mergewindow.Evaluator{Pool: db.Pool, GitHub: client, Worker: conflicts.NewClient(*worker, http.DefaultClient), Repos: []string{"o/r"}, Clock: clk,
			Load: func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
				return attributor.LoadWindowSnapshot(ctx, db.Pool, repo, now)
			}}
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
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		f := strings.Split(in.Text(), "\t")
		switch f[0] {
		case "pass":
			pass(e)
			fmt.Println("= passed")
		case "explain":
			raw := string(must(json.Marshal(must(attributor.LoadWindowSnapshot(ctx, db.Pool, "o/r", clk.Now())))))
			fmt.Println("= " + raw[:min(len(raw), 60000)])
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
