import { expect, test } from "bun:test";
import {
  type AgentStreamCoverageCheck,
  AgentStreamPublisher,
} from "@legion/pi-shared/agent-stream";
import {
  journalMessageFingerprint,
  keptBranchProjection,
  type LegionTurnOrigin,
  placedByWholeBranch,
  RUNTIME_CONTEXT_ENTRY,
  transcriptMessage,
  transcriptMessages,
} from "./transcript-messages";

const SESSION = "s1";
const SUBJECT = `agentstream.${SESSION}.frames`;
const STEPS = 2_000;

function seeded(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = state;
    mixed = Math.imul(mixed ^ (mixed >>> 15), mixed | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 4_294_967_296;
  };
}

function difference(check: AgentStreamCoverageCheck): unknown {
  const fresh = new Map(check.fresh.walk);
  for (const [key, place] of check.kept.walk) {
    const other = fresh.get(key);
    if (other === undefined || other.at !== place.at || other.last !== place.last)
      return { key, kept: place, fresh: other };
  }
  if (check.kept.walk.length !== check.fresh.walk.length) {
    return { keptKeys: check.kept.walk.length, freshKeys: check.fresh.walk.length };
  }
  const held = check.kept.held.findIndex(
    ([key, covered], index) =>
      check.fresh.held[index]?.[0] !== key || check.fresh.held[index]?.[1] !== covered
  );
  return held === -1 ? undefined : { kept: check.kept.held[held], fresh: check.fresh.held[held] };
}

const startOf = (branch: readonly Record<string, unknown>[]) =>
  branch.findLastIndex((entry) => entry.type === "reset_boundary") + 1;

