import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { appendFile, cp, readFile, stat, symlink, writeFile } from "node:fs/promises";
import * as path from "node:path";
import { roleToken } from "@legion/contracts";
import {
  type Cleanup,
  type PaneTranscriptStorage,
  rpcSessionState,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import { writtenLines } from "@legion/test-fixtures/transcript-lines";
import { settled, until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import checks from "./resume-host-checks.json";
import { RESUME_PROOF_ROOT, type ResumeHostEvent } from "./resume-host-contract";
import {
  CONTEXT_DIGEST_DIFFERS,
  compareFullFallback,
  FALLBACKS,
  fallbackInput,
} from "./resume-host-fallbacks";
import {
  ANSWER_WORDS,
  answerAt,
  appendShellBytes,
  assertPartial,
  COLD_GUARD_MS,
  ContextDigestSchema,
  card,
  clock,
  compact,
  compactionRow,
  compare,
  customMessage,
  digest,
  fileDigest,
  flush,
  GATE_PATH,
  GATE_QUESTION,
  gateWitnesses,
  HOUR,
  idle,
  jsonLines,
  jsonLinesFrom,
  cut as keepCut,
  life,
  type ObserverRow,
  type PRODUCERS,
  type Proof,
  prepareRecord as prepared,
  privateSnapshot,
  prompt,
  reachableWorkspaceIds,
  records,
  relay,
  releaseRecordings,
  required,
  restorationEffects,
  restore,
  START,
  seedBytes,
  send,
  sessionId,
  sourceManifest,
  startProof,
  TWO_LIFE_GUARD_MS,
  textOf,
  withoutResume,
  witnessesOf,
} from "./resume-host-fixture";
import { sqlTranscriptStorage } from "./resume-host-storage";

// Opt-in because these are external-build proofs, not a new default whole-package workload.
// Once selected, every input is mandatory; a missing integrated binary/seam/database fails.
const enabled = process.env.LEGION_RESUME_PROOF === "1";
const backend = process.env.LEGION_RESUME_BACKEND ?? "file";
const cell = process.env.LEGION_RESUME_CELL;
// The 1, 10 and 50 MiB SQL fixtures' no-compaction arms also read their complete context through
// `get_messages` on protocol v2, in an output subtree of their own (resume-host-checks.json).
const contextEquivalence = process.env.LEGION_RESUME_CONTEXT_EQUIVALENCE === "1";
const contextDigestControl = process.env.LEGION_RESUME_NEGATIVE_CONTROL === "context-digest";
if (enabled && !["file", "sqlite", "postgres"].includes(backend)) {
  throw new Error(`unknown LEGION_RESUME_BACKEND ${backend}`);
}
if (
  enabled &&
  cell !== undefined &&
  !checks.recordAccounting.cells.some(
    ({ days, cardsPerHour }) => cell === `${days}d-${cardsPerHour}cards`
  )
) {
  throw new Error(`unknown LEGION_RESUME_CELL ${cell}`);
}
const directories = temporaryDirectories("real-plugin-resume", { root: RESUME_PROOF_ROOT });
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const close of cleanup.splice(0).reverse()) await close();
}, COLD_GUARD_MS);

async function fixture(label: string, env?: Record<string, string>) {
  const output = path.join(required("LEGION_RESUME_PROOF_OUTPUT"), label);
  const proof = await startProof({ output, cleanup, env });
  await seedBytes(proof, 1_200_000);
  return proof;
}

const scenarios = [
  "role-branch",
  "attempt-command",
  "card-clock",
  "replay-consumer-notice",
  "answers-gate",
  "phase-workspace",
] as const;
const producerFamilies = {
  "role-branch": ["managed", "role"],
  "attempt-command": ["handled", "command"],
  "card-clock": ["card"],
  "replay-consumer-notice": ["replay", "consumer", "notice"],
  "answers-gate": ["answers", "gate", "gateRecord"],
  "phase-workspace": ["phase", "workspace"],
} as const satisfies Record<(typeof scenarios)[number], readonly (keyof typeof PRODUCERS)[]>;

