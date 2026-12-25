import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import {
  appendFileSync,
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createConnection, type Socket } from "node:net";
import { dirname, join } from "node:path";
import { readLines, record } from "./claude-bridge-stop-probe";

type Row = { ms: number; channel: string; line: string };
type Block = { type?: string; text?: string };
type Frame = {
  type?: string;
  subtype?: string;
  uuid?: string;
  isReplay?: boolean;
  isMeta?: boolean;
  request_id?: string;
  timestamp?: string;
  user_message_uuids?: string[];
  message?: { role?: string; content?: string | Block[] };
};
type Answer = {
  id?: string;
  ok?: boolean;
  error?: string;
  code?: string;
  drop?: string;
  row_uuid?: string;
};
type Receipt = {
  kind?: string;
  id?: string;
  uuid?: string;
  row_uuid?: string;
  drop?: string;
  count?: number;
};
type Message = {
  name: string;
  id: string;
  uuid: string;
  content: string;
  marked: boolean;
  held: boolean;
  sends: number[];
  answers: {
    ms: number;
    ok: boolean;
    error?: string;
    code?: string;
    drop?: string;
    row?: string;
  }[];
  receipts: { ms: number; kind: string; row?: string; drop?: string; count?: number }[];
};

function firstSend(message: Message): number {
  const [sent] = message.sends;
  if (sent === undefined) throw new Error(`${message.name} was never sent`);
  return sent;
}

const notTaken = "Claude Code ended the step without taking the delivery";
const ownEvidence = ["row", "result"];
const takenLine = /Envoy delivery (\S+) is taken: its (\S+)$/;

type JournalRecord = {
  seq?: number;
  kind?: string;
  id?: string;
  uuid?: string;
  evidence?: string;
  row?: string;
};

const windowMs = 30_000;
const startupMs = 120_000;
const dropMark = "REDELIVERY-DROPPED-";
const holdCodes = ["undecided", "take_unrecorded", "frame_unrecorded"];
const answerWaitMs = 5_000;
const holdMs = 5_000;
const passEarlyMs = 29_000;
const passLateMs = 40_000;
const passWatchMs = 50_000;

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

function projectOf(cwd: string): string {
  return cwd.replace(/[^A-Za-z0-9]/g, "-");
}

