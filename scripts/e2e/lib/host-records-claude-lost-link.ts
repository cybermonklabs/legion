import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { handled, tag } from "./host-records-claude-handled";
import { claudeProcess } from "./host-records-claude-stop";
import { freeze, inspect, signal } from "./host-records-codex-process";
import {
  endHost,
  type Json,
  jsonl,
  matching,
  present,
  record,
  Refusal,
  rowText,
  until,
} from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const MAY_BE_A_REPEAT =
  "This may be a repeat: the session ended before it could tell whether you had this message.";
/** The plugin gives Claude Code up 10 s to 25 s after its last question. A request that it never took ends after 30 s. */
const GIVEN_UP_BY_MS = 28_000;
const NEXT_HAND_OVER_MS = 45_000;
/** Claude Code keeps one question open at the plugin, for 5 s at most. */
const QUESTION_MS = 6_000;
/** A card that comes again has come by then, and a third copy would show. */
const QUIET_MS = 75_000;

type Cut = "taken" | "not-taken";

const holdsAt = (plugin: string, operation: string): boolean =>
  readdirSync(plugin, { recursive: true })
    .map(String)
    .filter((name) => /\.[cm]?js$/.test(name) && !name.includes("node_modules"))
    .some((name) => readFileSync(join(plugin, name), "utf8").includes(`"${operation}"`));

/** tmux sends a stopped program of its pane on at once, so it has to stand still first. */
function tmuxAbove(pid: number): number {
  for (let at = inspect(pid)?.parent ?? 0; at > 1; at = inspect(at)?.parent ?? 0)
    if (inspect(at)?.argv[0]?.split("/").at(-1)?.startsWith("tmux")) return at;
  throw new Refusal("Claude Code does not run under tmux");
}

/**
 * Claude Code stands still for longer than the plugin waits for it, while an agent's card is on its way.
 * `taken`: its open question at the plugin is answered with the card after it stood still, so it can write a card that the
 * plugin has given up. `not-taken`: it stood still for longer than a question stays open before the card came.
 */
