import { heapStats } from "bun:jsc";
import { describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  agentStreamFramesSubject,
} from "@legion/contracts";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { historyCursor } from "../../pi-shared/src/agent-stream-history";
import {
  DISPATCH_FIRST_ENTRY,
  journalMessageFingerprint,
  RUNTIME_CONTEXT_ENTRY,
  runtimeTranscriptOrder,
  transcriptEntryId,
  transcriptMessage,
} from "../src/transcript-messages";
import { replayAnswer } from "../test/agent-stream-harness";
import type { EnvoyModule } from "../test/envoy-module";
import {
  createPi,
  rowSessionShutdown,
  sessionContext,
  useExtensionHarness,
} from "../test/extension-harness";

const SESSION = "ses_note_controls";
const SUBJECT = agentStreamFramesSubject(SESSION);
const SECRET = new Uint8Array(32);
const TAIL = historyCursor(SECRET, undefined);
const CONTEXT_NOTES = "experimental_context_notes";
const DATE_REMINDER = "date-cwd-reminder";

interface ColdNote {
  readonly entry: {
    readonly customType: string;
    readonly data: unknown;
    readonly id: string;
    readonly parentId: string | null;
    readonly timestamp: string;
    readonly type: "custom";
  };
  readonly reads: () => number;
}

function coldEntry(
  id: string,
  customType: string,
  readData: () => unknown,
  at = 10,
  parentId: string | null = null
): ColdNote {
  let reads = 0;
  const entry = {
    customType,
    id,
    parentId,
    timestamp: new Date(at).toISOString(),
    type: "custom" as const,
    get data() {
      reads += 1;
      return readData();
    },
  };
  return { entry, reads: () => reads };
}