function shellQuote(value: string): string {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

function fakeClaude(trace: string, args: string[]) {
  const flag = args.findIndex((arg) => arg === "--session-id" || arg === "--resume");
  const session = flag >= 0 ? args[flag + 1] : undefined;
  const config = process.env.CLAUDE_CONFIG_DIR;
  if (!session || !config)
    throw new Error("the fake Claude Code needs a session and CLAUDE_CONFIG_DIR");
  const transcript = join(config, "projects", projectOf(process.cwd()), `${session}.jsonl`);
  mkdirSync(dirname(transcript), { recursive: true });
  record(trace, "tap", JSON.stringify({ inbox: process.env.LEGION_CLAUDE_INBOX, fake: true }));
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
  const dropped = new Set<string>();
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
    const text = textOf(input.message);
    if (text.startsWith("/rename ")) {
      answer("Session renamed");
      return;
    }
    const uuid = input.uuid || randomUUID();
    if (text.includes(dropMark) && !dropped.has(text)) {
      dropped.add(text);
      record(trace, "fake", JSON.stringify({ dropped: uuid }));
    } else {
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
  const triggers = dirname(trace);
  setInterval(() => {
    for (const name of readdirSync(triggers)) {
      if (!name.startsWith("prompt-check-")) continue;
      rmSync(join(triggers, name));
      out({
        type: "result",
        subtype: "error_during_execution",
        is_error: true,
        num_turns: 0,
        session_id: session,
        user_message_uuids: [name.slice("prompt-check-".length)],
        errors: ["prompt_check: the turn was stopped before its prompt was checked"],
      });
    }
  }, 50);
  process.stdin.on("end", () => process.exit(0));
}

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

  journal(): JournalRecord[] {
    const path = join(this.config, "legion-bridge", `${this.session}.jsonl`);
    if (!existsSync(path)) return [];
    return readFileSync(path, "utf8")
      .split("\n")
      .flatMap((line) => parse<JournalRecord>(line) ?? []);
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

class Envoy {
  readonly socket: Socket;
  receipts?: Socket;
  readonly waiting: Message[] = [];
  readonly delivered = new Map<string, Message>();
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
    const marks = message.marked
      ? { message: `dispatch-${message.id}`, take_receipts: true, rehand_uuid: true }
      : {};
    const line = JSON.stringify({
      id: message.id,
      uuid: message.uuid,
      content: message.content,
      ...marks,
    });
    message.sends.push(Date.now());
    this.waiting.push(message);
    this.delivered.set(message.id, message);
    record(this.trace, "inbox.in", line);
    this.socket.write(`${line}\n`);
  }

  answered(line: string) {
    record(this.trace, "inbox.out", line);
    const message = this.waiting.shift();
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
      ...(answer.error === undefined ? {} : { error: answer.error }),
      ...(answer.code === undefined ? {} : { code: answer.code }),
      ...(answer.drop === undefined ? {} : { drop: answer.drop }),
      ...(answer.row_uuid === undefined ? {} : { row: answer.row_uuid }),
    });
    if (answer.ok === true || answer.code === "withdrawn") return;
    if (message.marked && answer.code !== undefined && holdCodes.includes(answer.code)) {
      message.held = true;
      return;
    }
    this.redeliver(message);
  }

  redeliver(message: Message) {
    const delay = redeliveryDelayMs(message.sends.length);
    if (Date.now() + delay > firstSend(message) + windowMs) return;
    record(
      this.trace,
      "envoy",
      JSON.stringify({ redeliver: message.id, afterMs: delay, delivery: message.sends.length + 1 })
    );
    setTimeout(() => {
      if (!this.closed) this.deliver(message);
    }, delay);
  }

  async openReceipts(path: string) {
    const socket = createConnection({ path });
    this.receipts = socket;
    const connected = Promise.withResolvers<void>();
    socket.once("connect", () => connected.resolve());
    socket.once("error", connected.reject);
    await connected.promise;
    socket.on("error", (error) => {
      this.failure ??= error;
    });
    readLines(socket, (line) => this.receipt(line));
    const opening = JSON.stringify({
      kind: "receipts",
      id: "claude-bridge-redelivery",
      reads: ["transcript_unread", "rehand"],
    });
    record(this.trace, "receipts.in", opening);
    socket.write(`${opening}\n`);
  }

  receipt(line: string) {
    record(this.trace, "receipts.out", line);
    const receipt = parse<Receipt>(line);
    const message = receipt?.id === undefined ? undefined : this.delivered.get(receipt.id);
    if (!receipt?.kind || !message || receipt.uuid !== message.uuid) {
      this.failure ??= new Error(`the receipts connection wrote ${line}, which names no delivery`);
      return;
    }
    message.receipts.push({
      ms: Date.now(),
      kind: receipt.kind,
      ...(receipt.row_uuid === undefined ? {} : { row: receipt.row_uuid }),
      ...(receipt.drop === undefined ? {} : { drop: receipt.drop }),
      ...(receipt.count === undefined ? {} : { count: receipt.count }),
    });
    const ack = JSON.stringify({
      kind: "ack",
      id: message.id,
      uuid: message.uuid,
      of: receipt.kind,
      ...(receipt.kind === "refused" ? { count: receipt.count } : {}),
    });
    record(this.trace, "receipts.in", ack);
    this.receipts?.write(`${ack}\n`);
    const ends =
      receipt.kind === "refused" ||
      receipt.kind === "settled" ||
      receipt.kind === "transcript_unread";
    if (!message.held || !ends) return;
    message.held = false;
    if (receipt.kind === "refused") this.redeliver(message);
  }

  close() {
    this.closed = true;
    this.socket.destroy();
    this.receipts?.destroy();
  }
}