describe.skipIf(!enabled || backend !== "file")("real compiled host producer families", () => {
  for (const scenario of scenarios)
    test(
      scenario,
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await fixture(
          scenario,
          scenario === "phase-workspace" ? { LEGION_WORKSPACE_RECREATED: "true" } : undefined
        );
        let abandoned: string | undefined;
        let duplicate: string | undefined;
        let abandonedReplay: string | undefined;
        let originalCard: string | undefined;
        let answerKeep: string | undefined;
        await life(proof, async (rpc) => {
          if (scenario === "role-branch") {
            await prompt(proof, rpc, "Record the active branch before exploring another role.");
            const { sessionFile: file } = rpcSessionState(
              (await rpc.command({ type: "get_state" })).data
            );
            if (file === undefined) throw new Error("get_state supplied no session file");
            // Storage inspection is outside the measured comparison life and not a manager accessor.
            const before = records(await proof.pane.storage.read(file));
            const anchor = before.findLast((entry) => entry.type === "message")!;
            await prompt(
              proof,
              rpc,
              "Explore a newer role only on the branch that will be abandoned.",
              "claim-side"
            );
            const branch = records(await proof.pane.storage.read(file));
            abandoned = z
              .string()
              .min(1)
              .parse(branch.findLast((entry) => entry.customType === "envoy-role-claim")?.id);
            expect(
              branch.some((entry) => JSON.stringify(entry.data ?? null).includes("proof-abandoned"))
            ).toBe(true);
            const navigation = await rpc.command({ type: "navigate_tree", entryId: anchor.id });
            expect(navigation.data).toMatchObject({ cancelled: false });
            await prompt(
              proof,
              rpc,
              "Continue the original active branch, not the abandoned newer one."
            );
          } else if (scenario === "attempt-command") {
            duplicate = (
              await send(proof, rpc, "old-handled", "Read this person's exact message once.")
            ).envelope;
            const command = await send(
              proof,
              rpc,
              "old-shell",
              "!printf 'one shell execution\\n' >> proof-shell-count"
            );
            expect(
              proof.services.effects.filter(
                (effect) =>
                  effect.path.includes(`/messages/${command.id}/`) &&
                  effect.path.endsWith("/accept")
              )
            ).toHaveLength(1);
            expect(
              await readFile(path.join(proof.pane.workspace, "proof-shell-count"), "utf8")
            ).toBe("one shell execution\n");
            await relay(proof, command.envelope);
            await idle(rpc);
            expect(
              await readFile(path.join(proof.pane.workspace, "proof-shell-count"), "utf8")
            ).toBe("one shell execution\n");
            const statusBefore = (await jsonLines<ObserverRow>(proof.observations)).filter(
              (row) => row.phase === "status"
            ).length;
            const slash = await send(proof, rpc, "old-slash", "/resume-reader-status");
            const statusAfter = (await jsonLines<ObserverRow>(proof.observations)).filter(
              (row) => row.phase === "status"
            ).length;
            expect(statusAfter).toBe(statusBefore + 1);
            await relay(proof, slash.envelope);
            expect(
              (await jsonLines<ObserverRow>(proof.observations)).filter(
                (row) => row.phase === "status"
              )
            ).toHaveLength(statusAfter);
          } else if (scenario === "card-clock") {
            await card(proof, rpc, "PREFIX-CLOCK-CARD");
            const cardText = "ORIGINAL-CLOCK-CARD";
            originalCard = cardText;
            await card(proof, rpc, cardText);
            const request = proof.pane
              .turns()
              .findLast((turn) => JSON.stringify(turn.body).includes(cardText));
            expect(JSON.stringify(request?.body)).toContain("delivered");
            await flush(proof, rpc);
            const cardEntry = writtenLines(await textOf(proof), "alive")
              .map((line) => JSON.parse(line))
              .findLast(
                (entry) =>
                  entry.customType === "envoy-message" &&
                  JSON.stringify(entry.content).includes(cardText)
              );
            expect(cardEntry).toBeDefined();
            answerKeep = z.string().min(1).parse(cardEntry?.id);
          } else if (scenario === "replay-consumer-notice") {
            proof.services.topics = ["notifications.issue.PROOF-2", "notifications.issue.PROOF-3"];
            await prompt(proof, rpc, "Follow both independent issue topics.", "subscribe");
            await card(proof, rpc, "replay-before-gap");
            await flush(proof, rpc);
            const anchor = records(await textOf(proof)).findLast(
              (entry) => entry.type === "message"
            )!;
            abandonedReplay = await card(proof, rpc, "REPLAY-ON-ABANDONED-BRANCH");
            const navigation = await rpc.command({ type: "navigate_tree", entryId: anchor.id });
            expect(navigation.data).toMatchObject({ cancelled: false });
            await prompt(
              proof,
              rpc,
              "The file-wide replay ledger must remember the abandoned branch's delivery."
            );
            // A real registration changes the stream; the actual consumer creates and hands a gap notice.
            proof.services.stream = "proof-recreated-stream";
            proof.services.gap = true;
            await prompt(
              proof,
              rpc,
              "Reconcile the real consumer with the replaced stream.",
              "subscribe"
            );
            proof.services.gap = false;
            await card(proof, rpc, "replay-after-gap");
            await settled(
              "the actual gap notice handoff to be persisted",
              until("a real handed notice mark", async () =>
                writtenLines(await textOf(proof), "alive").some((line) => {
                  const entry = JSON.parse(line);
                  return entry.customType === "envoy-replay-notice" && entry.data?.handed === true;
                })
              )
            );
          } else if (scenario === "answers-gate") {
            proof.services.failGateRecord = true;
            await prompt(proof, rpc, "Ask the reviewed release question once.", "gate");
            expect(
              proof.services.effects.filter(
                (effect) => effect.path === "/api/v1/issues/PROOF-2/asks"
              )
            ).toHaveLength(1);
            const reviews = gateWitnesses(proof);
            expect(reviews.charter).toHaveLength(1);
            expect(reviews.rules).toHaveLength(1);
            expect(JSON.stringify(reviews.charter[0]!.body.messages)).toContain(
              "Keep the release on the tested revision."
            );
            for (let index = 0; index < 10; index++) {
              await clock(proof, rpc, proof.now + 1_000);
              answerAt(proof, `answer-${index}`);
              await prompt(proof, rpc, `Anchored answer request ${index}.`);
            }
            await flush(proof, rpc);
            const written = writtenLines(await textOf(proof), "alive").map((line) =>
              JSON.parse(line)
            );
            const anchor = written.find(
              (entry) =>
                entry.type === "message" &&
                JSON.stringify(entry.message).includes("Anchored answer request 2.")
            );
            expect(
              anchor,
              "the actual producer must write more than four reachable request anchors"
            ).toBeDefined();
            answerKeep = z.string().min(1).parse(anchor?.id);
            // The answers producer keys each record to its request as `role@timestamp`, so every
            // later prompt takes a millisecond of its own: the shared final prompt below would
            // otherwise read as request 9 with a reply after it.
            await clock(proof, rpc, proof.now + 1_000);
          } else {
            proof.services.owed = true;
            await prompt(
              proof,
              rpc,
              "Do the current phase's owed work without saying WAITING.",
              "active"
            );
            // A persisted reminder count proves the daemon read owed=true before it is cleared.
            await settled(
              "the actual phase stall to record the owed phase's reminder",
              until("a real phase stall entry counting a reminder", async () =>
                writtenLines(await textOf(proof), "alive").some((line) => {
                  const entry = JSON.parse(line);
                  return entry.customType === "legion-phase-stall" && entry.data?.count >= 1;
                })
              )
            );
            proof.services.owed = false;
            await idle(rpc);
          }
          await prompt(proof, rpc, "Keep only this final turn after all producer witnesses.");
          if (answerKeep) {
            await keepCut(proof, rpc, answerKeep);
          } else {
            await compact(proof, rpc);
          }
        });
        const prefix = await textOf(proof);
        const families = producerFamilies[scenario];
        const witness = witnessesOf(prefix, families);
        compactionRow(prefix, 0, witness);
        if (abandoned) expect(witness.role).toContain(abandoned);
        const preparedDigest = await prepared(proof);
        compactionRow(await textOf(proof), 0, witness);
        const oldWorkspaceIds =
          scenario === "phase-workspace" ? reachableWorkspaceIds(await textOf(proof)) : [];
        await compare(proof, scenario, async (rpc) => {
          if (scenario === "phase-workspace") {
            proof.services.replies.push([]);
            proof.services.nextStopReason = "max_tokens";
            await prompt(
              proof,
              rpc,
              "Start the interrupted turn before recovering the recreated workspace notice."
            );
          }
          // Each arm starts from the saved clock, so both move to the same new millisecond.
          if (scenario === "answers-gate") await clock(proof, rpc, proof.now + 1_000);
          await prompt(
            proof,
            rpc,
            "Read the restored producer state without repeating its effects."
          );
          if (scenario === "phase-workspace") {
            const current = JSON.stringify(proof.pane.turns().at(-1)?.body.messages);
            expect(
              current.split("Your workspace was recreated since your last turn").length - 1
            ).toBe(oldWorkspaceIds.length + 1);
          }
          if (scenario === "card-clock") {
            const current = JSON.stringify(proof.pane.turns().at(-1)?.body.messages);
            expect(current).toContain(originalCard!);
            expect(current).toContain("delivered");
          }
          if (scenario === "role-branch") {
            const claims = proof.pane.requests
              .slice(proof.requestStart)
              .filter((request) => request.path === "/v1/roles/set");
            expect(claims.length).toBeGreaterThan(0);
            expect(claims.every((claim) => claim.body.role !== "proof-abandoned")).toBe(true);
          }
          if (scenario === "replay-consumer-notice") {
            const registrations = proof.pane.requests
              .slice(proof.requestStart)
              .filter((request) => request.path === "/v1/interests/subscribe");
            expect(registrations.length).toBeGreaterThan(0);
            const first = registrations[0]!;
            expect(first.body.delivery).toMatchObject({
              resume: { stream_id: proof.services.stream, seq: proof.sequence },
            });
            for (const topic of proof.services.topics) {
              expect(
                registrations.some(
                  (request) =>
                    Array.isArray(request.body.topics) && request.body.topics.includes(topic)
                )
              ).toBe(true);
            }
            const consumers = records(prefix).filter(
              (entry) => entry.customType === "envoy-consumer-state"
            );
            expect(
              consumers.some(
                (entry) =>
                  typeof entry.data === "object" && entry.data !== null && "follows" in entry.data
              )
            ).toBe(true);
            const newest = consumers.at(-1)?.data;
            expect(typeof newest === "object" && newest !== null && !("follows" in newest)).toBe(
              true
            );
            const notices = records(prefix).filter(
              (entry) => entry.customType === "envoy-replay-notice"
            );
            expect(
              notices.some((entry) => JSON.stringify(entry.data).includes('"handed":true'))
            ).toBe(true);
            const before = writtenLines(await textOf(proof), "alive")
              .map((line) => JSON.parse(line))
              .filter((entry) => entry.customType === "envoy-message");
            await relay(proof, abandonedReplay!);
            await idle(rpc);
            await flush(proof, rpc);
            expect(
              writtenLines(await textOf(proof), "alive")
                .map((line) => JSON.parse(line))
                .filter((entry) => entry.customType === "envoy-message")
            ).toEqual(before);
          }
          if (scenario === "answers-gate") {
            const request = proof.pane.turns().at(-1);
            const messages = JSON.stringify(request?.body.messages);
            expect(
              messages.split("[Dispatch: what people wrote to this session").length - 1
            ).toBeGreaterThan(4);
            expect(messages).toContain("This list replaces every earlier list of people's answers");
            // These expected blocks come from the actual writer before the cut, not the stored
            // reducer. Every retained request anchor must still precede its full original block.
            let previous = -1;
            const all = records(prefix);
            for (let index = 2; index < 10; index++) {
              const label = `Anchored answer request ${index}.`;
              const anchor = all.find(
                (entry) => entry.type === "message" && JSON.stringify(entry.message).includes(label)
              );
              expect(anchor).toBeDefined();
              const message = z
                .object({ role: z.string(), timestamp: z.number() })
                .parse(anchor!.message);
              const written = all.find(
                (entry) =>
                  entry.customType === "envoy-answers-sent" &&
                  typeof entry.data === "object" &&
                  entry.data !== null &&
                  "after" in entry.data &&
                  entry.data.after === `${message.role}@${message.timestamp}`
              );
              expect(written, `the actual answers producer must witness ${label}`).toBeDefined();
              const data = z
                .object({ blocks: z.array(z.string()), words: z.array(z.string()) })
                .parse(written!.data);
              const words = data.words.flatMap((word) =>
                z.array(z.unknown()).parse(JSON.parse(word))
              );
              expect(words).toContain(`answer-${index}\n${ANSWER_WORDS}`);
              const anchorPosition = messages.indexOf(label);
              expect(anchorPosition).toBeGreaterThan(previous);
              const block = data.blocks.find((text) => text.includes(`answer-${index}`));
              expect(block).toBeDefined();
              expect(block).toContain(ANSWER_WORDS);
              previous = messages.indexOf(JSON.stringify(block).slice(1, -1), anchorPosition);
              expect(previous, `the complete answer must follow ${label}`).toBeGreaterThan(
                anchorPosition
              );
            }
          }
          if (duplicate) {
            const before = proof.services.effects.filter((effect) =>
              effect.path.endsWith("/accept")
            ).length;
            await relay(proof, duplicate);
            await idle(rpc);
            expect(
              proof.services.effects.filter((effect) => effect.path.endsWith("/accept"))
            ).toHaveLength(before);
          }
          if (scenario === "answers-gate") await clock(proof, rpc, proof.now + 1_000);
          await prompt(proof, rpc, "The producer effects remain exactly once.");
        });
        const resumedRows = await jsonLines<ObserverRow>(proof.observations);
        expect(
          resumedRows
            .filter((row) => row.phase === "session_start" && !row.loaded)
            .some((row) => row.recordDigest === preparedDigest)
        ).toBe(true);
        if (scenario === "phase-workspace") {
          const written = proof.frames.flatMap((frame) => {
            const message = customMessage(frame, "legion-workspace-recreated");
            if (message === undefined || !("details" in message)) return [];
            const details = message.details;
            return typeof details === "object" &&
              details !== null &&
              "id" in details &&
              typeof details.id === "string"
              ? [details.id]
              : [];
          });
          expect(written.length).toBeGreaterThan(0);
          for (const id of written) expect(oldWorkspaceIds).not.toContain(id);
        }
        if (originalCard) {
          const cardText = originalCard;
          const actual = proof.pane
            .turns()
            .filter((turn) => JSON.stringify(turn.body).includes(cardText));
          expect(actual.length).toBeGreaterThan(0);
        }
        await writeFile(
          path.join(proof.output, "producer-witnesses.json"),
          JSON.stringify(witness, null, 2)
        );
      },
      TWO_LIFE_GUARD_MS
    );

  test(
    "a real fork changes file and session; a foreign addressed receipt grants no command authority",
    async () => {
      useRowGuard(TWO_LIFE_GUARD_MS);
      const proof = await fixture("fork-file-rebinding");
      const parent = await proof.pane.session();
      let foreign: { id: string; envelope: string } | undefined;
      await life(proof, async (rpc) => {
        const old = await send(
          proof,
          rpc,
          "foreign-command",
          "!printf 'original execution\\n' >> foreign-command-count"
        );
        await flush(proof, rpc);
        // The command's receipt is a custom entry written after the command's last message, so a
        // fork at that message would leave it behind: a real turn after it puts the fork's
        // message after the receipt, and the flush writes that turn before the leaf is read.
        await prompt(proof, rpc, "Go on after the executed command.");
        await flush(proof, rpc);
        const entries = writtenLines(await textOf(proof), "alive").map((line) => JSON.parse(line));
        const leaf = entries.findLast((entry) => entry.type === "message");
        expect(leaf).toBeDefined();
        const forked = await rpc.command({ type: "fork", entryId: leaf.id });
        expect(forked.data).toMatchObject({ cancelled: false });
        await settled(
          "the real fork's session to register its own consumer",
          until("a new session id", () => sessionId(proof) !== parent.id)
        );
        const childId = sessionId(proof);
        const envelope = JSON.parse(old.envelope);
        envelope.event_id = "foreign-addressed-receipt";
        envelope.dedupe_key = "foreign-addressed-receipt";
        envelope.topic = `notifications.agent.${childId}`;
        const payload = JSON.parse(envelope.payload);
        payload.event.payload.target = `session:${childId}`;
        envelope.payload = JSON.stringify(payload);
        foreign = { id: old.id, envelope: JSON.stringify(envelope) };
        expect(
          await readFile(path.join(proof.pane.workspace, "foreign-command-count"), "utf8")
        ).toBe("original execution\n");
        await prompt(proof, rpc, "The fork must not use its parent's addressed command receipt.");
        await compact(proof, rpc);
      });
      const child = await proof.pane.session();
      expect(child.id).not.toBe(parent.id);
      expect(child.file).not.toBe(parent.file);
      const text = await textOf(proof);
      compactionRow(text, 0, witnessesOf(text, ["command", "handled", "managed"]));
      await prepared(proof);
      // The fork copied the parent's handled-attempt entry and command receipt (the witnesses
      // above), and the handled-attempt guard reads the whole file: the child shows its parent's
      // addressed command as a card, with no accept POST and no shell run. Each open relays the
      // envelope once, after the comparison's own prompt, so the measured partial path to the
      // first provider request is the one the comparison has without it. The relay returns once
      // the frame is done, after any accept POST or command; the card's own turn, a wake's on an
      // idle open, is awaited at the provider, as `card` awaits it, before the host is idle.
      const addressed = foreign!;
      const shown = z.object({
        content: z.unknown(),
        details: z.object({
          event_id: z.literal("foreign-addressed-receipt"),
          dispatchMessageId: z.literal(addressed.id),
        }),
      });
      await compare(proof, "fork-file-rebinding", async (rpc) => {
        await prompt(proof, rpc, "Read the restored state without repeating prior work.");
        const effectsFrom = proof.services.effects.length;
        const framesFrom = proof.frames.length;
        const turnsFrom = proof.pane.turns().length;
        await relay(proof, addressed.envelope);
        expect(
          proof.services.effects
            .slice(effectsFrom)
            .filter((effect) => effect.path.endsWith("/accept")),
          "the child must send no accept POST for its parent's handled command"
        ).toEqual([]);
        expect(
          await readFile(path.join(proof.pane.workspace, "foreign-command-count"), "utf8"),
          "the child must not run its parent's handled command"
        ).toBe("original execution\n");
        await settled(
          "the provider to receive the child's card of its parent's handled command",
          until("a provider turn holding the foreign command", () =>
            JSON.stringify(proof.pane.turns().slice(turnsFrom)).includes("foreign-command-count")
          )
        );
        await idle(rpc);
        expect(
          proof.frames.slice(framesFrom).some((frame) => {
            const card = shown.safeParse(customMessage(frame, "envoy-message"));
            return (
              card.success && JSON.stringify(card.data.content).includes("foreign-command-count")
            );
          }),
          "the child must show its parent's handled command as a card"
        ).toBe(true);
      });
    },
    TWO_LIFE_GUARD_MS
  );

  test(
    "old handled attempt waits for actual prefix read completion before any external effect",
    async () => {
      useRowGuard(TWO_LIFE_GUARD_MS);
      const proof = await fixture("held-prefix");
      let old: { id: string; envelope: string } | undefined;
      await life(proof, async (rpc) => {
        old = await send(
          proof,
          rpc,
          "very-old-command",
          "!printf 'executed once\\n' >> duplicate-sensitive-shell"
        );
        // Move the handled attempt outside the bounded recent set using actual accepted deliveries.
        for (let index = 0; index < 140; index++) {
          await clock(proof, rpc, proof.now + 1_000);
          await send(proof, rpc, `later-handled-${index}`, `Read later accepted message ${index}.`);
        }
        await clock(proof, rpc, proof.now + 8 * 24 * HOUR);
        await prompt(proof, rpc, "The handled command is older than the retained interval.");
        await compact(proof, rpc);
      });
      await prepared(proof);
      const fixtureText = await textOf(proof);
      const resetPrivate = await privateSnapshot(proof, "held-attempt-private");
      const oldCards = records(fixtureText)
        .filter((entry) => entry.customType === "envoy-message")
        .map((entry) => entry.id);
      // The role this pane's claim boot takes in every life (the harness's claim token).
      const role = roleToken("resume", "PROOF-2", "implementer");
      const run = async (held: boolean) => {
        const effectsFrom = proof.services.effects.length;
        let deliveryWireFrom = 0;
        const traceFrom = proof.traceLines();
        const traceBytes = (await stat(proof.trace)).size;
        const wireFrom = proof.services.wire.length;
        const result = await life(
          proof,
          async (rpc) => {
            expect(old).toBeDefined();
            // The claim boot readies the claim, then takes the role at the session's first turn or
            // at the fixture's 100 ms bound, whichever is first (`claimRoleAtFirstTurn`): Envoy's
            // bridge registers the session again and sets the role hard. That claim is this
            // life's startup, not an effect of the old command, so the command is offered only
            // once this life's ready, that registration and the hard claim have all landed.
            const { id: session } = await proof.pane.session();
            await settled(
              "this life's claim boot to ready its claim and take its role",
              until("the ready, registration and hard role claim of this session", () => {
                const wire = proof.services.wire.slice(wireFrom);
                const ready = wire.findIndex(
                  (request) =>
                    request.path === "/legion/v1/claims/ready" &&
                    request.body.claimToken === role &&
                    request.body.sessionId === session
                );
                if (ready < 0) return false;
                const registered = wire.findIndex(
                  (request, index) =>
                    index > ready &&
                    request.path === "/v1/interests/subscribe" &&
                    request.body.session_id === session
                );
                return (
                  registered >= 0 &&
                  wire.some(
                    (request, index) =>
                      index > registered &&
                      request.path === "/v1/roles/set" &&
                      request.body.role === role &&
                      request.body.session_id === session &&
                      request.body.soft !== true
                  )
                );
              })
            );
            deliveryWireFrom = proof.services.wire.length;
            const offered = relay(proof, old!.envelope);
            if (held) {
              await settled(
                "the real prefix read to reach the fixture's hold",
                proof.services.held.promise
              );
              const events = await jsonLinesFrom<ResumeHostEvent>(proof.trace, traceBytes);
              expect(events.some((event) => event.event === "load.held")).toBe(true);
              expect(events.some((event) => event.event === "load.end")).toBe(false);
              expect(events.at(-1)!.fences).toBeGreaterThan(0);
              const heldLoad = events.find((event) => event.event === "load.held")!;
              expect(heldLoad.loaded, "actual prefix bytes must not yet be visible").toBe(false);
              expect(
                Number.isSafeInteger(heldLoad.bytes) && heldLoad.bytes! > 0,
                "the hold must follow actual nonempty prefix I/O"
              ).toBe(true);
              expect(
                events.some(
                  (event) =>
                    event.event === "read.end" &&
                    event.operation === "prefix" &&
                    Number.isSafeInteger(event.bytes) &&
                    event.bytes! > 0
                )
              ).toBe(true);
              expect(proof.services.gateRequests).toHaveLength(1);
              const session = await proof.pane.session();
              expect(proof.services.gateRequests[0]).toMatchObject({
                sessionId: session.id,
                file: session.file,
              });
              expect(
                records(await textOf(proof))
                  .filter((entry) => entry.customType === "envoy-message")
                  .map((entry) => entry.id)
              ).toEqual(oldCards);
              expect(proof.services.effects.slice(effectsFrom)).toEqual([]);
              expect(
                proof.services.wire
                  .slice(deliveryWireFrom)
                  .filter(
                    (effect) =>
                      effect.path !== GATE_PATH && effect.path !== "/legion/v1/claims/activity"
                  ),
                "the held old-attempt action must have no external effect"
              ).toEqual([]);
              expect(
                await readFile(path.join(proof.pane.workspace, "duplicate-sensitive-shell"), "utf8")
              ).toBe("executed once\n");
              proof.services.gate.resolve();
            }
            await offered;
            await idle(rpc);
            await prompt(proof, rpc, "Read the old attempt's final dedupe result.");
          },
          { partial: held, gate: held, idStart: 0x71000000 }
        );
        const effects = proof.services.effects.slice(effectsFrom);
        expect(effects.filter((effect) => effect.path.endsWith("/accept"))).toEqual([]);
        expect(effects.filter((effect) => effect.path === "/anthropic/v1/messages")).toHaveLength(
          1
        );
        expect(
          effects.filter(
            (effect) => effect.path.endsWith("/reply") || effect.path === "/v1/messages/publish"
          )
        ).toEqual([]);
        expect(
          await readFile(path.join(proof.pane.workspace, "duplicate-sensitive-shell"), "utf8")
        ).toBe("executed once\n");
        if (held) {
          const relativeEnd = result.trace.findIndex((event) => event.event === "load.end");
          const end = relativeEnd < 0 ? -1 : traceFrom + relativeEnd;
          expect(end).toBeGreaterThan(-1);
          for (const effect of effects) expect(effect.tracePosition).toBeGreaterThan(end);
          for (const effect of proof.services.wire
            .slice(deliveryWireFrom)
            .filter(
              (item) => item.path !== GATE_PATH && item.path !== "/legion/v1/claims/activity"
            )) {
            expect(
              effect.tracePosition,
              `${effect.path} ran before the actual history load finished`
            ).toBeGreaterThan(end);
          }
          expect(result.trace.filter((event) => event.event === "load.begin")).toHaveLength(1);
          expect(result.trace.filter((event) => event.event === "load.end")).toHaveLength(1);
          expect(result.trace.filter((event) => event.event === "load.held")).toHaveLength(1);
          expect(result.trace.find((event) => event.event === "load.end")!.loaded).toBe(true);
        }
        return effects.map(({ path, body }) => ({ path, body }));
      };
      const partialEffects = await run(true);
      await restore(proof, withoutResume(fixtureText));
      await resetPrivate();
      expect(await run(false)).toEqual(partialEffects);
      await writeFile(
        path.join(proof.output, "held-prefix-comparison.json"),
        JSON.stringify(
          {
            fixture: digest(fixtureText),
            effects: partialEffects,
            gateRequests: proof.services.gateRequests,
            trace: await jsonLines<ResumeHostEvent>(proof.trace),
          },
          null,
          2
        )
      );
    },
    TWO_LIFE_GUARD_MS
  );
});

