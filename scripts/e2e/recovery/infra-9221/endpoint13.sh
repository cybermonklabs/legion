set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' e6e3aa395fb8f59f5184860b106dea1d60c8baefe6b2c9ae067144325a0f4b27 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
cat >"$report/negative.patch" <<'CONTROL'
diff --git a/packages/daemon/internal/daemon/agent_message.go b/packages/daemon/internal/daemon/agent_message.go
--- a/packages/daemon/internal/daemon/agent_message.go
+++ b/packages/daemon/internal/daemon/agent_message.go
@@ -11,19 +11,34 @@
 
 	"github.com/sjawhar/legion/daemon/internal/answerloop"
 	"github.com/sjawhar/legion/daemon/internal/claim"
-	"github.com/sjawhar/legion/daemon/internal/dispatch"
-	"github.com/sjawhar/legion/daemon/internal/intake"
-	"github.com/sjawhar/legion/daemon/internal/notify"
 	"github.com/sjawhar/legion/daemon/internal/record"
 	"github.com/sjawhar/legion/daemon/internal/store"
-	"github.com/sjawhar/legion/daemon/internal/wait"
 )
 
-// The deduplication mark and the pending delivery commit together.
+// releasedAgentSource is the processed_events source the daemon marks a message for a released
+// agent given under, by the message's key (answerloop.Wake.Key), in the transaction that queues
+// its row: the mark is what gives a message once, across redeliveries and restarts.
 const releasedAgentSource = string(record.OutboxKindAgentMessage)
 
-// releasedWakes keeps the target session on the outbox row through a pause,
-// a retry or a restart. The claim token alone can name a later conversation.
+// releasedWakes gives a message to an agent whose claim the daemon released (answerloop.Wakes):
+// in one transaction it marks the message given by its key and queues one agent_message row on
+// the agent's issue (record.AgentMessage). The row names the agent's own claim, which the wake
+// names (answerloop.Wake.Token), a numbered agent's such as `…-implementer-2` included.
+// The outbox delivers the row as it delivers a merge-queue removal: it wakes that claim, and
+// publishes the message to that claim's role topic once its woken session holds the role
+// (agentMessage). A project's pause holds the row until the resume.
+// A redelivery, and a restart's, finds the mark and queues nothing more. The outbox's records
+// wake the outbox once the transaction commits (projectRecords). A decision the message carries
+// (answerloop.Wake.Decision) rides on the row (record.AgentMessage.Decision), so that it reaches
+// the architect or the controller if no session takes the message (agentMessage).
+//
+// The message is the agent's own: a person's decision on its ask; every other Dispatch event that
+// reached it, asks it nothing and is no act of its own session, such as a message, comment or
+// reply, an edit or resolution of one, or the answer to, a reply on, or the resolution or edit of
+// an ask it follows but did not open (the answer loop's verdict wakes the agent for each); a
+// message of a source no agent answers; a question whose reply the loop does not post; or the
+// loop's own answer to it as an asker. So the architect and the controller are told nothing of
+// it, and the woken agent acts on it.
 type releasedWakes struct {
 	outbox *outbox
 	now    func() time.Time
@@ -56,8 +71,27 @@
 	return nil
 }
 