type Seen = {
  name: string;
  id: string;
  uuid: string;
  content: string;
  marked: boolean;
  sends: number[];
  answers: Message["answers"];
  receipts: Message["receipts"];
  writes: { ms: number; uuid: string | null }[];
  echoes: number;
  stepEndMs?: number;
  firstAnswerMs?: number;
  firstAnswerLine?: number;
  result?: { ms: number; line: number };
  takes: { evidence: string; row?: string }[];
  takesFrom: "journal" | "log";
  transcriptRows: {
    uuid?: string;
    type?: string;
    role?: string;
    isMeta: boolean | null;
    timestamp?: string;
  }[];
};

function observe(launch: Launch, message: Message, window = windowMs): Seen {
  const rows = launch
    .rows()
    .map((row, index) => ({ ...row, index, frame: parse<Frame>(row.line) }));
  const start = firstSend(message);
  const end = start + window;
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
  const answered = rows.find(
    (row) => row.channel === "inbox.out" && parse<Answer>(row.line)?.id === message.id
  );
  const result = rows.find(
    (row) =>
      row.channel === "claude.out" &&
      row.frame?.type === "result" &&
      row.frame.user_message_uuids?.length === 1 &&
      row.frame.user_message_uuids[0] === message.uuid
  );
  const journal = launch.journal();
  const own = journal.filter((entry) => entry.id === message.id && entry.uuid === message.uuid);
  const rewritten = journal.length < Math.max(0, ...journal.map((entry) => entry.seq ?? 0));
  const takesFrom = own.length === 0 && rewritten ? "log" : "journal";
  const takes =
    takesFrom === "log"
      ? rows.flatMap((row) => {
          const taken = row.channel === "stderr" ? takenLine.exec(row.line) : null;
          return taken?.[1] === message.id && taken[2] !== undefined
            ? [{ evidence: taken[2] }]
            : [];
        })
      : own
          .filter((entry) => entry.kind === "take")
          .map((entry) => ({
            evidence: entry.evidence ?? "",
            ...(entry.row === undefined ? {} : { row: entry.row }),
          }));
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
      ...(frame.uuid === undefined ? {} : { uuid: frame.uuid }),
      ...(frame.type === undefined ? {} : { type: frame.type }),
      ...(frame.message?.role === undefined ? {} : { role: frame.message.role }),
      isMeta: frame.isMeta ?? null,
      ...(frame.timestamp === undefined ? {} : { timestamp: frame.timestamp }),
    }));
  return {
    name: message.name,
    id: message.id,
    uuid: message.uuid,
    content: message.content,
    marked: message.marked,
    sends: message.sends,
    answers: message.answers,
    receipts: message.receipts,
    writes: writes.map((row) => ({ ms: row.ms, uuid: row.frame?.uuid ?? null })),
    echoes: rows.filter(
      (row) =>
        row.channel === "claude.out" &&
        row.frame?.type === "user" &&
        row.frame.isReplay === true &&
        (row.frame.uuid === message.uuid || textOf(row.frame.message) === message.content)
    ).length,
    ...(stepEnd === undefined ? {} : { stepEndMs: stepEnd.ms }),
    ...(message.answers[0] === undefined ? {} : { firstAnswerMs: message.answers[0].ms }),
    ...(answered === undefined ? {} : { firstAnswerLine: answered.index + 1 }),
    ...(result === undefined ? {} : { result: { ms: result.ms, line: result.index + 1 } }),
    takes,
    takesFrom,
    transcriptRows,
  };
}

type Read = { ms: number; took: string; bytes?: number; error?: string };

function reads(launch: Launch): Read[] {
  return launch.rows().flatMap((row): Read[] => {
    if (row.channel !== "stderr") return [];
    const done = /read (\d+) bytes of the native transcript in (\S+)/.exec(row.line);
    const took = done?.[2];
    if (done && took !== undefined) return [{ ms: row.ms, bytes: Number(done[1]), took }];
    const failed = /the read of the native transcript failed after (\S+): (.*)/.exec(row.line);
    const after = failed?.[1];
    const error = failed?.[2];
    return after !== undefined && error !== undefined ? [{ ms: row.ms, took: after, error }] : [];
  });
}

