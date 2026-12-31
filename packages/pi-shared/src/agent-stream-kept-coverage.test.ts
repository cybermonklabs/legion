import { expect, test } from "bun:test";
import {
  type AgentStreamCoverageCheck,
  type AgentStreamPosition,
  AgentStreamPublisher,
} from "./agent-stream";

const SESSION = "session";
const SUBJECT = `agentstream.${SESSION}.frames`;
const STEPS = 3_000;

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

function pictureData(serial: number): string {
  const bytes = Buffer.alloc(48);
  bytes.writeUInt32LE(serial);
  return bytes.toString("base64");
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

test.each([
  [1, "one list"],
  [2, "one list"],
  [3, "one list"],
  [1, "a list made again on each read"],
  [2, "a list made again on each read"],
  [3, "a list made again on each read"],
] as const)(
  "T9 exception 24: the kept source walk answers as a fresh walk after every step of seeded run %i (%s)",
  (seed, mode) => {
    const random = seeded(seed);
    const pick = (count: number) => Math.floor(random() * count);
    let messages: unknown[] = [];
    const pending: unknown[] = [];
    let serial = 0;
    let clock = 1_000;
    const stream = new AgentStreamPublisher({
      journalOrder: true,
      now: () => 1_000,
      publish: () => undefined,
      ringBytes: 30_000,
      transcriptSources: () => ({ kind: "none" }),
    });
    let handed: unknown[] = [];
    let grownInPlace = 0;
    const handOut = () => {
      if (mode === "one list") return messages;
      const made = [...messages];
      if (made.length < handed.length || handed.some((raw, index) => made[index] !== raw)) {
        handed = made;
        return handed;
      }
      if (made.length > handed.length) grownInPlace += 1;
      for (let index = handed.length; index < made.length; index += 1) handed.push(made[index]);
      return handed;
    };
    const attach = () =>
      stream.attachHistory(SESSION, {
        read: () => ({
          messages: handOut(),
          withMessageBodies: (use) => use(async (message) => message),
        }),
      });
    attach();
    stream.noteViewer();
    const stamp = () => {
      const roll = random();
      clock += roll < 0.1 ? 0 : roll < 0.2 ? -pick(5) : 1 + pick(20);
      return clock;
    };
    const message = (big = false): Record<string, unknown> => {
      serial += 1;
      const timestamp = stamp();
      const text = big ? "x".repeat(12_000) : `row ${serial}`;
      const pictured = random() < 0.3;
      const image = { data: pictureData(serial), mimeType: "image/png" };
      switch (pick(4)) {
        case 0:
          return {
            content: [{ text, type: "text" }],
            details: pictured ? { images: [image] } : {},
            isError: false,
            role: "toolResult",
            timestamp,
            toolCallId: `call-${serial}`,
            toolName: "generate_image",
          };
        case 1:
          return {
            content: text,
            id: `event-${serial}`,
            origin: "test",
            role: "event",
            timestamp,
            ...(random() < 0.3 && { sourceEntryId: `note-${serial}` }),
          };
        case 2:
          return { content: text, role: "user", timestamp };
        default:
          return {
            content: [{ text, type: "text" }, ...(pictured ? [{ ...image, type: "image" }] : [])],
            role: "assistant",
            timestamp,
          };
      }
    };
    const commit = (raw: unknown, source: "journal" | AgentStreamPosition = "journal") =>
      stream.record(SUBJECT, raw, false, undefined, source);
    const placeNear = (): AgentStreamPosition => ({ at: clock + pick(41) - 20 });
    const moveBranch = () => {
      const keep = pick(messages.length + 1);
      const grown = messages.length - keep + 1 + pick(3);
      messages = [...messages.slice(0, keep), ...Array.from({ length: grown }, () => message())];
    };
    const operations: [number, string, () => void][] = [
      [
        30,
        "commit",
        () => {
          const raw = message();
          messages.push(raw);
          commit(raw);
        },
      ],
      [
        10,
        "live",
        () => {
          const raw = { ...message(), role: "assistant" };
          for (let update = 0; update <= pick(3); update += 1)
            stream.record(
              SUBJECT,
              { ...raw, content: [{ text: `part ${update}`, type: "text" }] },
              true
            );
          messages.push(raw);
          commit(raw);
        },
      ],
      [10, "pending", () => pending.push(messages[messages.push(message()) - 1])],
      [
        10,
        "settle",
        () => {
          const raw = pending.shift();
          if (raw !== undefined) commit(raw, random() < 0.5 ? "journal" : placeNear());
        },
      ],
      [
        8,
        "positioned",
        () => {
          const raw = message();
          messages.push(raw);
          commit(raw, placeNear());
        },
      ],
      [
        6,
        "replace",
        () => {
          const users = messages.filter(
            (raw): raw is Record<string, unknown> =>
              typeof raw === "object" && raw !== null && "role" in raw && raw.role === "user"
          );
          const events = messages.filter(
            (raw): raw is Record<string, unknown> =>
              typeof raw === "object" && raw !== null && "role" in raw && raw.role === "event"
          );
          const user = users[pick(users.length)];
          if (user !== undefined) stream.record(SUBJECT, user, false, `id-${serial++}`, "journal");
          const event = events[pick(events.length)];
          if (event === undefined) return;
          const replaced = { ...event, sourceEntryId: `note-r${serial++}` };
          messages.push(replaced);
          commit(replaced);
        },
      ],
      [5, "report", () => stream.record(SUBJECT, message(), false, undefined, undefined, false)],
      [
        4,
        "reposition",
        () => {
          const keys = Array.from(stream.retainedRows(), ({ key }) => key);
          const key = keys[pick(keys.length)];
          if (key !== undefined) stream.reposition(SUBJECT, key, placeNear());
        },
      ],
      [
        4,
        "big",
        () => {
          const raw = message(true);
          messages.push(raw);
          commit(raw);
        },
      ],
      [3, "restore", () => stream.restore(messages)],
      [3, "branch", moveBranch],
      [
        3,
        "note moves",
        () => {
          const from = pick(messages.length);
          const moved = messages[from];
          if (moved === undefined || messages.length < 2) return;
          messages = [...messages.slice(0, from), ...messages.slice(from + 1), moved];
        },
      ],
      [
        3,
        "redraw in place",
        () => {
          const index = pick(messages.length);
          const drawn = messages[index];
          if (typeof drawn !== "object" || drawn === null) return;
          const text = `redrawn ${serial++}`;
          const content = "content" in drawn && Array.isArray(drawn.content);
          const redrawn = { ...drawn, content: content ? [{ text, type: "text" }] : text };
          messages[index] = redrawn;
          commit(redrawn);
        },
      ],
      [
        2,
        "branch and restore",
        () => {
          moveBranch();
          stream.restore(messages);
        },
      ],
      [1, "replace conversation", () => stream.replaceConversation(SUBJECT, messages)],
      [
        1,
        "reset",
        () => {
          stream.resetConversation();
          attach();
          stream.restore(messages);
        },
      ],
    ];
    const total = operations.reduce((sum, [weight]) => sum + weight, 0);
    const recent: string[] = [];
    const answers = { covered: 0, uncovered: 0 };
    for (let step = 0; step < STEPS; step += 1) {
      if (messages.length > 600) messages = messages.slice(0, 300);
      const roll = pick(total);
      let below = 0;
      const operation = operations.find(([weight]) => {
        below += weight;
        return roll < below;
      });
      if (operation === undefined) throw new Error("No operation was picked");
      operation[2]();
      recent.push(operation[1]);
      const check = stream.coverageForTests();
      if (check === undefined) throw new Error("The history was not attached");
      const found = difference(check);
      if (found !== undefined) {
        throw new Error(
          `Step ${step}, after ${recent.slice(-8).join(", ")}: ${JSON.stringify(found)}`
        );
      }
      for (const [, covered] of check.kept.held) answers[covered ? "covered" : "uncovered"] += 1;
    }
    expect(answers.covered).toBeGreaterThan(STEPS);
    expect(answers.uncovered).toBeGreaterThan(STEPS);
    expect(grownInPlace).toBeGreaterThanOrEqual(mode === "one list" ? 0 : STEPS / 4);
  }
);
