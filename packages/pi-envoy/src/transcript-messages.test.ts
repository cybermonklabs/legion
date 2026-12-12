import { expect, test } from "bun:test";
import { transcriptMessage } from "./transcript-messages";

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