test.each([1, 2, 3])(
  "T9 exception 24: while notes placed by the whole branch come and go, each read hands out an array that only grows and equals a fresh projection, and the kept source walk answers as a fresh walk, after every step of seeded run %i",
  (seed) => {
    const random = seeded(seed);
    const pick = (count: number) => Math.floor(random() * count);
    let branch: Record<string, unknown>[] = [];
    let serial = 0;
    const origins = new Map<unknown, LegionTurnOrigin>();
    const originOf = (entry: unknown) => origins.get(entry);
    const awaited: Record<string, unknown>[] = [];
    const projection = keptBranchProjection(() => undefined);
    const seen = new WeakMap<readonly unknown[], readonly unknown[]>();
    const broken: string[] = [];
    const counts = { grownWhole: 0, newArrays: 0, sameArray: 0 };
    const handOut = (): readonly unknown[] => {
      const start = startOf(branch);
      const messages = projection.messages([...branch], start, originOf);
      const before = seen.get(messages);
      if (before === undefined) counts.newArrays += 1;
      else {
        counts.sameArray += 1;
        const changed = before.findIndex((message, index) => messages[index] !== message);
        if (changed !== -1) broken.push(`an array handed out before changed at ${changed}`);
        if (
          messages.length > before.length &&
          branch.slice(start).some((entry) => placedByWholeBranch(entry))
        ) {
          counts.grownWhole += 1;
        }
      }
      seen.set(messages, [...messages]);
      return messages;
    };
    const stream = new AgentStreamPublisher({
      journalOrder: true,
      now: () => 1_000,
      publish: () => undefined,
      ringBytes: 30_000,
      transcriptSources: () => ({ kind: "none" }),
    });
    const attach = () =>
      stream.attachHistory(SESSION, {
        read: () => ({
          messages: handOut(),
          withMessageBodies: (use) => use(async (message) => message),
        }),
      });
    attach();
    stream.noteViewer();
    const reply = (big = false): Record<string, unknown> => {
      serial += 1;
      const text = big ? "x".repeat(12_000) : `reply ${serial}`;
      const bytes = Buffer.alloc(48);
      bytes.writeUInt32LE(serial);
      const image = { data: bytes.toString("base64"), mimeType: "image/png" };
      const pictured = random() < 0.4;
      const timestamp = 1_000 + serial;
      const message =
        pick(2) === 0
          ? {
              content: [{ text, type: "text" }, ...(pictured ? [{ ...image, type: "image" }] : [])],
              model: "a-model",
              provider: "a-provider",
              responseId: `response-${serial}`,
              role: "assistant",
              stopReason: "stop",
              timestamp,
            }
          : {
              content: [{ text, type: "text" }],
              details: pictured ? { images: [image] } : {},
              isError: false,
              role: "toolResult",
              timestamp,
              toolCallId: `call-${serial}`,
              toolName: "generate_image",
            };
      return { id: `e${serial}`, message, type: "message" };
    };
    const note = (after: string): Record<string, unknown> => {
      serial += 1;
      return {
        customType: RUNTIME_CONTEXT_ENTRY,
        data: { after, kind: "prewalk-plan", text: `plan ${serial}` },
        id: `n${serial}`,
        timestamp: new Date(1_000 + serial).toISOString(),
        type: "custom",
      };
    };
    const append = (entry: Record<string, unknown>) => {
      branch.push(entry);
      const message = transcriptMessage(entry, originOf(entry));
      if (message !== undefined && random() < 0.8) {
        stream.record(SUBJECT, message, false, undefined, "journal");
      }
    };
    const operations: [number, string, () => void][] = [
      [30, "reply", () => append(reply())],
      [
        8,
        "user turn",
        () => {
          serial += 1;
          const entry = {
            id: `u${serial}`,
            message: { content: `turn ${serial}`, role: "user", timestamp: 1_000 + serial },
            type: "message",
          };
          if (random() < 0.5) origins.set(entry, "legion-daemon");
          append(entry);
        },
      ],
      [
        6,
        "note that waits",
        () => {
          const later = reply();
          awaited.push(later);
          append(note(journalMessageFingerprint(later) ?? "unknown"));
        },
      ],
      [3, "note that waits for nothing", () => append(note(`nothing ${serial}`))],
      [
        6,
        "awaited reply",
        () => {
          const [later] = awaited.splice(pick(awaited.length), 1);
          if (later !== undefined) append(later);
        },
      ],
      [
        3,
        "origin change while the branch holds a note placed by the whole branch",
        () => {
          const live = branch.slice(startOf(branch));
          if (!live.some((entry) => placedByWholeBranch(entry))) return;
          const users = live.filter((entry) => String(entry.id).startsWith("u"));
          const entry = users[pick(users.length)];
          if (entry === undefined) return;
          if (origins.has(entry)) origins.delete(entry);
          else origins.set(entry, "legion-controller");
        },
      ],
      [
        3,
        "tip move",
        () => {
          const keep = Math.max(startOf(branch), branch.length - 1 - pick(3));
          branch = [...branch.slice(0, keep), reply()];
        },
      ],
      [2, "big", () => append(reply(true))],
      [2, "read again", () => handOut()],
      [3, "restore", () => stream.restore(handOut())],
      [
        1,
        "reset",
        () => {
          serial += 1;
          branch.push({ id: `r${serial}`, type: "reset_boundary" });
          stream.resetConversation();
          attach();
          stream.restore(handOut());
        },
      ],
    ];
    const total = operations.reduce((sum, [weight]) => sum + weight, 0);
    const recent: string[] = [];
    const answers = { covered: 0, uncovered: 0 };
    for (let step = 0; step < STEPS; step += 1) {
      if (branch.length > 600) branch = branch.slice(0, 300);
      const roll = pick(total);
      let below = 0;
      const operation = operations.find(([weight]) => {
        below += weight;
        return roll < below;
      });
      if (operation === undefined) throw new Error("No operation was picked");
      operation[2]();
      recent.push(operation[1]);
      const at = () => `Step ${step}, after ${recent.slice(-8).join(", ")}`;
      const start = startOf(branch);
      const messages = handOut();
      const fresh = transcriptMessages([...branch], branch.slice(start), originOf).messages;
      const unlike = fresh.findIndex((message, index) => messages[index] !== message);
      if (messages.length !== fresh.length || unlike !== -1) {
        throw new Error(`${at()}: the projection differs from a fresh one at ${unlike}`);
      }
      const check = stream.coverageForTests();
      if (check === undefined) throw new Error("The history was not attached");
      const found = difference(check);
      if (found !== undefined) throw new Error(`${at()}: ${JSON.stringify(found)}`);
      if (broken.length > 0) throw new Error(`${at()}: ${broken.join("; ")}`);
      for (const [, covered] of check.kept.held) answers[covered ? "covered" : "uncovered"] += 1;
    }
    expect(counts.grownWhole).toBeGreaterThan(STEPS / 4);
    expect(counts.newArrays).toBeGreaterThan(STEPS / 40);
    expect(answers.covered).toBeGreaterThan(STEPS);
    expect(answers.uncovered).toBeGreaterThan(STEPS / 10);
  }
);
