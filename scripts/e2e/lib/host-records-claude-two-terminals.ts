import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { handled } from "./host-records-claude-handled";
import type { Host } from "./host-records-host";
import { DeadlineError, type Json, jsonl, record, Refusal, until } from "./host-records-runtime";
import type { Scenarios } from "./host-records-scenarios";

const COMES_MS = 120_000;
const QUIET_MS = 15_000;
const NOT_KNOWN = /\b(?:not known|unknown)\b/i;
/** What the person reads while the command waits. Its result comes after that. */
const STILL_RUNNING = / is still running: /;
/** A command that waited this long since it was taken does not start any more. */
const START_LIMIT_MS = 60_000;
/** The second terminal gets the message within a second of the first. */
const SECOND_COMES_MS = 15_000;

async function orRefuse(what: string, read: () => boolean, ms = COMES_MS): Promise<void> {
  try {
    await until(what, () => (read() ? true : undefined), ms);
  } catch (error) {
    if (error instanceof DeadlineError) throw new Refusal(what);
    throw error;
  }
}

/**
 * A session is killed just before it starts a person's command. Two terminals then resume the conversation at once, and both come
 * to start the command before either has. It runs once, and the person reads one result.
 * The builds hold each process just before it saves that it starts a command.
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
  const proof = (file: string): string => join(host.root, "proof", file);
  const atItsStart = (eventId: unknown): Set<number> =>
    new Set(
      (existsSync(proof("events.jsonl")) ? jsonl(readFileSync(proof("events.jsonl"), "utf8")) : [])
        .filter(
          (event) => event.operation === "command-start" && event.identity?.eventId === eventId
        )
        .map(({ pid }) => pid)
    );
  writeFileSync(
    proof("control.json"),
    JSON.stringify({ operation: "command-start", action: "hold" })
  );
  const floor = relay.deliveries.length;
  const sentAt = Date.now();
  const { id } = await relay.person(host.id, `/${name}`, "steer");
  const delivery = await relay.delivery(host.id, `/${name}`, floor);
  const eventId = JSON.parse(delivery.data).event_id;
  await orRefuse("The first program did not come to start the command", () =>
    atItsStart(eventId).size === 1
  );
  const [killed] = atItsStart(eventId);
  await host.capture("before-the-kill");
  if (model.ran(mark) > 0) throw new Refusal("The command ran before the kill");
  await host.kill();
  const terminals = (): number[] => [...atItsStart(eventId)].filter((pid) => pid !== killed);

  const beside: Host = scenarios.host(join(dir, "beside"), true, host.id, undefined, host.root);
  beside.isBeside = true;
  Object.assign(beside.files, commandFile);
  await Promise.all([host, beside].map((each) => each.start(true, rig.plugin, false)));
  await orRefuse("No terminal came to start the command", () => terminals().length > 0);
  for (const end = Date.now() + SECOND_COMES_MS; Date.now() < end; await Bun.sleep(100))
    if (terminals().length === 2) break;
  if (model.ran(mark) > 0) throw new Refusal("The command ran while the terminals were held");
  rmSync(proof("control.json"), { force: true });
  const letGoAt = Date.now();
  const letGoAfterMs = letGoAt - sentAt;
  const outcomeOf = async (): Promise<unknown> => {
    const [attempt] = await host.dispatchSql(
      `select row_to_json(t) from (select command_outcome from public.message_deliveries where message_id = '${id}' order by attempt desc limit 1) t`
    );
    return attempt?.command_outcome ?? null;
  };
  for (const end = Date.now() + COMES_MS; Date.now() < end; await Bun.sleep(500))
    if ((await outcomeOf()) !== null) break;
  await Bun.sleep(QUIET_MS);
  const outcome = await outcomeOf();
  const replies = (await relay.repliesTo(id)).filter((reply) => !STILL_RUNNING.test(reply));
  const states = jsonl(readFileSync(host.recordsFile(), "utf8"))
    .filter(({ kind }) => kind === "command-state" || kind === "completion")
    .filter(({ payload }: Json) => payload.identity?.person?.id === id)
    .map(({ kind, payload }) => ({
      kind,
      state: payload.state,
      outcome: payload.outcome?.kind,
      answer: payload.outcome?.answer?.commandOutcome,
    }));
  const copies = new Set(
    relay.deliveries.slice(floor).filter(({ data }) => data.includes(name)).map(({ reply }) => reply)
  );
  const givenBack = relay.replies.filter(
    ({ at, subject, data }) => at >= letGoAt && copies.has(subject) && /^refused:/.test(data)
  ).length;
  const failures = existsSync(proof("failed-takes.jsonl"))
    ? jsonl(readFileSync(proof("failed-takes.jsonl"), "utf8"))
    : [];
  const seen = {
    failures: [...new Set(failures.map(({ pid, causes }) => JSON.stringify({ pid, causes })))].slice(0, 6),
    pidsAtItsStart: terminals(),
    givenBack,
    ran: model.ran(mark),
    outcome,
    letGoAfterMs,
    replies,
    states,
  };
  record(join(dir, "two-terminals.jsonl"), { at: Date.now(), id, ...seen });
  await host.capture("both-went-on");
  if (seen.ran === 0 && letGoAfterMs >= START_LIMIT_MS)
    throw new Refusal(`The terminals were held for longer than a command may wait: ${JSON.stringify(seen)}`);
  assert.equal(seen.ran, 1, `The command did not run once: ${JSON.stringify(seen)}`);
  assert(
    outcome === "ran" && replies.length === 1 && !NOT_KNOWN.test(replies[0]!),
    `The person did not read the one result of the command: ${JSON.stringify(seen)}`
  );
  if (seen.pidsAtItsStart.length < 2 && givenBack === 0)
    throw new Refusal(
      `Only one terminal had to do with the command, which ran once and had one result: ${JSON.stringify(seen)}`
    );
}

/** How long each command of a person runs. */
const RUNS_FOR_MS = [0, 2_000, 10_000] as const;