function takenOnce(seen: Seen, clause: (seen: Seen) => string[]): string[] {
  const answer = seen.answers[0];
  const why = answer?.ok
    ? clause(seen)
    : [`${seen.name} was first answered ${JSON.stringify(answer ?? "nothing")}, not taken`];
  if (seen.writes.length !== 1)
    why.push(
      `the bridge wrote ${seen.name} to Claude Code ${seen.writes.length} times within ${windowMs / 1000} s`
    );
  if (seen.echoes > 0) why.push(`Claude Code echoed ${seen.name} ${seen.echoes} times`);
  return why;
}

function atStepEnd(seen: Seen): string[] {
  if (seen.stepEndMs === undefined || (seen.firstAnswerMs ?? 0) < seen.stepEndMs)
    return [`${seen.name} was answered taken before its step's result`];
  return [];
}

function onOwnEvidence(seen: Seen): string[] {
  const [take, ...more] = seen.takes;
  if (take === undefined || more.length > 0 || !ownEvidence.includes(take.evidence)) {
    const holder =
      seen.takesFrom === "log"
        ? "the bridge's log, its journal rewritten, names"
        : "the bridge's journal holds";
    return [
      `${holder} the takes ${JSON.stringify(seen.takes)} of ${seen.name}, not one on its own row or a result that names it alone`,
    ];
  }
  if (take.row !== undefined && take.row !== seen.uuid)
    return [`the bridge's journal takes ${seen.name} on row ${take.row}, not on its own`];
  if (take.evidence === "result") {
    const line = seen.firstAnswerLine ?? 0;
    if (seen.result === undefined || seen.result.line > line)
      return [
        `${seen.name} was answered taken on a result before Claude Code wrote a result that names it alone`,
      ];
    return [];
  }
  const why: string[] = [];
  const answered = seen.firstAnswerMs ?? 0;
  const written = seen.writes[0]?.ms;
  if (written === undefined || answered <= written)
    why.push(
      `${seen.name} was answered taken on its row at ${answered} ms, not after the bridge wrote it to Claude Code at ${written} ms`
    );
  const stamp = seen.transcriptRows.find((row) => row.uuid === seen.uuid)?.timestamp;
  const rowMs = stamp === undefined ? Number.NaN : Date.parse(stamp);
  if (Number.isNaN(rowMs) || answered < rowMs)
    why.push(
      `${seen.name} was answered taken on its row at ${new Date(answered).toISOString()}, before its transcript row's timestamp ${stamp ?? "(none)"}`
    );
  return why;
}

function heldUndecided(seen: Seen, promptCheckMs: number): string[] {
  const why: string[] = [];
  const before = seen.writes.filter((write) => write.ms < promptCheckMs);
  if (before.length !== 1 || before[0]?.uuid !== seen.uuid)
    why.push(
      `before the prompt_check result the bridge wrote ${seen.name} under ${JSON.stringify(before.map((write) => write.uuid))}, not once under its uuid`
    );
  const answers = seen.answers.filter((answer) => answer.ms < promptCheckMs);
  if (seen.marked && (answers.length !== 1 || answers[0]?.code !== "undecided"))
    why.push(
      `before the prompt_check result ${seen.name} was answered ${JSON.stringify(answers)}, not undecided once`
    );
  if (!seen.marked && answers.length > 0)
    why.push(
      `before the prompt_check result ${seen.name} was answered ${JSON.stringify(answers)}, not left pending`
    );
  if (seen.echoes > 0) why.push(`Claude Code echoed ${seen.name} ${seen.echoes} times`);
  if (seen.transcriptRows.some((row) => row.uuid === seen.uuid))
    why.push(`the transcript holds a row of ${seen.name}'s own uuid`);
  return why;
}