for (const partial of [true, false])
  test.skipIf(!enabled || backend !== "file")(
    `ordinary/proof binary transparency: ${partial ? "partial" : "full"} with tracing and gating unset`,
    async () => {
      useRowGuard(TWO_LIFE_GUARD_MS);
      const ordinary = required("LEGION_TEST_OMP_ORDINARY");
      const ordinarySha256 = await fileDigest(ordinary);
      expect(ordinarySha256).toBe(required("LEGION_TEST_OMP_ORDINARY_SHA256"));
      const proof = await startProof({
        output: path.join(
          required("LEGION_RESUME_PROOF_OUTPUT"),
          `transparency-${partial ? "partial" : "full"}`
        ),
        cleanup,
        trace: false,
      });
      await seedBytes(proof, 1_200_000);
      let duplicate: string | undefined;
      await life(proof, async (rpc) => {
        duplicate = (
          await send(
            proof,
            rpc,
            "transparency-old-person",
            "Keep this actual accepted message exactly once."
          )
        ).envelope;
        await card(proof, rpc, "TRANSPARENCY-ORIGINAL-CARD");
        answerAt(proof, "transparency-answer");
        await prompt(
          proof,
          rpc,
          "Read the complete canonical answer and review the real write.",
          "gate"
        );
        await compact(proof, rpc);
      });
      await prepared(proof);
      const fixture = await textOf(proof);
      const input = partial ? fixture : withoutResume(fixture);
      const resetPrivate = await privateSnapshot(proof, "transparency-private");
      const saved = { now: proof.now, sequence: proof.sequence };
      const results: {
        binary: string;
        requests: unknown;
        effects: unknown;
        restoration: unknown;
        observations: ObserverRow[];
      }[] = [];
      for (const binary of [ordinary, proof.binary]) {
        await restore(proof, input);
        await resetPrivate();
        proof.now = saved.now;
        proof.services.now = saved.now;
        proof.sequence = saved.sequence;
        const requestFrom = proof.pane.requests.length;
        const effectsFrom = proof.services.effects.length;
        const driverFrom = (await jsonLines<Record<string, unknown>>(proof.driverOutput)).length;
        const observed = await life(
          proof,
          async (rpc) => {
            await relay(proof, duplicate!);
            await idle(rpc);
            await prompt(proof, rpc, "Read the same restored state through this actual binary.");
            await card(proof, rpc, "TRANSPARENCY-NEW-CARD");
            await prompt(
              proof,
              rpc,
              "The same reviewed question is the next real producer action.",
              "gate"
            );
          },
          { binary, partial, idStart: 0x76000000, now: saved.now }
        );
        expect(observed.trace, "the proof build must emit no trace when tracing is unset").toEqual(
          []
        );
        for (const row of (await jsonLines<Record<string, unknown>>(proof.driverOutput)).slice(
          driverFrom
        )) {
          expect(
            row.traceConfigured,
            "tracing must be absent, not merely disabled by an empty value"
          ).toBe(false);
          expect(row.prefixGateConfigured, "the prefix gate must be absent in both lanes").toBe(
            false
          );
        }
        const requests = proof.pane.requests.slice(requestFrom);
        const providers = requests.filter((request) => request.path === "/anthropic/v1/messages");
        expect(providers.length).toBeGreaterThan(0);
        results.push({
          binary,
          requests: providers,
          effects: proof.services.effects
            .slice(effectsFrom)
            .map(({ path, body }) => ({ path, body })),
          restoration: restorationEffects(requests),
          observations: observed.observations,
        });
      }
      expect(results[1]!.requests).toEqual(results[0]!.requests);
      expect(results[1]!.effects).toEqual(results[0]!.effects);
      expect(results[1]!.restoration).toEqual(results[0]!.restoration);
      expect(results[1]!.observations).toEqual(results[0]!.observations);
      expect(await readFile(proof.trace, "utf8")).toBe("");
      await writeFile(
        path.join(proof.output, "transparency.json"),
        JSON.stringify(
          {
            fixture: digest(input),
            ordinarySha256,
            results,
          },
          null,
          2
        )
      );
    },
    TWO_LIFE_GUARD_MS
  );

