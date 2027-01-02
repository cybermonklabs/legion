//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const killBeforeDeliveryCommitEnv = "DISPATCH_TEST_KILL_BEFORE_DELIVERY_COMMIT"

type killCopyMarker struct {
	Database string `json:"database"`
	Issue    string `json:"issue"`
	Body     string `json:"body"`
}

const (
	killCopyHeld    = "kill copy: the write's transaction held its delivery intents before its commit: "
	killCopyRefused = "kill copy: the write's transaction held no delivery intent before its commit: "
	killCopySent    = "kill copy: Envoy took a send: "
)

const killCopyGuard = 3 * time.Minute

// TestAKillBetweenTheIntentAndTheCommitDeliversNothing: a process killed after its write's
// delivery intent is inserted and before the write commits leaves no intent and no attempt, and
// a relay run afterwards sends nothing (dispatch://INFRA-7343, R1, "a kill of the process before
// the commit leaves no intent"; plan v9, W1). The test starts a copy of its own binary
// (-test.run names this test alone, which reads its marker), which writes a comment mentioning a
// session on this test's database, and says on its standard output what it sent to Envoy. The copy's beforeDeliveryCommit reads the
// write's intents through the write's own transaction, writes their ids on its standard output and
// sends the copy SIGKILL. The parent then finds no comment, no attempt and no intent, runs the
// outbox's relay over the same database (its Deps.Intents this server's Background.RelayIntent),
// and no send reached Envoy from either.
func TestAKillBetweenTheIntentAndTheCommitDeliversNothing(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(killBeforeDeliveryCommitEnv); encoded != "" {
		killBeforeDeliveryCommit(t, encoded)
		return
	}
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		"s-kill": {Title: "kill", Capabilities: []string{"steer"}},
	}, nil)
	rig := testserver.NewIntentRig(t, "KIL", listener, nil, testserver.TestServerOptions{})
	marker := killCopyMarker{
		Database: rig.Database.Pool.Config().ConnString(), Issue: rig.Issue,
		Body: "A comment whose write is killed between its intent and its commit (" + uuid.NewString() + ")",
	}
	encoded, err := json.Marshal(marker)
	if err != nil {
		t.Fatalf("encode the copy's marker: %v", err)
	}
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], killCopyGuard,
		"^TestAKillBetweenTheIntentAndTheCommitDeliversNothing$", killBeforeDeliveryCommitEnv+"="+string(encoded))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !killedBySIGKILL(exit) {
		if refused, ok := lineAfter(stdout, killCopyRefused); ok {
			t.Fatalf("the copy's comment write held no delivery intent in its own transaction before its commit, so no kill came between an intent and its commit "+
				"(dispatch://INFRA-7343's W2 adds delivery_intents, its W3 the comment's intent): %s", refused)
		}
		t.Fatalf("the copy ended (%v) rather than being killed at its write's seam before the commit:\nstdout:\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	held, ok := lineAfter(stdout, killCopyHeld)
	if !ok {
		t.Fatalf("the copy was killed before it wrote what its write's transaction held:\nstdout:\n%s\nstderr:\n%s", stdout, stderr)
	}
	comment, intents, _ := strings.Cut(held, " ")
	t.Logf("the copy's write of comment %s held the intents %s when it was killed", comment, intents)

	var comments, attempts int
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments where id = $1 or body = $2),
		       (select count(*) from comment_deliveries where comment_id = $1)
	`, comment, marker.Body).Scan(&comments, &attempts); err != nil {
		t.Fatalf("read what the killed write left: %v", err)
	}
	if comments != 0 || attempts != 0 {
		t.Fatalf("the write killed before its commit left %d comments and %d attempts, want none", comments, attempts)
	}
	if left := testserver.IntentsOf(t, rig.Database, comment); len(left) > 0 {
		t.Fatalf("the write killed before its commit left its intents: %+v", left)
	}

	testserver.RunRelayBeside(t, rig.Served)
	testwait.Until(t, "the relay to go over every event of the issue and every delivery intent", func() (string, bool) {
		var unpublished, pending int
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select (select count(*) from event_delivery where issue_key = $1 and published_at is null),
			       (select count(*) from delivery_intents where state = 'pending')
		`, rig.Issue).Scan(&unpublished, &pending); err != nil {
			t.Fatalf("read what the relay has left: %v", err)
		}
		return fmt.Sprintf("%d events of %s unpublished, %d intents pending", unpublished, rig.Issue, pending),
			unpublished == 0 && pending == 0
	})
	var sends []string
	for line := range strings.Lines(stdout) {
		if strings.HasPrefix(line, killCopySent) {
			sends = append(sends, line)
		}
	}
	for _, call := range slices.Concat(rig.Listened.Each(envoytest.AskResolve), rig.Listened.Each(envoytest.AskRoleSend)) {
		sends = append(sends, call.String())
	}
	if len(sends) > 0 {
		t.Fatalf("Envoy took %q after a write killed before its commit, want no send", sends)
	}
}

func killBeforeDeliveryCommit(t *testing.T, encoded string) {
	var marker killCopyMarker
	if err := json.Unmarshal([]byte(encoded), &marker); err != nil {
		t.Fatalf("decode the copy's marker %s: %v", killBeforeDeliveryCommitEnv, err)
	}
	database, err := store.Open(context.Background(), marker.Database)
	if err != nil {
		t.Fatalf("open the parent's database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	listener := envoytest.New(t, envoytest.Live("s-kill", "kill", "steer"))
	listener.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Sends() {
			fmt.Fprintln(os.Stdout, killCopySent+call.String())
		}
		return nil
	})
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, EnvoyURL: listener.URL, EnvoyTimeout: apitest.PastAnyRun,
	})
	(*api.ServerBeforeDeliveryCommitForTest(served)) = func(ctx context.Context, tx pgx.Tx, write core.DeliveryWriteForTest) error {
		intents, err := testserver.ReadDeliveryIntents(ctx, tx, `post_id = $1`, write.PostID)
		if err != nil || len(intents) == 0 {
			if _, printErr := fmt.Fprintf(os.Stdout, "%s%v (%d intents of comment %s)\n", killCopyRefused, err, len(intents), write.PostID); printErr != nil {
				return fmt.Errorf("print the refusal for the parent: %w", printErr)
			}
			return core.ErrorfForTest(apicode.DatabaseUnavailable, "the write held no delivery intent before its commit")
		}
		ids := make([]string, 0, len(intents))
		for _, intent := range intents {
			ids = append(ids, intent.ID)
		}
		if _, err := fmt.Fprintf(os.Stdout, "%s%s %s\n", killCopyHeld, write.PostID, strings.Join(ids, ",")); err != nil {
			return fmt.Errorf("print the held intents for the parent: %w", err)
		}
		if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
			return fmt.Errorf("send the copy SIGKILL: %w", err)
		}
		select {}
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+marker.Issue+"/comments", map[string]any{
		"body": marker.Body, "mentions": []map[string]any{{"target": "session:s-kill"}},
	}, "alice")
	t.Fatalf("the comment's write answered %d %s, and no kill came at its seam before its commit", response.Code, response.Body.String())
}

func killedBySIGKILL(exit *exec.ExitError) bool {
	status, ok := exit.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

func lineAfter(output, prefix string) (string, bool) {
	for line := range strings.Lines(output) {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return strings.TrimSuffix(rest, "\n"), true
		}
	}
	return "", false
}