function notTakenThenOnceUnderARow(seen: Seen, promptCheckMs: number): string[] {
  const why: string[] = [];
  if (seen.marked) {
    const refused = seen.receipts.filter((receipt) => receipt.kind === "refused");
    const refusal = refused.length === 1 ? refused[0] : undefined;
    if (refusal === undefined || refusal.ms < promptCheckMs || refusal.drop !== "prompt_check")
      why.push(
        `${seen.name}'s refused lines are ${JSON.stringify(refused)}, not one after the prompt_check result naming the prompt_check drop`
      );
  } else {
    const answer = seen.answers[0];
    if (
      !answer ||
      answer.ms < promptCheckMs ||
      answer.ok ||
      answer.error !== notTaken ||
      answer.drop !== "prompt_check"
    )
      why.push(
        `${seen.name} was first answered ${JSON.stringify(answer ?? "nothing")}, not ${JSON.stringify(notTaken)} naming the prompt_check drop after the prompt_check result`
      );
  }
  if (seen.sends.length < 2) why.push(`Envoy did not deliver ${seen.name} again`);
  const row = seen.writes[1]?.uuid ?? undefined;
  if (seen.writes.length !== 2 || row === undefined || row === seen.uuid)
    why.push(
      `the bridge wrote ${seen.name} under ${JSON.stringify(seen.writes.map((write) => write.uuid))}, not under its uuid and then once under a row id of its own`
    );
  const rehands = seen.receipts.filter((receipt) => receipt.kind === "rehand");
  const rehand = rehands.length === 1 ? rehands[0] : undefined;
  if (
    seen.marked &&
    (rehand === undefined || rehand.row !== row || rehand.ms > (seen.writes[1]?.ms ?? 0))
  )
    why.push(
      `${seen.name}'s rehand lines are ${JSON.stringify(rehands)}, not one naming its row before the bridge wrote it under that row`
    );
  if (!seen.marked && rehands.length > 0)
    why.push(`the bridge announced a row of ${seen.name}, a line with no rehand_uuid mark`);
  const taken =
    seen.answers.some((answer) => answer.ok && answer.row === (seen.marked ? row : undefined)) ||
    (seen.marked &&
      seen.receipts.some((receipt) => receipt.kind === "settled" && receipt.row === row));
  if (!taken)
    why.push(
      `${seen.name}'s redelivery was not answered taken under ${row}: answers ${JSON.stringify(seen.answers)}, receipts ${JSON.stringify(seen.receipts)}`
    );
  const rows = seen.transcriptRows.filter((each) => each.uuid === row).length;
  if (rows !== 1)
    why.push(`the transcript holds ${rows} rows of ${seen.name}'s row ${row}, not one`);
  return why;
}

function waitedBehind(seen: Seen, promptCheckMs: number): string[] {
  const why: string[] = [];
  const answer = seen.answers[0];
  if (!answer || answer.ms >= promptCheckMs || answer.code !== "undecided")
    why.push(
      `${seen.name} was first answered ${JSON.stringify(answer ?? "nothing")}, not undecided while it waited`
    );
  if (seen.writes.some((write) => write.ms < promptCheckMs))
    why.push(`the bridge wrote ${seen.name} to Claude Code while the line before it was undecided`);
  if (seen.writes.length !== 1)
    why.push(`the bridge wrote ${seen.name} to Claude Code ${seen.writes.length} times, not once`);
  if (
    !seen.answers.some((each) => each.ok) &&
    !seen.receipts.some((receipt) => receipt.kind === "settled")
  )
    why.push(`${seen.name} was never taken`);
  return why;
}