// Every scheduled cut has its own unchanged cold-pane bound. Running an entire multi-day cell
// under one five-minute row would change the original timeout rather than keep it.
for (const { days, cardsPerHour, records: requiredRecords } of checks.recordAccounting.cells) {
  const name = `${days}d-${cardsPerHour}cards`;
  describe.skipIf(!enabled || backend !== "file" || (cell !== undefined && cell !== name))(
    `all records ${name}`,
    () => {
      const ownCleanup: Cleanup = [];
      let proof: Proof;
      let rowCount = 0;
      let beforeSources: Record<string, string>;
      beforeAll(async () => {
        useRowGuard(COLD_GUARD_MS);
        beforeSources = await sourceManifest(path.resolve(import.meta.dir, "../../.."));
        proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), name),
          cleanup: ownCleanup,
          env: {
            LEGION_STALL_WAITING_MS: "500",
            LEGION_STALL_REMINDER_MS: "500",
            LEGION_STALL_ARCHITECT_AFTER: "2",
          },
        });
        await seedBytes(proof, 1_200_000);
        await prepared(proof);
        await writeFile(path.join(proof.output, "compactions.jsonl"), "");
      }, COLD_GUARD_MS);
      afterAll(async () => {
        try {
          expect(rowCount).toBe(requiredRecords);
          expect(await sourceManifest(path.resolve(import.meta.dir, "../../.."))).toEqual(
            beforeSources
          );
          await writeFile(
            path.join(proof.output, "source-manifest.json"),
            JSON.stringify(beforeSources, null, 2)
          );
        } finally {
          for (const close of ownCleanup.reverse()) await close();
        }
      }, COLD_GUARD_MS);
      for (let cut = 1; cut <= requiredRecords; cut++)
        test(
          `hour ${cut * 4}: actual record admitted below 256 KiB`,
          async () => {
            useRowGuard(TWO_LIFE_GUARD_MS);
            const firstHour = (cut - 1) * 4;
            await life(proof, async (rpc) => {
              for (let hour = firstHour; hour < firstHour + 4; hour++) {
                for (let minute = 0; minute < 60; minute++) {
                  // The clock is read at actions, not on a minute with no input or producer work.
                  if (minute % 15 !== 0 && (minute * cardsPerHour) % 60 >= cardsPerHour) continue;
                  await clock(proof, rpc, START + (hour + 1) * HOUR + minute * 60_000);
                  if (minute % 15 === 0) {
                    answerAt(proof, `canonical-${name}-${hour}-${minute}`);
                    if (minute === 15) {
                      await send(
                        proof,
                        rpc,
                        `${name}-person-${hour}`,
                        `Person message at hour ${hour}. ${ANSWER_WORDS.slice(0, 300)}`
                      );
                      await send(
                        proof,
                        rpc,
                        `${name}-command-${hour}`,
                        `!printf 'hour ${hour}\\n' >> cadence-shell`
                      );
                    } else if (minute === 30) {
                      if (hour % 6 === 0) {
                        proof.services.topics = Array.from(
                          { length: 5 },
                          (_, index) => `notifications.issue.PROOF-${hour + index + 2}`
                        );
                        proof.services.stream = `cadence-stream-${hour}`;
                        proof.services.gap = true;
                      }
                      await prompt(
                        proof,
                        rpc,
                        `Reviewed write at hour ${hour}.`,
                        hour % 6 === 0 ? "gate-subscribe" : "gate"
                      );
                      proof.services.gap = false;
                    } else if (minute === 45 && hour % 6 === 0) {
                      const from = proof.frames.length;
                      proof.services.owed = true;
                      await prompt(
                        proof,
                        rpc,
                        `Hourly turn ${hour}:${minute}. ${ANSWER_WORDS.slice(0, 300)}`,
                        "active"
                      );
                      await settled(
                        "the cadence's actual six-hour reminder",
                        until("the actual phase reminder message", () =>
                          proof.frames
                            .slice(from)
                            .some(
                              (frame) => customMessage(frame, "legion-phase-reminder") !== undefined
                            )
                        )
                      );
                      proof.services.owed = false;
                      await idle(rpc);
                    } else {
                      await prompt(
                        proof,
                        rpc,
                        `Hourly turn ${hour}:${minute}. ${ANSWER_WORDS.slice(0, 300)}`
                      );
                    }
                  }
                  if ((minute * cardsPerHour) % 60 < cardsPerHour) {
                    await card(proof, rpc, `${name}-hour-${hour}-card-${minute}`);
                  }
                }
              }
              await clock(proof, rpc, START + (firstHour + 5) * HOUR - 1_000);
              await compact(proof, rpc);
            });
            const text = await textOf(proof);
            const actual = records(text);
            const witnesses = witnessesOf(
              text,
              [
                "managed",
                "role",
                "handled",
                "command",
                "card",
                "replay",
                "consumer",
                "notice",
                "answers",
                "gate",
                "phase",
                "phaseReminder",
              ],
              actual
            );
            const row = compactionRow(text, cut * 4, witnesses, actual);
            const cards = actual.filter(
              (entry) =>
                entry.customType === "envoy-message" &&
                JSON.stringify(entry.content).includes(`${name}-hour-`)
            ).length;
            const hourlyTurns = actual.filter((entry) => {
              if (
                entry.type !== "message" ||
                typeof entry.message !== "object" ||
                entry.message === null ||
                Reflect.get(entry.message, "role") !== "user"
              )
                return false;
              const content = JSON.stringify(Reflect.get(entry.message, "content"));
              return (
                content.includes("Hourly turn ") ||
                content.includes("Person message at hour ") ||
                content.includes("Reviewed write at hour ")
              );
            }).length;
            const reviewed = gateWitnesses(proof);
            const posts = proof.services.effects.filter(
              (effect) => effect.path === "/api/v1/issues/PROOF-2/asks"
            );
            expect(posts).toHaveLength(4);
            for (const post of posts) expect(post.body.question).toBe(GATE_QUESTION);
            expect(reviewed.charter).toHaveLength(4);
            expect(reviewed.rules).toHaveLength(4);
            expect(cards).toBe(cut * 4 * cardsPerHour);
            expect(hourlyTurns).toBe(cut * 4 * 4);
            // Every one of the 270 records is actually reopened and admitted by the compiled host.
            const admitted = await life(
              proof,
              async (rpc) => {
                await prompt(
                  proof,
                  rpc,
                  "Read the current compacted session without replaying writes."
                );
              },
              { partial: true }
            );
            assertPartial(proof, admitted.trace, admitted.observations);
            expect(
              admitted.observations.find((observation) => observation.phase === "session_start")
                ?.recordDigest
            ).toBe(row.reducerDigest);
            row.admitted = true;
            const measured = {
              ...row,
              cards,
              hourlyTurns,
              gatePosts: posts.map((post) => post.body),
              gateReviews: reviewed,
              host: admitted,
            };
            rowCount++;
            await appendFile(
              path.join(proof.output, "compactions.jsonl"),
              `${JSON.stringify(measured)}\n`
            );
            if ([1, Math.ceil(days * 3), requiredRecords].includes(cut))
              await compare(proof, `cut-${cut}`);
            releaseRecordings(proof);
          },
          TWO_LIFE_GUARD_MS
        );
    }
  );
}

