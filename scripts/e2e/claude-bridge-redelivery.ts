import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import {
  appendFileSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { createConnection, type Socket } from "node:net";
import { dirname, join } from "node:path";
import { readLines, record } from "./claude-bridge-stop-probe";

// The driver of scripts/e2e/claude-bridge-redelivery.sh: it runs one `legion claude-bridge` and
// acts as the Legion inbox client and as Envoy around it (scripts/e2e/docs/claude-bridge-redelivery.md).
// Run as `fake-claude` it is the fake Claude Code of cases 1 and 2.

type Row = { ms: number; channel: string; line: string };
type Block = { type?: string; text?: string };
type Frame = {
  type?: string;
  subtype?: string;
  uuid?: string;
  isReplay?: boolean;
  isMeta?: boolean;
  request_id?: string;
  message?: { role?: string; content?: string | Block[] };
};
type Answer = { id?: string; ok?: boolean; error?: string; code?: string };
type Message = {
  name: string;
  // The Envoy event's id and the native UUID the plugin gives it (packages/claude-envoy's
  // createInboxNotifier): both the same on every redelivery.
  id: string;
  uuid: string;
  content: string;
  sends: number[];
  answers: { ms: number; ok: boolean; error?: string; code?: string }[];
};

// What the bridge says when a step ended without taking a delivery: errNotTaken, in
// packages/daemon/internal/claudebridge/bridge.go.
const notTaken = "Claude Code ended the step without taking the delivery";
// Every case watches each delivery this long from its first send: four of Envoy's redeliveries
// (five sends) of a frame the session goes on refusing. Their delays are 1, 2, 4 and 8 s
// (redeliveryDelayMs), so the sends come at about 0, 1, 3, 7 and 15 s; the next delay, 16 s, puts
// the send after them at about 31 s, past the window.
const windowMs = 30_000;
// The pinned Claude Code under bunx can take a while to start; the fake starts at once.
const startupMs = 120_000;

// Envoy's listener gives a frame the session refused back to the server with the delay
// relayNakDelayFor(relayNakDelay, delivered) asks for (packages/envoy/cmd/listener/session_relay.go):
// relayNakDelay, 1 s, after the frame's first delivery, doubled for each delivery since, up to
// relayNakDelayMax, 30 s. delivered is how many times the frame was delivered.
function redeliveryDelayMs(delivered: number): number {
  return Math.min(1_000 * 2 ** (delivered - 1), 30_000);
}

function textOf(message: Frame["message"]): string {
  const content = message?.content;
  if (typeof content === "string") return content;
  return (
    content
      ?.filter((block) => block.type === "text")
      .map((block) => block.text ?? "")
      .join("\n") ?? ""
  );
}

// One JSON object line of a stream the driver records, read as the shape that stream writes; a
// line that is no JSON object is none.
function parse<T extends object>(line: string): T | undefined {
  try {
    const value: unknown = JSON.parse(line);
    return value !== null && typeof value === "object" ? (value as T) : undefined;
  } catch (error) {
    if (!(error instanceof SyntaxError)) throw error;
  }
}

function rowsOf(path: string): Row[] {
  const raw = existsSync(path) ? readFileSync(path, "utf8") : "";
  const end = raw.lastIndexOf("\n");
  if (end < 0) return [];
  return raw
    .slice(0, end)
    .split("\n")
    .filter(Boolean)
    .map((line) => JSON.parse(line) as Row);
}

// The project directory Claude Code keeps a session's transcript in: its working directory with
// every character but a letter or a digit written as `-`.
function projectOf(cwd: string): string {
  return cwd.replace(/[^A-Za-z0-9]/g, "-");
}

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

// The fake Claude Code: stream-json on stdin and stdout. Each user message but the seed's
// `/rename` gets a transcript row of the message's own uuid (one of its own where the message
// names none), unless --no-transcript, before an init, an assistant line and a result. It writes
// no `isReplay` line, as Claude Code 2.1.310 writes none for a user message that holds
// `<local-command-stdout>` or `<bash-stdout>`.
function fakeClaude(trace: string, args: string[]) {
  const skip = args.includes("--no-transcript");
  const flag = args.findIndex((arg) => arg === "--session-id" || arg === "--resume");
  const session = flag >= 0 ? args[flag + 1] : undefined;
  const config = process.env.CLAUDE_CONFIG_DIR;
  if (!session || !config)
    throw new Error("the fake Claude Code needs a session and CLAUDE_CONFIG_DIR");
  const transcript = join(config, "projects", projectOf(process.cwd()), `${session}.jsonl`);
  mkdirSync(dirname(transcript), { recursive: true });
  record(
    trace,
    "tap",
    JSON.stringify({ inbox: process.env.LEGION_CLAUDE_INBOX, fake: true, skip })
  );
  const out = (frame: object) => {
    const line = JSON.stringify(frame);
    record(trace, "claude.out", line);
    process.stdout.write(`${line}\n`);
  };
  const answer = (text: string) => {
    out({
      type: "assistant",
      session_id: session,
      message: { role: "assistant", model: "fake-claude", content: [{ type: "text", text }] },
    });
    out({
      type: "result",
      subtype: "success",
      is_error: false,
      terminal_reason: "completed",
      session_id: session,
    });
  };
  readLines(process.stdin, (line) => {
    record(trace, "claude.in", line);
    const input = parse<Frame>(line);
    if (input?.type === "control_request") {
      out({
        type: "control_response",
        response: { subtype: "success", request_id: input.request_id, response: {} },
      });
      return;
    }
    if (input?.type !== "user") return;
    if (textOf(input.message).startsWith("/rename ")) {
      answer("Session renamed");
      return;
    }
    const uuid = input.uuid || randomUUID();
    if (!skip) {
      const row = {
        type: "user",
        uuid,
        sessionId: session,
        timestamp: new Date().toISOString(),
        message: input.message,
      };
      appendFileSync(transcript, `${JSON.stringify(row)}\n`);
    }
    out({ type: "system", subtype: "init", session_id: session, model: "fake-claude" });
    answer("OK");
  });
  process.stdin.on("end", () => process.exit(0));
}

// One `legion claude-bridge` and the Claude Code it runs, in a session of its own under dir.
class Launch {
  readonly dir: string;
  readonly trace: string;
  readonly cwd: string;
  readonly config: string;
  readonly session = randomUUID();
  readonly closed = Promise.withResolvers<void>();
  readonly proc;
  exited = false;

  constructor(
    work: string,
    legion: string,
    name: string,
    claude: (launch: Launch) => string[],
    env: Record<string, string | undefined>
  ) {
    this.dir = join(work, name);
    this.trace = join(this.dir, "trace.jsonl");
    this.cwd = join(this.dir, "cwd");
    this.config = join(this.dir, "config");
    const home = join(this.dir, "home");
    for (const path of [this.cwd, this.config, home]) mkdirSync(path, { recursive: true });
    writeFileSync(this.trace, "");
    this.proc = spawn(legion, ["claude-bridge", "--", ...claude(this)], {
      cwd: this.cwd,
      detached: true,
      stdio: ["pipe", "pipe", "pipe"],
      env: {
        PATH: process.env.PATH,
        HOME: home,
        TMPDIR: work,
        BUN_INSTALL_CACHE_DIR: process.env.BUN_INSTALL_CACHE_DIR,
        CLAUDE_CONFIG_DIR: this.config,
        CLAUDE_CODE_DISABLE_CRON: "1",
        LEGION_ROLE: "implementer",
        LEGION_ISSUE: "BRIDGE-REDELIVERY",
        ...env,
      },
    });
    readLines(this.proc.stdout, (line) => record(this.trace, "rpc.out", line));
    readLines(this.proc.stderr, (line) => record(this.trace, "stderr", line));
    this.proc.stdin.on("error", (error) => {
      // The bridge may exit before the driver closes its input.
      if (!("code" in error) || error.code !== "EPIPE") throw error;
    });
    this.proc.once("close", (code, signal) => {
      this.exited = true;
      record(this.trace, "bridge", JSON.stringify({ exit: code, signal }));
      this.closed.resolve();
    });
  }

  rows(): Row[] {
    return rowsOf(this.trace);
  }

  async inbox(): Promise<string> {
    const deadline = performance.now() + startupMs;
    while (performance.now() < deadline) {
      if (this.exited)
        throw new Error(`the bridge exited before Claude Code started; see ${this.trace}`);
      for (const row of this.rows()) {
        if (row.channel !== "tap") continue;
        const tap: unknown = JSON.parse(row.line);
        if (
          tap &&
          typeof tap === "object" &&
          "inbox" in tap &&
          typeof tap.inbox === "string" &&
          tap.inbox
        )
          return tap.inbox;
      }
      await Bun.sleep(50);
    }
    throw new Error(`Claude Code did not start within ${startupMs} ms; see ${this.trace}`);
  }

  transcripts(): string[] {
    const projects = join(this.config, "projects");
    if (!existsSync(projects)) return [];
    return readdirSync(projects)
      .map((project) => join(projects, project, `${this.session}.jsonl`))
      .filter((path) => existsSync(path));
  }

  async stop() {
    this.proc.stdin.end();
    const closed = await Promise.race([
      this.closed.promise.then(() => true),
      Bun.sleep(8_000).then(() => false),
    ]);
    try {
      if (this.proc.pid !== undefined) process.kill(-this.proc.pid, "SIGKILL");
    } catch (error) {
      if (!(error instanceof Error) || !("code" in error) || error.code !== "ESRCH") throw error;
    }
    if (!closed) await Promise.race([this.closed.promise, Bun.sleep(1_000)]);
    for (const [index, path] of this.transcripts().entries())
      copyFileSync(path, join(this.dir, `transcript-${index}.jsonl`));
  }
}

// Envoy and the Legion inbox client at once: one connection, as the plugin keeps one, each
// answer read in the order the lines went, and a delivery the bridge refused written again, the
// same line, after the delay Envoy waits before it delivers a refused frame again, for as long as
// that delivery's window lasts.
class Envoy {
  readonly socket: Socket;
  readonly waiting: Message[] = [];
  readonly connected = Promise.withResolvers<void>();
  closed = false;
  failure?: Error;

  constructor(
    readonly trace: string,
    path: string
  ) {
    this.socket = createConnection({ path });
    this.socket.once("connect", () => this.connected.resolve());
    this.socket.on("error", (error) => {
      this.failure ??= error;
      this.connected.reject(error);
    });
    readLines(this.socket, (line) => this.answered(line));
  }

  deliver(message: Message) {
    const line = JSON.stringify({ id: message.id, uuid: message.uuid, content: message.content });
    message.sends.push(Date.now());
    this.waiting.push(message);
    record(this.trace, "inbox.in", line);
    this.socket.write(`${line}\n`);
  }

  answered(line: string) {
    record(this.trace, "inbox.out", line);
    const message = this.waiting.shift();
    // The bridge's answer line (inbox.go's InboxAnswer); its id is checked against the delivery.
    const answer = parse<Answer>(line);
    if (!message || answer?.id !== message.id) {
      this.failure ??= new Error(
        `the inbox answered ${line}, which answers no delivery in its order`
      );
      return;
    }
    message.answers.push({
      ms: Date.now(),
      ok: answer.ok === true,
      error: answer.error,
      code: answer.code,
    });
    if (answer.ok === true || answer.code === "withdrawn") return;
    const delay = redeliveryDelayMs(message.sends.length);
    if (Date.now() + delay > message.sends[0] + windowMs) return;
    record(
      this.trace,
      "envoy",
      JSON.stringify({ redeliver: message.id, afterMs: delay, delivery: message.sends.length + 1 })
    );
    setTimeout(() => {
      if (!this.closed) this.deliver(message);
    }, delay);
  }

  close() {
    this.closed = true;
    this.socket.destroy();
  }
}

type Seen = {
  name: string;
  id: string;
  uuid: string;
  content: string;
  sends: number[];
  answers: Message["answers"];
  // Each user message the bridge wrote to Claude Code within the window, and the uuid it carried.
  writes: { ms: number; uuid: string | null }[];
  echoes: number;
  // The result line that ended the step the first write started, and the ms of the first answer.
  stepEndMs?: number;
  firstAnswerMs?: number;
  transcriptRows: { uuid?: string; type?: string; role?: string; isMeta: boolean | null }[];
  foundByReader: boolean;
};

function observe(launch: Launch, message: Message): Seen {
  const rows = launch
    .rows()
    .map((row, index) => ({ ...row, index, frame: parse<Frame>(row.line) }));
  const start = message.sends[0];
  const end = start + windowMs;
  const inputs = rows.filter(
    (row) =>
      row.channel === "claude.in" &&
      row.frame?.type === "user" &&
      textOf(row.frame.message) === message.content
  );
  const writes = inputs.filter((row) => row.ms >= start && row.ms <= end);
  const sent = new Set(
    inputs.map((row) => row.frame?.uuid).filter((uuid): uuid is string => !!uuid)
  );
  const first = writes[0];
  const stepEnd =
    first &&
    rows.find(
      (row) =>
        row.index > first.index && row.channel === "claude.out" && row.frame?.type === "result"
    );
  const transcriptRows = launch
    .transcripts()
    .flatMap((path) => readFileSync(path, "utf8").split("\n"))
    .map((line) => parse<Frame>(line))
    .filter(
      (frame): frame is Frame =>
        !!frame &&
        ((frame.uuid !== undefined && sent.has(frame.uuid)) ||
          (frame.type === "user" && textOf(frame.message) === message.content))
    )
    .map((frame) => ({
      uuid: frame.uuid,
      type: frame.type,
      role: frame.message?.role,
      isMeta: frame.isMeta ?? null,
    }));
  return {
    name: message.name,
    id: message.id,
    uuid: message.uuid,
    content: message.content,
    sends: message.sends,
    answers: message.answers,
    writes: writes.map((row) => ({ ms: row.ms, uuid: row.frame?.uuid ?? null })),
    echoes: rows.filter(
      (row) =>
        row.channel === "claude.out" &&
        row.frame?.type === "user" &&
        row.frame.isReplay === true &&
        (row.frame.uuid === message.uuid || textOf(row.frame.message) === message.content)
    ).length,
    stepEndMs: stepEnd?.ms,
    firstAnswerMs: message.answers[0]?.ms,
    transcriptRows,
    foundByReader: rows.some(
      (row) =>
        row.channel === "stderr" &&
        row.line.includes(`Envoy delivery ${message.id} is in the native transcript`)
    ),
  };
}

// Each read of the native transcript the bridge logged, with what it read and how long it took,
// or why it failed.
type Read = { ms: number; took: string; bytes?: number; error?: string };

function reads(launch: Launch): Read[] {
  return launch.rows().flatMap((row): Read[] => {
    if (row.channel !== "stderr") return [];
    const done = /read (\d+) bytes of the native transcript in (\S+)/.exec(row.line);
    if (done) return [{ ms: row.ms, bytes: Number(done[1]), took: done[2] }];
    const failed = /the read of the native transcript failed after (\S+): (.*)/.exec(row.line);
    return failed ? [{ ms: row.ms, took: failed[1], error: failed[2] }] : [];
  });
}

// Taken at its step's end, written to Claude Code once in its window, and never echoed.
function takenOnce(seen: Seen): string[] {
  const why: string[] = [];
  const answer = seen.answers[0];
  if (!answer?.ok)
    why.push(`${seen.name} was first answered ${JSON.stringify(answer ?? "nothing")}, not taken`);
  else if (seen.stepEndMs === undefined || (seen.firstAnswerMs ?? 0) < seen.stepEndMs)
    why.push(`${seen.name} was answered taken before its step's result`);
  if (seen.writes.length !== 1)
    why.push(
      `the bridge wrote ${seen.name} to Claude Code ${seen.writes.length} times within ${windowMs / 1000} s`
    );
  if (seen.echoes > 0) why.push(`Claude Code echoed ${seen.name} ${seen.echoes} times`);
  return why;
}

function message(name: string, content: string): Message {
  return {
    name,
    id: randomUUID().replaceAll("-", ""),
    uuid: randomUUID(),
    content,
    sends: [],
    answers: [],
  };
}

async function runCase(
  work: string,
  legion: string,
  name: string,
  messages: Message[],
  claude: (launch: Launch) => string[],
  env: Record<string, string | undefined> = {}
): Promise<Launch> {
  const launch = new Launch(work, legion, name, claude, env);
  try {
    const envoy = new Envoy(launch.trace, await launch.inbox());
    await envoy.connected.promise;
    for (const each of messages) envoy.deliver(each);
    await Bun.sleep(windowMs + 1_000);
    envoy.close();
    if (envoy.failure) throw envoy.failure;
  } finally {
    await launch.stop();
  }
  return launch;
}

async function main() {
  const [work, legion, label, casesArg, pin, bunx, keyFile] = process.argv.slice(2);
  const cases = new Set(casesArg.split(","));
  const tag = randomUUID().slice(0, 8);
  const pasted = () => [
    message(
      "local-command-stdout",
      `<local-command-stdout>REDELIVERY-LOCAL-${tag}: the person pasted this block. Reply OK only and call no tools.</local-command-stdout>`
    ),
    message(
      "bash-stdout",
      `<bash-stdout>REDELIVERY-BASH-${tag}: the person pasted this output. Reply OK only and call no tools.</bash-stdout>`
    ),
  ];
  const stream = [
    "-p",
    "--input-format",
    "stream-json",
    "--output-format",
    "stream-json",
    "--verbose",
    "--replay-user-messages",
  ];
  const fake = (skip: boolean) => (launch: Launch) => [
    process.execPath,
    import.meta.path,
    "fake-claude",
    launch.trace,
    ...(skip ? ["--no-transcript"] : []),
    ...stream,
    "--session-id",
    launch.session,
  ];
  const evidence: object[] = [];
  let failed = false;
  const report = (
    number: number,
    launch: Launch | undefined,
    seen: Seen[],
    why: string[],
    extra: object = {}
  ) => {
    failed ||= why.length > 0;
    const verdict = why.length > 0 ? "FAIL" : "PASS";
    evidence.push({
      case: number,
      label,
      verdict,
      why,
      dir: launch?.dir,
      reads: launch ? reads(launch) : [],
      deliveries: seen,
      ...extra,
    });
    const said = seen.map(
      (each) =>
        `${each.name} answered ${each.answers.map((a) => (a.ok ? "taken" : JSON.stringify(a.error))).join(", ")}, written ${each.writes.length} time(s) in ${windowMs / 1000} s`
    );
    console.log(`${verdict} case ${number} (${label}): ${[...why, ...said].join("; ")}`);
  };
  const attempt = async (number: number, run: () => Promise<void>) => {
    try {
      await run();
    } catch (error) {
      report(number, undefined, [], [error instanceof Error ? error.message : String(error)]);
    }
  };

  if (cases.has("1"))
    await attempt(1, async () => {
      const messages = pasted();
      const launch = await runCase(work, legion, "case-1", messages, fake(false));
      const seen = messages.map((each) => observe(launch, each));
      report(1, launch, seen, seen.flatMap(takenOnce));
    });

  if (cases.has("2"))
    await attempt(2, async () => {
      const dropped = message(
        "dropped",
        `REDELIVERY-DROPPED-${tag}: a message the fake Claude Code neither writes nor echoes.`
      );
      const launch = await runCase(work, legion, "case-2", [dropped], fake(true));
      const seen = observe(launch, dropped);
      const why: string[] = [];
      const answer = seen.answers[0];
      if (answer?.ok !== false || answer.error !== notTaken)
        why.push(
          `dropped was first answered ${JSON.stringify(answer ?? "nothing")}, not ${JSON.stringify(notTaken)}`
        );
      if (seen.writes.length < 2)
        why.push(
          `the bridge wrote dropped to Claude Code ${seen.writes.length} time(s) within ${windowMs / 1000} s, never again after the refusal`
        );
      report(2, launch, [seen], why);
    });

  if (cases.has("3"))
    await attempt(3, async () => {
      const model = process.env.CLAUDE_BRIDGE_REDELIVERY_MODEL || "claude-haiku-4-5";
      const messages = pasted();
      const launch = await runCase(
        work,
        legion,
        "case-3",
        messages,
        (launch) => {
          const cache = process.env.BUN_INSTALL_CACHE_DIR;
          if (!cache) throw new Error("claude-bridge-redelivery.sh sets BUN_INSTALL_CACHE_DIR");
          const mcp = join(launch.dir, "mcp.json");
          writeFileSync(mcp, JSON.stringify({ mcpServers: {} }));
          const prompt = join(launch.dir, "prompt.txt");
          writeFileSync(
            prompt,
            "This is a local proof. Follow the current user message literally. Use no tools.\n"
          );
          // The bridge reads the version of the Claude Code it runs as `<argv[0]> --version` with
          // only PATH and HOME (claudeVersionOf), so argv[0] is a script that runs the tap, whose
          // bunx answers for the pinned Claude Code, and not bun, which would answer its own
          // version. The script names bunx's cache itself, since that probe drops it.
          const claude = join(launch.dir, "claude");
          const tap = [
            process.execPath,
            join(import.meta.dir, "claude-bridge-stop-probe.ts"),
            "tap",
            launch.trace,
            keyFile,
            bunx,
            pin,
          ];
          writeFileSync(
            claude,
            `#!/bin/sh\nexport BUN_INSTALL_CACHE_DIR=${shellQuote(cache)}\nexec ${tap.map(shellQuote).join(" ")} "$@"\n`,
            { mode: 0o700 }
          );
          return [
            claude,
            ...stream,
            "--strict-mcp-config",
            "--mcp-config",
            mcp,
            "--model",
            model,
            "--session-id",
            launch.session,
            "--append-system-prompt-file",
            prompt,
          ];
        },
        { ANTHROPIC_BASE_URL: process.env.ANTHROPIC_BASE_URL }
      );
      const seen = messages.map((each) => observe(launch, each));
      const why = seen.flatMap((each) => {
        const own = takenOnce(each);
        if (!each.writes.some((write) => write.uuid === each.uuid))
          own.push(`the bridge sent ${each.name} without its uuid ${each.uuid}`);
        if (!each.transcriptRows.some((row) => row.uuid === each.uuid))
          own.push(`Claude Code's transcript holds no row of ${each.name}'s uuid`);
        if (!each.foundByReader)
          own.push(`the bridge's transcript reader did not find ${each.name}`);
        return own;
      });
      report(3, launch, seen, why, { claudeCode: pin, model });
    });

  const legionSha256 = new Bun.CryptoHasher("sha256").update(readFileSync(legion)).digest("hex");
  writeFileSync(
    join(work, "evidence.json"),
    `${JSON.stringify({ label, legion, legionSha256, windowMs, cases: evidence }, null, 2)}\n`
  );
  console.log(
    `claude-bridge-redelivery (${label}): ${failed ? "FAIL" : "PASS"}; evidence in ${join(work, "evidence.json")}`
  );
  process.exit(failed ? 1 : 0);
}

if (import.meta.main) {
  if (process.argv[2] === "fake-claude") fakeClaude(process.argv[3], process.argv.slice(4));
  else await main();
}
