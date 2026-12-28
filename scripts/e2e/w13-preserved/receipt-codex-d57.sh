set -euo pipefail
umask 077
git fetch --no-tags /work/in/source.bundle refs/heads/work/w13-combined
git switch --detach FETCH_HEAD
test "$(git rev-parse HEAD)" = dcb83c7c6eccc074d33457c7ca0927bda6178a36
test "$(git rev-parse HEAD^{tree})" = 6cbc7b297d5301a7481606e7a6db0c66e3a344c3
git log -1 --format="W13 tested %H tree %T"
report=/work/live-requests
mkdir -p "$report"
sha256sum /work/in/receipt.patch | tee "$report/patch.sha256"
git apply --index --whitespace=nowarn /work/in/receipt.patch
git write-tree | tee "$report/actual-tree"
test "$(cat "$report/actual-tree")" = 5e66b96a9c323176af55798d093d08246adb85fa 
test "$(git write-tree)" = 5e66b96a9c323176af55798d093d08246adb85fa
cat >"$report/selector.patch" <<'W13_EOF'
--- a/scripts/e2e/lib/session-recovery-host.ts
+++ b/scripts/e2e/lib/session-recovery-host.ts
@@ -1,3 +1,4 @@
+import { pickDeliveryMode } from "./delivery-mode";
 import { createHash } from "node:crypto";
 import {
   closeSync,
@@ -403,7 +404,7 @@
   };
   const open = async () => {
     await page.goto(`${dispatch}/agents/${session}/live`);
-    await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
+    await pickDeliveryMode(page.getByRole("combobox", { name: "Delivery mode" }), "steer");
     await page.getByTestId("agent-composer").waitFor();
   };
   const send = (body: string) => sendFromBrowser(setup, host, session, body);
--- a/scripts/e2e/lib/session-recovery-codex.ts
+++ b/scripts/e2e/lib/session-recovery-codex.ts
@@ -1,3 +1,4 @@
+import { pickDeliveryMode } from "./delivery-mode";
 import { Database } from "bun:sqlite";
 import { existsSync, readFileSync } from "node:fs";
 import { join } from "node:path";
@@ -96,7 +97,7 @@
     return answer.ok && (await answer.json()).state === "live";
   });
   await page.goto(`${surface.dispatch}/agents/${fixture.sessionId}/live`);
-  await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
+  await pickDeliveryMode(page.getByRole("combobox", { name: "Delivery mode" }), "steer");
   await page.getByTestId("agent-composer").waitFor();
 }
 
@@ -655,7 +656,7 @@
     return answer.ok && (await answer.json()).state === "live";
   });
   await page.goto(`${setup.dispatch}/agents/${session}/live`);
-  await page.getByRole("combobox", { name: "Delivery mode" }).selectOption("steer");
+  await pickDeliveryMode(page.getByRole("combobox", { name: "Delivery mode" }), "steer");
   await page.getByTestId("agent-composer").waitFor();
   return { scenario, session, directory, stateDirectory, take, registered };
 }
W13_EOF
printf '%s  %s\n' d82230c536dfafa7b1a5483bd6e3f591c08a36414fd2de9d4c210b2394eb6c43 "$report/selector.patch" | sha256sum --check
git apply --check --index "$report/selector.patch"
git apply --index "$report/selector.patch"
git write-tree | tee "$report/selector.tree"
test "$(git write-tree)" = 8c6aba71a00f30e8aff20666bb5e4e55c0fbca02
test "$(git write-tree)" = 8c6aba71a00f30e8aff20666bb5e4e55c0fbca02
cat >"$report/activity.patch" <<'W13_EOF'
--- a/packages/dispatch/web/src/features/agent-view/AgentConversationPage.tsx
+++ b/packages/dispatch/web/src/features/agent-view/AgentConversationPage.tsx
@@ -171,6 +171,11 @@
   return advertised.length === 0 ? ["aside"] : advertised;
 }
 
+function sentAgainTurn(mutationKey: readonly string[]): string | undefined {
+  const [scope, , action, turn] = mutationKey;
+  return scope === "agent-live" && action === "send-again" ? turn : undefined;
+}
+
 function sessionHeldLine(count: number, reason: NonNullable<Agent["held_reason"]>): string {
   const messages = `${count} ${count === 1 ? "message" : "messages"} held`;
   switch (reason) {
@@ -185,11 +190,6 @@
     case "behind_undecided":
       return `${messages}, starting with one the session has not confirmed`;
   }
-}
-
-function sentAgainTurn(mutationKey: readonly string[]): string | undefined {
-  const [scope, , action, turn] = mutationKey;
-  return scope === "agent-live" && action === "send-again" ? turn : undefined;
 }
 
 export function AgentConversationPage({
@@ -489,89 +489,98 @@
         ) : null}
         {paneControls}
       </header>
