import { afterEach, describe, expect, test } from "bun:test";
import { mkdir, readFile, rm, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { Cleanup, Rpc } from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import {
  gateExtension,
  kernelOf,
  ofKind,
  runs,
  type StallWatchRecord,
  stepOf,
  WARM_CELL,
  warmedWedge,
} from "../../pi-legion/test/stall-watchdog-pane";
import {
  assertPartial,
  COLD_GUARD_MS,
  card,
  clock,
  compact,
  compactionRow,
  compare,
  customMessage,
  cut,
  flush,
  idle,
  life,
  pictureCard,
  prepareRecord,
  prompt,
  records,
  relay,
  required,
  seedBytes,
  startProof,
  TWO_LIFE_GUARD_MS,
  textOf,
  witnessesOf,
} from "./resume-host-fixture";

const enabled = process.env.LEGION_RESUME_PROOF === "1";
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close();
}, COLD_GUARD_MS);

describe.skipIf(!enabled || (process.env.LEGION_RESUME_BACKEND ?? "file") !== "file")(
  "real compiled host rare producer families",
  () => {
    test(
      "a killed real turn restores held notices in first-text order and never revives handed notices",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "held-notice-restart"),
          cleanup,
        });
        await seedBytes(proof, 1_200_000);
        let delivered: string | undefined;
        await life(proof, async (rpc) => {
          delivered = await card(proof, rpc, "NOTICE-DEDUPED-CARD");
          await prompt(proof, rpc, "Keep a completed turn before the interrupted request.");
          await compact(proof, rpc);
        });
        await prepareRecord(proof);
        const provider = Promise.withResolvers<void>();
        proof.services.holdProvider = provider;
        await life(
          proof,
          async (rpc) => {
            const from = proof.services.effects.length;
            rpc.send({
              type: "prompt",
              message: "Hold this actual provider request before its first output.",
            });
            await settled(
              "the actual provider request to be held",
              until("the held model HTTP request", () =>
                proof.services.effects
                  .slice(from)
                  .some((effect) => effect.path === "/anthropic/v1/messages")
              )
            );
            // The actual consumer sees a retention gap and then a changed stream. Its duplicate ledger
            // suppresses the already-delivered card, but both real gap producers run while the host is busy.
            proof.services.stream = "notice-recreated-stream";
            await relay(proof, delivered!, true);
            await flush(proof, rpc);
            const notices = records(await textOf(proof)).filter(
              (entry) => entry.customType === "envoy-replay-notice"
            );
            expect(notices).toHaveLength(2);
            expect(
              notices.every(
                (entry) =>
                  typeof entry.data === "object" &&
                  entry.data !== null &&
                  !Reflect.has(entry.data, "handed")
              )
            ).toBe(true);
            // A real empty-kept compaction persists the interrupted turn and these held producer records.
            // No hook or action is replayed; this same child is then killed before shutdown or a settled heartbeat.
            await cut(proof, rpc, "");
          },
          { crash: true, partial: true }
        );
        provider.resolve();
        proof.services.holdProvider = undefined;
        const input = await textOf(proof);
        const held = records(input)
          .filter((entry) => entry.customType === "envoy-replay-notice")
          .map((entry) => entry.data as { id: string; content: string });
        expect(held[0]!.content).toContain("messages older than 72 hours");
        expect(held[1]!.content).toContain("notification stream was recreated");
        compactionRow(input, 0, witnessesOf(input, ["notice", "card", "replay"]));
        const handoff = async (rpc: Rpc) => {
          await settled(
            "the restored real notices to be handed once",
            until("the actual handed producer marks", async () => {
              const lines = writtenLines(await textOf(proof), "alive").map((line) =>
                JSON.parse(line)
              );
              return held.every(({ id }) =>
                lines.some(
                  (entry) =>
                    entry.customType === "envoy-replay-notice" &&
                    entry.data?.id === id &&
                    entry.data?.handed === true
                )
              );
            })
          );
          await prompt(
            proof,
            rpc,
            "Read the held notices in the order they were originally produced."
          );
          const messages = JSON.stringify(proof.pane.turns().at(-1)!.body.messages);
          let previous = -1;
          for (const notice of held) {
            const encoded = JSON.stringify(notice.content).slice(1, -1);
            const position = messages.indexOf(encoded);
            expect(position).toBeGreaterThan(previous);
            expect(messages.indexOf(encoded, position + encoded.length)).toBe(-1);
            previous = position;
          }
          await flush(proof, rpc);
          for (const { id } of held)
            expect(
              records(await textOf(proof)).filter(
                (entry) =>
                  entry.customType === "envoy-replay-notice" &&
                  Reflect.get(entry.data as object, "id") === id &&
                  Reflect.get(entry.data as object, "handed") === true
              )
            ).toHaveLength(1);
        };
        await compare(proof, "held-notice-first-text-order", handoff);
        await life(proof, handoff, { partial: true });
        const before = records(await textOf(proof)).filter(
          (entry) => entry.customType === "envoy-replay-notice"
        );
        const restarted = await life(
          proof,
          async (rpc) => {
            await prompt(
              proof,
              rpc,
              "A previously handed notice must not be handed again after restart."
            );
          },
          { partial: true }
        );
        assertPartial(proof, restarted.trace, restarted.observations);
        expect(
          records(await textOf(proof)).filter((entry) => entry.customType === "envoy-replay-notice")
        ).toEqual(before);
      },
      TWO_LIFE_GUARD_MS
    );

    test(
      "real image cards preserve addresses and show one live image after compaction and resume",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "picture-address"),
          cleanup,
          images: true,
        });
        await seedBytes(proof, 1_200_000);
        await life(proof, async (rpc) => {
          await pictureCard(proof, rpc, "PICTURE-BEFORE-CUT");
          const first = JSON.stringify(proof.pane.turns().at(-1)?.body.messages);
          expect(first).toContain('"type":"image"');
          expect(first).toContain("dispatch://PROOF-2/artifact/resume-picture@v1");
          await prompt(proof, rpc, "Keep the final turn after the old image card.");
          await compact(proof, rpc);
        });
        const text = await textOf(proof);
        compactionRow(text, 0, witnessesOf(text, ["card"]));
        await prepareRecord(proof);
        await compare(proof, "picture-address", async (rpc) => {
          await prompt(proof, rpc, "Read the resumed image context before another card.");
          await pictureCard(proof, rpc, "PICTURE-AFTER-RESUME");
          const actual = JSON.stringify(proof.pane.turns().at(-1)?.body.messages);
          expect(actual).toContain("dispatch://PROOF-2/artifact/resume-picture@v1");
          expect(actual.split('"type":"image"').length - 1).toBe(1);
        });
      },
      TWO_LIFE_GUARD_MS
    );

    test(
      "a real card admitted during held automatic compaction gets its own request after the fold",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "folded-card-wake"),
          cleanup,
          config: [
            "compaction:",
            "  thresholdTokens: 100000",
            "  asyncEnabled: false",
            "  autoContinue: false",
            "  keepRecentTokens: 1",
            "  methodOrder: [soft]",
            "  midTurnEnabled: false",
            "retry:",
            "  enabled: false",
          ],
        });
        await seedBytes(proof, 1_200_000);
        await life(proof, async (rpc) => {
          const held = Promise.withResolvers<void>();
          proof.services.holdProvider = held;
          const from = proof.services.effects.length;
          rpc.send({ type: "prompt", message: "Start an actual turn that the person interrupts." });
          await settled(
            "the interrupted turn to reach the actual provider",
            until("the held provider request", () =>
              proof.services.effects
                .slice(from)
                .some((effect) => effect.path === "/anthropic/v1/messages")
            )
          );
          await rpc.command({ type: "abort" });
          held.resolve();
          proof.services.holdProvider = undefined;
          await idle(rpc);

          const summary = Promise.withResolvers<void>();
          const summaryHeld = Promise.withResolvers<void>();
          proof.services.holdSummary = summary;
          proof.services.summaryHeld = summaryHeld;
          proof.services.nextInputTokens = 150_000;
          const first = card(proof, rpc, "AUTOCOMPACT-FIRST");
          await settled(
            "the actual automatic compaction to reach its summary request",
            summaryHeld.promise
          );
          const admissions = proof.relayAdmissions;
          const late = card(proof, rpc, "AUTOCOMPACT-LATE");
          await settled(
            "the consumer to admit the late card while the summary is still held",
            until("the real received acknowledgement", () => proof.relayAdmissions > admissions)
          );
          summary.resolve();
          proof.services.holdSummary = undefined;
          proof.services.summaryHeld = undefined;
          await Promise.all([first, late]);
          const request = proof.pane
            .turns()
            .findLast((turn) => JSON.stringify(turn.body.messages).includes("AUTOCOMPACT-LATE"));
          expect(request).toBeDefined();
          expect(JSON.stringify(request!.body.messages)).toContain("AUTOCOMPACT-LATE");
          await prompt(proof, rpc, "The folded card has been read; keep the current task.");
          await compact(proof, rpc);
        });
        const text = await textOf(proof);
        compactionRow(text, 0, witnessesOf(text, ["card"]));
        await prepareRecord(proof);
        await compare(proof, "folded-card-wake");
      },
      TWO_LIFE_GUARD_MS
    );

    test(
      "ordinary ask reminder is supplemental, not the active Legion proof",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "ordinary-ask-reminder"),
          cleanup,
          legion: false,
        });
        await seedBytes(proof, 1_200_000);
        await life(proof, async (rpc) => {
          proof.services.askWaiting = true;
          await prompt(
            proof,
            rpc,
            "A person must decide the release question before work continues."
          );
          // The prompt settles before the stop-time self-check runs (`checkAtSettle`, on the host's
          // timer after the run ends), so the person's decision stays pending until the reminder
          // its WAITING verdict steers is written and the turn that reminder starts has settled.
          await settled(
            "the actual stop-time self-check to deliver its ask reminder",
            until("a real ask reminder message", async () =>
              writtenLines(await textOf(proof), "alive").some(
                (line) => JSON.parse(line).customType === "dispatch-ask-reminder"
              )
            )
          );
          await idle(rpc);
          proof.services.askWaiting = false;
          await prompt(proof, rpc, "The prior waiting reminder is historical, not a new request.");
          await compact(proof, rpc);
        });
        const text = await textOf(proof);
        compactionRow(text, 0, witnessesOf(text, ["askReminder"]));
        expect(proof.pane.selfChecks().length).toBeGreaterThan(0);
        await prepareRecord(proof);
        await compare(proof, "ordinary-ask-reminder");
      },
      TWO_LIFE_GUARD_MS
    );

    test(
      "phase timer writes a real reminder and restores count without reviving old context",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "phase-timer"),
          cleanup,
          env: {
            LEGION_STALL_WAITING_MS: "500",
            LEGION_STALL_REMINDER_MS: "500",
            LEGION_STALL_ARCHITECT_AFTER: "2",
          },
        });
        await seedBytes(proof, 1_200_000);
        await life(proof, async (rpc) => {
          const from = proof.services.effects.length;
          proof.services.owed = true;
          await prompt(proof, rpc, "The implementing phase still needs work.", "active");
          await settled(
            "the actual phase timer to deliver its custom reminder",
            until("a real phase reminder message", async () => {
              const text = await textOf(proof);
              return writtenLines(text, "alive").some(
                (line) => JSON.parse(line).customType === "legion-phase-reminder"
              );
            })
          );
          // The architect is told only once `architectAfter` (2 here) delivered reminders in a row
          // changed nothing (`architectDue`, pi-shared's phase-reminder.ts), after the first
          // reminder: the phase stays owed until that publication.
          await settled(
            "the actual phase stall to tell the architect",
            until("the real architect publication", () =>
              proof.services.effects
                .slice(from)
                .some((effect) => effect.path === "/v1/messages/publish")
            )
          );
          proof.services.owed = false;
          await idle(rpc);
          await prompt(proof, rpc, "The daemon now says this role owes nothing.");
          await compact(proof, rpc);
        });
        const text = await textOf(proof);
        compactionRow(text, 0, witnessesOf(text, ["phase", "phaseReminder"]));
        expect(
          proof.services.effects.filter((effect) => effect.path === "/v1/messages/publish")
        ).toHaveLength(1);
        await prepareRecord(proof);
        const effectsFrom = proof.services.effects.length;
        await compare(proof, "phase-reminder");
        expect(
          proof.services.effects
            .slice(effectsFrom)
            .filter((effect) => effect.path === "/v1/messages/publish")
        ).toEqual([]);
      },
      TWO_LIFE_GUARD_MS
    );

    test(
      "actual stalled eval produces evidence and its real abort restart before compaction",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const output = path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "stall-evidence-restart");
        await mkdir(output, { recursive: true });
        const pidFile = path.join(output, "wedged-child.pid");
        await rm(pidFile, { force: true });
        await rm(`${pidFile}.started`, { force: true });
        const gateFile = path.join(output, "gate.ts");
        await writeFile(gateFile, gateExtension(pidFile));
        const proof = await startProof({
          output,
          cleanup,
          extensionsAfter: [gateFile],
          env: { LEGION_STALL_CALL_BOUND_MS: "6000", LEGION_STALL_STEP_MS: "5000" },
        });
        await seedBytes(proof, 1_200_000);
        const stallRecords = async () =>
          writtenLines(await textOf(proof), "alive")
            .map((line) => JSON.parse(line) as { customType?: string; data?: unknown })
            .filter((entry) => entry.customType === "legion-stall-watch")
            .map((entry) => entry.data as StallWatchRecord);
        await life(proof, async (rpc) => {
          // Use the process tree's real wall clock while the actual watchdog judges real children.
          // The completed fixture is frozen again for comparison; this user action is never replayed.
          await clock(proof, rpc, Date.now());
          proof.services.replies.push([WARM_CELL]);
          await prompt(proof, rpc, "Warm the real Python kernel before wedging another call.");
          await clock(proof, rpc, Date.now());
          const wedge = warmedWedge(
            pidFile,
            { goOn: true },
            "WAITING: restarted work is recorded."
          );
          proof.services.replies.push(wedge(2));
          const from = proof.frames.length;
          rpc.send({ type: "prompt", message: "Start the real stalled evaluation." });
          const childPid = await settled(
            "the wedged eval to start its child after the gate",
            until("the wedged child pid", async () => {
              await clock(proof, rpc, Date.now());
              try {
                const parsed = Number((await readFile(pidFile, "utf8")).trim());
                return Number.isInteger(parsed) && parsed > 0 ? parsed : undefined;
              } catch {
                return undefined;
              }
            })
          );
          cleanup.push(async () => {
            try {
              process.kill(childPid, "SIGKILL");
            } catch {
              // The first watchdog step ended it.
            }
          });
          const firstStep = await settled(
            "the watchdog's first step to record evidence and end the child",
            until("evidence and end-processes records", async () => {
              await clock(proof, rpc, Date.now());
              const entries = await stallRecords();
              const evidence = ofKind(entries, "evidence").at(0);
              const ended = stepOf(entries, "end-processes");
              return evidence !== undefined && ended !== undefined
                ? { evidence, ended }
                : undefined;
            })
          );
          expect(firstStep.evidence.tool).toBe("eval");
          expect(firstStep.evidence.allowedMs).toBe(6000);
          expect(firstStep.evidence.tree.read).toBe(true);
          if (firstStep.evidence.tree.read) {
            expect(
              firstStep.evidence.tree.processes.some((process) => process.pid === childPid)
            ).toBe(true);
          }
          expect(firstStep.ended.toolCallId).toBe(firstStep.evidence.toolCallId);
          expect(firstStep.ended.outcome).toBe("ended 1 process of the call");
          await settled(
            "the wedged child process to exit after step one",
            until("the child process gone", async () => {
              await clock(proof, rpc, Date.now());
              return (await runs(childPid)) ? undefined : true;
            })
          );
          expect(await runs(kernelOf(firstStep.evidence).pid)).toBe(true);
          await settled(
            "the actual watchdog to abort the call and write its restart",
            until("the real restart message", async () => {
              await clock(proof, rpc, Date.now());
              return proof.frames
                .slice(from)
                .some((frame) => customMessage(frame, "legion-stall-restart") !== undefined);
            })
          );
          await idle(rpc);
          await clock(proof, rpc, Date.now());
          await prompt(proof, rpc, "The stalled call is over; preserve only the current work.");
          await compact(proof, rpc);
        });
        const text = await textOf(proof);
        const entries = records(text)
          .filter((entry) => entry.customType === "legion-stall-watch")
          .map((entry) => entry.data as StallWatchRecord);
        const evidences = ofKind(entries, "evidence");
        expect(evidences).toHaveLength(1);
        const evidence = evidences[0];
        if (!evidence) throw new Error("expected one stall evidence record");
        const steps = ofKind(entries, "step");
        expect(steps.map((record) => record.step)).toEqual(["end-processes", "abort-turn"]);
        expect(ofKind(entries, "stopped")).toEqual([]);
        const ended = stepOf(entries, "end-processes");
        const aborted = stepOf(entries, "abort-turn");
        if (!ended || !aborted) throw new Error("expected both end-processes and abort-turn steps");
        expect(aborted.toolCallId).toBe(evidence.toolCallId);
        expect(aborted.outcome).toBe(
          "the turn was ended with the host's abort(); the session was sent the message naming the ended call"
        );
        expect(aborted.openMs).toBeGreaterThanOrEqual(ended.openMs + 5000);
        const restarts = records(text).filter(
          (entry) => entry.customType === "legion-stall-restart"
        );
        expect(restarts).toHaveLength(1);
        expect(String(restarts[0]?.content ?? "")).toContain(
          "Your turn was ended because its `eval` call"
        );
        expect(
          proof.pane
            .turns()
            .some((turn) =>
              JSON.stringify(turn.body.messages).includes("Your turn was ended because")
            )
        ).toBe(true);
        compactionRow(text, 0, witnessesOf(text, ["stall", "restart"]));
        expect(
          proof.services.effects.filter((effect) => effect.path === "/v1/messages/publish")
        ).toHaveLength(1);
        await prepareRecord(proof);
        await compare(proof, "stall-evidence-restart", async (rpc) => {
          await prompt(proof, rpc, "Read the task without reviving an old restart message.");
          expect(JSON.stringify(proof.pane.turns().at(-1)?.body.messages)).not.toContain(
            "Your turn was ended because"
          );
        });
      },
      TWO_LIFE_GUARD_MS
    );
  }
);