function wentPast(first: Seen, second: Seen): string[] {
  const why: string[] = [];
  const undecided = first.answers[0];
  if (undecided?.code !== "undecided")
    why.push(
      `${first.name} was first answered ${JSON.stringify(undecided ?? "nothing")}, not undecided`
    );
  if (first.writes.length !== 1 || first.writes[0]?.uuid !== first.uuid)
    why.push(
      `the bridge wrote ${first.name} under ${JSON.stringify(first.writes.map((write) => write.uuid))}, not once under its uuid`
    );
  if (first.transcriptRows.some((row) => row.uuid === first.uuid))
    why.push(`the transcript holds a row of ${first.name}'s own uuid`);
  const kinds = first.receipts.map((receipt) => receipt.kind);
  if (
    kinds.filter((kind) => kind === "transcript_unread").length !== 1 ||
    kinds.some((kind) => kind === "settled" || kind === "refused")
  )
    why.push(
      `${first.name}'s receipts lines are ${JSON.stringify(kinds)}, not one transcript_unread line and no settled or refused line`
    );
  if (first.sends.length !== 2)
    why.push(
      `the driver delivered ${first.name} ${first.sends.length} times, not once more after its transcript_unread line`
    );
  else if (first.answers[1]?.code !== "undecided")
    why.push(
      `${first.name} offered again was answered ${JSON.stringify(first.answers[1] ?? "nothing")}, not undecided`
    );
  if (second.answers[0]?.code !== "undecided")
    why.push(
      `${second.name} was first answered ${JSON.stringify(second.answers[0] ?? "nothing")}, not undecided while it waited`
    );
  if (second.writes.length !== 1)
    why.push(
      `the bridge wrote ${second.name} to Claude Code ${second.writes.length} times, not once`
    );
  else if (undecided && second.writes[0] !== undefined) {
    const after = second.writes[0].ms - undecided.ms;
    if (after < passEarlyMs || after > passLateMs)
      why.push(
        `the bridge wrote ${second.name} ${after} ms after ${first.name}'s undecided answer, not at its 30 s bound`
      );
  }
  if (
    !second.answers.some((each) => each.ok) &&
    !second.receipts.some((receipt) => receipt.kind === "settled")
  )
    why.push(`${second.name} was never taken`);
  return why;
}