-// A pause holds this row until resume. Only the session on the row may
-// receive it. A claim that has ended uses the undelivered decision route.
+// agentMessage publishes the message of an agent_message row (record.AgentMessage), one the
+// answer loop does not answer for an agent whose claim the daemon released (releasedWakes), to
+// the Envoy role topic of the claim the row names (record.AgentMessage.Claim), a numbered agent's
+// included, and to nothing else. A row that names no claim, as a daemon before that field queued
+// it, is for its role's own claim on the row's issue (record.ClaimOrOwn). The row is delivered
+// as deliverHeld delivers a held message: that claim is woken where it is released, and the row
+// waits on its backoff, or for the turn of a launch the wake pacing holds (parkedWait), until a
+// session holds the role, and then publishes once. The row and not the listener keeps the
+// message: a kept copy lives one hour from its publish, which a wake the pacing or a pause holds
+// can outlast. A project's pause holds the row (record.pauseHolds), and the row's first attempt
+// after the resume wakes the role with that pause's held wake (record.OutboxRow.HeldByPause).
+//
+// Each attempt first finishes the row undelivered, with one log line naming why, once no wake can
+// bring the claim back: the issue is not recorded, or it has left the workflow or its tree
+// lingers (wakeable), where a close stops the claim rather than a wake resuming it. What
+// follows — a claim that failed or ended, the design gate, the wake and the publish — is
+// deliverHeld's. A person's decision on the agent's ask that the row carries
+// (record.AgentMessage.Decision) goes on, at each of those undelivered ends and before the row
+// finishes, as the decision of an agent that is not released does (passUndelivered), for the
+// agent's conversation the row names: no session of the claim takes the message any more, and the
+// decision would reach nobody.
 func (r *outbox) agentMessage(ctx context.Context, row record.OutboxRow, payload record.AgentMessage) error {
 	if r.notices == nil {
 		return errors.New("agent message executor has no Envoy publisher")
@@ -76,7 +110,7 @@
 	if decision != nil {
 		attributes = append(attributes, "decision", decision.ID)
 	}
-	return r.deliverHeld(ctx, row, heldMessage{token: token, role: payload.Role, session: payload.Session,
+	return r.deliverHeld(ctx, row, heldMessage{token: token, role: payload.Role,
 		what: fmt.Sprintf("the message for the released %s of %s", payload.Role, row.Issue), message: payload.Text,
 		attributes: attributes,
 		end: func(ctx context.Context, delivered bool, _ uint64) error {
@@ -91,60 +125,6 @@
 		},
 		claimEnded: "outbox message for a released agent finished undelivered: the role's claim has failed or ended",
 		delivered:  "outbox message for a released agent delivered"})
-}
-
-// Phase owners start during the resume pass. A root architect can be
-// stopped outside its own phase. Use the same session wake the listener
-// would report, keyed by this row so a retry cannot start it twice.
-func (r *outbox) resumeForMessage(ctx context.Context, row record.OutboxRow, m heldMessage) error {
-	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
-	result, err := intake.ApplyFact(ctx, r.pool, releasedAgentSource, key, intake.ListenerWake{
-		Kind: intake.ListenerWakeAgent, Session: m.session, At: row.CreatedAt, Report: key,
-	}, r.handlers...)
-	if err != nil {
-		return fmt.Errorf("wake session %s: %w", m.session, err)
-	}
-	if result.Refusal != nil {
-		return fmt.Errorf("wake session %s refused: %v", m.session, result.Refusal)
-	}
-	return wait.Routine(wait.Errorf("%s waits for session %s to resume", m.what, m.session))
-}
-
-// Checking the role holder alone leaves a race with a fresh-session retry.
-// The daemon sends its own notice directly to the recorded session. It is
-// never a delegated answer, and must not re-enter the answer loop.
-func (r *outbox) sendSessionNotice(ctx context.Context, row record.OutboxRow, m heldMessage, message string) (string, error) {
-	publisher, ok := r.notices.(answerloop.Envoy)
-	if !ok {
-		return "", errors.New("the agent message publisher cannot send to a session")
-	}
-	topic := notify.RoleTopicPrefix + string(m.token)
-	key := record.OutboxPublishKey(row.ID, row.CreatedAt)
-	if err := r.heldBack(ctx, topic, key); err != nil {
-		return "", err
-	}
-	if before, sent := r.sentBefore(ctx, row); sent {
-		return before.holder, nil
-	}
-	holder, state, err := r.notices.RoleHolder(ctx, string(m.token))
-	if err != nil {
-		return "", err
-	}
-	if holder != m.session || state != notify.StateLive {
-		return "", wait.Errorf("%s waits for %s to hold %s live, found %s", m.what, m.session, m.token, holderNamed(holder, state))
-	}
-	message, payload, key, err := r.firstPublish(ctx, row, message, message, key)
-	if err != nil {
-		return "", err
-	}
-	if err := publisher.Send(ctx, notify.Message{
-		Target: m.session, SourceSession: dispatch.DaemonSession(r.dispatchProject), Text: message,
-		IdempotencyKey: key, LiveOnly: true,
-	}); err != nil {
-		return "", err
-	}
-	r.recordRoleNotice(ctx, row, topic, message, m.session, false, payload, key, []claim.Role{m.role})
-	return m.session, nil
 }
 
 // carriedDecision is the person's decision an agent_message row carries
diff --git a/packages/daemon/internal/daemon/merge_queue_removal.go b/packages/daemon/internal/daemon/merge_queue_removal.go
--- a/packages/daemon/internal/daemon/merge_queue_removal.go
+++ b/packages/daemon/internal/daemon/merge_queue_removal.go
@@ -99,7 +99,6 @@
 
 type heldMessage struct {
 	token      claim.Token
-	session    string
 	role       claim.Role
 	what       string
 	message    string
@@ -130,14 +129,6 @@
 		r.releaseReviewHold(row.Issue, m.token, row.ID)
 		return nil
 	}
-	if m.session != "" {
-		if !held.HoldsSession(m.session) {
-			return wait.Routine(wait.Errorf("%s is for session %s, but %s now records %s", m.what, m.session, m.token, held.Session))
-		}
-		if held.State == supervise.StateQueued {
-			return r.resumeForMessage(ctx, row, m)
-		}
-	}
 	if r.supervisor != nil && r.supervisor.deps.DeliveryWaits != nil {
 		if reviewWait := r.supervisor.deps.DeliveryWaits(held.Claim, m.reviews, outboxHoldSource(row.ID)); reviewWait != nil {
 			return reviewWait
@@ -178,16 +169,7 @@
 	if m.mergeRules {
 		message = supervise.MergingTask(message, row.Issue, r.commentReviews())
 	}
-	var holder string
-	var published error
-	if m.session != "" {
-		if !launch.HoldsSession(m.session) || supervise.Unregistered(launch.State) {
-			return wait.Errorf("%s waits for session %s to register", m.what, m.session)
-		}
-		holder, published = r.sendSessionNotice(ctx, row, m, message)
-	} else {
-		holder, published = r.publishTo(ctx, row, notify.RoleTopicPrefix+string(m.token), message, message, record.OutboxPublishKey(row.ID, row.CreatedAt), m.role)
-	}
+	holder, published := r.publishTo(ctx, row, notify.RoleTopicPrefix+string(m.token), message, message, record.OutboxPublishKey(row.ID, row.CreatedAt), m.role)
 	switch {
 	case published == nil && holder != "" && launch.Session != "" && !launch.HoldsSession(holder):
 		return wait.Errorf("%s was stored for session %s, which is not %s, the session of its %s's launch %d: it waits for that session to hold the role",
diff --git a/packages/daemon/internal/daemon/pause.go b/packages/daemon/internal/daemon/pause.go
--- a/packages/daemon/internal/daemon/pause.go
+++ b/packages/daemon/internal/daemon/pause.go
@@ -150,10 +150,7 @@
 }
 
 func pausable(c supervise.Claim, held store.Pause) bool {
-	// Match liveClaimsOf. A session already queued without a process was
-	// not stopped by this pause, even when supervision still knows it.
-	return (!c.RunsNothing() || c.Locator != nil) && !c.Gone() && !c.ProjectReleased() &&
-		(held.HoldsController() || !claim.IsController(c.Role, c.Issue, c.Tree))
+	return !c.Gone() && !c.ProjectReleased() && (held.HoldsController() || !claim.IsController(c.Role, c.Issue, c.Tree))
 }
 
 func stopTokens(stops []store.PauseStopClaim) []string {
CONTROL
exercise() (
  cd packages/daemon
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=8m -run "$1" -v ./internal/daemon
)
git apply "$report/negative.patch"
status=0
if exercise '^(TestPauseCatchUpDoesNotTakeAnAlreadyQueuedSession|TestAnOldWakeNeverReachesTheReplacementSession)$' >"$report/control.log" 2>&1; then echo 'previous source passed the regression tests'; status=1; fi
cat "$report/control.log"
for match in 'catch-up claimed an already queued session' 'the replacement took the old session'; do
  grep -Fq -- "$match" "$report/control.log" || { echo "UNKNOWN: missing challenge: $match"; status=1; }
done
git apply --reverse "$report/negative.patch"
sha256sum --check --quiet "$report/changed.sha256"
exercise '^(TestPauseCatchUpDoesNotTakeAnAlreadyQueuedSession|TestAnOldWakeNeverReachesTheReplacementSession|TestPausedAnswerWakeStaysWithTheStoppedSessionUntilResume|TestRestorationGateRejectsAHandOffAfterFailedBackfill|TestTheBootOfAPausedProjectStopsALiveClaimOfAnotherProjectsIssue|TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume)$' >"$report/candidate.log" 2>&1 || status=1
cat "$report/candidate.log"
for check in TestPauseCatchUpDoesNotTakeAnAlreadyQueuedSession TestAnOldWakeNeverReachesTheReplacementSession TestPausedAnswerWakeStaysWithTheStoppedSessionUntilResume TestRestorationGateRejectsAHandOffAfterFailedBackfill TestTheBootOfAPausedProjectStopsALiveClaimOfAnotherProjectsIssue TestARoleMessageThePauseHeldForARoleItStoppedIsDeliveredOnceAfterTheResume; do
  grep -q -- "^--- PASS: $check " "$report/candidate.log" || { echo "UNKNOWN: no pass for $check"; status=1; }
done
if grep -q -- '--- SKIP:' "$report/candidate.log"; then status=1; fi
exit "$status"
