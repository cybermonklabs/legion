import { randomUUID } from "node:crypto";
import { join } from "node:path";
import { reportsItsSessions, serversOf, sessionEndsOf, sessionNamedAtTheClear } from "./host-records-claude-early-end";
import { PLUGIN_DIR_DATA } from "./host-records-claude-sessions";
import { claudeProcess } from "./host-records-claude-stop";
import { inspect } from "./host-records-codex-process";
import type { Host } from "./host-records-host";
import { endsUnreadOnNative, gapsOnNative, type NativeSession, originOnNative } from "./host-records-native-checks";
import { marker, registersForThePodOf, servicesOf } from "./host-records-pi-real-native";
import { heldNotes, type Json, hostRecords, jsonl, matching, Refusal, rowText, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const ENDS_MS = 60_000;
/** How long the terminal gets to take the typed `/clear` before the turn goes on. */
const TAKES_IT_MS = 2_000;

/** Ends Claude Code itself by SIGTERM, and then clears what the case started beside it. Claude Code's own hook says that it ended in order. */
async function stopsInOrder(host: Host, binary: string): Promise<Json> {
  const pid = claudeProcess(host.run, binary);
  const before = sessionEndsOf(host.dir).length;
  const from = Date.now();
  try {
    process.kill(pid, "SIGTERM");
    await until("Claude Code to end by itself", () => ([undefined, "Z"].includes(inspect(pid)?.state) ? true : undefined), ENDS_MS).catch((error: unknown) => {
      throw new Refusal(`Claude Code did not end at SIGTERM: ${String(error).slice(0, 600)}`);
    });
    await until("the plugin's server to end by itself", () => (serversOf(host).length === 0 ? true : undefined), ENDS_MS).catch((error: unknown) => {
      throw new Refusal(`The plugin's server outlives Claude Code: ${String(error).slice(0, 600)}`);
    });
    const ended = { ms: Date.now() - from, ends: sessionEndsOf(host.dir).slice(before) };
    console.log(`native-stop-in-order ${JSON.stringify(ended)}`);
    if (ended.ends.length === 0) throw new Refusal("Claude Code told its own hook of no end of the session, so it did not stop in order");
    return ended;
  } finally {
    await host.kill();
  }
}

/** Claude Code in a terminal, since one under Legion's bridge never takes the native path. */
function claudeNative(scenarios: Scenarios, dir: string): NativeSession {
  servicesOf(scenarios);
  const { rig, relay, model } = scenarios;
  const host = scenarios.host(dir, true);
  host.pluginData = PLUGIN_DIR_DATA;
  reportsItsSessions(host, host.dir);
  let now = host;
  const requests = (words: string): number => model.requests.filter(({ input }) => JSON.stringify(input.messages).includes(words)).length;
  const of = (session: string): Host => (session === host.id ? host : now);
  const transcriptOf = (session: string): Promise<string> => (session === host.id ? host.stored("transcript") : of(session).stored("transcript").catch(() => ""));
  const prompt = async (words: string): Promise<void> => {
    const before = jsonl(await transcriptOf(now.id)).length;
    await host.prompt(words);
    await until(
      `the turn of ${words} to end`,
      async () => {
        const rows = jsonl(await transcriptOf(now.id)).slice(before);
        const from = rows.findIndex((row) => JSON.stringify(row).includes(words));
        return from >= 0 && rows.slice(from).some((row) => row.subtype === "turn_duration") ? true : undefined;
      },
      120_000
    );
  };
  const marks = [randomUUID(), randomUUID(), randomUUID()] as const;
  for (const mark of marks)
    host.files[`config/commands/hr-native-${mark}.md`] = `---\ndescription: A command of the origin proof.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`;
  return {
    rig,
    relay,
    dir: host.dir,
    id: () => now.id,
    begin: async () => {
      await host.start(false, undefined, false);
      await prompt("HOST-RECORDS-START-1");
    },
    resume: () => host.start(true, undefined, false),
    prompt,
    kill: () => host.kill(),
    stopInOrder: () => stopsInOrder(host, rig.claude),
    heldTurn: async () => {
      const busy = marker("holds-the-turn");
      model.hold(busy);
      const release = (): void => model.release(busy);
      try {
        await host.prompt(busy);
        await until("the agent to be in a turn", () => (requests(busy) > 0 ? true : undefined), 120_000);
      } catch (error) {
        release();
        throw error;
      }
      return release;
    },
    clear: async (goesOn) => {
      const clearedAt = Date.now();
      // The terminal takes the typed words in the running turn, and Claude Code runs them as the turn ends.
      await host.press("-l", "/clear");
      await Bun.sleep(1_000);
      await host.press("Enter");
      await Bun.sleep(TAKES_IT_MS);
      goesOn();
      const session = await sessionNamedAtTheClear(host.dir);
      const answeredAfterMs = Date.now() - clearedAt;
      const registeredAt = await registersForThePodOf(rig.realServices!, host, session);
      now = scenarios.host(join(host.dir, "after-clear"), true, session, undefined, host.root);
      now.pluginData = host.pluginData;
      return { session, clearedAt, registeredAt, answeredAfterMs };
    },
    rows: async (session) => {
      const raw = await transcriptOf(session);
      return [...matching(raw, session, "").map(rowText), ...heldNotes(raw)];
    },
    records: async (session) => hostRecords(await of(session).stored("records").catch(() => "")),
    requests,
    command: { marks, text: (mark) => `/hr-native-${mark}`, ran: (mark) => model.ran(mark) },
    log: () => "",
    capture: (label) => host.capture(label),
  };
}

export const claudeGapsOnNative = (scenarios: Scenarios, dir: string): Promise<void> => gapsOnNative(claudeNative(scenarios, dir), () => claudeNative(scenarios, join(dir, "another-new-session")));
export const claudeEndsWithUnreadMail = (scenarios: Scenarios, dir: string): Promise<void> => endsUnreadOnNative(claudeNative(scenarios, dir));
export const claudeOriginOnNative = (scenarios: Scenarios, dir: string): Promise<void> => originOnNative(claudeNative(scenarios, dir));
