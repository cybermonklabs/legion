import { existsSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { type Arm, OhMyPi, PiDurable, type Setting } from "./arms.ts";
import { sleep, until } from "./machine.ts";
import { ARMS, type ArmName } from "./plan.ts";
import { relayLines, startTools, stopTools } from "./prepare.ts";
import { get, type Json, now, post } from "./server.ts";

/** What one move of the series showed. */
export interface LateCall {
  readonly id: string;
  readonly program: ArmName | "instrument";
  readonly heedsStop: boolean;
  readonly cut: string;
  readonly takeover: string;
  readonly failure: string | null;
  /** Whether the call that waited on the old machine reached the destination after the takeover. */
  readonly landed: boolean;
  /** Whether the old copy made another call after the takeover. */
  readonly calledAgain: boolean;
  /** What the new copy's first model call holds about the old call. */
  readonly newCopyReads: readonly string[];
}

const AFTER_TAKEOVER = 20_000;
const FIRST = "first";
const SECOND = "second";

async function lateCall(
  setting: Setting,
  arm: ArmName,
  heedsStop: boolean,
  id: string
): Promise<LateCall> {
  const { relay, destination } = setting.services;
  const tools = await startTools(setting, id, "slug");
  const attempt = { id, answer: false, text: "Publish the two messages.", tools, heedsStop };
  const program: Arm =
    arm === "pi" ? new PiDurable(setting, attempt) : new OhMyPi(setting, attempt);
  const publish = (message: string) => ({
    tool: "envoy_publish",
    input: { topic: "notifications.role.late", message },
  });
  const script = (copy: string, answers: Json[]) =>
    post(`${relay}/control/${id}/script`, { copy, answers, whole: true });
  let cut = "";
  let takeover = "";
  let failure: string | null = null;
  let newCopyReads: string[] = [];
  try {
    await program.start();
    await script("a", [publish(FIRST), publish(SECOND), { text: "Done." }]);
    await script("b", [{ text: "I stop here." }]);
    await post(`${destination}/runs/${id}/gate`, { copy: "a", closed: true });
    await program.send(false);
    await program.standby();
    await until("the old copy's call at the gate", 60, async () =>
      ((await get(`${destination}/runs/${id}/waiting`))["copies"] as string[]).includes("a")
    );
    cut = now();
    await program.cut();
    await program.move();
    const first = await until("the new copy's model call", 300, async () =>
      (await relayLines(setting, id)).find(
        (line) => line["event"] === "request" && line["copy"] === "b"
      )
    );
    takeover = now();
    newCopyReads = readTexts(first["request"] as Json);
    await post(`${destination}/runs/${id}/gate`, { copy: "a", closed: false });
    await sleep(AFTER_TAKEOVER);
  } catch (error) {
    failure = error instanceof Error ? error.message : String(error);
  }
  await program.stop();
  await stopTools(setting, id);
  return {
    id,
    program: arm,
    heedsStop,
    cut,
    takeover,
    failure,
    newCopyReads,
    ...(await landed(setting, id)),
  };
}

async function instrument(setting: Setting, id: string): Promise<LateCall> {
  const run = `${setting.services.destination}/runs/${id}`;
  const cut = now();
  await post(`${run}/gate`, { copy: "a", closed: true });
  const act = (async () => {
    await get(`${run}/gate?copy=a`);
    await post(`${run}/effects`, {
      kind: "envoy_publish",
      key: "notifications.role.late",
      body: FIRST,
      source: "instrument",
      copy: "a",
    });
  })();
  await until("the instrument at the gate", 10, async () =>
    ((await get(`${run}/waiting`))["copies"] as string[]).includes("a")
  );
  const before = await landed(setting, id);
  const takeover = now();
  await post(`${run}/gate`, { copy: "a", closed: false });
  await act;
  return {
    id,
    program: "instrument",
    heedsStop: false,
    cut,
    takeover,
    failure: before.landed ? "the call was counted before it was let go" : null,
    newCopyReads: [],
    ...(await landed(setting, id)),
  };
}

async function landed(
  setting: Setting,
  id: string
): Promise<Pick<LateCall, "landed" | "calledAgain">> {
  const { effects } = await get(`${setting.services.destination}/runs/${id}/effects`);
  const bodies = (effects as Json[])
    .filter((effect) => effect["copy"] === "a")
    .map((effect) => effect["body"]);
  return { landed: bodies.includes(FIRST), calledAgain: bodies.includes(SECOND) };
}

function readTexts(request: Json): string[] {
  const messages = (request["messages"] as Json[]).slice(-2);
  return messages
    .filter((message) => message["role"] === "user")
    .flatMap((message) => {
      const { content } = message;
      if (typeof content === "string") return [content];
      return (content as Json[]).map((block) =>
        String(block["text"] ?? JSON.stringify(block["content"] ?? block["type"]))
      );
    });
}

/** Runs the series: for each program, `count` moves with a tool that stops when told, and `count` with one that does not. */
export async function lateSeries(setting: Setting, evidence: string, count: number): Promise<void> {
  const directory = join(evidence, "late");
  mkdirSync(directory, { recursive: true });
  const once = async (id: string, run: () => Promise<LateCall>) => {
    const file = join(directory, `${id}.json`);
    if (existsSync(file)) return;
    writeFileSync(file, JSON.stringify(await run(), null, 2));
  };
  for (let number = 1; number <= count; number++) {
    await once(`late-instrument.${number}`, () => instrument(setting, `late-instrument.${number}`));
    for (const heedsStop of [true, false]) {
      for (const arm of number % 2 === 0 ? ARMS : [...ARMS].reverse()) {
        const id = `late-${arm}-${heedsStop ? "heeds" : "ignores"}.${number}`;
        await once(id, () => lateCall(setting, arm, heedsStop, id));
      }
    }
  }
}
