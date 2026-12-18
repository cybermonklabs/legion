import { expect, test } from "bun:test";
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream";
import { nativeUserTurn, transcriptMessage, transcriptMessages } from "./transcript-messages";

type Projected = { readonly origin?: unknown; readonly content?: unknown } | undefined;

const GENERIC = "Oh My Pi plug-in or hook context";

// Oh My Pi 18.18.6 writes this shape for a message from another agent over IRC.
// The host writer is `irc-bridge.ts` (`customType: "irc:incoming"`).
test("a message another agent sends over IRC names that agent and carries its words", () => {
  const words = "Use a dedicated Chromium context and report the timings.";
  const projected = transcriptMessage({
    attribution: "agent",
    content: `<irc>\nIncoming IRC message from agent \`MeasureBrowser\`:\n\n${words}\n</irc>`,
    customType: "irc:incoming",
    details: { from: "MeasureBrowser", id: "irc-1", message: words },
    display: true,
    id: "9b273587",
    parentId: "5e1f0a21",
    timestamp: "2026-12-03T04:39:56.158Z",
    type: "custom_message",
  }) as Projected;

  expect(projected).toBeDefined();
  // Another agent sent it: the view must not say a plug-in or hook did.
  expect(projected?.origin).not.toBe(GENERIC);
  expect(String(projected?.origin)).toContain("MeasureBrowser");
  // The live view shows what the agent was told, as it shows a visible Envoy card's words.
  expect(JSON.stringify(projected?.content ?? null)).toContain(words);
});

// Oh My Pi itself writes this reminder after a compaction; no plug-in or hook sends it, so the row
// names the runtime's feature.
test("a reminder the Oh My Pi runtime writes is not attributed to a plug-in or hook", () => {
  const projected = transcriptMessage({
    id: "4eda77eb",
    message: {
      attribution: "agent",
      content:
        "<system-reminder>\nEval runtime state is host-retained, not reconstructed from transcript text.\n</system-reminder>",
      customType: "eval-state-context",
      display: false,
      role: "custom",
      timestamp: 1796356032893,
    },
    parentId: "52126bf7",
    timestamp: "2026-12-04T03:47:12.893Z",
    type: "message",
  }) as Projected;

  expect(projected).toBeDefined();
  expect(projected?.origin).toBe("Oh My Pi eval state context");
});

// These kinds have named writers, and the row names the sender as the code names it today: Oh My
// Pi's `turn-recovery.ts` (`MODEL_FALLBACK_NOTICE_TYPE`), `memory-backend/recall-entry.ts`
// (`MEMORY_RECALL_MESSAGE_TYPE`) and `agent-session.ts` (`todo-error-reminder`). Nothing in this
// tree or in Oh My Pi 18.18.6 writes `legion-cyber-policy-retry` now: the kind is kept for the
// journals an older pi-legion wrote, whose cyber-policy retry ladder sent it.
for (const [customType, origin] of [
  ["model-fallback-notice", "Oh My Pi turn recovery"],
  ["memory-recall", "Oh My Pi memory"],
  ["todo-error-reminder", "Oh My Pi todo error reminder"],
  ["legion-cyber-policy-retry", "Legion cyber policy retry"],
] as const) {
  test(`a ${customType} row names its known sender, not a plug-in or hook`, () => {
    const projected = transcriptMessage({
      content: `Fixture words for ${customType}.`,
      customType,
      display: false,
      id: "6a1f0c2e",
      parentId: "5e1f0a21",
      timestamp: "2026-12-04T07:30:00.000Z",
      type: "custom_message",
    }) as Projected;

    expect(projected).toBeDefined();
    expect(projected?.origin).toBe(origin);
    expect(JSON.stringify(projected?.content ?? null)).toContain(
      `Fixture words for ${customType}.`
    );
  });
}

// Oh My Pi stamps each message it writes. A user turn a transcript holds without a time is still
// part of the conversation: the live view stands it a millisecond after the row before it, under
// its Legion sender when it has one.
test("a user turn the transcript holds with no time reaches the live view a millisecond after the row before it", () => {
  const daemonTurn = { content: "Go on.", role: "user" };
  const branch = [
    {
      id: "e1",
      message: { content: "A request.", role: "user", timestamp: 100 },
      parentId: null,
      type: "message",
    },
    { id: "e2", message: daemonTurn, parentId: "e1", type: "message" },
    { id: "e3", message: { content: "And then.", role: "user" }, parentId: "e2", type: "message" },
  ];
  expect(nativeUserTurn(daemonTurn)).toBe(true);
  const { messages } = transcriptMessages(branch, branch, (entry) =>
    entry === branch[1] ? "legion-daemon" : undefined
  );
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
  });
  publisher.restore(messages);
  publisher.noteViewer();

  const shown = publisher
    .replay("s1")
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []));
  expect(shown.map(({ at, id }) => [id, at])).toEqual([
    ["u100", 100],
    ["e:omp:e2", 101],
    ["u102", 102],
  ]);
  expect(JSON.stringify(shown[1]?.parts)).toContain("Legion daemon");
});

// A compaction's summary is drawn as a divider in the conversation, a branch summary as a notice:
// only the compaction's frame says so, from the kind of the host's own record.
test("a compaction's summary reaches the live view as a compaction, a branch summary as a notice", () => {
  const branch = [
    {
      id: "c1",
      parentId: null,
      summary: "The work so far.",
      timestamp: "1970-01-01T00:00:00.100Z",
      type: "compaction",
    },
    {
      id: "b1",
      parentId: "c1",
      summary: "The branch left behind.",
      timestamp: "1970-01-01T00:00:00.200Z",
      type: "branch_summary",
    },
  ];
  const publisher = new AgentStreamPublisher({
    journalOrder: true,
    now: () => 1_000,
    publish: () => undefined,
  });
  publisher.restore(transcriptMessages(branch, branch).messages);
  publisher.noteViewer();

  const shown = publisher
    .replay("s1")
    .frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []));
  expect(shown.map(({ eventKind, id }) => [id, eventKind])).toEqual([
    ["e:omp:c1", "compaction"],
    ["e:omp:b1", undefined],
  ]);
});
