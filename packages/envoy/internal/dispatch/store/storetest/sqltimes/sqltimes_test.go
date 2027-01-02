// Package sqltimes runs the SQL that its argument holds on a new database and prints how long each
// marked statement takes.
package sqltimes

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"flag"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var script = flag.String("script", "", "gzipped SQL in base64")

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func TestTheTimesOfTheScript(t *testing.T) {
	if *script == "" {
		t.Skip("no -script")
	}
	packed, err := base64.RawURLEncoding.DecodeString(*script)
	if err != nil {
		t.Fatal(err)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(unzipped)
	if err != nil {
		t.Fatal(err)
	}
	s := storetest.Open(t)
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, s.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	setup := ""
	for _, part := range strings.Split(string(text), "\n;;") {
		kind, body, _ := strings.Cut(strings.TrimPrefix(part, ";;"), "\n")
		kind, name, _ := strings.Cut(strings.TrimSpace(kind), " ")
		switch kind {
		case "run":
			began := time.Now()
			if _, err := conn.Exec(ctx, body); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			t.Logf("RAN %s in %s", name, time.Since(began).Round(time.Millisecond))
		case "request":
			setup = body
		case "time", "plan":
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, setup); err != nil {
				t.Fatalf("%s: the request's settings: %v", name, err)
			}
			var took []time.Duration
			first := ""
			for range 300 {
				began := time.Now()
				rows, err := tx.Query(ctx, body, pgx.QueryExecModeSimpleProtocol)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				took = append(took, time.Since(began))
				first = strings.Join(lines, "\n")
				if kind == "plan" || took[0] > 5*time.Second {
					break
				}
			}
			tx.Rollback(ctx)
			slices.Sort(took)
			at := func(share float64) time.Duration {
				return took[int(share*float64(len(took)-1))].Round(10 * time.Microsecond)
			}
			t.Logf("TIME %s | %s | n %d | p50 %s | p95 %s | p99 %s | max %s", name, first, len(took), at(0.5), at(0.95), at(0.99), at(1))
		}
	}
	t.Error("the times stand above")
}
