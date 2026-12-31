import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { handled, tag } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { DeadlineError, type Json, jsonl, record, Refusal, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const COMES_MS = 120_000;
const QUIET_MS = 15_000;
const NOT_KNOWN = /\b(?:not known|unknown)\b/i;

async function orRefuse(what: string, read: () => boolean, ms = COMES_MS): Promise<void> {
  try {
    await until(what, () => (read() ? true : undefined), ms);
  } catch (error) {
    if (error instanceof DeadlineError) throw new Refusal(what);
    throw error;
  }
}

/**
 * A session is killed while a person's command waits for the end of a turn. Two terminals then resume the conversation at once,
 * and both come to start the command before either has. It runs once, and the person reads one result.
 * The builds hold each process just before it starts a command.
 */
export async function claudeTwoTerminals(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "Two bridges on one conversation are no case of this row");
  const { model, relay, rig } = scenarios;
  const mark = randomUUID();
  const name = `hr-both-${mark}`;
  const commandFile = {
    [`config/commands/${name}.md`]: `---\ndescription: Count a command of the two terminals.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`,
  };
  const host = scenarios.host(join(dir, "killed"), true);
  Object.assign(host.files, commandFile);
  await host.start();
  await handled(scenarios, host, "before-the-kill");
  const busy = tag("a-long-answer");
  model.hold(busy);
  await host.prompt(busy);
  await orRefuse("The first turn did not begin", () =>
    model.requests.some(({ input }) => JSON.stringify(input.messages).includes(busy))
  );
  const floor = relay.deliveries.length;
  const { id } = await relay.person(host.id, `/${name}`, "steer");
  const delivery = await relay.delivery(host.id, `/${name}`, floor);
  const eventId = JSON.parse(delivery.data).event_id;
  await Bun.sleep(5_000);
  await host.capture("before-the-kill");
  if (model.ran(mark) > 0) throw new Refusal("The command ran before the kill");
  await host.kill();
  model.release(busy);

  const proof = (file: string): string => join(host.root, "proof", file);
  writeFileSync(
    proof("control.json"),
    JSON.stringify({ operation: "command-start", action: "hold", eventId })
  );
  const beside: Host = scenarios.host(join(dir, "beside"), true, host.id, undefined, host.root);
  beside.isBeside = true;
  Object.assign(beside.files, commandFile);
  await Promise.all([host, beside].map((each) => each.start(true, rig.plugin, false)));
  const atItsStart = (): Set<number> =>
    new Set(
      (existsSync(proof("events.jsonl")) ? jsonl(readFileSync(proof("events.jsonl"), "utf8")) : [])
        .filter(
          (event) => event.operation === "command-start" && event.identity?.eventId === eventId
        )
        .map(({ pid }) => pid)
    );
  try {
    await orRefuse(
      "Not both terminals came to start the command",
      () => atItsStart().size === 2
    );
  } catch (error) {
    record(join(dir, "two-terminals.jsonl"), {
      at: Date.now(),
      pidsAtItsStart: [...atItsStart()],
      ran: model.ran(mark),
    });
    throw error;
  }
  if (model.ran(mark) > 0) throw new Refusal("The command ran before both terminals were held");
  rmSync(proof("control.json"), { force: true });
  await orRefuse("No terminal ran the command", () => model.ran(mark) > 0);
  await Bun.sleep(QUIET_MS);
  const [attempt] = await host.dispatchSql(
    `select row_to_json(t) from (select command_outcome from public.message_deliveries where message_id = '${id}' order by attempt desc limit 1) t`
  );
  const replies = await relay.repliesTo(id);
  const states = jsonl(readFileSync(host.recordsFile(), "utf8"))
    .filter(({ kind }) => kind === "command-state" || kind === "completion")
    .filter(({ payload }: Json) => payload.identity?.person?.id === id)
    .map(({ kind, payload }) => ({
      kind,
      state: payload.state,
      outcome: payload.outcome?.kind,
      answer: payload.outcome?.answer?.commandOutcome,
    }));
  const seen = {
    pidsAtItsStart: [...atItsStart()],
    ran: model.ran(mark),
    outcome: attempt?.command_outcome ?? null,
    replies,
    states,
  };
  record(join(dir, "two-terminals.jsonl"), { at: Date.now(), id, ...seen });
  await host.capture("both-went-on");
  assert.equal(seen.ran, 1, `The command ran more than once: ${JSON.stringify(seen)}`);
  assert(
    seen.outcome === "ran" && !replies.some((reply) => NOT_KNOWN.test(reply)),
    `The person did not read the one result of the command: ${JSON.stringify(seen)}`
  );
}
