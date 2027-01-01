//go:build unix

package main

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const draftStatement = "delete from nats_hold"

func copyOfDatabase(t *testing.T, live string) string {
	t.Helper()
	from, err := url.Parse(live)
	if err != nil {
		t.Fatal(err)
	}
	var set []string
	if path := from.Query().Get("search_path"); path != "" {
		set = append(set, "search_path="+path)
	}
	return testdb.DatabaseOn(t, os.Getenv(storetest.DatabaseURLEnv), strings.TrimPrefix(from.Path, "/"), "broker_test", set...)
}

func runDraftStatement(t *testing.T, databaseURL string) string {
	t.Helper()
	at, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("psql"); err != nil {
		tag, err := connectTo(t, databaseURL).Exec(t.Context(), draftStatement)
		if err != nil {
			t.Fatal(err)
		}
		return "pgx: " + tag.String()
	}
	query := at.Query()
	path := query.Get("search_path")
	query.Del("search_path")
	at.RawQuery = query.Encode()
	psql := exec.CommandContext(t.Context(), "psql", "-X", "-v", "ON_ERROR_STOP=1", "-c", draftStatement, at.String())
	psql.Env = os.Environ()
	if path != "" {
		psql.Env = append(psql.Env, "PGOPTIONS=-c search_path="+path)
	}
	out, err := psql.CombinedOutput()
	if err != nil {
		t.Fatalf("psql: %v: %s", err, out)
	}
	return "psql: " + strings.TrimSpace(string(out))
}