-      {agent !== undefined && (agent.held_count ?? 0) > 0 && agent.held_reason != null ? (
-        <p className={`mt-2 text-sm ${textMutedOnCanvas}`} data-testid="session-held">
-          {sessionHeldLine(agent.held_count ?? 0, agent.held_reason)}
-        </p>
-      ) : null}
-      {stored.isError ? (
-        <p className={`mt-2 text-sm ${dangerText}`}>
-          Could not load your messages with this session.
-        </p>
-      ) : null}
-      {status === "unavailable" ? (
-        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-stream-unavailable">
-          This Dispatch cannot reach the session's conversation.
-        </p>
-      ) : null}
-      {}
-      {current && agent !== undefined && noDelivery !== undefined ? (
-        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-takes-no-messages">
-          {noDelivery}
-        </p>
-      ) : null}
-      {switchRefusal === null ? null : (
-        <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-send-error">
+      <div className="flex min-h-0 flex-1 gap-4">
+        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
+          {agent !== undefined && (agent.held_count ?? 0) > 0 && agent.held_reason != null ? (
+            <p className={`mt-2 text-sm ${textMutedOnCanvas}`} data-testid="session-held">
+              {sessionHeldLine(agent.held_count ?? 0, agent.held_reason)}
+            </p>
+          ) : null}
+          {stored.isError ? (
+            <p className={`mt-2 text-sm ${dangerText}`}>
+              Could not load your messages with this session.
+            </p>
+          ) : null}
+          {status === "unavailable" ? (
+            <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-stream-unavailable">
+              This Dispatch cannot reach the session's conversation.
+            </p>
+          ) : null}
           {}
-          {switchRefusal instanceof SendStoppedError
-            ? stoppedWriteNote("the switch", "sent", {
-                anew: "Picking a model or thinking level again sends a new switch.",
-              })
-            : `Could not send: ${apiErrorMessage(switchRefusal, "could not reach the session")}`}
-        </p>
-      )}
-      {}
-      <ErrorBoundary region="this conversation" resetKey={sessionId}>
-        <AgentRuntimeThread
-          commands={commands}
-          conversation={conversation}
-          empty={texts?.empty ?? NOTHING_YET_TEXT}
-          firstScreenReady={replays > 0 || status === "not-answering" || status === "unavailable"}
-          front={front}
-          history={history}
-          modes={modes}
-          notice={texts?.notice}
-          onPickMode={setPicked}
-          onSend={onSend}
-          ownSendCount={ownSendCount}
-          sends={sends}
-          placeholder={
-            switchPending
-              ? "Waiting for the session to answer the switch…"
-              : `Delivered as ${MODE_LABELS[mode]} — Message ${label}…`
-          }
-          replayCount={replays}
-          replayedIds={replayedIds}
-          resetKey={sessionId}
-          sendAgain={{ pending: sendingAgain, press: onSend }}
-          sendDisabled={switchPending}
-          sessionId={sessionId}
-          sessionGone={listFact === "gone" || (current && agent === undefined)}
-          stop={{
-            control:
-              stopTurn === null
-                ? undefined
-                : {
-                    busy: stopPending || stopEnding,
-                    press: () => void onStop(stopTurn),
-                  },
-            outcome: stopPending && stopTurn === null ? "Stopping…" : stopOutcome,
-            unavailable: stopUnavailable,
-          }}
-          stored={stored.data}
-          storedPending={stored.isPending}
-          streamStatus={status}
-          viewer={viewer?.kind === "user" ? viewer.login : undefined}
-        />
-      </ErrorBoundary>
-      <div className={`shrink-0 ${HIDDEN_WITH_KEYBOARD}`} ref={footerRef}>
-        {}
-        <div
-          className="mt-2 flex items-center gap-2 text-xs"
-          data-testid="agent-composer-footer"
-          tabIndex={-1}
-          {...{ [DIALOG_RETURN_ATTRIBUTE]: "" }}
-        >
+          {current && agent !== undefined && noDelivery !== undefined ? (
+            <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-takes-no-messages">
+              {noDelivery}
+            </p>
+          ) : null}
+          {switchRefusal === null ? null : (
+            <p className={`mt-2 text-sm ${dangerText}`} data-testid="agent-send-error">
+              {}
+              {switchRefusal instanceof SendStoppedError
+                ? stoppedWriteNote("the switch", "sent", {
+                    anew: "Picking a model or thinking level again sends a new switch.",
+                  })
+                : `Could not send: ${apiErrorMessage(switchRefusal, "could not reach the session")}`}
+            </p>
+          )}
+          {}
+          <PillSheetContainer.Provider value={viewRef}>
+            <ErrorBoundary region="this conversation" resetKey={sessionId}>
+              <AgentRuntimeThread
+                activity={{
+                  onOpenSubagents: setOpenedSubagents,
+                  openedSubagents,
+                  pills: !paneShown,
+                  sessionName: label,
+                  wide,
+                }}
+                announceAs={besideAnother ? label : undefined}
+                commands={commands}
+                conversation={conversation}
+                dispatchCards={dispatchCards}
+                empty={texts?.empty ?? NOTHING_YET_TEXT}
+                firstScreenReady={
+                  replays > 0 || status === "not-answering" || status === "unavailable"
+                }
+                front={front}
+                history={history}
+                modes={modes}
+                notice={texts?.notice}
+                onPickMode={setPicked}
+                onSend={onSend}
+                onWindowEnd={onWindowEnd}
+                ownSendCount={ownSendCount}
+                sends={sends}
+                placeholder={
+                  switchPending
+                    ? "Waiting for the session to answer the switch…"
+                    : `Delivered as ${MODE_LABELS[mode]} — Message ${label}…`
+                }
+                replayCount={replays}
+                replayedIds={replayedIds}
+                resetKey={sessionId}
+                sendAgain={{ pending: sendingAgain, press: onSend }}
+                sendDisabled={switchPending}
+                sessionId={sessionId}
+                sessionGone={listFact === "gone" || (current && agent === undefined)}
+                stop={{
+                  control:
+                    stopTurn === null
+                      ? undefined
+                      : {
+                          busy: stopPending || stopEnding,
+                          press: () => void onStop(stopTurn),
+                        },
+                  outcome: stopPending && stopTurn === null ? "Stopping…" : stopOutcome,
+                  unavailable: stopUnavailable,
+                }}
+                stored={stored.data}
+                storedPending={stored.isPending}
+                streamStatus={status}
+                viewer={viewer?.kind === "user" ? viewer.login : undefined}
+                windowRead={windowRead}
+              />
+            </ErrorBoundary>
+          </PillSheetContainer.Provider>
           <div
             className={`shrink-0 ${HIDDEN_WITH_KEYBOARD}`}
             hidden={openedSubagents.length > 0}
--- a/scripts/e2e/envoy-session-recovery.ts
+++ b/scripts/e2e/envoy-session-recovery.ts
@@ -635,6 +635,10 @@
     extraHTTPHeaders: { "X-Dispatch-User": "live-delivery" },
   });
   const page = await context.newPage();
+  page.on("pageerror", (error) => emit({ kind: "page-error", message: error.message, where: error.stack?.split("\n").slice(0, 3) }));
+  page.on("console", (entry) => {
+    if (entry.type() === "error") emit({ kind: "page-console-error", message: entry.text().slice(0, 500) });
+  });
   const debugPort = Number(
     readFileSync(join(profile, "DevToolsActivePort"), "utf8").split("\n")[0]
   );
W13_EOF
printf '%s  %s\n' f8df2ffbf735fe2b0cfd167b089cf325e2f05ba243a48489fafdd8c271c8ba65 "$report/activity.patch" | sha256sum --check
git apply --check --index "$report/activity.patch"
git apply --index "$report/activity.patch"
git write-tree | tee "$report/activity.tree"
test "$(git write-tree)" = 08c776311bc4a928b16e9fcb07f07ac356a55077
git diff --cached --name-only > "$report/files"
test "$(wc -l < "$report/files")" = 735
test "$(git write-tree)" = 08c776311bc4a928b16e9fcb07f07ac356a55077
cat >"$report/receipt-fixture.patch" <<'W13_EOF'
--- a/packages/envoy/internal/dispatch/api/message_write_receipts_test.go
+++ b/packages/envoy/internal/dispatch/api/message_write_receipts_test.go
@@ -710,10 +710,33 @@
 		readWithdrawnMessage(t, world.handler, world.message.ID+"?as_of="+after.UTC().Format(time.RFC3339Nano)).Deliveries[0])
 }
 