async function cutAt(scenarios: Scenarios, dir: string, cut: Cut): Promise<string | undefined> {
  const { relay, rig } = scenarios;
  const host = scenarios.host(join(dir, cut), true);
  let failed = true;
  try {
    await host.start();
    host.requireProofHook();
    await handled(scenarios, host, `before-${cut}`);
    let claude: number;
    try {
      claude = claudeProcess(host.run, rig.claude);
    } catch (error) {
      throw new Refusal(`The row did not find Claude Code's own process: ${error}`);
    }
    const tmux = tmuxAbove(claude);
    const standsStill = async (): Promise<void> => {
      await freeze(tmux);
      await freeze(claude);
    };
    await Bun.sleep(3_000);
    const control = join(host.root, "proof", "control.json");
    const words = tag(cut);
    const from = jsonl(await host.file("events")).length;
    const events = async (operation: string): Promise<Json[]> =>
      jsonl(await host.file("events"))
        .slice(from)
        .filter((event) => event.operation === operation);
    const cards = async (): Promise<string[]> =>
      matching(await host.stored("transcript"), host.id, words).map(rowText);
    const stands = (): boolean => inspect(claude)?.state === "T";
    let delivery: Json;
    let stoppedAt = 0;
    let firstHandOverAfterMs: number | null = null;
    let nextHandOverAfterMs: number | null = null;
    try {
      if (cut === "not-taken") {
        await standsStill();
        stoppedAt = Date.now();
        await Bun.sleep(QUESTION_MS);
        delivery = await scenarios.send(host, words);
      } else {
        writeFileSync(control, JSON.stringify({ operation: "hand-over", action: "hold" }));
        delivery = await scenarios.send(host, words);
        await until(
          "the plugin to hand the card over",
          async () => ((await events("hand-over")).length > 0 ? true : undefined),
          60_000
        ).catch((error: unknown) => {
          throw new Refusal(`The plugin never came to hand the card over: ${error}`);
        });
        await standsStill();
        stoppedAt = Date.now();
        rmSync(control, { force: true });
      }
      await Bun.sleep(500);
      if (!stands()) throw new Refusal("Claude Code does not stand still");
      if (cut === "taken") {
        const next = await until(
          "the plugin to hand the card over again",
          async () => (await events("hand-over"))[1],
          NEXT_HAND_OVER_MS
        ).catch(() => undefined);
        nextHandOverAfterMs = next === undefined ? null : next.at - stoppedAt;
        await Bun.sleep(2_000);
      } else await Bun.sleep(Math.max(0, stoppedAt + GIVEN_UP_BY_MS - Date.now()));
      if (!stands()) throw new Refusal("Claude Code went on by itself");
      const handOvers = await events("hand-over");
      firstHandOverAfterMs = handOvers[0] === undefined ? null : handOvers[0].at - stoppedAt;
      if ((await cards()).length > 0) throw new Refusal("The card was written while Claude Code stood still");
    } finally {
      rmSync(control, { force: true });
      signal(claude, "SIGCONT");
      signal(tmux, "SIGCONT");
    }
    const wentOnAt = Date.now();
    let shown: string[] = [];
    await until(
      "the card in the conversation",
      async () => {
        shown = await cards();
        return shown.length > 0 ? true : undefined;
      },
      150_000
    ).catch(() => undefined);
    await Bun.sleep(QUIET_MS);
    shown = await cards();
    const copies = relay.deliveries.filter(({ data }) => String(data).includes(words));
    const seen = {
      cut,
      words,
      stoodStillForMs: wentOnAt - stoppedAt,
      firstHandOverAfterMs,
      nextHandOverAfterMs,
      handOversAtTheEndAfterMs: (await events("hand-over")).map(({ at }) => at - stoppedAt),
      rows: shown.map((text) => ({ saysRepeat: text.includes(MAY_BE_A_REPEAT) })),
      answers: copies.map((copy) => relay.answers(copy).map(({ data }) => data)),
      controlIsGone: !existsSync(control) && present(control) === "",
    };
    record(join(host.dir, "card-at-a-lost-link.jsonl"), { at: Date.now(), ...seen, texts: shown });
    await host.capture("after-the-quiet-time");
    assert(shown.length > 0, `LOST: the card never came into the conversation: ${JSON.stringify(seen)}`);
    await scenarios.committed(host, delivery);
    const plain = shown.filter((text) => !text.includes(MAY_BE_A_REPEAT));
    assert(plain.length <= 1, `DOUBLED: the card came again without the line that it may be a repeat: ${JSON.stringify(seen)}`);
    assert(shown.length <= 2, `The card came ${shown.length} times: ${JSON.stringify(seen)}`);
    if (cut === "not-taken") {
      assert.equal(shown.length, 1, `A card that Claude Code had not taken came twice: ${JSON.stringify(seen)}`);
      assert(!shown[0]!.includes(MAY_BE_A_REPEAT), `A card that nobody can have seen says that it may be a repeat: ${JSON.stringify(seen)}`);
      failed = false;
      return undefined;
    }
    failed = false;
    if (nextHandOverAfterMs === null || nextHandOverAfterMs >= 30_000)
      return `The plugin did not give up a card that Claude Code had taken, so this cut shows nothing: ${JSON.stringify(seen)}`;
    if (shown.length === plain.length)
      return `The card was given up and then shown once without the line. Its first copy can be the one that stands: ${JSON.stringify(seen)}`;
    return undefined;
  } finally {
    await endHost(host, failed);
  }
}

export async function claudeCardAtALostLink(scenarios: Scenarios, dir: string, isTerminal: boolean): Promise<void> {
  if (!isTerminal) throw new Refusal("This row runs in a terminal alone");
  if (!holdsAt(scenarios.rig.plugin, "hand-over")) throw new Refusal("This build has no hold at hand-over");
  const notDriven: string[] = [];
  for (const cut of ["taken", "not-taken"] as const) {
    const missed = await cutAt(scenarios, dir, cut);
    if (missed !== undefined) notDriven.push(missed);
  }
  if (notDriven.length > 0) throw new Refusal(notDriven.join("; "));
}
