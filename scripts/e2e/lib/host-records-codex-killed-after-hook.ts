import assert from "node:assert/strict";
import { mkdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { asSetup, premise } from "./host-records-codex-code-mode";
import { inboxFiles } from "./host-records-codex-dropped-hook";
import { type CodexHost, marker } from "./host-records-codex-host";
import { freezeAtTheHook } from "./host-records-codex-later-copies";
import type { CodexScenarios } from "./host-records-codex-scenarios";
import { record, until } from "./host-records-runtime";

const MAY_BE_A_REPEAT =
  "This may be a repeat: the session ended before it could tell whether you had this message.";
const QUIET_MS = 15_000;

/** Whether the plugin's hook took the message and noted that it had written its whole output. */
function isHandedOver(host: CodexHost, words: string): boolean {
  const inbox = inboxFiles(host);
  const taken = inbox.find(({ path, raw }) => path.includes("/taken/") && raw.includes(words));
  if (taken === undefined) return false;
  const entry = taken.path.slice(taken.path.lastIndexOf("/") + 1);
  const takes = inbox.filter(({ path }) => path.includes(`/takes/${entry}/`) && path.endsWith(".json"));
  return takes.length === 1 && takes.every(({ path }) =>
    inbox.some((file) => file.path.endsWith(`/finished/${path.slice(path.lastIndexOf("/") + 1)}`)));
}

/** Codex is killed after the plugin's hook has written a person's message and a card, and before Codex saves a line of them. */
export async function codexKilledOnceTheHookHandedOver(
  scenarios: CodexScenarios,
  dir: string
): Promise<void> {
  mkdirSync(dir, { recursive: true });
  const log = join(dir, "killed-after-the-hook.jsonl");
  const host = await asSetup(scenarios.started(dir));
  await asSetup(scenarios.busyWithTool(host, 8));
  const sent = [
    await asSetup(scenarios.send(host, marker("cut-person"), "person")),
    await asSetup(scenarios.send(host, marker("cut-card"))),
  ];
  const look = () => sent.map(({ words, delivery }) => ({
    words,
    isInAFile: host.rollouts().some(({ path }) => readFileSync(path, "utf8").includes(words)),
    rows: host.shown(words).map(({ route, text }) => ({ route, text })),
    completions: scenarios.completions(host, delivery).length,
    isHandedOver: isHandedOver(host, words),
  }));
  await asSetup(until("both messages in the waiting inbox", () =>
    sent.every(({ words }) =>
      inboxFiles(host).some(({ path, raw }) => path.includes("/waiting/") && raw.includes(words)))
      ? true
      : undefined, 6_000));
  await asSetup(freezeAtTheHook(host));
  await asSetup(until("the hook to note that it wrote both messages", () =>
    look().every((message) => message.isHandedOver) ? true : undefined, 30_000));
  const atTheKill = look();
  record(log, { at: Date.now(), phase: "handed over, Codex stands still", messages: atTheKill });
  premise(atTheKill.every(({ rows, isInAFile }) => rows.length === 0 && !isInAFile), "Codex saved a line before the kill");
  assert(atTheKill.every(({ completions }) => completions === 0),
    "The plugin called a message handled that only its hook had written");
  await host.kill();
  const killed = look();
  record(log, { at: Date.now(), phase: "killed", messages: killed });
  premise(killed.every(({ rows, isInAFile }) => rows.length === 0 && !isInAFile),
    "Codex saved a line of a message before the kill");
  assert(killed.every((message) => message.isHandedOver),
    "The plugin moved a message that its hook had written while Codex stood still");
  assert(killed.every(({ completions }) => completions === 0),
    "The plugin called a message handled at the kill, and no line of it is saved");
  await host.resume();
  for (const { words, delivery } of sent) {
    await scenarios.shown(host, words);
    const completion = await scenarios.committed(host, delivery);
    scenarios.relay.assertRecordedFirst(await scenarios.relay.settled(host.id, words), completion.id);
  }
  await host.idle();
  await Bun.sleep(QUIET_MS);
  await scenarios.busyWithTool(host, 1);
  await host.idle();
  const after = look();
  record(log, { at: Date.now(), phase: "started again", messages: after });
  await host.capture("started-again");
  for (const { rows, completions } of after) {
    assert.equal(rows.length, 1, "A message that the kill cut off does not show exactly once");
    const { text } = rows[0]!;
    assert.equal(text.split(MAY_BE_A_REPEAT).length - 1, sent.filter(({ words }) => text.includes(words)).length,
      "A row does not hold one line that it may be a repeat for each message in it");
    assert.equal(completions, 1, "A message has not exactly one completion record");
  }
  await host.kill();
  await host.resume();
  await host.idle();
  await Bun.sleep(QUIET_MS);
  const last = look();
  record(log, { at: Date.now(), phase: "started once more", messages: last });
  await host.capture("started-once-more");
  assert(last.every(({ rows, completions }) => rows.length === 1 && completions === 1),
    "One more start changed the rows of a message that was handled");
}