/**
 * One conversation is open in two terminals, and nobody kills anything. A person sends a command, which runs for a while.
 * It runs once, and the person reads one result, which says what it printed. The second terminal registers no delivery modes,
 * so Dispatch refuses a message at some moments: the row sends it again and records that.
 */
export async function claudeTwoTerminalsOpen(
  scenarios: Scenarios,
  dir: string,
  isTerminal: boolean
): Promise<void> {
  assert(isTerminal, "Two bridges on one conversation are no case of this row");
  const { model, relay, rig } = scenarios;
  const commands = RUNS_FOR_MS.map((runsForMs) => ({ runsForMs, mark: randomUUID() }));
  const files = Object.fromEntries(
    commands.map(({ mark }) => [
      `config/commands/hr-open-${mark}.md`,
      `---\ndescription: Count a command of the two terminals.\nallowed-tools: Bash\n---\n!\`${model.command(mark)}\`\n`,
    ])
  );
  const host = scenarios.host(join(dir, "first"), true);
  Object.assign(host.files, files);
  await host.start();
  await handled(scenarios, host, "with-one-terminal");
  const listed: Json[] = [];
  let isSampling = true;
  const sampling = (async () => {
    const last = new Map<string, string>();
    for (const end = Date.now() + 10 * 60_000; isSampling && Date.now() < end; await Bun.sleep(100))
      for (const query of ["", "?include=unresponsive,stopped"]) {
        const at = Date.now();
        const answer = await fetch(`${rig.listener}/v1/registry/${host.id}${query}`, {
          signal: AbortSignal.timeout(10_000),
        })
          .then(async (response) => {
            const entry = response.ok ? ((await response.json()) as Json) : {};
            return {
              status: response.status,
              state: entry.state,
              capabilities: entry.capabilities,
            };
          })
          .catch((error: unknown) => ({ failed: String(error) }));
        const now = JSON.stringify(answer);
        if (last.get(query) === now) continue;
        last.set(query, now);
        listed.push({ at, query, ...answer });
      }
  })();
  host.requireProofHook();
  const proof = join(host.root, "proof", "events.jsonl");
  const pidsNow = (): number[] =>
    (existsSync(proof) ? jsonl(readFileSync(proof, "utf8")) : []).map(({ pid }): number => pid);
  const ofTheFirst = new Set(pidsNow());
  const besideAt = Date.now();
  const beside: Host = scenarios.host(join(dir, "beside"), true, host.id, undefined, host.root);
  beside.isBeside = true;
  Object.assign(beside.files, files);
  await beside.start(true, rig.plugin, false);
  await Bun.sleep(QUIET_MS);
  const pidsOf = (eventId: unknown): number[] => [
    ...new Set(
      (existsSync(proof) ? jsonl(readFileSync(proof, "utf8")) : [])
        .filter((event) => event.identity?.eventId === eventId)
        .map(({ pid }): number => pid)
    ),
  ];
  const all: Json[] = [];
  for (const { runsForMs, mark } of commands) {
    const name = `hr-open-${mark}`;
    if (runsForMs > 0) model.holdShell(mark);
    const floor = relay.deliveries.length;
    const refusals: Json[] = [];
    let sent: Json | undefined;
    for (const end = Date.now() + COMES_MS; sent === undefined && Date.now() < end; )
      sent = await relay.person(host.id, `/${name}`, "steer").catch(async (error: unknown) => {
        if (!String(error).includes("does not advertise")) throw error;
        refusals.push({ at: Date.now(), error: String(error).slice(0, 300) });
        await Bun.sleep(500);
        return undefined;
      });
    if (sent === undefined) {
      isSampling = false;
      await sampling;
      record(join(dir, "two-terminals-open.jsonl"), { at: Date.now(), besideAt, refusals, listed });
      assert.fail(`Dispatch refused each of ${refusals.length} sends of a command`);
    }
    const { id } = sent;
    const copies = (): number =>
      relay.deliveries.slice(floor).filter(({ data }) => data.includes(name)).length;
    for (const end = Date.now() + COMES_MS; Date.now() < end; await Bun.sleep(100))
      if (model.ran(mark) > 0) break;
    await Bun.sleep(runsForMs);
    model.release(mark);
    const outcomeOf = async (): Promise<unknown> => {
      const [attempt] = await host.dispatchSql(
        `select row_to_json(t) from (select command_outcome from public.message_deliveries where message_id = '${id}' order by attempt desc limit 1) t`
      );
      return attempt?.command_outcome ?? null;
    };
    for (const end = Date.now() + COMES_MS; Date.now() < end; await Bun.sleep(500))
      if ((await outcomeOf()) !== null) break;
    all.push({ runsForMs, id, mark, refusals, copies, outcomeOf });
  }
  await Bun.sleep(START_LIMIT_MS);
  for (const each of all) {
    const { message } = await relay.messageThread(each.id);
    const first = relay.deliveries.find(({ data }) => data.includes(`hr-open-${each.mark}`));
    Object.assign(each, {
      ran: model.ran(each.mark),
      copies: each.copies(),
      outcome: await each.outcomeOf(),
      replies: await relay.repliesTo(each.id),
      errors: (message.deliveries as Json[]).flatMap(({ error }) => error ?? []),
      pids: first === undefined ? [] : pidsOf(JSON.parse(first.data).event_id),
    });
  }
  isSampling = false;
  await sampling;
  record(join(dir, "two-terminals-open.jsonl"), { at: Date.now(), besideAt, all, listed });
  await host.capture("after-the-commands");
  for (const seen of all) {
    const told = [...(seen.replies as string[]), ...(seen.errors as string[])];
    assert(
      !told.some((each) => NOT_KNOWN.test(each)),
      `The person read that a result is not known: ${JSON.stringify(all)}`
    );
    const results = (seen.replies as string[]).filter((reply) => !STILL_RUNNING.test(reply));
    assert(
      seen.ran === 1 &&
        seen.outcome === "ran" &&
        results.length === 1 &&
        /ran in this session/.test(results[0]!) &&
        (seen.errors as string[]).length === 0,
      `The person did not read the one result of a command: ${JSON.stringify(all)}`
    );
  }
  const isOfBoth = ({ pids }: Json): boolean =>
    (pids as number[]).some((pid) => ofTheFirst.has(pid)) &&
    (pids as number[]).some((pid) => !ofTheFirst.has(pid));
  if (!all.every(isOfBoth))
    throw new Refusal(`Only one terminal ever saw a command: ${JSON.stringify(all)}`);
}
