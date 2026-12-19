import { appendFile, readdir } from "node:fs/promises";
import { join } from "node:path";
import type { ConversationPage, StoredSend } from "./live-conversation-browser";
import { userMessageOf } from "./live-conversation-codex";
import {
  type Fields,
  fields,
  Journal,
  readObject,
  type TranscriptRow,
  text,
  waitFor,
} from "./live-conversation-runtime";

/**
 * The served `envoy-session-delivery.sh --serve --real-sessions --codex-plugins-from <first parent
 * of #6995's merge>,<#6995's merge>` stack that c-sender-origin step 6 drives, as its banner names
 * it: its evidence directory (`work`), where `codex-next` and `codex-resume` go, Dispatch's
 * address and the person the browser signs in as, the Codex thread, the shared listener's address,
 * the banner's tmux command (its binary and `-S <socket>`) and the Codex executable.
 */
export type ServedCodexStack = {
  work: string;
  dispatch: string;
  person: string;
  thread: string;
  listener: string;
  tmux: string[];
  codex: string;
};

/** Step 6's phase, as its reports name it. */
export const stepSix = "c-sender-origin step 6";

/** The session every card of the step comes from, which the card's row names as its sender. */
export const tester = "live-delivery-tester";

/** A rollout row and the byte its line starts at, which the step's reading names. */
export type RolloutLine = { offset: number; row: TranscriptRow };

/** Each complete line of the rollout `journal` reads, with the byte it starts at. */
export async function rolloutLines(journal: Journal): Promise<RolloutLine[]> {
  return (await journal.read()).map((row) => ({ offset: journal.startOf(row.line), row }));
}

/** The type of a rollout line's payload, such as a turn event's or a call's. */
export function payloadType({ row }: RolloutLine): string {
  return text(fields(row.payload).type);
}

/** Codex's terminal in the stack's tmux, as a person meets it: `send-keys` of `keys` to it, and
 *  what its screen shows. */
export type CodexPane = { keys(...keys: string[]): Promise<unknown>; capture(): Promise<string> };

/**
 * A person's prompt typed at Codex's terminal `pane`: its words, then Return once the screen shows
 * them, since a terminal can take a Return that comes with the words into its composer as one more
 * line of them. The screen is read by its letters and digits alone, as the composer wraps the
 * prompt and draws marks of its own around it.
 */
export async function typePrompt(
  pane: CodexPane,
  words: string,
  signal: AbortSignal
): Promise<void> {
  const letters = (value: string) => value.replaceAll(/[^\p{L}\p{N}]/gu, "");
  await pane.keys("-l", words);
  await waitFor(
    "Codex's terminal to show the typed prompt",
    async () => (letters(await pane.capture()).includes(letters(words)) ? true : undefined),
    35_000,
    signal
  );
  await pane.keys("Enter");
}

/**
 * The served stack's Codex thread as step 6 works it (`codexThread`), one thread with one state
 * directory on each plugin the stack installs: its one rollout (`journal`, at `rollout`), read a
 * line at a time with the byte each starts at (`lines`), and the byte its last line starts at
 * (`end`); the plugin's state directory and its inbox for the thread; Codex's terminal; the step's
 * log; waits on the rollout's turns; and the ways the step puts a line in: a hand-run `codex
 * queue`, an agent's card through the listener, answering its listener event id, a prompt typed at
 * Codex's terminal, and a person's Dispatch message.
 */
export type CodexThread = {
  signal: AbortSignal;
  stack: ServedCodexStack;
  journal: Journal;
  rollout: string;
  stateDir: string;
  inbox: string;
  pane: CodexPane;
  log(what: string, data?: Fields): Promise<void>;
  lines(): Promise<RolloutLine[]>;
  end(): Promise<number>;
  /** The first user message past byte `floor`, once a turn after it ended and none runs. */
  idleAfter(what: string, floor: number, ms?: number): Promise<RolloutLine>;
  /** What `make` answers, and the byte of the line it put in while no turn ran, once that line's
   *  turn ended: the first user message past the rollout's end before it. */
  putIn<T>(what: string, make: () => Promise<T>): Promise<[T, number]>;
  whenIdle(): Promise<unknown>;
  queue(words: string): Promise<void>;
  card(words: string): Promise<string>;
  type(words: string): Promise<void>;
  send(words: string): Promise<StoredSend>;
};

/**
 * The served `stack`'s Codex thread as step 6 works it, with `view` the person's page, which sends
 * the person's messages, and the step's log `step6.jsonl` under `evidence`.
 */
