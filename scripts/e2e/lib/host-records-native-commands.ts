import { strict as assert } from "node:assert";
import { randomUUID } from "node:crypto";
import { AFTER_A_KILL_MS, arrives, asks, inTheMailbox, judged, MAIL_MS, type NativeSession, storesOf } from "./host-records-native-checks";
import { attemptsOf, comesByTheRelay, isOnTheRelay } from "./host-records-native-moves";
import { LATE_COPY_MS, marker } from "./host-records-pi-real-native";
import { type Json, Refusal, until } from "./host-records-runtime";

interface Questions {
  /** How often the model was asked a person's side question. */
  readonly asked: (mark: string) => number;
  /** The last request that holds the words, as the program sent it. */
  readonly requestWith: (words: string) => Json | undefined;
}

interface Ran {
  readonly command: number;
  readonly question: number;
  readonly isAnswered: boolean;
  readonly answer: readonly string[];
}

/** A person's command from Dispatch runs, and a side question is asked and answered. */
async function bothRun(session: NativeSession, id: string, mark: string, model: Questions): Promise<Ran> {
  const { relay, command } = session;
  const side = randomUUID();
  await relay.person(id, command!.text(mark), "steer");
  await until("the person's command to run", () => (command!.ran(mark) > 0 ? true : undefined), MAIL_MS, session.log).catch(() => false);
  const question = await relay.person(id, `HOST-RECORDS-SIDE:${side}`, "btw");
  const answer = await until("the side question's answer at Dispatch", async () => {
    const replies = await relay.repliesTo(question.id);
    return replies.some((reply) => reply.includes(`HOST-RECORDS-SIDE-ANSWER-${side}`)) ? replies : undefined;
  }, MAIL_MS, session.log).catch(async () => relay.repliesTo(question.id));
  // A command that the program runs a second time does so later than its first answer.
  await Bun.sleep(LATE_COPY_MS);
  return { command: command!.ran(mark), question: model.asked(side), isAnswered: answer.some((reply) => reply.includes(`HOST-RECORDS-SIDE-ANSWER-${side}`)), answer };
}

/**
 * A person sends a command and a side question from Dispatch, and both run. Then the person sends a `/clear` and a second command right after it. The
 * plugin's server stands still until both are in the session's mailbox, so it takes the second while Claude Code opens the new conversation.
 * The second command does not run in the new conversation, and its person is told. A command that is sent to the new one runs there.
 */
export async function commandsAroundAClear(session: NativeSession, model: Questions): Promise<void> {
  const { relay, rig, command, terminal } = session;
  if (command === undefined || terminal === undefined) throw new Refusal("This host has no command or no terminal");
  await session.begin();
  const old = session.id();
  const stores = await storesOf(session);
  await arrives(session, marker("handled-first"));
  const [first, justAfter, inTheNewer] = command.marks;
  const before = await bothRun(session, old, first!, model);
  judged(session, "commands.jsonl", "native-commands-before-the-clear", { before });
  assert.deepEqual([before.command, before.question, before.isAnswered], [1, 1, true], "A command or a side question from Dispatch does not run once");
  await asks(session);

  let clearing = "";
  let following = "";
  let stoodStillMs = 0;
  const cleared = await terminal.goesBy("the /clear from Dispatch", async () => {
    const goesOn = terminal.silencesTheServer();
    const from = Date.now();
    try {
      clearing = String((await relay.person(old, "/clear", "steer")).id);
      await inTheMailbox(stores, "/clear");
      following = String((await relay.post(rig.dispatch, `/api/v1/agents/${old}/messages`, { body: command.text(justAfter!), delivery: "steer" }, true)).id);
      await inTheMailbox(stores, command.text(justAfter!));
    } finally {
      stoodStillMs = Date.now() - from;
      if (!goesOn()) throw new Refusal("Claude Code replaced the server that stood still");
    }
  });
  if (cleared.source !== "clear" || cleared.session === old) throw new Refusal(`The /clear opened no new conversation: ${JSON.stringify(cleared)}`);
  await terminal.registers(cleared.session);
  const own = marker("for-the-newer-one");
  await arrives(session, own, AFTER_A_KILL_MS);
  await Bun.sleep(LATE_COPY_MS);
  const rowsWithIt = async (id: string): Promise<readonly string[]> => [...(await session.rows(id)), ...((await session.heldLines?.(id)) ?? [])].filter((row) => row.includes(justAfter!)).map((row) => row.slice(0, 700));
  const shown = { inTheOlder: await rowsWithIt(old), inTheNewer: await rowsWithIt(cleared.session) };
  const told = {
    clearing: await attemptsOf(session, clearing),
    following: await attemptsOf(session, following),
    outcome: (await relay.commandOutcome(old, following).catch((error: unknown) => `unread: ${String(error).slice(0, 200)}`)) ?? null,
  };
  const after = await bothRun(session, cleared.session, inTheNewer!, model);
  const ranJustAfter = command.ran(justAfter!);
  judged(session, "commands.jsonl", "native-commands-around-a-clear", { old, cleared, stoodStillMs, before, ranJustAfter, shown, told, after });
  await session.capture("final-native");
  if (ranJustAfter > 0 && shown.inTheNewer.length === 0) throw new Refusal(`The command ran in the older conversation, before the /clear took effect: ${JSON.stringify(shown).slice(0, 900)}`);
  assert.equal(ranJustAfter, 0, "A command that was sent to the older conversation runs in the newer one");
  assert.deepEqual([after.command, after.question, after.isAnswered], [1, 1, true], "A command or a side question from Dispatch does not run once in the new conversation");
  const words = JSON.stringify([told.following.attempts.map(({ error }) => error ?? null), told.following.replies]);
  assert(/before it ran|did not run|not run/i.test(words), `The person is not told that the command did not run: ${words}`);
}