function message(name: string, content: string, marked = false): Message {
  return {
    name,
    id: randomUUID().replaceAll("-", ""),
    uuid: randomUUID(),
    content,
    marked,
    held: false,
    sends: [],
    answers: [],
    receipts: [],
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

async function runDropped(
  work: string,
  legion: string,
  name: string,
  messages: Message[],
  claude: (launch: Launch) => string[]
): Promise<{ launch: Launch; promptCheckMs: number }> {
  const launch = new Launch(work, legion, name, claude, {});
  let promptCheckMs = 0;
  try {
    const path = await launch.inbox();
    const envoy = new Envoy(launch.trace, path);
    await envoy.connected.promise;
    await envoy.openReceipts(path);
    for (const each of messages) {
      envoy.deliver(each);
      const deadline = performance.now() + answerWaitMs;
      while (each.answers.length === 0 && performance.now() < deadline) await Bun.sleep(50);
    }
    await Bun.sleep(holdMs);
    promptCheckMs = Date.now();
    const [first] = messages;
    if (first === undefined) throw new Error(`${name} was given no message to drop`);
    record(launch.trace, "driver", JSON.stringify({ promptCheck: first.uuid }));
    writeFileSync(join(launch.dir, `prompt-check-${first.uuid}`), "");
    await Bun.sleep(Math.max(firstSend(first) + windowMs + 1_000 - Date.now(), 0));
    envoy.close();
    if (envoy.failure) throw envoy.failure;
  } finally {
    await launch.stop();
  }
  return { launch, promptCheckMs };
}

async function runPassed(
  work: string,
  legion: string,
  name: string,
  messages: Message[],
  claude: (launch: Launch) => string[]
): Promise<Launch> {
  const launch = new Launch(work, legion, name, claude, {});
  try {
    const path = await launch.inbox();
    const envoy = new Envoy(launch.trace, path);
    await envoy.connected.promise;
    await envoy.openReceipts(path);
    for (const each of messages) {
      envoy.deliver(each);
      const deadline = performance.now() + answerWaitMs;
      while (each.answers.length === 0 && performance.now() < deadline) await Bun.sleep(50);
    }
    const [first] = messages;
    if (first === undefined) throw new Error(`${name} was given no message to pass`);
    const end = firstSend(first) + passWatchMs;
    while (
      !first.receipts.some((receipt) => receipt.kind === "transcript_unread") &&
      Date.now() < end
    )
      await Bun.sleep(50);
    if (first.receipts.some((receipt) => receipt.kind === "transcript_unread")) {
      record(launch.trace, "driver", JSON.stringify({ offeredAgain: first.uuid }));
      envoy.deliver(first);
    }
    await Bun.sleep(Math.max(end - Date.now(), 0));
    envoy.close();
    if (envoy.failure) throw envoy.failure;
  } finally {
    await launch.stop();
  }
  return launch;
}

async function main() {
  const [work, legion, label, casesArg, pin, bunx, keyFile] = process.argv.slice(2);
  if (
    work === undefined ||
    legion === undefined ||
    label === undefined ||
    casesArg === undefined ||
    pin === undefined ||
    bunx === undefined ||
    keyFile === undefined
  )
    throw new Error(
      "usage: claude-bridge-redelivery.ts <work> <legion> <label> <cases> <pin> <bunx> <key file>, as claude-bridge-redelivery.sh runs it"
    );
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
  const fake = (launch: Launch) => [
    process.execPath,
    import.meta.path,
    "fake-claude",
    launch.trace,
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
        `${each.name} answered ${each.answers.map((a) => (a.ok ? "taken" : (a.code ?? JSON.stringify(a.error)))).join(", ")}, receipts ${each.receipts.map((r) => r.kind).join(", ") || "none"}, written ${each.writes.length} time(s) in ${windowMs / 1000} s`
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
      const launch = await runCase(work, legion, "case-1", messages, fake);
      const seen = messages.map((each) => observe(launch, each));
      report(
        1,
        launch,
        seen,
        seen.flatMap((each) => takenOnce(each, atStepEnd))
      );
    });

  if (cases.has("2"))
    await attempt(2, async () => {
      const send = message(
        "dropped-send",
        `${dropMark}SEND-${tag}: a person's Send the fake Claude Code drops the first time.`,
        true
      );
      const behind = message(
        "send-behind",
        `REDELIVERY-BEHIND-${tag}: the person's next Send.`,
        true
      );
      const agent = message(
        "dropped-agent",
        `${dropMark}AGENT-${tag}: an agent's message the fake Claude Code drops the first time.`
      );
      const untold = message(
        "untold-send",
        `${dropMark}UNTOLD-${tag}: a person's Send the fake Claude Code drops and never names.`,
        true
      );
      const past = message(
        "send-past",
        `REDELIVERY-PAST-${tag}: the person's Send that goes past it.`,
        true
      );
      const persons = await runDropped(work, legion, "case-2", [send, behind], fake);
      const agents = await runDropped(work, legion, "case-2-agent", [agent], fake);
      const bound = await runPassed(work, legion, "case-2-bound", [untold, past], fake);
      const sendSeen = observe(persons.launch, send);
      const behindSeen = observe(persons.launch, behind);
      const agentSeen = observe(agents.launch, agent);
      const untoldSeen = observe(bound, untold, passWatchMs);
      const pastSeen = observe(bound, past, passWatchMs);
      const why = [
        ...heldUndecided(sendSeen, persons.promptCheckMs),
        ...waitedBehind(behindSeen, persons.promptCheckMs),
        ...notTakenThenOnceUnderARow(sendSeen, persons.promptCheckMs),
        ...heldUndecided(agentSeen, agents.promptCheckMs),
        ...notTakenThenOnceUnderARow(agentSeen, agents.promptCheckMs),
        ...wentPast(untoldSeen, pastSeen),
      ];
      report(2, persons.launch, [sendSeen, behindSeen, agentSeen, untoldSeen, pastSeen], why, {
        promptCheckMs: persons.promptCheckMs,
        agentDir: agents.launch.dir,
        agentReads: reads(agents.launch),
        agentPromptCheckMs: agents.promptCheckMs,
        boundDir: bound.dir,
        boundReads: reads(bound),
      });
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
        const own = takenOnce(each, onOwnEvidence);
        if (!each.writes.some((write) => write.uuid === each.uuid))
          own.push(`the bridge sent ${each.name} without its uuid ${each.uuid}`);
        const rows = each.transcriptRows.filter((row) => row.uuid === each.uuid).length;
        if (rows !== 1)
          own.push(`Claude Code's transcript holds ${rows} rows of ${each.name}'s uuid, not one`);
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
  const [, , mode, trace] = process.argv;
  if (mode === "fake-claude") {
    if (trace === undefined) throw new Error("fake-claude takes its trace file first");
    fakeClaude(trace, process.argv.slice(4));
  } else await main();
}