export async function codexThread(
  stack: ServedCodexStack,
  view: ConversationPage,
  evidence: string
): Promise<CodexThread> {
  const { signal } = view;
  const codexBase = join(stack.work, "sessions/codex");
  const codexHome = join(codexBase, "codex-home");
  const log = async (what: string, data: Fields = {}) => {
    await appendFile(
      join(evidence, "step6.jsonl"),
      `${JSON.stringify({ at: new Date().toISOString(), what, ...data })}\n`
    );
  };
  const rollouts = await Array.fromAsync(
    new Bun.Glob(`**/*${stack.thread}.jsonl`).scan({ cwd: join(codexHome, "sessions") })
  );
  const [found] = rollouts;
  if (found === undefined || rollouts.length !== 1) {
    throw new Error(`${codexHome} holds ${rollouts.length} rollouts of thread ${stack.thread}`);
  }
  const rollout = join(codexHome, "sessions", found);
  const journal = new Journal(rollout);
  const [state] = (await readdir(join(codexHome, "plugins/data"))).filter((name) =>
    name.startsWith("codex-envoy-")
  );
  if (state === undefined) throw new Error(`${codexHome} holds no codex-envoy state directory`);
  const stateDir = join(codexHome, "plugins/data", state);
  const inbox = join(stateDir, "codex-inbox", encodeURIComponent(stack.thread));
  const lines = () => rolloutLines(journal);
  const end = async () => (await lines()).at(-1)?.offset ?? -1;
  const turnEvents = ["task_started", "task_complete", "turn_aborted"];
  // No turn runs: the rollout's last turn event is no start.
  const idle = async () => {
    const last = (await lines()).filter((line) => turnEvents.includes(payloadType(line))).at(-1);
    return last === undefined || payloadType(last) !== "task_started";
  };
  const idleAfter = (what: string, floor: number, ms = 240_000) =>
    waitFor(
      `the turn of ${what} to end`,
      async () => {
        const all = await lines();
        const line = all.find(
          (other) => other.offset > floor && userMessageOf(other.row) !== undefined
        );
        if (line === undefined) return undefined;
        const ended = all.some(
          (other) =>
            other.offset > line.offset &&
            turnEvents.includes(payloadType(other)) &&
            payloadType(other) !== "task_started"
        );
        return ended && (await idle()) ? line : undefined;
      },
      ms,
      signal
    );
  const putIn = async <T>(what: string, make: () => Promise<T>): Promise<[T, number]> => {
    const floor = await end();
    const made = await make();
    return [made, (await idleAfter(what, floor)).offset];
  };
  const whenIdle = () =>
    waitFor("no turn running", async () => ((await idle()) ? true : undefined), 300_000, signal);
  const run = async (command: string[], env: Record<string, string> = {}) => {
    const child = Bun.spawn(command, {
      env: { ...process.env, ...env },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    const [status, out, err] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (status !== 0) throw new Error(`${command[0]} exited ${status}: ${err.trim()}`);
    return out.trim();
  };
  const pane: CodexPane = {
    keys: (...keys) => run([...stack.tmux, "send-keys", "-t", "codex", ...keys]),
    capture: () => run([...stack.tmux, "capture-pane", "-p", "-t", "codex"]),
  };
  const queue = async (words: string) => {
    const answer = await run(
      [stack.codex, "queue", "--thread", stack.thread, `--message=${words}`],
      {
        HOME: join(codexBase, "home"),
        CODEX_HOME: codexHome,
        TMPDIR: join(codexBase, "tmp"),
      }
    );
    await log("queue", { words, answer });
  };
  const card = async (words: string) => {
    const response = await fetch(`${stack.listener}/v1/messages/send`, {
      body: JSON.stringify({
        message: words,
        source: "agent",
        source_session: tester,
        target_session: stack.thread,
      }),
      headers: { "Content-Type": "application/json" },
      method: "POST",
      signal,
    });
    const id = text(readObject(await response.text()).event_id);
    await log("card", { words, status: response.status, eventId: id });
    if (!response.ok || id === "") throw new Error(`The listener answered ${response.status}`);
    return id;
  };
  const type = async (words: string) => {
    await typePrompt(pane, words, signal);
    await log("typed", { words });
  };
  const send = async (words: string): Promise<StoredSend> => {
    const stored = await view.send(words, "history", { mode: "steer" });
    await view.endSendWatch();
    await log("send", { words, id: stored.id });
    return { id: stored.id, body: stored.body };
  };
  return {
    signal,
    stack,
    journal,
    rollout,
    stateDir,
    inbox,
    pane,
    log,
    lines,
    end,
    idleAfter,
    putIn,
    whenIdle,
    queue,
    card,
    type,
    send,
  };
}