/** Under `ENVOY_SESSION_ID` the session's id at Envoy is not Claude Code's own. A command and a side question from Dispatch run there too. */
export async function commandsUnderAnotherId(session: NativeSession, id: string, model: Questions): Promise<void> {
  const { rig, command, terminal } = session;
  if (command === undefined || terminal === undefined) throw new Refusal("This host has no command or no terminal");
  session.onRelay(true);
  await session.begin();
  // The pod may use a name only once its deployment has registered that name for it.
  await terminal.registers(id);
  await until("the relay to know the session under its other id", async () => ((await fetch(`${rig.listener}/v1/registry/${id}`, { signal: AbortSignal.timeout(10_000) })).status === 200 ? true : undefined), 180_000, session.log).catch((error: unknown) => {
    throw new Refusal(`The session does not run under the id of ENVOY_SESSION_ID: ${String(error).slice(0, 900)}`);
  });
  const ran = await bothRun(session, id, command.marks[0]!, model);
  judged(session, "commands.jsonl", "native-commands-under-another-id", { own: session.id(), id, ran });
  await session.capture("final-native");
  assert.deepEqual([ran.command, ran.question, ran.isAnswered], [1, 1, true], "Under ENVOY_SESSION_ID a command or a side question from Dispatch does not run once");
}

/** Claude Code takes the short names of its own list, and asks for the model that the name stands for. */
const MODEL = "opus";
const EFFORT = "low";

/**
 * On the relay, a command and a side question of a person run, and so do a new model and a new effort: the next request of the agent has both. Then the
 * person sends a `/clear` and a second command right after it, while the plugin's server stands still. The second command does not run in the new
 * conversation, and its person is told. What is sent to the new one runs there.
 */
