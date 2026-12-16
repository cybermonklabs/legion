// Package budget counts the gateway's calls to GitHub by the counter each one moves.
package budget

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
)

type Receipt struct {
	Installation                                         int64
	Resource                                             string
	Reset                                                int64
	Used, Remaining, Limit                               int
	Status                                               int
	Charged, JWT                                         bool
	Source                                               gatewaywire.Source
	CallerKind, Caller, Profile, Grant, Claim, Route, Method string
	Followers                                            int
	Duration                                             time.Duration
}

type Window struct {
	Installation int64
	Resource     string
	Reset        int64
	Used, Limit  int
}

type Budget struct{}

func New(reg prometheus.Registerer, log *slog.Logger, now func() time.Time) *Budget { return &Budget{} }

func (b *Budget) Upstream(r Receipt) {}

func (b *Budget) Answered(route, source, callerKind, profile, statusClass string, installation int64) {}

func (b *Budget) Merged(route string) {}

func (b *Budget) Refused(code string) {}

func (b *Budget) Minted(kind string) {}

func (b *Budget) Degraded(part string, on bool) {}

func (b *Budget) Windows() []Window { return nil }

func ReceiptOf(h http.Header) (resource string, reset int64, used, remaining, limit int, ok bool) {
	return "", 0, 0, 0, 0, false
}
