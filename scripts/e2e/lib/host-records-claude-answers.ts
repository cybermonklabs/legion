import type { OpenSession } from "./host-records-answers";
import { handled, restart, tag } from "./host-records-claude-handled";
import { claudeProcess } from "./host-records-claude-stop";
import { storesNotesLate } from "./host-records-claude-version";
import { openDispatchGate } from "./host-records-dispatch-gate";
import { endHost, heldNotes, jsonl, matching, rowText } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const OPEN_ASKS_WAIT_MS = 3_000;
const BRIDGE_TURNS_MS = 3 * OPEN_ASKS_WAIT_MS + 5_000;

/** Opens Claude Code sessions whose calls of Dispatch each go by a route of their own: in a terminal, behind the bridge, or in a pod. */
export function claudeSessions(scenarios: Scenarios, isByBridge: boolean): OpenSession {
  const { model, relay, rig, selection } = scenarios;
  return async ({ dir, asked, marks, asProxy }) => {
    const gate = await openDispatchGate(rig, selection.placement, dir, asProxy);
    const isAtTerminal = selection.placement === "local" && !isByBridge;
    const host = scenarios.host(dir, isAtTerminal);
    host.reachDispatchBy(gate);
    for (const mark of marks)
      host.files[`config/commands/hr-${mark}.md`] =
        `---\ndescription: A command of the answer proof.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`;
    const linked = async (): Promise<void> => {
      await handled(scenarios, host, "answering-link");
      if (asked === "question") await relay.offers(host.id, "btw");
    };
    await host.start();
    await linked();
    return {
      relay,
      id: host.id,
      dir,
      gate,
      asked,
      words: (mark) => (asked === "question" ? `HOST-RECORDS-SIDE:${mark}` : `/hr-${mark}`),
      runs: (mark) => (asked === "question" ? model.asked(mark) : model.ran(mark)),
      hold: (mark) => model.hold(mark),
      release: (mark) => model.release(mark),
      rows: async () => matching(await host.stored("transcript"), host.id, "").map(rowText),
      records: async () => jsonl(await host.stored("records")),
      savesAnswers: true,
      holdRecord: async ({ data }) => {
        const eventId = JSON.parse(data).event_id;
        const from = jsonl(await host.file("events")).length;
        await host.control("append", "hold", eventId);
        return () => scenarios.boundary(host, "append", from, eventId);
      },
      restart: async (between) => {
        await restart(host, between);
        await linked();
      },
      writer: async () => claudeProcess(host.run, rig.claude),
      queuesNotices: false,
      ownTurnsMs: isAtTerminal ? undefined : BRIDGE_TURNS_MS,
      keptBack:
        isAtTerminal && storesNotesLate(rig.claudeVersion)
          ? {
              notices: async () => heldNotes(await host.stored("transcript")),
              askAgain: () => host.prompt(tag("the-person-goes-on")),
            }
          : undefined,
      capture: (label) => host.capture(label),
      leave: selection.placement === "pod" ? (hasFailed) => endHost(host, hasFailed) : undefined,
    };
  };
}