export async function commandsOnTheRelay(session: NativeSession, model: Questions): Promise<void> {
  const { relay, rig, command, terminal } = session;
  if (command === undefined || terminal === undefined) throw new Refusal("This host has no command or no terminal");
  session.onRelay(true);
  await session.begin();
  await isOnTheRelay(session);
  const old = session.id();
  const comes = async (name: string): Promise<void> => {
    const words = marker(name);
    await relay.agent(session.id(), words);
    await comesByTheRelay(session, words);
  };
  await comes("handled-first");
  const [first, justAfter, inTheNewer] = command.marks;
  const before = await bothRun(session, old, first!, model);
  judged(session, "commands.jsonl", "commands-on-the-relay-before-the-clear", { before });

  const asked = async (name: string): Promise<Json> => {
    const words = marker(name);
    await session.prompt(words);
    const request = model.requestWith(words);
    return { model: request?.model ?? null, effort: (request?.output_config as Json | undefined)?.effort ?? null };
  };
  const tells = async (body: string): Promise<Json> => {
    const { id } = await relay.person(old, body, "steer");
    // A slow command gets a first answer that it still runs, so only the outcome ends the wait.
    let last: unknown = null;
    const outcome = await until(`the outcome of ${body}`, async () => {
      last = (await relay.commandOutcome(old, String(id))) ?? null;
      return typeof last === "string" && /^(?:ran|refused|not_sent)$/.test(last) ? last : undefined;
    }, MAIL_MS, session.log).catch(() => last);
    return { outcome, replies: await relay.repliesTo(String(id)) };
  };
  const settings = { before: await asked("before-the-new-model"), model: await tells(`/model ${MODEL}`), effort: await tells(`/effort ${EFFORT}`), after: await asked("after-the-new-model") };
  judged(session, "commands.jsonl", "commands-on-the-relay-settings", { settings });

  let clearing = "";
  let following = "";
  let followingFrame: Json | undefined;
  const cleared = await terminal.goesBy("the /clear from Dispatch", async () => {
    const goesOn = terminal.silencesTheServer();
    try {
      const floor = relay.deliveries.length;
      clearing = String((await relay.person(old, "/clear", "steer")).id);
      await relay.delivery(old, "/clear", floor);
      following = String((await relay.post(rig.dispatch, `/api/v1/agents/${old}/messages`, { body: command.text(justAfter!), delivery: "steer" }, true)).id);
      // The server takes the plugin's part in Claude Code for gone after ten seconds without a word of it, so it stands still for less.
      followingFrame = await relay.delivery(old, command.text(justAfter!), floor, 4_000).catch(() => undefined);
    } finally {
      if (!goesOn()) throw new Refusal("Claude Code replaced the server that stood still");
    }
  });
  if (cleared.source !== "clear" || cleared.session === old) throw new Refusal(`The /clear opened no new conversation: ${JSON.stringify(cleared)}`);
  await terminal.registers(cleared.session);
  await isOnTheRelay(session);
  await comes("for-the-newer-one");
  await Bun.sleep(LATE_COPY_MS);
  const rowsWithIt = async (id: string): Promise<readonly string[]> => [...(await session.rows(id)), ...((await session.heldLines?.(id)) ?? [])].filter((row) => row.includes(justAfter!)).map((row) => row.slice(0, 700));
  const shown = { inTheOlder: await rowsWithIt(old), inTheNewer: await rowsWithIt(cleared.session) };
  const told = {
    clearing: await attemptsOf(session, clearing),
    following: await attemptsOf(session, following),
    outcome: (await relay.commandOutcome(old, following).catch((error: unknown) => `unread: ${String(error).slice(0, 200)}`)) ?? null,
  };
  const after = await bothRun(session, cleared.session, inTheNewer!, model);
  const ranJustAfter = command.ran(justAfter!);
  followingFrame ??= relay.deliveries.find((row) => row.session === old && String(row.data).includes(justAfter!));
  const answersToIt = followingFrame === undefined ? [] : relay.answers(followingFrame).map(({ at, data }) => ({ at, data }));
  judged(session, "commands.jsonl", "commands-on-the-relay", { old, cleared, followingFrameAt: followingFrame?.at ?? null, answersToIt, before, settings, ranJustAfter, shown, told, after });
  await session.capture("final-native");
  assert.deepEqual([before.command, before.question, before.isAnswered], [1, 1, true], "A command or a side question from Dispatch does not run once");
  assert.deepEqual([settings.model.outcome, settings.effort.outcome], ["ran", "ran"], `Dispatch does not hear that a new model and a new effort were set: ${JSON.stringify(settings)}`);
  assert(!String(settings.before.model).includes(MODEL) && String(settings.after.model).includes(MODEL), `The agent's next request does not have the new model: ${JSON.stringify(settings)}`);
  if (ranJustAfter > 0 && shown.inTheOlder.length > 0 && shown.inTheNewer.length === 0) throw new Refusal(`The command ran in the older conversation, before the /clear took effect: ${JSON.stringify(shown).slice(0, 900)}`);
  assert.equal(ranJustAfter, 0, "A command that was sent to the older conversation runs in the newer one");
  assert.deepEqual([after.command, after.question, after.isAnswered], [1, 1, true], "A command or a side question from Dispatch does not run once in the new conversation");
  if (answersToIt.length === 0) throw new Refusal("The plugin never answered for the second command, so it did not reach the plugin of the older conversation");
  const words = JSON.stringify([told.following.attempts.map(({ error }) => error ?? null), told.following.replies, told.outcome]);
  assert(/before it ran|did not run|not run/i.test(words), `The person is not told that the command did not run: ${words}`);
  if (settings.before.effort === null && settings.after.effort === null) throw new Refusal("Claude Code names no effort to the stand-in model, so nothing shows the new one");
  assert.deepEqual([settings.before.effort === EFFORT, settings.after.effort], [false, EFFORT], `The agent's next request does not have the new effort: ${JSON.stringify(settings)}`);
}