for (const sqlBackend of ["sqlite", "postgres"] as const)
  describe.skipIf(!enabled || backend !== sqlBackend)(
    `${sqlBackend} actual plugin storage reads`,
    () => {
      const root = temporaryDirectory(`resume-${sqlBackend}`, { root: RESUME_PROOF_ROOT });
      const ownCleanup: Cleanup = [];
      let storage: PaneTranscriptStorage;
      beforeAll(async () => {
        storage = await sqlTranscriptStorage({
          source: required("LEGION_TEST_OMP_SOURCE"),
          root,
          backend: sqlBackend,
          cleanup: ownCleanup,
        });
      }, COLD_GUARD_MS);
      afterAll(async () => {
        for (const close of ownCleanup.reverse()) await close();
      }, COLD_GUARD_MS);
      for (const megabytes of [1, 10, 50])
        describe(`${megabytes} MiB fixture`, () => {
          const fixtureCleanup: Cleanup = [];
          // The equivalence lane requires the 1 and 10 MiB replies and measures the 50 MiB one,
          // which may pass the host's 64 MiB reassembly limit.
          const equivalence = megabytes === 50 ? "measure" : "equal";
          let proof: Proof;
          beforeAll(async () => {
            useRowGuard(COLD_GUARD_MS);
            proof = await startProof({
              output: path.join(
                required("LEGION_RESUME_PROOF_OUTPUT"),
                ...(contextEquivalence ? ["context-equivalence"] : []),
                `${sqlBackend}-${megabytes}MiB`
              ),
              cleanup: fixtureCleanup,
              storage,
            });
          }, COLD_GUARD_MS);
          afterAll(async () => {
            for (const close of fixtureCleanup.reverse()) await close();
          }, COLD_GUARD_MS);
          // Generation also retains the existing per-row cold-pane guard. A 50 MiB input is not
          // silently shrunk or squeezed into a longer timeout for a single generation row.
          for (let chunk = 1; chunk <= megabytes; chunk++)
            test(
              `generate through MiB ${chunk}`,
              async () => {
                useRowGuard(COLD_GUARD_MS);
                await seedBytes(proof, chunk * 1024 * 1024 + 100_000);
              },
              COLD_GUARD_MS
            );
          test(
            "actual tail bytes and complete-history baseline",
            async () => {
              useRowGuard(TWO_LIFE_GUARD_MS);
              await life(proof, async (rpc) => {
                answerAt(proof, "sql-final-answer");
                await prompt(proof, rpc, "The final real-plugin turn before the storage cut.");
                await compact(proof, rpc);
              });
              await prepared(proof);
              const text = await textOf(proof);
              const entries = records(text);
              const lines = writtenLines(text, "gone");
              const compactEntry = entries.findLast((entry) => entry.type === "compaction")!;
              const keep = String(compactEntry.firstKeptEntryId);
              let cutOffset = 0;
              for (const [index, entry] of entries.entries()) {
                if (entry.id === keep) break;
                cutOffset += Buffer.byteLength(lines[index]!, "utf8") + 1;
              }
              await compare(proof, "sql");
              const result = JSON.parse(
                await readFile(path.join(proof.output, "sql-comparison.json"), "utf8")
              );
              const readsThroughFirstRequest = (trace: ResumeHostEvent[]) => {
                const provider = trace.findIndex((event) => event.event === "provider.request");
                expect(
                  provider,
                  "the real provider dispatch must bound the storage measurement"
                ).toBeGreaterThan(-1);
                return trace.slice(0, provider + 1).filter((event) => event.event === "read.end");
              };
              const reads = readsThroughFirstRequest(result.partial.trace);
              const tail = reads.filter((event) => event.operation === "suffix");
              expect(tail.length).toBeGreaterThan(0);
              const bytes = tail.reduce((sum, event) => {
                expect(event.bytes).toBeNumber();
                return sum + event.bytes!;
              }, 0);
              expect(bytes).toBeLessThanOrEqual(Buffer.byteLength(text) - cutOffset + 512 * 1024);
              const baselineReads = readsThroughFirstRequest(result.full.trace);
              expect(baselineReads.length).toBeGreaterThan(0);
              for (const event of [...reads, ...baselineReads]) {
                expect(Number.isSafeInteger(event.bytes) && event.bytes! >= 0).toBe(true);
                expect(
                  Number.isSafeInteger(event.rows) && event.rows! >= 0,
                  "the real SQL backend must expose actual returned part rows, never inferred counts"
                ).toBe(true);
                expect(
                  Number.isSafeInteger(event.partBytes) && event.partBytes! >= 0,
                  "SQL bounds need actual fetched part-body bytes, not only yielded suffix bytes"
                ).toBe(true);
              }
              const fetchedPartBytes = reads.reduce((sum, event) => sum + event.partBytes!, 0);
              expect(
                fetchedPartBytes,
                "the actual SQL part-body fetch must stay within tail plus one window"
              ).toBeLessThanOrEqual(Buffer.byteLength(text) - cutOffset + 512 * 1024);
              await writeFile(
                path.join(proof.output, "storage-measurement.json"),
                JSON.stringify(
                  {
                    backend: sqlBackend,
                    megabytes,
                    sourceBytes: Buffer.byteLength(text),
                    tailBytes: bytes,
                    tailPartRows: tail.reduce((sum, event) => sum + event.rows!, 0),
                    partialOpenBytes: reads.reduce((sum, event) => sum + event.bytes!, 0),
                    partialOpenPartRows: reads.reduce((sum, event) => sum + event.rows!, 0),
                    partialOpenFetchedPartBytes: fetchedPartBytes,
                    fullBaselineBytes: baselineReads.reduce((sum, event) => sum + event.bytes!, 0),
                    fullBaselinePartRows: baselineReads.reduce(
                      (sum, event) => sum + event.rows!,
                      0
                    ),
                    fullBaselineFetchedPartBytes: baselineReads.reduce(
                      (sum, event) => sum + event.partBytes!,
                      0
                    ),
                    head: result.partial.trace,
                    fullBaseline: result.full.trace,
                  },
                  null,
                  2
                )
              );
            },
            TWO_LIFE_GUARD_MS
          );
          for (const kind of FALLBACKS)
            test(
              `full fallback: ${kind}`,
              async () => {
                useRowGuard(TWO_LIFE_GUARD_MS);
                const text = await textOf(proof);
                await compareFullFallback(proof, kind, fallbackInput(text, kind), {
                  rpc: contextEquivalence && kind === "no-compaction" ? equivalence : undefined,
                });
              },
              TWO_LIFE_GUARD_MS
            );
          for (let chunk = 1; chunk <= megabytes + 2; chunk++)
            test(
              `append beyond old cut: MiB ${chunk}`,
              async () => {
                useRowGuard(COLD_GUARD_MS);
                await appendShellBytes(proof, (megabytes + chunk) * 1024 * 1024 + 300_000);
              },
              COLD_GUARD_MS
            );
          test(
            "full fallback: no usable compaction before half",
            async () => {
              useRowGuard(TWO_LIFE_GUARD_MS);
              const text = await textOf(proof);
              let offset = 0;
              let newestCompactionOffset = -1;
              for (const line of text.split("\n").filter(Boolean)) {
                if (JSON.parse(line).type === "compaction") newestCompactionOffset = offset;
                offset += Buffer.byteLength(line, "utf8") + 1;
              }
              expect(newestCompactionOffset).toBeGreaterThan(-1);
              expect(newestCompactionOffset).toBeLessThan(offset / 2);
              await compareFullFallback(proof, "before-half", text);
            },
            TWO_LIFE_GUARD_MS
          );
        });
    }
  );

