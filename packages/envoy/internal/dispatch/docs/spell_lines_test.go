package docs

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The six lines are the forms the deployment's spelling alert matches: a change to a message, a
// level, a key or an order here changes that contract, and the alert's policies with it.
const (
	spellingAlertTextLines = `time=2026-12-20T18:00:00.000Z level=WARN msg="dispatch: a write stopped at the work bound" artifact=0b6f1c2e-0000-4000-8000-000000000001 issue=INFRA-1 path=upload cause=work-bound writer=title shape=line-break block=4d1c2e3f-0000-4000-8000-000000000002
time=2026-12-20T18:00:00.000Z level=WARN msg="dispatch: a write took the hold path at the hold bound" artifact=0b6f1c2e-0000-4000-8000-000000000001 issue=INFRA-1 path=read cause=hold-bound blocks=4d1c2e3f-0000-4000-8000-000000000002 passes=0
time=2026-12-20T18:00:00.000Z level=WARN msg="dispatch: a request spelled under its issue's owner lock after three tries" artifact=0b6f1c2e-0000-4000-8000-000000000001 issue=INFRA-1 path=edit duration_ms=2134
`
	spellingAlertCloudLines = `{"time":"2026-12-20T18:00:00Z","severity":"WARNING","message":"dispatch: a write stopped at the work bound","artifact":"0b6f1c2e-0000-4000-8000-000000000001","issue":"INFRA-1","path":"upload","cause":"work-bound","writer":"title","shape":"line-break","block":"4d1c2e3f-0000-4000-8000-000000000002"}
{"time":"2026-12-20T18:00:00Z","severity":"WARNING","message":"dispatch: a write took the hold path at the hold bound","artifact":"0b6f1c2e-0000-4000-8000-000000000001","issue":"INFRA-1","path":"read","cause":"hold-bound","blocks":"4d1c2e3f-0000-4000-8000-000000000002","passes":0}
{"time":"2026-12-20T18:00:00Z","severity":"WARNING","message":"dispatch: a request spelled under its issue's owner lock after three tries","artifact":"0b6f1c2e-0000-4000-8000-000000000001","issue":"INFRA-1","path":"edit","duration_ms":2134}
`
)

func TestTheSpellingAlertLinesKeepTheirContract(t *testing.T) {
	t.Parallel()
	const (
		artifact = "0b6f1c2e-0000-4000-8000-000000000001"
		issue    = "INFRA-1"
		block    = "4d1c2e3f-0000-4000-8000-000000000002"
	)
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
		want    string
	}{
		{name: "text", handler: func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }, want: spellingAlertTextLines},
		{name: "cloud", handler: logging.NewCloudHandler, want: spellingAlertCloudLines},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			var written bytes.Buffer
			logger := slog.New(fixedTimeHandler{Handler: form.handler(&written)})
			logWorkBoundStop(logger, artifact, issue, "upload", "title", "line-break", block)
			logHoldBoundStop(logger, artifact, issue, "read", []string{block}, 0)
			logUnderLock(logger, artifact, issue, "edit", 2134*time.Millisecond+400*time.Microsecond)
			if got := written.String(); got != form.want {
				t.Fatalf("the lines read\n%s\nwant\n%s", got, form.want)
			}
		})
	}
}

// A spelling the work bound stopped at its final whole reading cuts no node, and is still logged,
// once, naming none, and counted once: the alert reads only the lines.
func TestAWorkBoundStopThatCutNoNodeIsLoggedAndCountedOnce(t *testing.T) {
	t.Parallel()
	var written bytes.Buffer
	service := &Service{logger: slog.New(slog.NewTextHandler(&written, nil))}
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	service.logBounds("INFRA-1", "0b6f1c2e-0000-4000-8000-000000000001", "upload", pmdoc.DocumentSpelling{Rendered: true, Stopped: true})
	lines := strings.Count(written.String(), workBoundStopMessage)
	if counts := spellingEventCounts(t, registry); lines != 1 || counts[spellingEventWorkBound] != 1 {
		t.Fatalf("the stop wrote %d work-bound lines and counted %d, want one of each:\n%s", lines, counts[spellingEventWorkBound], written.String())
	}
	if !strings.Contains(written.String(), "cause=work-bound writer=\"\" shape=\"\" block=\"\"") {
		t.Fatalf("the stop's line names a node:\n%s", written.String())
	}
}

// fixedTimeHandler stamps each record with the examples' time, 2026-12-20T18:00:00Z, before its
// handler writes it, so the cloud handler's own time attribute renders as the examples do.
type fixedTimeHandler struct {
	slog.Handler
}

func (h fixedTimeHandler) Handle(ctx context.Context, record slog.Record) error {
	record.Time = time.Date(2026, 12, 20, 18, 0, 0, 0, time.UTC)
	return h.Handler.Handle(ctx, record)
}

func (h fixedTimeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return fixedTimeHandler{Handler: h.Handler.WithAttrs(attrs)}
}

func (h fixedTimeHandler) WithGroup(name string) slog.Handler {
	return fixedTimeHandler{Handler: h.Handler.WithGroup(name)}
}
