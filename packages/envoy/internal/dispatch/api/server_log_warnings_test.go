package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// The lone-CR warning (warnOfALoneCR) and the search's warnings (runSearch,
// runMeaningSearchWithFallback, logMeaningStatementEnded, runHedgedMeaningSearch) are written
// through the server's log (server.log). A server built with a logger of its own (Deps.Logger)
// writes them to that logger and none to the default logger; a server built with none, as
// cmd/dispatch builds it, writes them to the default logger as it is at that line. The first row
// fails a warning that still writes to slog.Default() past the server's logger; the second fails
// one that a server with no logger drops or writes anywhere but the default.
func TestTheServersWarningsGoToItsLoggerAndWithNoneToTheDefaultLogger(t *testing.T) {
	// Not parallel: it sets the process's default logger (logtest.SetDefault), which is what it tests.
	defaultLog := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(defaultLog, nil))
	// written is message as the text handler writes it, so a line that is merely similar does not
	// stand in for it.
	written := func(message string) string { return "msg=" + strconv.Quote(message) }
	const (
		loneCR       = "dispatch: a write's identifier holds a lone carriage return (a CR that no line feed follows); a later release refuses it, so remove the lone CR"
		meaningEnded = "dispatch search: meaning statement ended"
	)
	for _, row := range []struct {
		name string
		own  bool
	}{
		{"a server with a logger of its own writes them there and none to the default", true},
		{"a server with none writes them to the default logger", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			own := &logtest.Buffer{}
			options := testServerOptions{}
			if row.own {
				options.logger = slog.New(slog.NewTextHandler(own, nil))
			}
			handler, _, _, served := newRegisteredTestServer(t, options)
			project := strings.Split(createInteractionIssue(t, handler, "LOGS", "Where warnings go", "A spec\n").Key, "-")[0]
			start := defaultLog.Len()

			response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": project, "title": "Labelled", "force": true, "labels": []string{"lone\rlabel"},
			}, "alice")
			wantStatus(t, "create an issue whose label holds a lone CR", response, http.StatusCreated)
			served.logMeaningStatementEnded(context.Background(), searchParameters{}, errors.New("planted: the meaning statement ended"))

			fromDefault := defaultLog.String()[start:]
			target, other := own.String(), fromDefault
			if !row.own {
				target, other = fromDefault, own.String()
			}
			for _, message := range []string{loneCR, meaningEnded} {
				if !strings.Contains(target, written(message)) {
					t.Errorf("no %q line where it belongs; it holds:\n%s", message, target)
				}
				if strings.Contains(other, written(message)) {
					t.Errorf("a %q line where it does not belong:\n%s", message, other)
				}
			}
		})
	}
}