describe.skipIf(!enabled || process.env.LEGION_RESUME_NEGATIVE_CONTROL !== "omission")(
  "actual-host omission semantic control",
  () => {
    test(
      "omitting the live producer reducer fails normal partial startup",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const directory = directories("omitted-producer");
        const workspace = path.resolve(import.meta.dir, "../../..");
        const copy = path.join(directory, "pi-envoy");
        await cp(path.join(workspace, "packages/pi-envoy"), copy, {
          recursive: true,
          filter: (file) =>
            !file.split(path.sep).some((part) => ["node_modules", "dist", ".git"].includes(part)),
        });
        await symlink(
          path.join(workspace, "packages/pi-envoy/node_modules"),
          path.join(copy, "node_modules")
        );
        // The copied entry uses its supported adjacent layout to load the real repository skills.
        await symlink(path.join(workspace, "skills"), path.join(copy, "extensions/skills"));
        const entry = path.join(copy, "extensions/envoy.ts");
        const original = await readFile(entry, "utf8");
        const needle = "...Object.values(SESSION_REDUCERS)";
        expect(original.split(needle)).toHaveLength(2);
        await writeFile(
          entry,
          original.replace(
            needle,
            "...Object.values(SESSION_REDUCERS).filter(reducer => reducer.id !== SESSION_REDUCERS.live.id)"
          )
        );
        const proof = await startProof({
          output: path.join(required("LEGION_RESUME_PROOF_OUTPUT"), "omission-control"),
          cleanup,
          entries: {
            envoy: entry,
            legion: path.join(workspace, "packages/pi-legion/extensions/legion.ts"),
          },
        });
        await seedBytes(proof, 1_200_000);
        await life(proof, async (rpc) => {
          await card(proof, rpc, "required-live-producer-witness");
          await prompt(proof, rpc, "Retain a final turn after the producer body.");
          await compact(proof, rpc);
        });
        await prepared(proof);
        // Deliberately unchanged positive assertion: this isolated command must exit 1 here for the
        // unexpected host fallback/wrong consumer result, never at an import or missing witness.
        await compare(proof, "omitted-live-reducer");
      },
      TWO_LIFE_GUARD_MS
    );
  }
);