+func TestWriteReceiptHandoffWaitsForTheNativeWrite(t *testing.T) {
+	t.Parallel()
+	world := newWriteReceiptWorld(t)
+	world.accept(t, "handoff")
+	world.accept(t, "handoffs")
+	waiting := world.read(t)
+	if waiting.State != model.DeliveryStateQueued || deref(waiting.Handoff) != model.HandoffRecorded ||
+		deref(waiting.WriteReceipt) != model.WriteReceiptPending || waiting.WrittenAt != nil || waiting.AcceptedAt == nil {
+		t.Fatalf("unwritten handoff cannot be sent: %+v", waiting)
+	}
+	cut := databaseClock(t, world.database)
+	awaitDatabasePast(t, world.database, cut)
+	world.accept(t, "written")
+	if written := world.read(t); written.State != model.DeliveryStateSent || written.WrittenAt == nil ||
+		written.Attempt != waiting.Attempt || written.SessionID != waiting.SessionID || !written.AcceptedAt.Equal(*waiting.AcceptedAt) {
+		t.Fatalf("native write did not settle the same acceptance: %+v", written)
+	}
+	before := readWithdrawnMessage(t, world.handler, world.message.ID+"?as_of="+cut.UTC().Format(time.RFC3339Nano)).Deliveries
+	if len(before) != 1 || before[0].State != model.DeliveryStateQueued || before[0].WrittenAt != nil {
+		t.Fatalf("the later native write changed the earlier disposition: %+v", before)
+	}
+}
+
 func TestWriteReceiptExpiryKeepsTheReachedSessionInTheStoreCensus(t *testing.T) {
 	t.Parallel()
 	world := newWriteReceiptWorld(t)
-	if accepted := world.accept(t, "handoff"); accepted.State != model.DeliveryStateSent {
+	if accepted := world.accept(t, "handoff"); accepted.State != model.DeliveryStateQueued {
 		t.Fatalf("the accepted Send = %+v, want the attempt the listener took", accepted)
 	}
 	requireStoreCensusZero(t, world.database, "after the listener took the Send")
@@ -1017,7 +1040,7 @@
 
 func TestWriteReceiptNativeConfirmationPreservesThePendingSettleAndRecordsALateSession(t *testing.T) {
 	t.Parallel()
-	for _, outcome := range []string{"sent", "duplicate", "expired", "listener failure"} {
+	for _, outcome := range []string{"sent", "duplicate", "expired", "listener failure", "unwritten"} {
 		t.Run(outcome, func(t *testing.T) {
 			world := &writeReceiptWorld{}
 			received := make(chan string, 1)
@@ -1079,6 +1102,22 @@
 			world.message = model.Message{ID: id, Deliveries: []model.MessageDelivery{{SessionID: "s1"}}}
 			world.accept(t, "handoff")
 			requireNoSessionNode(t, world.database, "s1", "the delivery sender still owns its pending attempt")
+			if outcome == "unwritten" {
+				world.accept(t, "handoffs")
+				releaseSend()
+				response := testwait.Receive(t, "the listener to acknowledge the envelope", finished)
+				if response.Code != http.StatusCreated {
+					t.Fatalf("create direct Send: %d %s", response.Code, response.Body.String())
+				}
+				settled := settledMessageDelivery(t, world.database, id, 1)
+				if settled.State != model.DeliveryStateQueued || deref(settled.WriteReceipt) != model.WriteReceiptPending || settled.WrittenAt != nil {
+					t.Fatalf("listener settlement claimed an unwritten handoff: %+v", settled)
+				}
+				if taken := world.accept(t, "written"); taken.State != model.DeliveryStateSent || taken.WrittenAt == nil {
+					t.Fatalf("the native write did not settle the queued handoff: %+v", taken)
+				}
+				return
+			}
 			if outcome == "expired" {
 				if err := world.server.reconcileWriteReceipt(t.Context(), world.due(t)); err != nil {
 					t.Fatal(err)
@@ -1632,7 +1671,7 @@
 	}
 	got := world.read(t)
 	if deref(got.Handoff) != model.HandoffRecorded || deref(got.WriteReceipt) != model.WriteReceiptPending ||
-		got.WrittenAt != nil || got.WriteReceiptExpiredAt != nil || got.State == model.DeliveryStateFailed || got.Error != nil {
+		got.WrittenAt != nil || got.WriteReceiptExpiredAt != nil || got.State != model.DeliveryStateQueued || got.Error != nil {
 		t.Fatalf("resumed handoff without a take = %+v", got)
 	}
 }
W13_EOF
printf '%s  %s\n' f85bef720a61f903e0311788a44e96f0803af008336996566933e7305e0218a8 "$report/receipt-fixture.patch" | sha256sum --check
git apply --check --index "$report/receipt-fixture.patch"
git apply --index "$report/receipt-fixture.patch"
git write-tree | tee "$report/receipt-fixture.tree"
test "$(git write-tree)" = 79bf477e44490549c149b509ebb1246e169fa656
test "$(git write-tree)" = 79bf477e44490549c149b509ebb1246e169fa656
cat >"$report/queued.patch" <<'W13_EOF'
--- a/packages/envoy/internal/dispatch/api/message_delivery.go
+++ b/packages/envoy/internal/dispatch/api/message_delivery.go
@@ -484,6 +484,8 @@
 	}
 	accepted, err := scanMessageDelivery(tx.QueryRow(ctx, `
 		update message_deliveries set accepted_at = now(), accepted_as = $3,
+			state = case when $6 and state = 'sent' and not `+messageDeliverySettledSQL+`
+				then 'queued' else state end,
 			write_receipt = case when $4 then 'pending' end,
 			write_receipt_due_at = case when $4 and not `+messageDeliverySettledSQL+`
 				then now() + $5::bigint * interval '1 microsecond' end,
@@ -511,6 +513,16 @@
 		s.writeHandlerError(w, r, err)
 		return
 	}
+	// The listener can settle first. Date the change so reads at an earlier cut keep
+	// the listener's original receipt and later reads see the pending native write.
+	var waiting model.Event
+	if state != accepted.State {
+		waiting, err = s.appendEvent(ctx, tx, messageDeliveryReceipt(message, actor, accepted, ""))
+		if err != nil {
+			s.writeHandlerError(w, r, err)
+			return
+		}
+	}
 	if err := tx.Commit(ctx); err != nil {
 		s.writeHandlerError(w, r, err)
 		return
@@ -522,6 +534,9 @@
 		}
 	}
 	s.publish(ctx, appended)
+	if state != accepted.State {
+		s.publish(ctx, waiting)
+	}
 	WriteJSON(w, http.StatusOK, acceptedDelivery{
 		MessageDelivery: accepted, Body: message.Body, Answered: acceptAnswered(accepted),
 	})
--- a/packages/envoy/internal/dispatch/api/message_write_receipts.go
+++ b/packages/envoy/internal/dispatch/api/message_write_receipts.go
@@ -360,7 +360,7 @@
 			return attempt.HandedOverAt != nil || messageDeliverySettled(attempt)
 		},
 		set: `handoff = 'recorded', handed_over_at = now(),
-			state = case when write_receipt_expired_at is not null then 'sent' else state end,
+			state = case when write_receipt_expired_at is not null then 'queued' else state end,
 			error = case when write_receipt_expired_at is null then error end,
 			write_receipt = case when write_receipt_expired_at is not null then 'pending' else write_receipt end,
 			write_receipt_expired_at = null`,
--- a/packages/envoy/internal/dispatch/api/relay_message_intent.go
+++ b/packages/envoy/internal/dispatch/api/relay_message_intent.go
@@ -199,7 +199,10 @@
 	row, err := scanMessageDelivery(tx.QueryRow(ctx, `
 		update message_deliveries d
 		set envelope_id = $4,
-		    state = case when d.accepted_at is not null and $5 = 'failed' then 'sent' else $5 end,
+		    state = case
+			when d.handoff is not null and d.write_receipt = 'pending' and d.withdrawn_at is null and d.reply_id is null then 'queued'
+			when d.accepted_at is not null and $5 = 'failed' then 'sent'
+			else $5 end,
 		    error = case when d.accepted_at is null then $6 end, duplicate = $7,
 		    session_id = case when $9::boolean then $10::text else d.session_id end,
 		    held_reason = case when d.accepted_at is null and $5 = 'failed' then null else d.held_reason end,
W13_EOF
printf '%s  %s\n' b80cc0d366a5c963b8f86e6b05461266ae371317606dfe59519bb8e8b79feae8 "$report/queued.patch" | sha256sum --check
git apply --check --index "$report/queued.patch"
git apply --index "$report/queued.patch"
git write-tree | tee "$report/queued.tree"
test "$(git write-tree)" = 0a1521b879f823e272efcbdf5e35e47efb25e196
test "$(git write-tree)" = 0a1521b879f823e272efcbdf5e35e47efb25e196
cat >"$report/boundaries.patch" <<'W13_EOF'
--- a/scripts/e2e/lib/session-recovery-host.ts
+++ b/scripts/e2e/lib/session-recovery-host.ts
@@ -907,11 +907,24 @@
         `Dispatch did not answer the ${host} host's handoff record of the Send 200`
       );
     if (scenario === "slash-never") await proof.requireUnwrittenRefusal(id, refusedToken);
-    if (scenario === "receipt-never")
-      requireCondition(
-        proof.counts(token).users === 1,
+    if (scenario === "receipt-never") {
+      const observed = proof.counts(token);
+      const matched = proof.transcriptFiles().flatMap((file) => readFileSync(file, "utf8").split("\n").flatMap((line, index) => {
+        if (!line.includes(token)) return [];
+        let row;
+        try { row = JSON.parse(line); } catch { return [{ index, partial: true }]; }
+        const text = JSON.stringify(row.message?.content ?? row.attachment?.prompt ?? "");
+        const at = text.indexOf(token);
+        return [{ file, index, type: row.type, meta: row.isMeta, uuid: row.uuid, role: row.message?.role,
+          contains: at >= 0, card: /envoy:|<channel\b/.test(text), exact: text.includes(body),
+          typeName: row.attachment?.type, session: row.sessionId }];
+      }));
+      emit({ kind: "at-write", id, host, token, observed, matched });
+      requireCondition(
+        observed.users === 1,
         `invalid ${host} receipt-never premise: the host posted the Send's written receipt with no native user row of it`
       );
+    }
     await proof.stop(
       scenario === "slash-never" || scenario === "receipt-never" ? "SIGKILL" : "SIGTERM"
     );
--- a/scripts/e2e/envoy-session-recovery.ts
+++ b/scripts/e2e/envoy-session-recovery.ts
@@ -486,7 +486,8 @@
         const held = gate;
         if (held.sticky !== true) gates.delete(gate.kind);
         held.id ??= route.id;
-        emit({ kind: "http-held", boundary: kind, id: route.id });
+        emit({ kind: "http-held", boundary: kind, id: route.id,
+          ...(kind === "written" ? { taken: JSON.parse(body || "{}").taken ?? null } : {}) });
         await held.release.promise;
         if (held.drop) {
           observe({ at: Date.now(), phase: "dropped", ...route });
@@ -679,6 +680,16 @@
     held: (marker: string) => modelHolds.has(marker),
     release: (marker: string) => modelHolds.get(marker)?.resolve(),
   };
+  const caseErrors: string[] = [];
+  const failedCase = (host: string, problem: unknown) => {
+    const error = String(problem instanceof Error ? problem.stack ?? problem.message : problem).slice(0, 1800);
+    caseErrors.push(error);
+    emit({ kind: "scenario-failed", host, error });
+    for (const held of holds) {
+      disarm(held);
+      held.release.resolve();
+    }
+  };
   if (runsHosts) {
     const hosts = selection === "silent-command" ? (["pi"] as const) : (["cc", "pi"] as const);
     for (const host of hosts) {
@@ -702,7 +713,12 @@
         else await piRecovery(proof, selection);
       }
       if (hostWindows.length > 0)
-        await recoveryWindows(proof, wire, heartbeatMs, goneHorizonMs, hostWindows);
+        try {
+          await recoveryWindows(proof, wire, heartbeatMs, goneHorizonMs, hostWindows);
+        } catch (error) {
+          failedCase(host, error);
+          if (proof.alive(proof.current)) await proof.stop("SIGTERM");
+        }
       if (runsStop) await stopOpenAccept(proof, wire, modelSteps, heartbeatMs, boundMs);
     }
   }
@@ -810,7 +826,8 @@
   }
   if (codexRecoveryCases.length > 0) {
     const recoveryProcess = join(root, "packages/claude-envoy/tests/codex-served-recovery.ts");
-    await codexRecovery(
+    for (const selectedCase of codexRecoveryCases) try {
+      await codexRecovery(
       {
         ...surface,
         listener: configs.pi.envoy.url,
@@ -870,8 +887,11 @@
         },
       },
       wire,
-      codexRecoveryCases
-    );
+      [selectedCase]
+      );
+    } catch (error) {
+      failedCase(selectedCase, error);
+    }
   }
   for (const sharedCase of sharedCodexCases) {
     const fixture = await servedFixture<ServedSharedCodex>(
@@ -934,6 +954,7 @@
       );
     await fixture.close();
   }
+  if (caseErrors.length) throw new Error(caseErrors.join("\n"));
   await nats.close();
   closeBus = undefined;
   await context.close();
W13_EOF
printf '%s  %s\n' 815074de4ea6531f4b6d222bd5154efde9acfafd1291b962e2e81103a70ff388 "$report/boundaries.patch" | sha256sum --check
git apply --check --index "$report/boundaries.patch"
git apply --index "$report/boundaries.patch"
git write-tree | tee "$report/boundaries.tree"
test "$(git write-tree)" = c505a493f231ecbac872720b542e8ec19c751702
test "$(git write-tree)" = c505a493f231ecbac872720b542e8ec19c751702
cat >"$report/owner-inbox.patch" <<'W13_EOF'
--- a/packages/claude-envoy/src/codex/codex-server.ts
+++ b/packages/claude-envoy/src/codex/codex-server.ts
@@ -1836,6 +1836,12 @@
       await requireActive()
     } else if (launch === undefined) throw new Error(CODEX_REFUSAL)
     delivery = codexDelivery
+    if (launch !== undefined) {
+      await codexRelayCall(launch, "inbox", {
+        thread: record.session_id,
+        directory: codexInboxDirectory(stateDirectory, record.session_id),
+      })
+    }
     const nativeReady = (): Promise<void> =>
       transcriptCaughtUp(follower, stopping.signal, TRANSCRIPT_CATCH_UP_MS)
     const deliver = codexDelivery.deliver
W13_EOF
printf '%s  %s\n' 2a2a60bed30b2ae8f84f7c15b5b43f36cf3d54a86f9fa01c44a06c3dc87686e6 "$report/owner-inbox.patch" | sha256sum --check
git apply --check --index "$report/owner-inbox.patch"
git apply --index "$report/owner-inbox.patch"
git write-tree | tee "$report/owner-inbox.tree"
test "$(git write-tree)" = 0024d4c761cb8c21535cf372682cceac020bf6b0
test "$(git write-tree)" = 0024d4c761cb8c21535cf372682cceac020bf6b0
cat >"$report/stop-preserve.patch" <<'W13_EOF'
--- a/packages/envoy-client/src/dispatch-commands/codex-relay.ts
+++ b/packages/envoy-client/src/dispatch-commands/codex-relay.ts
@@ -1,3 +1,4 @@
+import { closeSync, constants, fstatSync, openSync, readSync } from "node:fs";
 import { appendFileSync, mkdirSync, readdirSync, renameSync, rmSync, writeFileSync } from "node:fs";
 import { basename, dirname, isAbsolute, join, resolve } from "node:path";
 import {
@@ -67,10 +68,104 @@
   reported: boolean;
 }
 
+interface RolloutTail {
+  readonly device: number;
+  readonly inode: number;
+  readonly size: number;
+  readonly data: Buffer;
+}
+
+function rolloutTail(path: string | undefined): RolloutTail | undefined {
+  if (!path) return;
+  try {
+    const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW | constants.O_NONBLOCK);
+    try {
+      const stat = fstatSync(fd);
+      if (!stat.isFile()) return;
+      const data = Buffer.alloc(Math.min(stat.size, 1024 * 1024));
+      const offset = stat.size - data.length;
+      if (readSync(fd, data, 0, data.length, offset) !== data.length || data.at(-1) !== 10) return;
+      return { device: stat.dev, inode: stat.ino, size: stat.size, data };
+    } finally {
+      closeSync(fd);
+    }
+  } catch {
+    return undefined;
+  }
+}
+
+// An exec_command can return a background terminal while its item stays in progress.
+// The interrupted turn also writes outputs for aborted calls. Only outputs already on
+// disk before the interrupt prove that a command was handed back to the model.
+function returnedCommands(
+  before: RolloutTail | undefined,
+  after: RolloutTail | undefined,
+  threadId: string,
+  turn: CodexObject,
+  interruptAt: number,
+  commands: ReadonlyMap<string, string>
+): Set<string> | undefined {
+  if (!before || !after || before.device !== after.device || before.inode !== after.inode ||
+      after.size <= before.size || typeof turn.durationMs !== "number") return;
+  const added = after.size - before.size;
+  const boundary = after.data.length - added;
+  if (boundary <= 0 || !after.data.subarray(0, boundary).equals(before.data.subarray(-boundary))) return;
+  const returned = new Set<string>();
+  const calls = [...commands];
+  const results = new Map<string, boolean>();
+  let ended = false;
+  let session = false;
+  const decoder = new TextDecoder("utf-8", { fatal: true });
+  let end = after.data.length - 1;
+  while (end > 0) {
+    const start = after.data.lastIndexOf(10, end - 1) + 1;
+    if (!start && after.size > after.data.length) return;
+    const prior = end < boundary;
+    const line = decoder.decode(after.data.subarray(start, end));
+    end = start - 1;
+    const row = codexObject(JSON.parse(line));
+    const payload = codexObject(row?.payload);
+    if (!row || !payload) return;
+    if (row.type === "event_msg") {
+      if (payload.type === "task_started") {
+        if (prior && payload.turn_id === turn.id && ended && session && !calls.length) return returned;
+        return;
+      }
+      if (payload.type === "task_complete") return;
+      if (payload.type === "turn_aborted") {
+        if (prior || ended || payload.turn_id !== turn.id || payload.reason !== "interrupted" ||
+            payload.duration_ms !== turn.durationMs) return;
+        ended = true;
+      }
+      if (payload.thread_id !== undefined && payload.turn_id === turn.id) {
+        if (payload.thread_id !== threadId) return;
+        if (prior) session = true;
+      }
+    }
+    if (row.type !== "response_item" || typeof payload.call_id !== "string") continue;
+    const meta = codexObject(payload.internal_chat_message_metadata_passthrough);
+    if (!ended || !meta || meta.turn_id !== turn.id) return;
+    const id = payload.call_id;
+    if (payload.type === "function_call_output") {
+      if (results.has(id) || typeof meta.create_time !== "number") return;
+      const at = meta.create_time * 1000;
+      if (!Number.isFinite(at) || at === interruptAt || prior !== (at < interruptAt)) return;
+      results.set(id, prior);
+    } else if (payload.type === "function_call" && payload.name === "exec_command") {
+      const command = calls.pop();
+      if (!prior || !command || command[1] !== id || !results.has(id)) return;
+      if (results.get(id)) returned.add(command[0]);
+      results.delete(id);
+    }
+  }
+}
+
 interface LoadedThread {
   readonly cwd: string;
   readonly admitted: boolean;
-  readonly foreground: Map<string, string>;
+  readonly rollout: string | undefined;
+  readonly commands: Map<string, string>;
+  checking: { interrupt?: { turn: string; answer: Promise<number> } };
   stoppedTurn?: string;
   status: string;
   attached: boolean;
@@ -109,6 +204,8 @@
 
   const interrupts = new Map<string, {
     turn: string;
+    interruptAt: number;
+    before: RolloutTail | undefined;
     answer: Promise<number>;
     finish: (status: number) => void;
   }>();
@@ -159,10 +256,14 @@
   const settleCommands = async (
     threadId: string,
     commands: ReadonlyMap<string, string>,
+    rollout: string | undefined,
+    before: RolloutTail | undefined,
+    turn: CodexObject,
+    interruptAt: number,
     current: () => boolean
   ): Promise<number> => {
     if (commands.size === 0) return 204;
-    const running = async () => {
+    const running = async (skip?: ReadonlySet<string>) => {
       const remaining = new Set<string>();
       const cursors = new Set<string>();
       let cursor: string | undefined;
@@ -173,7 +274,7 @@
         for (const row of page.data) {
           const terminal = codexObject(row);
           if (typeof terminal?.processId !== "string") throw new Error("Missing terminal ID");
-          if (!commands.has(terminal.processId)) continue;
+          if (!commands.has(terminal.processId) || skip?.has(terminal.processId)) continue;
           if (commands.get(terminal.processId) !== terminal.itemId)
             throw new Error("Codex terminal changed owners");
           remaining.add(terminal.processId);
@@ -187,12 +288,17 @@
       return remaining;
     };
     const active = await running();
+    if (!current()) return 503;
+    if (!active.size) return 204;
+    const returned = returnedCommands(before, rolloutTail(rollout), threadId, turn, interruptAt, commands);
+    if (!returned) return 503;
     for (const processId of active) {
+      if (returned.has(processId)) continue;
       if (!current()) return 503;
       const result = await call("thread/backgroundTerminals/terminate", { threadId, processId });
       if (typeof result.terminated !== "boolean") return 503;
     }
-    return active.size === 0 || (await running()).size === 0 ? 204 : 503;
+    return (await running(returned)).size === 0 && current() ? 204 : 503;
   };
 
   const deny = (thread: string): void => {
@@ -312,7 +418,9 @@
     threads.set(id, {
       cwd,
       admitted: allowed,
-      foreground: new Map(),
+      rollout: typeof thread.path === "string" && isAbsolute(thread.path) ? thread.path : undefined,
+      commands: new Map(),
+      checking: {},
       status: typeof status === "string" ? status : "unknown",
       attached: true,
     });
@@ -348,7 +456,7 @@
           item.status === "inProgress" && typeof item.id === "string" &&
           typeof item.processId === "string" && typeof params?.turnId === "string" &&
           params.turnId === approvals.activeTurn(id)) {
-        thread.foreground.set(item.processId, item.id);
+        thread.commands.set(item.processId, item.id);
       }
       if (item?.type === "subAgentActivity" && item.kind === "started") {
         reportThread({ id: item.agentThreadId }, thread.admitted && !refused.has(id), thread.cwd);
@@ -364,7 +472,7 @@
       const previous = interrupts.get(id);
       const turnId = codexObject(params?.turn)?.id;
       if (previous && previous.turn !== turnId) previous.finish(503);
-      if (approvals.activeTurn(id) !== turnId) thread.foreground.clear();
+      if (approvals.activeTurn(id) !== turnId) thread.commands.clear();
       thread.status = "active";
     } else if (packet.method === "turn/completed") {
       const turn = codexObject(params?.turn);
@@ -374,16 +482,13 @@
         else {
           const current = () => interrupts.get(id) === stop && threads.get(id) === thread &&
             acceptsApprovals(id);
-          void settleCommands(id, new Map(thread.foreground), current)
+          void settleCommands(id, new Map(thread.commands), thread.rollout, stop.before, turn, stop.interruptAt, current)
             .then(stop.finish, () => stop.finish(503));
         }
       }
-      if (turn?.id === approvals.activeTurn(id)) thread.foreground.clear();
+      if (turn?.id === approvals.activeTurn(id)) thread.commands.clear();
     } else if (packet.method === "item/completed") {
       const item = codexObject(params?.item);
-      if (item?.type === "commandExecution" && params?.turnId === approvals.activeTurn(id) &&
-          typeof item.processId === "string" && thread.foreground.get(item.processId) === item.id)
-        thread.foreground.delete(item.processId);
       if (item?.type === "userMessage") {
         const entries = messages.get(id) ?? [];
         const index = entries.findIndex(({ messageId }) => messageId === item.clientId);
@@ -580,6 +685,9 @@
         const unix = join(options.directory, `r-${nonce}`);
         const inbox = inboxes.get(id);
         if (!inbox) return new Response(null, { status: 409 });
+        // A second request can finish verifying the owner after the first Stop settles.
+        // Keep its answer only for callers already checking that owner.
+        const checking = thread.checking;
         const owner = await codexControlOwner(appServer, pid, unix, inbox, standbys.get(pid));
         // Older plugins translate 409 into "nothing to stop", even during a
         // live turn. A standby that never registered has no control rights.
@@ -597,28 +705,35 @@
         }
         if (!control || control.sessionId !== id ||
             await codexControlOwner(appServer, pid, unix, inbox, standbys.get(pid)) !== owner ||
-            !acceptsApprovals(id) || inboxes.get(id) !== inbox)
+            !acceptsApprovals(id) || threads.get(id) !== thread || inboxes.get(id) !== inbox)
           return new Response(null, { status: 409 });
         if (control.type === "interrupt") {
           const stop = parseAgentStreamInterrupt(control);
           if (!stop) return new Response(null, { status: 409 });
-          const pending = interrupts.get(id);
+          const pending = checking.interrupt ?? interrupts.get(id);
+          const active = approvals.activeTurn(id);
           if (pending) {
+            if (active !== undefined && active !== pending.turn) return new Response(null, { status: 409 });
             return new Response(null, {
               status: pending.turn === stop.turnId ? await pending.answer : 409,
             });
           }
-          if (approvals.activeTurn(id) !== stop.turnId) return new Response(null, { status: 409 });
+          if (active !== stop.turnId) return new Response(null, { status: 409 });
+          if (checking !== thread.checking) return new Response(null, { status: 409 });
           const answered = Promise.withResolvers<number>();
           const finish = (status: number) => {
             if (interrupts.get(id)?.finish !== finish) return;
             if (status === 204) thread.stoppedTurn = stop.turnId;
+            thread.checking = {};
             interrupts.delete(id);
             clearTimeout(timer);
             answered.resolve(status);
           };
           const timer = setTimeout(() => finish(503), AGENT_STREAM_INTERRUPT_ANSWER_MS);
-          interrupts.set(id, { turn: stop.turnId, answer: answered.promise, finish });
+          const before = thread.commands.size ? rolloutTail(thread.rollout) : undefined;
+          const interruptAt = performance.timeOrigin + performance.now();
+          checking.interrupt = { turn: stop.turnId, answer: answered.promise };
+          interrupts.set(id, { ...checking.interrupt, interruptAt, before, finish });
           // The RPC result only acknowledges the request. Wait for Codex's
           // interrupted completion on this connection before saying it stopped.
           void call("turn/interrupt", { threadId: id, turnId: stop.turnId }).catch(() => finish(503));
--- a/packages/envoy-client/src/__tests__/codex-approvals.test.ts
+++ b/packages/envoy-client/src/__tests__/codex-approvals.test.ts
@@ -266,7 +266,25 @@
   expect(h.responses).toEqual([]);
 });
 
-test("the managed socket keeps R10 and forwards a single response over the original connection", async () => {
+for (const variant of [
+  "distinct",
+  "reuse",
+  "missing",
+  "truncated",
+  "stale",
+  "wrong-session",
+  "no-yield-result",
+  "different-end",
+  "retired-turn",
+  "malformed",
+  "unreadable-at-stop",
+  "rewritten",
+  "short-prelude",
+  "unflushed-result",
+  "incomplete-turn",
+  "mismatched-process",
+  "synthetic-clock",
+]) test(`the managed socket keeps Stop bound to its own foreground command (${variant})`, async () => {
   const directory = mkdtempSync(join(tmpdir(), "codex-decisions-"));
   const backend = join(directory, "backend.sock");
   const catalog = join(directory, "models.json");
@@ -285,7 +303,28 @@
   const starts: unknown[] = [];
   const queued = { id: crypto.randomUUID(), clientUserMessageId: Bun.randomUUIDv7() };
   const foreground = { itemId: "running", processId: "80456" };
-  const background = { itemId: "yielded", processId: "84222" };
+  const background = { itemId: variant === "reuse" ? foreground.itemId : "yielded", processId: "84222" };
+  const rollout = join(directory, "rollout.jsonl");
+  const turnId = variant === "stale" ? "previous-turn" : turn;
+  const session = variant === "wrong-session" ? other : thread;
+  const event = (type: string, payload: object) => JSON.stringify({ type, payload }) + "\n";
+  const task = (type: string, fields = {}) => event("event_msg", { type, turn_id: turnId, ...fields });
+  const commandEvent = (id: string, type: string) => event("response_item", {
+    type,
+    name: "exec_command",
+    call_id: id,
+    internal_chat_message_metadata_passthrough: {
+      turn_id: turnId,
+      create_time: (performance.timeOrigin + performance.now()) / 1000 +
+        (variant === "synthetic-clock" && id === "yielded" ? 60 : 0),
+    },
+  });
+  const running = (variant === "incomplete-turn" ? "" : task("task_started")) +
+    (variant === "malformed" ? "{not json}\n" : "") +
+    task("item_completed", { thread_id: session }) +
+    commandEvent(background.itemId, "function_call") +
+    (variant === "no-yield-result" ? "" : commandEvent(background.itemId, "function_call_output")) +
+    commandEvent(foreground.itemId, "function_call");
   const terminated: unknown[] = [];
   const terminalGone = Promise.withResolvers<void>();
   const verifying = Promise.withResolvers<void>();
@@ -339,7 +378,7 @@
           threadConfigs.push(params.config);
           result = { thread: { id: thread, cwd: directory, status: { type: "idle" } } };
         } else if (method === "thread/resume") {
-          resume.resolve(() => send({ id, result: { thread: { id: thread, cwd: directory } } }));
+          resume.resolve(() => send({ id, result: { thread: { id: thread, cwd: directory, path: rollout } } }));
           return;
         } else if (method === "thread/queue/add") {
           expect(params.clientUserMessageId).toBe(queued.clientUserMessageId);
@@ -354,7 +393,8 @@
           if (params.cursor === undefined) {
             result = { data: [background], nextCursor: "second" };
           } else if (terminated.length === 0) {
-            result = { data: [foreground], nextCursor: null };
+            const item = variant === "mismatched-process" ? { ...foreground, itemId: "other" } : foreground;
+            result = { data: [item], nextCursor: null };
           } else {
             verifying.resolve();
             void terminalGone.promise.then(() => send({ id, result: { data: [], nextCursor: null } }));
@@ -369,19 +409,29 @@
           send({ id, result: {} });
           interrupted.resolve();
           void complete.promise.then(() => {
+            // The foreground tool returns during cancellation. Its command can still be alive.
+            const finished = running + commandEvent(foreground.itemId, "function_call_output") +
+              task("turn_aborted", { reason: "interrupted", duration_ms: variant === "different-end" ? 7 : 6 });
+            if (variant !== "missing") {
+              writeFileSync(rollout, variant === "truncated" ? finished.slice(0, -4) :
+                variant === "retired-turn" ? finished + task("task_started", { turn_id: "later" }) : finished);
+            }
             send({ method: "thread/status/changed", params: { threadId: thread, status: { type: "idle" } } });
-            send({ method: "turn/completed", params: { threadId: thread, turn: { id: turn, status: "interrupted" } } });
+            send({ method: "turn/completed", params: { threadId: thread, turn: { id: turn, status: "interrupted", durationMs: 6 } } });
           });
           return;
         } else if (method === "turn/start") {
           send({ method: "turn/started", params: { threadId: thread, turn: { id: turn } } });
+          if (variant !== "missing" && variant !== "unreadable-at-stop") {
+            const beforeStop = variant === "rewritten" ? running.replace("yielded", "changed") :
+              variant === "short-prelude" ? running.slice(0, -3) :
+              variant === "unflushed-result" ? running.split("\n").slice(0, 3).join("\n") + "\n" : running;
+            writeFileSync(rollout, beforeStop);
+          }
           for (const { itemId, processId } of [background, foreground]) {
             const item = { type: "commandExecution", source: "unifiedExecStartup", id: itemId, processId };
             const base = { threadId: thread, turnId: turn };
             send({ method: "item/started", params: { ...base, item: { ...item, status: "inProgress" } } });
-            if (itemId === background.itemId) {
-              send({ method: "item/completed", params: { ...base, item: { ...item, status: "completed" } } });
-            }
           }
           send({ id: 0, method: command, params: { threadId: thread, turnId: turn, ...cmd } });
         }
@@ -633,6 +683,16 @@
     }
     expect(await Promise.race([answer, call(14, "thread/read", {})])).toBeUndefined();
     complete.resolve();
+    if (variant !== "distinct" && variant !== "reuse") {
+      terminalGone.resolve();
+      const status = await answer;
+      expect(terminated).toEqual([]);
+      expect(status).toBe(503);
+      expect(readFileSync(join(registry, "second-answer"), "utf8")).toBe("503");
+      expect(interruptCount).toBe(1);
+      expect(starts).toHaveLength(0);
+      return;
+    }
     expect(await Promise.race([answer, verifying.promise])).toBeUndefined();
     expect(terminated).toEqual([{ threadId: thread, processId: foreground.processId }]);
     terminalGone.resolve();
W13_EOF
printf '%s  %s\n' 4be1462911a178c20520499be4f7d104554dcb3aa2d2e7f0cb253502cc979a9c "$report/stop-preserve.patch" | sha256sum --check
git apply --check --index "$report/stop-preserve.patch"
git apply --index "$report/stop-preserve.patch"
git write-tree | tee "$report/stop-preserve.tree"
test "$(git write-tree)" = d6d0aa23cd90eae7f68560e269643c70ec21ab5f
test "$(git write-tree)" = d6d0aa23cd90eae7f68560e269643c70ec21ab5f
cat >"$report/receipt-controls.patch" <<'W13_EOF'
--- a/packages/envoy/internal/dispatch/api/message_write_receipts_test.go
+++ b/packages/envoy/internal/dispatch/api/message_write_receipts_test.go
@@ -806,6 +806,7 @@
 				envoyURL: listener.URL, clock: clocktest.Held(),
 			})
 			want := make([]string, 0, count+1)
+			before := make(map[string]model.MessageDelivery)
 			due := make([]dueWriteReceipt, 0, count+1)
 			for index := range count + 1 {
 				session := fmt.Sprintf("receipt-session-%d", index%count)
@@ -825,6 +826,9 @@
 					t.Fatal(err)
 				}
 				want = append(want, world.message.ID)
+				if cancelPass {
+					before[row.message] = world.read(t)
+				}
 				due = append(due, row)
 			}
 			holding.Store(true)
@@ -875,8 +879,12 @@
 						from message_deliveries where message_id = $1 and attempt = 1`, row.message).Scan(&deadline); err != nil {
 						t.Fatal(err)
 					}
-					if got.State != "sent" || deref(got.WriteReceipt) != "pending" || !deadline.Equal(row.due) {
-						t.Fatalf("canceled lookup reconciled a deadline: %+v, due %v, want %v", got, deadline, row.due)
+					if !reflect.DeepEqual(got, before[row.message]) || !deadline.Equal(row.due) {
+						t.Fatalf("cancel changed the saved attempt or its deadline: before=%+v after=%+v due=%v want=%v", before[row.message], got, deadline, row.due)
+					}
+					if got.State != "queued" || deref(got.WriteReceipt) != "pending" || deref(got.Handoff) != "pending" ||
+						got.HandedOverAt != nil || got.WrittenAt != nil || got.Taken != nil || got.WriteReceiptExpiredAt != nil {
+						t.Fatalf("canceled lookup needs an accepted Send still waiting for handoff: %+v", got)
 					}
 				} else if got.State != "failed" || deref(got.WriteReceipt) != "unconfirmed" || deref(got.Error) != unconfirmedWriteError ||
 					got.WriteReceiptExpiredAt == nil {
--- a/packages/envoy/internal/dispatch/api/delivery_held_policy_test.go
+++ b/packages/envoy/internal/dispatch/api/delivery_held_policy_test.go
@@ -185,13 +185,20 @@
 			switch outcome {
 			case "host error", "receipt expiry", "sender failure", "mode superseded", "deleted message":
 				wantState = "failed"
-			case "sender queued":
+			case "sender queued", "accepted sender failure":
 				wantState = "queued"
 			}
 			if got.State != wantState {
 				t.Fatalf("%s did not reach its expected outcome: %+v, want %s", outcome, got, wantState)
 			}
 			switch outcome {
+			case "accepted sender failure":
+				if held.AcceptedAt == nil || got.AcceptedAt == nil || !got.AcceptedAt.Equal(*held.AcceptedAt) ||
+					got.SessionID != held.SessionID || got.Attempt != held.Attempt || deref(got.Handoff) != "pending" ||
+					deref(got.WriteReceipt) != "pending" || got.WrittenAt != nil || got.Taken != nil || got.HandedOverAt != nil ||
+					got.WriteReceiptExpiredAt != nil || got.ReplyID != nil || got.Error != nil {
+					t.Fatalf("the failed listener response changed an accepted Send still waiting for handoff: %+v", got)
+				}
 			case "written":
 				if deref(got.WriteReceipt) != "written" || got.WrittenAt == nil {
 					t.Fatalf("positive native evidence missing: %+v", got)
W13_EOF
printf '%s  %s\n' b6311b0c73fd52dedbda127a1a29ab8288234cb0c65b68588fc10f536ddb71cc "$report/receipt-controls.patch" | sha256sum --check
git apply --check --index "$report/receipt-controls.patch"
git apply --index "$report/receipt-controls.patch"
git write-tree | tee "$report/receipt-controls.tree"
test "$(git write-tree)" = a52d72009842f93ad41d0de4e3cf51017ecd183a
git diff --cached --name-only > "$report/integrated-files"
test "$(wc -l < "$report/integrated-files")" = 737
native_ask_pg=$(mktemp -d /work/tmp/native-ask-pg.XXXXXXXX)
native_ask_fetch() {
  curl --fail --silent --show-error --location --max-time 90 "$1" -o "$native_ask_pg/$2"
  printf '%s  %s\n' "$3" "$native_ask_pg/$2" | sha256sum -c
}
native_ask_fetch https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz postgres.tgz 53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4
native_ask_fetch 'https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pgvector/postgresql-18-pgvector_0.8.7-2.pgdg24.04%2B1_amd64.deb' vector.deb 6ea44b99e9fec7453638ea598f4cc9adc228f3de250700a523a9c716326f5a03
native_ask_fetch 'https://apt-archive.postgresql.org/pub/repos/apt/pool/main/p/pg-textsearch/postgresql-18-pg-textsearch_1.5.1-3.pgdg24.04%2B2_amd64.deb' textsearch.deb 5889340d153f7454e773725d187f196cd8d2914c51e0cee9fba518e9ab83ba33
tar -xzf "$native_ask_pg/postgres.tgz" -C "$native_ask_pg" --strip-components=1
for native_ask_extension in vector textsearch; do
  dpkg-deb -x "$native_ask_pg/$native_ask_extension.deb" "$native_ask_pg/$native_ask_extension"
  cp -a "$native_ask_pg/$native_ask_extension/usr/lib/postgresql/18/lib/." "$native_ask_pg/lib/"
  cp -a "$native_ask_pg/$native_ask_extension/usr/share/postgresql/18/extension/." "$native_ask_pg/share/extension/"
done
"$native_ask_pg/bin/initdb" -D "$native_ask_pg/data" -U postgres --locale=C --encoding=UTF8 --no-sync
# The candidate, previous release and Send control each start their own pool.
"$native_ask_pg/bin/pg_ctl" -D "$native_ask_pg/data" -l "$native_ask_pg/postgres.log" -o '-c listen_addresses=127.0.0.1 -c unix_socket_directories= -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off -c dynamic_shared_memory_type=mmap -p 55432' -w start
dsn='postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable'
psql "$dsn" -X -v ON_ERROR_STOP=1 -c 'SHOW max_connections; CREATE EXTENSION vector; CREATE EXTENSION pg_textsearch; SELECT extname FROM pg_extension ORDER BY extname;'
native_ask_compat=$(mktemp -d /work/tmp/native-ask-compat.XXXXXXXX)
curl -fsSL --max-time 60 'https://deb.debian.org/debian/pool/main/s/socat/socat_1.8.0.3-1+deb13u1_amd64.deb' -o "$native_ask_compat/socat.deb"
dpkg-deb -x "$native_ask_compat/socat.deb" "$native_ask_compat/socat"
curl -fsSL --max-time 60 'https://deb.debian.org/debian/pool/main/t/tcp-wrappers/libwrap0_7.6.q-36_amd64.deb' -o "$native_ask_compat/libwrap.deb"
dpkg-deb -x "$native_ask_compat/libwrap.deb" "$native_ask_compat/socat"
mkdir -p "$native_ask_compat/bin"
printf '#!/bin/sh\nLD_LIBRARY_PATH="%s/socat/usr/lib/x86_64-linux-gnu" exec "%s/socat/usr/bin/socat" "$@"\n' \
  "$native_ask_compat" "$native_ask_compat" >"$native_ask_compat/bin/socat"
chmod 700 "$native_ask_compat/bin/socat"
run_path="$native_ask_compat/bin:$PATH"
env PATH="$run_path" socat -V
trap '"$native_ask_pg/bin/pg_ctl" -D "$native_ask_pg/data" -m immediate -w stop' EXIT
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/contracts && bun run gen:api && bun run build)
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
browser=$(cd packages/dispatch && bun -e 'console.log(require("@playwright/test").chromium.executablePath())')
"$browser" --version
base_tmp=$(mktemp -d "$TMPDIR/synthetic.XXXXXXXX")
for tool in go bun jq curl setsid psql git tar mkfifo python3; do command -v "$tool"; done
status=0
python3 - <<'W13_SELECTION'
from pathlib import Path
path = Path('scripts/e2e/envoy-session-recovery.ts')
source = path.read_text()
needle = '  "receipt-never",\n  "codex-shared",'
assert source.count(needle) == 1
source = source.replace(needle, '  "receipt-never",\n  "w13-codex-receipts",\n  "codex-shared",')
needle = '    : selection === "receipt-never"'
assert source.count(needle) == 1
source = source.replace(needle, '    : selection === "receipt-never" || selection === "w13-codex-receipts"')
path.write_text(source)
W13_SELECTION
sha256sum scripts/e2e/envoy-session-recovery.ts
timeout --kill-after=20s 1200s env DISPATCH_TEST_DATABASE_URL="$dsn" LEGION_TEST_PG_DSN="$dsn" PATH="$run_path" TMPDIR="$base_tmp" LEGION_WORKSPACE="$PWD" GOMAXPROCS=3 GOFLAGS=-p=3 GOMEMLIMIT=3600MiB SESSION_RECOVERY_CHROMIUM="$browser" SESSION_DELIVERY_OMP="$LEGION_TEST_OMP" bun scripts/e2e/envoy-session-recovery.ts w13-codex-receipts || status=$?
printf '%s\n' "$status" > "$report/receipt-driver.exit"
for file in "$base_tmp"/sr-*/{proof.jsonl,stack*.log} "$base_tmp"/sr-*/stack/logs/{build-*,bun-install*,*setup*}.log; do
  if [[ -f "$file" ]]; then cp "$file" "$report/"; if [[ "$file" = *stack.log ]]; then cat "$file"; fi; fi
done
for folder in "$base_tmp"/sr-*; do
  for diag in "$folder"/codex-recovery-*/*-stderr.log; do if [[ -s "$diag" ]]; then cp "$diag" "$report/$(basename "$(dirname "$diag")")-$(basename "$diag")"; fi; done
  if [[ -d "$folder/screenshots" ]]; then cp -a "$folder/screenshots" "$report/"; fi
  python3 - "$folder" "$report/session-observations.json" <<'DIAGNOSTIC'
from pathlib import Path
import sys,json
root=Path(sys.argv[1]);out={}
for path in [*root.glob('stack/sessions/*/rpc-*.log'),*root.glob('stack/sessions/cc/config/projects/*/*.jsonl'),*root.glob('stack/sessions/pi/sessions/*.jsonl'),*root.glob('codex-recovery-*/*.jsonl'),*root.glob('codex-*.jsonl')]:
 rows=[]
 for line in path.read_text(errors='replace').splitlines():
  try: x=json.loads(line)
  except Exception: continue
  if not isinstance(x,dict):continue
  msg=x.get('message',{}) if isinstance(x.get('message'),dict)else {}
  obs={k:x.get(k)for k in ('kind','type','subtype','id','session_id','host','tools','mcp_servers','scenario','queueId','attempt','recoveryPasses','messageId','session','sessionId','row','pass') if k in x}
  if 'projects' in path.parts or path.parent.name=='sessions':
   obs.update({k:x.get(k)for k in ('uuid','isMeta','sessionId','timestamp')if k in x})
   obs['role']=msg.get('role'); obs['witness']=[w for w in __import__('re').findall('recovery-[0-9a-f-]{36}',line)]
   obs['channel']=bool(__import__('re').search(r'envoy:|<channel\b',json.dumps(msg.get('content'))))
  if isinstance(msg.get('content'),list):obs['blocks']=[{k:b.get(k)for k in ['name','type','tool_use_id','is_error']if k in b}for b in msg['content']if isinstance(b,dict)]
  rows.append(obs)
 out[str(path.relative_to(root))]=rows
http=root/'http.json'
if http.is_file():out['requests']=[{k:v for k,v in x.items()if k in ('url','id','kind','phase','attempt','status','route','method','path','host','session','at','receipt')} for x in json.loads(http.read_text())]
Path(sys.argv[2]).write_text(json.dumps(out))
DIAGNOSTIC
  if [[ -d "$folder/stack/sessions/cc" ]]; then
    python3 - "$folder/stack/sessions/cc" "$report/offer.json" <<'OFFER'
import sys,json,pathlib
folder=pathlib.Path(sys.argv[1]); rows=[]
for l in folder.glob('*.log'):
 for raw in l.read_text(errors='replace').splitlines():
  try: row=json.loads(raw)
  except Exception: continue
  if row.get('subtype')=='init':rows.append({k:row.get(k)for k in ['type','subtype','tools','mcp_servers']})
pathlib.Path(sys.argv[2]).write_text(json.dumps(rows))
OFFER
  fi
done
if [[ -f "$report/proof.jsonl" ]]; then jq -c 'select(.kind=="scenario-complete")|[.host,.scenario,.id]' "$report/proof.jsonl"; else echo 'UNKNOWN: no receipt proof'; exit 2; fi
if [[ "$status" != 0 ]]; then exit "$status"; fi
jq -e -s 'map(select(.kind == "scenario-complete" and .host == "codex")) | (map(.scenario) | sort) == ["recovery-record-pending", "recovery-written"] and (map(.id) | unique | length) == 2' "$report/proof.jsonl"