function ring(journalOrder = true) {
  const stream = new AgentStreamPublisher({
    journalOrder,
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(
    SESSION,
    {
      read: () => {
        throw new Error("Expected a ring page without reading the transcript");
      },
    },
    () => false,
    SECRET
  );
  return stream;
}

function textRows(frames: readonly AgentStreamFrame[] | undefined) {
  return frames?.flatMap((frame) =>
    frame.kind === "message"
      ? [
          [
            frame.message.id,
            frame.message.parts.map((part) => (part.type === "text" ? part.text : part)),
          ],
        ]
      : []
  );
}

function userEntry(id: string, content: string, at: number, parentId: string | null = null) {
  return {
    id,
    message: { content, role: "user", timestamp: at },
    parentId,
    timestamp: new Date(at).toISOString(),
    type: "message",
  };
}

function runtimeData(text: string, after?: string) {
  return { kind: "prewalk-plan", text, ...(after !== undefined && { after }) };
}

const noteCases = [
  {
    customType: RUNTIME_CONTEXT_ENTRY,
    data: runtimeData,
    heading: "Oh My Pi runtime:",
    messageId: "e:omp:note",
    hiddenWhenEmpty: true,
  },
  {
    customType: CONTEXT_NOTES,
    data: (text: string) => ({ text, version: 1 }),
    heading: "Oh My Pi context notes:",
    messageId: "e:omp:note",
    hiddenWhenEmpty: true,
  },
  {
    customType: DISPATCH_FIRST_ENTRY,
    data: (content: string) => ({ content }),
    heading: "Envoy Dispatch instructions:",
    messageId: "e:omp:dispatch-first",
    hiddenWhenEmpty: false,
  },
  {
    customType: DATE_REMINDER,
    data: (reminder: string) => ({ reminder }),
    heading: "Oh My Pi date and directory reminder:",
    messageId: "e:omp:note",
    hiddenWhenEmpty: false,
  },
];

for (const { customType, data, heading, messageId } of noteCases) {
  test(`T10a ${customType} reads data once at commit`, async () => {
    const note = coldEntry("note", customType, () => data("A cold note."));
    const stream = ring();
    const projected = transcriptMessage(note.entry);
    const afterProjection = note.reads();
    stream.record(SUBJECT, projected, false, undefined, "journal");
    const afterCommit = note.reads();
    stream.noteViewer();
    const replay = stream.replay(SESSION);
    const afterReplay = note.reads();
    const page = await stream.history(SESSION, TAIL);
    const shown = [[messageId, [heading, "A cold note."]]];
    expect(textRows(replay.frames)).toEqual(shown);
    expect(textRows(page?.frames)).toEqual(shown);
    expect([afterProjection, afterCommit, afterReplay, note.reads()]).toEqual([0, 1, 1, 1]);
  });
}

for (const journalOrder of [true, false]) {
  for (const { customType, data, heading, hiddenWhenEmpty, messageId } of noteCases) {
    for (const nextText of ["B", ""]) {
      const change = nextText === "" ? "cleared" : "changed";
      test(`T10b ${customType} follows ${change} data on restore with journal order ${journalOrder}`, async () => {
        let text = "A";
        const note = coldEntry("note", customType, () => data(text));
        const row = transcriptMessage(note.entry);
        const stream = ring(journalOrder);
        stream.record(SUBJECT, row, false, undefined, "journal");
        stream.noteViewer();
        const original = [[messageId, [heading, "A"]]];
        expect(textRows(stream.replay(SESSION).frames)).toEqual(original);
        const afterCommit = note.reads();

        text = nextText;
        expect(textRows(stream.replay(SESSION).frames)).toEqual(original);
        stream.restore([row]);
        const parts = nextText === "" ? [heading] : [heading, nextText];
        const restored = nextText === "" && hiddenWhenEmpty ? [] : [[messageId, parts]];
        expect(textRows(stream.replay(SESSION).frames)).toEqual(restored);
        expect(textRows((await stream.history(SESSION, TAIL))?.frames)).toEqual(restored);
        expect(note.reads() - afterCommit).toBe(1);
      });
    }
  }
}

test("T10b restore uses the new Dispatch instructions entry with the fixed message id", () => {
  const old = coldEntry("first-dispatch", DISPATCH_FIRST_ENTRY, () => ({ content: "A" }));
  const next = coldEntry("next-dispatch", DISPATCH_FIRST_ENTRY, () => ({ content: "B" }), 20);
  const stream = ring();
  stream.record(SUBJECT, transcriptMessage(old.entry), false, undefined, "journal");
  stream.noteViewer();
  expect(textRows(stream.replay(SESSION).frames)).toEqual([
    ["e:omp:dispatch-first", ["Envoy Dispatch instructions:", "A"]],
  ]);
  stream.restore([transcriptMessage(next.entry)]);
  expect(textRows(stream.replay(SESSION).frames)).toEqual([
    ["e:omp:dispatch-first", ["Envoy Dispatch instructions:", "B"]],
  ]);
  expect([old.reads(), next.reads()]).toEqual([1, 1]);
});

test("T10b a transcript page of hidden notes advances to the older visible row", async () => {
  const hidden = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
    coldEntry(`hidden-${index}`, CONTEXT_NOTES, () => ({ text: "", version: 1 }), index + 2)
  );
  const messages = [
    transcriptMessage(userEntry("visible", "The older visible row.", 1)),
    ...hidden.map(({ entry }) => transcriptMessage(entry)),
  ];
  const stream = new AgentStreamPublisher({
    now: () => 1_000,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  });
  stream.attachHistory(
    SESSION,
    { read: () => ({ messages, withMessageBodies: (use) => use(async (raw) => raw) }) },
    () => true,
    SECRET
  );
  stream.noteViewer();
  const first = await stream.history(SESSION, TAIL);
  expect(first?.frames).toEqual([]);
  const earlier = first?.earlier;
  expect(earlier).toEqual(expect.any(String));
  expect(earlier).not.toBe(TAIL);
  if (typeof earlier !== "string") throw new Error("Expected a cursor past the hidden rows");
  const second = await stream.history(SESSION, earlier);
  expect(textRows(second?.frames)).toEqual([["u1", ["The older visible row."]]]);
  expect(second?.earlier).toBeUndefined();
  expect(hidden.map(({ reads }) => reads())).toEqual(hidden.map(() => 1));
});

test("T10 an already-read hidden runtime note never opens its data in the batch or restore", () => {
  const empty = coldEntry("empty-runtime", RUNTIME_CONTEXT_ENTRY, () => runtimeData(""));
  const direct = transcriptMessage(empty.entry);
  expect(empty.reads()).toBe(0);
  runtimeTranscriptOrder([empty.entry], 0, true);
  expect(empty.reads()).toBe(1);
  const stream = ring();
  stream.noteViewer();
  stream.commitBatch(SUBJECT, [direct], () => undefined);
  stream.restore([direct]);
  expect(empty.reads()).toBe(1);
  expect(textRows(stream.replay(SESSION).frames)).toEqual([]);
});

const HEAP_NOTES = 100;
const KIB = 1024;

function orderingFixture(bytes: number) {
  const anchor = userEntry("anchor", "Place the notes after me.", 1000);
  const after = journalMessageFingerprint(anchor);
  const notes = Array.from({ length: HEAP_NOTES }, (_, index) =>
    coldEntry(`runtime-${index}`, RUNTIME_CONTEXT_ENTRY, () => {
      const textBytes = Buffer.alloc(bytes, 0x6e);
      textBytes.writeUInt32LE(index);
      return runtimeData(textBytes.toString("latin1"), after);
    })
  );
  return { branch: [...notes.map(({ entry }) => entry), anchor], notes };
}

function heapBytes(): number {
  let least = Infinity;
  for (let sample = 0; sample < 3; sample += 1) {
    Bun.gc(true);
    least = Math.min(least, heapStats().heapSize);
  }
  return least;
}

test("T10c runtime note ordering retains less than 1 KiB per entry", () => {
  const warm = orderingFixture(KIB);
  runtimeTranscriptOrder(warm.branch, 0, true);
  runtimeTranscriptOrder(warm.branch, 0, true);
  const { branch, notes } = orderingFixture(100 * KIB);
  const before = heapBytes();
  const first = runtimeTranscriptOrder(branch, 0, true);
  const second = runtimeTranscriptOrder(branch, 0, true);
  const retained = heapBytes() - before;
  const expectedIds = ["anchor", ...notes.map(({ entry }) => entry.id)];
  expect(first?.entries.map(transcriptEntryId)).toEqual(expectedIds);
  expect(second?.entries.map(transcriptEntryId)).toEqual(expectedIds);
  expect(notes.map(({ reads }) => reads())).toEqual(notes.map(() => 1));
  expect(retained).toBeLessThan(HEAP_NOTES * KIB);
});

test("T10c ordering fingerprints a journal candidate just once across walks", () => {
  const anchor = userEntry("anchor", "Place the note after me.", 1000);
  const other = userEntry("other", "This turn is not the anchor.", 20);
  const after = journalMessageFingerprint(anchor);
  const note = coldEntry("note", RUNTIME_CONTEXT_ENTRY, () =>
    runtimeData("After the anchor.", after)
  );
  const reads: string[] = [];
  const counted = (entry: typeof anchor) => ({
    ...entry,
    message: {
      ...entry.message,
      get content() {
        reads.push(entry.id);
        return entry.message.content;
      },
    },
  });
  const custom = {
    customType: "ordinary-custom-turn",
    id: "custom",
    timestamp: new Date(25).toISOString(),
    type: "custom_message",
    get content() {
      reads.push("custom");
      return "This custom turn is not the anchor either.";
    },
  };
  const branch = [note.entry, counted(other), custom, counted(anchor)];
  for (let walk = 0; walk < 2; walk += 1) {
    expect(runtimeTranscriptOrder(branch, 0, true)?.entries.map(transcriptEntryId)).toEqual([
      "other",
      "custom",
      "anchor",
      "note",
    ]);
  }
  expect(reads).toEqual(["other", "custom", "anchor"]);
});

type RuntimeListener = (event: { readonly type: string; readonly message: unknown }) => void;

async function startWriter(name: string, hasEntryLookup = true) {
  const fixture = createPi();
  const base = sessionContext(SESSION);
  const trunk = { id: "trunk", type: "custom", customType: "host-marker" };
  const branch: { id: string }[] = [trunk];
  const entries = [...branch];
  const append = (entry: { id: string }) => {
    branch.push(entry);
    entries.push(entry);
  };
  const written: { note: ColdNote; data: unknown }[] = [];
  let listener: RuntimeListener | undefined;
  let writes = 0;
  const manager = {
    ...base.sessionManager,
    getBranch: () => branch,
    getEntries: () => entries,
    getLeafId: () => branch.at(-1)?.id ?? null,
    ...(hasEntryLookup && { getEntry: (id: string) => entries.find((entry) => entry.id === id) }),
  };
  const context = { ...base, mode: "rpc" as const, sessionManager: manager };
  const session = {
    sessionManager: manager,
    subscribe(handler: RuntimeListener) {
      listener = handler;
      return () => {
        listener = undefined;
      };
    },
  };
  testAgentRoster().push({ id: "Main", kind: "main", session, sessionFile: null });
  const { default: envoyExtension }: EnvoyModule = await import(`./envoy.ts?note-controls-${name}`);
  await envoyExtension({
    ...fixture.pi,
    appendEntry(customType, data) {
      const id = `written-${++writes}`;
      const parentId = manager.getLeafId();
      if (customType !== RUNTIME_CONTEXT_ENTRY) {
        const entry = { customType, data, id, parentId, type: "custom" };
        append(entry);
        return;
      }
      const note = coldEntry(id, customType, () => data, 40, parentId);
      append(note.entry);
      written.push({ note, data });
    },
  });
  rowSessionShutdown(fixture, context);
  const start = fixture.handlers.get("session_start");
  if (start === undefined) throw new Error("Expected the Envoy session_start handler");
  await start({}, context);
  if (listener === undefined) throw new Error("Expected the Envoy runtime writer subscription");
  const writer = listener;
  return {
    branch,
    context,
    fixture,
    append,
    written,
    end: (message: unknown) => writer({ type: "message_end", message }),
  };
}

const nativeNote = {
  attribution: "agent",
  content: "Written by the runtime note writer.",
  customType: "prewalk-plan",
  display: false,
  role: "custom",
  timestamp: 40,
};

describe("Envoy runtime note writer", () => {
  useExtensionHarness();

  test("T10b changing branches removes a committed note absent from the restored branch", async () => {
    const host = await startWriter("navigation");
    const initialBranch = [...host.branch];
    const shared = userEntry("shared", "The turn on both branches.", 20, initialBranch.at(-1)?.id);
    host.append(shared);
    host.end(nativeNote);
    const written = host.written[0];
    if (written === undefined) throw new Error("Expected the writer to append a runtime note");
    const before = await replayAnswer(SESSION, "inbox-note-before-navigation");
    const messages = (frames: readonly Record<string, unknown>[]) =>
      frames.flatMap(({ kind, message }) =>
        kind === "message" && message !== null && typeof message === "object" && "id" in message
          ? [message.id]
          : []
      );
    expect(messages(before.frames)).toEqual(["u20", `e:omp:${written.note.entry.id}`]);
    host.branch.splice(0, host.branch.length, ...initialBranch, shared);
    const tree = host.fixture.handlers.get("session_tree");
    if (tree === undefined) throw new Error("Expected the Envoy session_tree handler");
    await tree({}, host.context);
    const after = await replayAnswer(SESSION, "inbox-note-after-navigation");
    expect(messages(after.frames)).toEqual(["u20"]);
  });

  for (const { name, hasEntryLookup, anchored, expectedReads } of [
    { name: "remove-seed", hasEntryLookup: true, anchored: true, expectedReads: 0 },
    { name: "seed-without-anchor", hasEntryLookup: true, anchored: false, expectedReads: 0 },
    { name: "unseeded-writer", hasEntryLookup: false, anchored: true, expectedReads: 1 },
  ]) {
    test(`T10d ${name} orders a note appended by the Envoy writer`, async () => {
      const host = await startWriter(name, hasEntryLookup);
      const precedingIds = host.branch.map(({ id }) => id);
      const anchor = userEntry("anchor", "A turn the host has yet to journal.", 30);
      if (anchored) host.end(anchor.message);
      host.end(nativeNote);
      expect(host.written).toHaveLength(1);
      const written = host.written[0];
      if (written === undefined) throw new Error("Expected the writer to append a runtime note");
      const { note, data } = written;
      const after = anchored ? journalMessageFingerprint(anchor) : undefined;
      expect(data).toEqual(runtimeData(nativeNote.content, after));
      expect(note.reads()).toBe(0);

      const first = runtimeTranscriptOrder(host.branch, 0, false);
      expect(first?.entries.map(transcriptEntryId)).toEqual(anchored ? precedingIds : undefined);
      expect(first?.end).toBe(anchored ? precedingIds.length : undefined);
      if (anchored) {
        const journaled = { ...anchor, parentId: note.entry.id };
        host.append(journaled);
      }
      const second = runtimeTranscriptOrder(host.branch, 0, true);
      expect(second?.entries.map(transcriptEntryId)).toEqual(
        anchored ? [...precedingIds, anchor.id, note.entry.id] : undefined
      );
      expect(second?.end).toBe(anchored ? precedingIds.length + 2 : undefined);
      expect(note.reads()).toBe(expectedReads);
    });
  }
});