func TestHoldRestoreAsTheDraftSays(t *testing.T) {
	t.Parallel()
	for name, apart := range map[string]bool{"own-database": true, "shared-database": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			say := func(format string, args ...any) { t.Helper(); t.Logf("HOLD "+name+": "+format, args...) }
			holdKey, holdPublic := holdKeyText(t)
			s := newPathStandOn(t, storetest.URL(t), pathBuild("7s"))
			setting, live := "BROKER_DATABASE_URL", s.databaseURL
			if apart {
				setting, live = config.NATSLoginDatabaseVariable, storetest.DatabaseURL(t)
			}
			on := func(databaseURL, read string, more ...string) []string {
				return slices.Concat([]string{offersNative, operatorAndDaemon, "BROKER_NATS_HOLD_READ=" + read, "BROKER_NATS_HOLD_SIGNING_KEYS=" + holdPublic, setting + "=" + databaseURL}, more)
			}
			s.start(t, on(live, "true"))
			if err := s.holdClient(t, s.brokers[0], holdKey).Bootstrap(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			s.start(t)
			written, forgotten, unread := copyOfDatabase(t, live), copyOfDatabase(t, live), copyOfDatabase(t, live)

			s.start(t, on(live, "true"))
			held := stopWriters(t, s.holdClient(t, s.brokers[0], holdKey))
			say("after the backup a stop is held at gen %d; the operator may write: %t", held.Gen, s.operatorMayWrite(t))
			s.start(t)
			heldInTheBackup := copyOfDatabase(t, live)

			code := func(err error) string {
				var refused *holdrecord.RouteError
				if errors.As(err, &refused) {
					return refused.Code + ": " + refused.Message
				}
				if err != nil {
					return err.Error()
				}
				return "stored"
			}
			services := func(when string, want bool) {
				t.Helper()
				err := s.connectAccount(t, loginDaemon)
				if (err == nil) != want || err != nil && !errors.Is(err, nats.ErrAuthorization) {
					t.Errorf("%s: the sign-in of a service ended with %v, want it admitted: %t", when, err, want)
				}
				if err := s.connectAccount(t, pathOperator); err != nil {
					t.Errorf("%s: the hub refused the operator: %v", when, err)
				}
			}

			// The step as the draft has it.
			say("the draft's statement answered %q", runDraftStatement(t, written))
			s.start(t, on(written, "true"))
			alone := startBroker(t, brokerOptions{Binary: s.binary, Env: slices.Concat(s.env, on(written, "true", restores, "BROKER_NATS_URLS=nats://127.0.0.1:1"))})
			testwait.Until(t, "the copy without a hub to be healthy", func() (int, bool) {
				status := statusOf(t, http.MethodGet, "http://"+alone.Addr+"/healthz")
				return status, status == http.StatusOK
			})
			p := s.session(t, "ses_written")
			token, _, problem := p.token(t, s.brokers[0])
			p.refused(t, token, "without a row")
			services("without a row", false)
			said := s.brokers[0].Output.String()
			say("without a row: healthz %d, a session and a service refused, the operator admitted, a token's problem %q, hold_unknown in the log: %t",
				statusOf(t, http.MethodGet, "http://"+s.brokers[0].Addr+"/healthz"), problem, strings.Contains(said, "hold_unknown"))
			operator := s.holdClient(t, alone, holdKey)
			_, err := operator.Row(testwait.Context(t))
			say("without a row GET answers %q", code(err))
			_, err = operator.RestoreRow(testwait.Context(t), held.Gen+1, natsgrant.OperatorPhaseHeld, loginStop, "a restore")
			say("the stop that began after the backup, restored as held: %q", code(err))
			if err == nil {
				t.Error("a stop that the backup does not know was restored as held")
			}
			row, err := operator.RestoreRow(testwait.Context(t), 2, natsgrant.OperatorPhaseReleased, "", "a restore")
			say("restored as released at gen 2: %q, gen %d %s", code(err), row.Gen, row.Phase)
			if err != nil {
				t.Error("the row could not be set again")
			}
			p.requireAdmittedOn(t, "legacy")
			services("after the row was set at the other copy", true)
			say("after the row was set at the other copy a session and a service are in without a restart; the operator may write: %t", s.operatorMayWrite(t))
			again := stopWriters(t, operator)
			say("the stop taken again under its own id: gen %d %s; the operator may write: %t", again.Gen, again.Phase, s.operatorMayWrite(t))
			stopBroker(t, alone)

			// The step forgotten, with a released row in the backup.
			s.start(t, on(forgotten, "true"))
			operator = s.holdClient(t, s.brokers[0], holdKey)
			row, err = operator.Row(testwait.Context(t))
			say("forgotten: GET answers %q: gen %d %s, though a stop was held at gen %d", code(err), row.Gen, row.Phase, held.Gen)
			f := s.session(t, "ses_forgotten")
			f.requireAdmittedOn(t, "legacy")
			services("forgotten", true)
			say("forgotten: a session and a service are in; the operator may write: %t", s.operatorMayWrite(t))
			_, err = s.holdClient(t, s.brokers[0], holdKey).RestoreRow(testwait.Context(t), 2, natsgrant.OperatorPhaseReleased, "", "a restore")
			say("forgotten: the row set again as step 8 says: %q", code(err))
			say("forgotten: the statement under the running copy answered %q", runDraftStatement(t, forgotten))
			token, _, _ = f.token(t, s.brokers[0])
			f.refused(t, token, "after the late delete")
			_, err = s.holdClient(t, s.brokers[0], holdKey).RestoreRow(testwait.Context(t), 2, natsgrant.OperatorPhaseReleased, "", "a restore")
			say("forgotten: after the late delete a session is refused, and the row set again: %q", code(err))
			f.requireAdmittedOn(t, "legacy")

			// The step forgotten, with a held row in the backup.
			s.start(t, on(heldInTheBackup, "true"))
			operator = s.holdClient(t, s.brokers[0], holdKey)
			row, err = operator.Row(testwait.Context(t))
			h := s.session(t, "ses_held")
			h.requireAdmittedOn(t, "legacy")
			say("forgotten, held in the backup: GET answers %q: gen %d %s; a session is in; the operator may write: %t", code(err), row.Gen, row.Phase, s.operatorMayWrite(t))
			endStop(t, operator)
			say("forgotten, held in the backup: the stop ended in the ordinary way; the operator may write: %t", s.operatorMayWrite(t))

			// A stack that does not read the row.
			runDraftStatement(t, unread)
			s.start(t, on(unread, "false"))
			u := s.session(t, "ses_unread")
			u.requireAdmittedOn(t, "legacy")
			services("with BROKER_NATS_HOLD_READ=false and no row", true)
			say("with BROKER_NATS_HOLD_READ=false and no row a session and a service are in")
		})
	}
}