// One ASCII character of an old generated user message, far before the tail, changes in the
// second arm alone. Both arms still hold as many messages and bytes and read the whole stored
// history, so the comparison must fail on the digest itself; the same comparison of the exactly
// restored input must then pass.
describe.skipIf(!enabled || backend !== "file" || !contextDigestControl)(
  "actual-host context-digest semantic control",
  () => {
    test(
      "one changed character of an old user message fails the digest, and the exact input passes",
      async () => {
        useRowGuard(TWO_LIFE_GUARD_MS);
        const proof = await fixture("context-digest-control");
        const text = await textOf(proof);
        const candidate = fallbackInput(text, "no-compaction");
        const lines = candidate.split("\n");
        const index = lines.findIndex((line) => {
          if (!line) return false;
          const entry = JSON.parse(line);
          return (
            entry.type === "message" &&
            entry.message?.role === "user" &&
            JSON.stringify(entry.message.content).includes("Archive evidence ")
          );
        });
        expect(index, "the fixture must hold an old generated user message").toBeGreaterThan(0);
        const at = lines.slice(0, index).join("\n").length + 1 + lines[index]!.indexOf("Archive");
        expect(candidate[at]).toBe("A");
        expect(
          Buffer.byteLength(candidate.slice(0, at)),
          "the changed message must lie before the host's 512 KiB tail window"
        ).toBeLessThan(Buffer.byteLength(candidate) - 512 * 1024);
        const changed = `${candidate.slice(0, at)}a${candidate.slice(at + 1)}`;
        let failure: unknown;
        try {
          await compareFullFallback(proof, "no-compaction", candidate, {
            full: changed,
            name: "context-digest-changed",
          });
        } catch (error) {
          failure = error;
        }
        expect(String(failure)).toContain(CONTEXT_DIGEST_DIFFERS);
        // The two arms' digests, which the comparison kept before its digest assertion failed.
        const evidence = path.join(proof.output, "context-digest-changed-contexts.json");
        const arm = z.object({ live: ContextDigestSchema, coveredBytes: z.number() });
        const { contexts } = z
          .object({ contexts: z.tuple([arm, arm]) })
          .parse(JSON.parse(await readFile(evidence, "utf8")));
        const [kept, mutated] = contexts;
        expect(mutated.live.messages).toBe(kept.live.messages);
        expect(mutated.live.bytes).toBe(kept.live.bytes);
        expect(mutated.live.sha256).not.toBe(kept.live.sha256);
        expect(kept.coveredBytes).toBe(Buffer.byteLength(candidate));
        expect(mutated.coveredBytes).toBe(Buffer.byteLength(changed));
        // The failed comparison put the session's own transcript back exactly as it found it.
        expect(digest(await textOf(proof))).toBe(digest(text));
        const restored = `${changed.slice(0, at)}A${changed.slice(at + 1)}`;
        await compareFullFallback(proof, "no-compaction", candidate, {
          full: restored,
          name: "context-digest-restored",
        });
      },
      TWO_LIFE_GUARD_MS
    );
  }
);
