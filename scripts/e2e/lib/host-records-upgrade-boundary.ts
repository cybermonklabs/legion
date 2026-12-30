import assert from "node:assert/strict";
import { type Dirent, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { interests } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import type { Host as Harness, Schedule, Selection } from "./host-records-options";
import { type Json, matching, present, Refusal } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const HALF = "HOST_RECORDS_UPGRADE_HALF";
const FILE = "first-half.json";
const SCHEDULES = ["legacy-takeover", "return-and-back", "cut-command", "pasted-card"];

type Selected = Pick<Schedule, "case" | "name"> & { readonly host: Harness };
export interface BaseMessage {
  readonly words: string;
  readonly delivery: Json;
}
interface BaseSession {
  readonly host: Host;
  readonly messages: readonly BaseMessage[];
}

export function endsAtTheUpgrade(): boolean {
  return process.env[HALF] === "first";
}

function hasBoundary(schedule: Selected): boolean {
  return (
    process.env.HOST_RECORDS_PLACEMENT !== "pod" &&
    schedule.host === "claude" &&
    schedule.case === "upgrade" &&
    SCHEDULES.includes(schedule.name)
  );
}

export function checkHalf(selection: Selection, selected: readonly Selected[]): void {
  const half = process.env[HALF];
  if (half === undefined) return;
  if (half !== "first") throw new Refusal(`${HALF} is "first" or not set, not "${half}"`);
  const other = selected.find((schedule) => !hasBoundary(schedule));
  if (other !== undefined)
    throw new Refusal(
      `${selection.placement} ${other.host} ${other.case}/${other.name} has no first half to end at`
    );
}

/** Fails a schedule that ended well without a complete record of its half on the base release. */
export function requireFirstHalf(schedule: Selected, dir: string): void {
  if (!hasBoundary(schedule)) return;
  assert(isComplete(dir), "The schedule ended without a complete record of its first half");
}

function isComplete(dir: string): boolean {
  const raw = present(join(dir, FILE));
  return raw !== "" && JSON.parse(raw).complete === true;
}

/** What a result says of the two halves: red with a complete first half is red after the upgrade. */
export function halves(schedule: Selected, dir: string): Json {
  if (!hasBoundary(schedule)) return {};
  return {
    firstHalf: isComplete(dir) ? "complete" : "not complete",
    ...(endsAtTheUpgrade() ? { secondHalf: "not run" } : {}),
  };
}

/** The host's record files below `dir`; a session that still runs can remove a directory while this reads. */
function recordFiles(dir: string): string[] {
  let entries: Dirent[];
  try {
    entries = readdirSync(dir, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return [];
    throw error;
  }
  return entries.flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.name.includes("envoy-host-records")) return [path];
    return entry.isDirectory() ? recordFiles(path) : [];
  });
}

/** The id of the message of a person that a frame carries, or `undefined` for a card. */
function personMessage(envelope: Json): string | undefined {
  if (envelope.source !== "dispatch" || typeof envelope.payload !== "string") return undefined;
  const { delivery, event } = JSON.parse(envelope.payload) as Json;
  return delivery === undefined ? undefined : event.payload.id;
}

async function observe(scenarios: Scenarios, { host, messages }: BaseSession): Promise<Json> {
  const config = join(host.root, "config");
  const data = join(config, host.pluginData);
  const name = `${encodeURIComponent(host.id)}.json`;
  const own = {
    replay: present(join(data, `replay-${name}`)),
    turns: present(join(data, "turns", name)),
  };
  const saved = join(host.dir, "base-files");
  mkdirSync(saved, { recursive: true, mode: 0o700 });
  for (const [kind, raw] of Object.entries(own))
    if (raw !== "") writeFileSync(join(saved, `${kind}.json`), raw, { mode: 0o600 });
  const ledger: Json[] = own.replay === "" ? [] : (JSON.parse(own.replay).ledger ?? []);
  const handled: string[] = own.turns === "" ? [] : (JSON.parse(own.turns).handled ?? []);
  const transcript = await host.stored("transcript");
  return {
    session: host.id,
    generation: host.generation,
    plugin: JSON.parse(readFileSync(join(config, "mcp.json"), "utf8")).mcpServers.legion.args[0],
    recordFiles: recordFiles(host.root).map((path) => relative(host.root, path)),
    ownFiles: { replay: own.replay !== "", turns: own.turns !== "" },
    follows: await interests(scenarios, host).catch((error: unknown) => `not read: ${error}`),
    messages: messages.map(({ words, delivery }) => {
      const envelope = JSON.parse(delivery.data) as Json;
      const person = personMessage(envelope);
      return {
        words,
        kind: person === undefined ? "card" : "person",
        rows: matching(transcript, host.id, words).length,
        answers: scenarios.relay.answers(delivery).map((answer) => answer.data),
        named:
          person === undefined
            ? ledger.some((entry) => entry.event_id === envelope.event_id)
            : handled.includes(`${person}#1`),
      };
    }),
  };
}

/**
 * Ends the half of an upgrade schedule that runs on the base release, before the head first starts.
 * Returns whether the schedule ends here.
 */
export async function firstHalf(
  scenarios: Scenarios,
  host: Host,
  messages: readonly BaseMessage[],
  others: readonly BaseSession[] = []
): Promise<boolean> {
  const { rig, selection } = scenarios;
  if (host.active) {
    await host.capture(`before-head-${host.generation}`);
    await host.kill();
  }
  const sessions: Json[] = [];
  for (const session of [{ host, messages }, ...others])
    sessions.push(await observe(scenarios, session));
  const save = (complete: boolean, setupComplete = false): void =>
    writeFileSync(
      join(host.dir, FILE),
      JSON.stringify(
        {
          complete,
          setupComplete,
          at: Date.now(),
          base: selection.base,
          basePlugin: rig.basePlugin,
          basePluginSHA256: present(join(rig.work, "base/plugin.sha256")).split(" ")[0],
          claude: rig.claudeVersion,
          endsHere: endsAtTheUpgrade(),
          sessions,
        },
        null,
        2
      ),
      { mode: 0o600 }
    );
  save(false);
  for (const { generation, plugin, messages: seen } of sessions) {
    assert.equal(generation, 1, "The session was started again before the upgrade");
    assert(
      rig.basePlugin !== undefined && plugin.startsWith(`${rig.basePlugin}/`),
      `The session before the upgrade ran ${plugin}, not the base release`
    );
    assert(seen.length > 0, "The first half handled no message");
    for (const { words, rows, answers } of seen) {
      assert.equal(rows, 1, `The base release showed ${words} ${rows} times`);
      assert(
        answers.includes("done") && !answers.includes("nak"),
        `The base release answered ${words} with ${answers.join(", ")}`
      );
    }
  }
  save(false, true);
  for (const each of sessions)
    assert.deepEqual(each.recordFiles, [], "The base release kept host records for Claude Code");
  for (const { messages: seen } of sessions)
    for (const { words, kind, named } of seen)
      assert(named, `The base release's own files do not name the ${kind} ${words}`);
  save(true, true);
  return endsAtTheUpgrade();
}
