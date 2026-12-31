package oauth_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	cipherstore "github.com/sjawhar/envoy/internal/cipher/store"
)

type tripTracer struct {
	mu  sync.Mutex
	sql []string
}

var trips tripTracer

func (tr *tripTracer) add(sql string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.sql = append(tr.sql, strings.Join(strings.Fields(sql), " "))
}

func (tr *tripTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.add(data.SQL)
	return ctx
}
func (*tripTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (tr *tripTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	first := ""
	for _, q := range data.Batch.QueuedQueries {
		first += " | " + q.SQL[:min(len(q.SQL), 60)]
	}
	tr.add("BATCH" + first)
	return ctx
}
func (*tripTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*tripTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)   {}

func (tr *tripTracer) take() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	out := tr.sql
	tr.sql = nil
	return out
}

func tracedPool(_ any, dsn string) (*pgxpool.Pool, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.ConnConfig.Tracer = &trips
	return pgxpool.NewWithConfig(context.Background(), cfg)
}

func TestTrips(t *testing.T) {
	d := newHoldDispatch(t, map[string]projectaccesstest.Row{project: {Visibility: "private", Listed: []string{person}}}, person)
	count := func(name string, trade func() (int, map[string]any)) {
		for range 3 {
			if status, body := trade(); status != http.StatusOK {
				t.Fatalf("%s: %d %v", name, status, body)
			}
			_ = d.access.AwaitKept(t.Context())
		}
		for _, kind := range []string{"warm", "cold"} {
			if kind == "cold" {
				d.pastCache()
			}
			trips.take()
			if status, body := trade(); status != http.StatusOK {
				t.Fatalf("%s: %d %v", name, status, body)
			}
			_ = d.access.AwaitKept(t.Context())
			sql := trips.take()
			fmt.Printf("TRIPS %s, %s: %d\n", name, kind, len(sql))
			for i, s := range sql {
				fmt.Printf("TRIP %s/%s %d %s\n", name, kind, i+1, s[:min(len(s), 150)])
			}
		}
	}
	keeps := func(f *fixture) { d.access.Keep(&cipherstore.Store{Pool: f.pool}, nil, nil) }

	f, key := newExchangeFixture(t, d.configure), newKey(t)
	keeps(f.fixture)
	machine := f.devBoxToken(t, key, person)
	count("machine login", func() (int, map[string]any) { return f.machineTrade(t, machine, project, key) })
	f.registers(t, account, "pod-uid-1", "example-trips")
	pod := newKey(t)
	var podForm url.Values = exchangeForm(f.podToken(t, "pod-uid-1", nil), oauthwire.SubjectTokenTypeKubernetes, "example-trips")
	count("pod entry", func() (int, map[string]any) { return f.exchange(t, podForm, pod) })

	s := newSignInFixtureWith(t, d.configure)
	keeps(s.fixture)
	box := newKey(t)
	own := func(projects string) func() (int, map[string]any) {
		return func() (int, map[string]any) {
			form := signInForm(s.personToken(t, person, deviceAudience, true, signInDomain), s.machineToken(t, signInMachine, machineAudience, true), "ada-box-1")
			if projects != "" {
				form = withProjects(form, projects)
			}
			return s.exchange(t, form, box)
		}
	}
	count("sign-in with a project", own(project))
	count("sign-in without", own(""))
	_ = kubernetes.AccountEntry{}
	_ = oauth.Config{}
}
