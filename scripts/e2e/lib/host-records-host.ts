import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
import {
  copyFileSync,
  createWriteStream,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { createServer, type Server, type Socket } from "node:net";
import { join } from "node:path";
import { Readable } from "node:stream";
import { pipeline } from "node:stream/promises";
import type { DispatchGate } from "./host-records-dispatch-gate";
import type { Model } from "./host-records-model";
import {
  bounded,
  cleanEnvironment,
  command,
  commandToFile,
  DeadlineError,
  type Json,
  jsonl,
  lines,
  Process,
  Refusal,
  Rpc,
  record,
  until,
} from "./host-records-runtime";

const EVIDENCE_MS = 600_000;
const FIRST_SAVE_MS = 30_000;
export type Rig = {
  root: string;
  work: string;
  listener: string;
  dispatch: string;
  nats: string;
  localNats: string;
  natsMonitor?: string;
  database: string;
  databaseFile: string;
  dispatchDatabaseFile?: string;
  listenerBinary?: string;
  accessBroker?: string;
  claude: string;
  claudeVersion: string;
  plugin: string;
  basePlugin?: string;
  legion: string;
  agentToken: string;
};
export type StartupFailureReason = "child-exited" | "endpoint-timeout" | "start-failed";
export class StartupFailure extends Error {
  override readonly name = "StartupFailure";
  constructor(
    readonly reason: StartupFailureReason,
    message: string,
    readonly log: string | undefined,
    options: ErrorOptions
  ) {
    super(message, options);
  }
}
type Registration = { status: number; instance?: string };
async function registration(listener: string, session: string): Promise<Registration> {
  const answer = await fetch(`${listener}/v1/registry/${session}?view=registration`, {
    signal: AbortSignal.timeout(3_000),
  });
  return {
    status: answer.status,
    instance: answer.ok ? ((await answer.json()) as Json).client_instance_id : undefined,
  };
}
export async function registeredProcess(
  listener: string,
  session: string
): Promise<string | undefined> {
  let last: Registration | undefined;
  const { instance } = await until(
    `the listener's answer for the registration of ${session}`,
    async () => {
      last = await registration(listener, session);
      return last.status === 200 || last.status === 404 ? last : undefined;
    },
    30_000,
    () => last
  );
  return instance;
}
export async function newRegistration(
  listener: string,
  session: string,
  ended: string | undefined,
  what: string,
  ms: number
): Promise<void> {
  let last: Registration | undefined;
  await until(
    what,
    async () => {
      last = await registration(listener, session);
      return last.instance !== undefined && last.instance !== ended ? true : undefined;
    },
    ms,
    () => ({ ...last, ended })
  );
}
export class Host {
  readonly id: string;
  readonly run: string;
  readonly root: string;
  generation = 0;
  process?: Process;
  url = "";
  server?: Server;
  rpc?: Rpc;
  private launcherExit?: Json;
  legion?: string;
  private recordsEnding?: "ndjson" | "jsonl";
  readonly launcherSockets = new Set<Socket>();
  active = false;
  opened = false;
  pluginData = "envoy-plugin-data";
  dispatch: string;
  environment: Readonly<Record<string, string>> = {};
  readonly files: Record<string, string> = {};
  transcriptPath?: string;
  forkFrom?: string;
  receiptEvidence = false;
  localKeeper = false;
  readonly agentFile: string = "scripts/e2e/lib/host-records-agent.ts";
  launchedAt = 0;
  constructor(
    readonly rig: Rig,
    readonly model: Model,
    readonly dir: string,
    readonly terminal = false,
    id: string = randomUUID(),
    run: string = randomUUID(),
    sharedRoot?: string
  ) {
    this.run = run;
    this.id = id;
    this.root = sharedRoot ?? mkdtempSync("/tmp/hr-");
    mkdirSync(dir, { recursive: true });
    this.dispatch = rig.dispatch;
  }
  reachDispatchBy(gate: DispatchGate): void {
    this.dispatch = gate.url;
    if (gate.proxy === undefined) return;
    this.files["proxy-ca.pem"] = gate.proxy.ca;
    this.environment = {
      ...this.environment,
      HTTPS_PROXY: gate.proxy.url,
      NO_PROXY: new URL(this.model.url).host,
      NODE_EXTRA_CA_CERTS: join(this.root, "proxy-ca.pem"),
    };
  }
  private where(): string {
    return `session ${this.id} (generation ${this.generation})`;
  }
  private note(operation: string, failures: readonly unknown[]): void {
    record(join(this.dir, "host-failures.jsonl"), {
      at: Date.now(),
      operation,
      session: this.id,
      generation: this.generation,
      failures: failures.map((failure) =>
        failure instanceof Error ? failure.message : String(failure)
      ),
    });
  }
  private raise(operation: string, failures: readonly unknown[]): void {
    if (failures.length === 0) return;
    this.note(operation, failures);
    if (failures.length === 1) throw failures[0];
    throw new AggregateError(
      failures,
      `${operation} of ${this.where()} failed: ${failures.map((failure) => (failure instanceof Error ? failure.message : String(failure))).join("; ")}`
    );
  }
  private async execute(
    operation: string,
    argv: string[],
    env: NodeJS.ProcessEnv,
    ms: number,
    input?: string
  ): Promise<string> {
    try {
      return await command(argv, undefined, env, ms, input);
    } catch (error) {
      if (error instanceof DeadlineError) this.note(operation, [error]);
      throw error;
    }
  }
  launch(resume: boolean, plugin = this.rig.plugin): Json {
    return {
      session: this.id,
      run: this.run,
      root: this.root,
      plugin,
      model: this.model.url,
      listener: this.rig.listener,
      nats: this.rig.nats,
      dispatch: this.dispatch,
      agentToken: this.rig.agentToken,
      resume,
      forkFrom: this.forkFrom,
      terminal: this.terminal,
      pluginData: this.pluginData,
      bun: process.execPath,
      claude: this.rig.claude,
      claudeVersion: this.rig.claudeVersion,
      legion: this.legion ?? this.rig.legion,
      bind: "127.0.0.1",
      controlPort: 0,
      environment: this.environment,
      files: this.files,
      recordsFile: this.recordsFile(),
    };
  }
  async start(resume = false, plugin = this.rig.plugin, waitForRegistration = true): Promise<void> {
    this.generation += 1;
    this.launchedAt = Date.now();
    const ended = waitForRegistration
      ? await registeredProcess(this.rig.listener, this.id)
      : undefined;
    try {
      const agent = this.localKeeper
        ? await this.startLocalLauncher(resume, plugin)
        : new Process(
            [process.execPath, join(this.rig.root, this.agentFile)],
            join(this.dir, `launch-${this.generation}`),
            cleanEnvironment({
              HOST_RECORDS_LAUNCH_JSON: JSON.stringify(this.launch(resume, plugin)),
              HOST_RECORDS_RUN: this.run,
            })
          );
      this.process = agent;
      const ready = await until(
        `the real host control endpoint of ${this.where()}`,
        () => {
          const row = agent.rows.find((each) => each.ready === true);
          if (row === undefined) this.assertAgentRuns();
          if (
            row === undefined &&
            (agent.child.exitCode !== null || agent.child.signalCode !== null)
          )
            throw new Error(
              `The host agent ended before it was ready: ${JSON.stringify(agent.observed())}`
            );
          return row;
        },
        120_000,
        () => agent.observed()
      );
      this.url = `http://127.0.0.1:${ready.port}`;
    } catch (error) {
      const seen = JSON.stringify(this.process?.observed());
      await this.kill().catch(() => undefined);
      const reason: StartupFailureReason =
        this.launcherExit !== undefined
          ? "child-exited"
          : error instanceof DeadlineError
            ? "endpoint-timeout"
            : "start-failed";
      const log = join(this.dir, `launch-${this.generation}`);
      throw new StartupFailure(
        reason,
        `${this.where()} did not start: ${error instanceof Error ? error.message : String(error)}; host state: ${seen}`,
        existsSync(log) ? log : undefined,
        { cause: error }
      );
    }
    this.active = true;
    this.opened = true;
    let last: unknown = "no state read yet";
    if (this.terminal)
      await until(
        `the actual terminal prompt of ${this.where()}`,
        async () => {
          const state = await this.state();
          last = state;
          return state.prompt ? true : undefined;
        },
        120_000,
        () => last
      );
    if (!waitForRegistration) return;
    await this.awaitRegistered(ended);
  }
  async promptStarted(content: string): Promise<() => Promise<void>> {
    const id = await this.prompt(content);
    return async () => {
      if (id === undefined) return;
      await until(
        `the prompt turn of ${this.where()} to finish`,
        async () => {
          const rows = jsonl(await this.file("output"));
          return rows.some((row) => row.type === "prompt_result" && row.id === id)
            ? true
            : undefined;
        },
        120_000
      );
    };
  }
  async awaitRegistered(ended?: string): Promise<void> {
    const done = await this.promptStarted(`HOST-RECORDS-START-${this.generation}`);
    await newRegistration(
      this.rig.listener,
      this.id,
      ended,
      `the packed plugin registration of ${this.where()}`,
      120_000
    );
    let last: unknown = "no transcript read yet";
    await until(
      `the completed real startup row of ${this.where()}`,
      async () => {
        const rows = jsonl(await this.file("transcript"));
        last = { transcriptRows: rows.length, lastType: rows.at(-1)?.type };
        return rows.some(
          (row) =>
            row.type === "user" &&
            JSON.stringify(row.message).includes(`HOST-RECORDS-START-${this.generation}`)
        )
          ? true
          : undefined;
      },
      120_000,
      () => last
    );
    await done();
    this.transcriptPath = (await this.state()).transcript;
  }
  private async openLauncher(): Promise<{ port: number; connected: Promise<void> }> {
    this.launcherExit = undefined;
    const connected = Promise.withResolvers<void>();
    this.server = createServer((socket) => {
      this.launcherSockets.add(socket);
      socket.once("close", () => {
        this.launcherSockets.delete(socket);
      });
      socket.on("error", (error) =>
        record(join(this.dir, "launcher-errors.jsonl"), {
          at: Date.now(),
          generation: this.generation,
          error: String(error),
        })
      );
      let first = true;
      lines(socket, (line) => {
        const row = JSON.parse(line);
        if (!first) {
          if (row.type === "launcher_state" && row.lastExit?.generation === this.generation)
            this.launcherExit = row.lastExit;
          return;
        }
        first = false;
        assert.equal(row.type, "launcher_hello");
        assert.equal(row.token, this.run);
        record(join(this.dir, "launcher-hello.jsonl"), { ...row, token: "[run-local token]" });
        socket.write(`${JSON.stringify({ type: "launcher_hello_ack" })}\n`);
        this.rpc = new Rpc(socket, join(this.dir, `launcher-${this.generation}.jsonl`));
        connected.resolve();
      });
    });
    const listening = Promise.withResolvers<void>();
    this.server.once("error", listening.reject);
    this.server.listen(0, "127.0.0.1", listening.resolve);
    await bounded(`the launcher server of ${this.where()} to listen`, listening.promise, 10_000);
    const address = this.server.address();
    assert(address && typeof address !== "string");
    return { port: address.port, connected: connected.promise };
  }
  private assertAgentRuns(): void {
    assert(
      this.launcherExit === undefined,
      `The launcher reported that the host agent exited before its control endpoint opened: ${JSON.stringify(this.launcherExit)}`
    );
  }
  private async startAgent(argv: string[], env: string[], resume: boolean): Promise<void> {
    const transcript = resume ? await this.sqlTranscriptPath() : undefined;
    const answer = await this.rpc!.call({
      type: "launcher_start",
      id: randomUUID(),
      generation: this.generation,
      claim: this.run,
      argv,
      env,
      ...(transcript ? { resumeFile: transcript } : {}),
    });
    assert.equal(answer.ok, true, answer.error);
  }
  private async startLocalLauncher(resume: boolean, plugin: string): Promise<Process> {
    const home = join(this.root, "home"),
      privateDir = join(this.root, "private"),
      token = join(this.root, "launcher-token");
    for (const directory of [home, privateDir])
      mkdirSync(directory, { recursive: true, mode: 0o700 });
    writeFileSync(token, this.run, { mode: 0o600 });
    const { port, connected } = await this.openLauncher();
    const launcher = new Process(
      [
        this.legion ?? this.rig.legion,
        "launcher",
        "--connect",
        `tcp://127.0.0.1:${port}`,
        "--token-file",
        token,
        "--role",
        "implementer",
        "--private-dir",
        privateDir,
      ],
      join(this.dir, `launch-${this.generation}`),
      cleanEnvironment({ HOST_RECORDS_RUN: this.run, HOME: home }),
      this.root
    );
    this.process = launcher;
    const connectedOrExited = await bounded(
      `the real launcher of ${this.where()} to connect`,
      Promise.race([
        connected.then(() => ({ kind: "connected" as const })),
        launcher.exited.then((status) => ({ kind: "exited" as const, status })),
      ]),
      180_000,
      () => launcher.observed()
    );
    assert.equal(
      connectedOrExited.kind,
      "connected",
      `The local launcher ended with ${connectedOrExited.kind === "exited" ? connectedOrExited.status : ""} before it connected`
    );
    const env = cleanEnvironment({
      HOST_RECORDS_LAUNCH_JSON: JSON.stringify(this.launch(resume, plugin)),
      HOST_RECORDS_RUN: this.run,
      HOME: home,
      LEGION_CLAUDE_SESSION_ID: this.id,
      CLAUDE_CONFIG_DIR: join(this.root, "config"),
      LEGION_HOST_RECORDS_PROOF_DIR: join(this.root, "proof"),
      OMP_SESSION_STORAGE: "sql",
      OMP_SESSION_SQL_DSN_FILE: this.rig.databaseFile,
      OMP_SESSION_SQL_CREATE_TABLE: "1",
    });
    await this.startAgent(
      [process.execPath, join(this.rig.root, this.agentFile)],
      Object.entries(env).flatMap(([name, value]) =>
        value === undefined ? [] : [`${name}=${value}`]
      ),
      resume
    );
    return launcher;
  }
  async request(path: string, body?: Json): Promise<Response> {
    return fetch(`${this.url}${path}`, {
      method: body === undefined ? "GET" : "POST",
      headers: { "x-host-records-run": this.run, "content-type": "application/json" },
      ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      signal: AbortSignal.timeout(90_000),
    });
  }
  async state(): Promise<Json> {
    const response = await this.request("/state");
    assert(response.ok);
    return response.json();
  }
  private async assertHostRuns(): Promise<void> {
    const { exited } = await this.state();
    if (exited === null) return;
    const last = readFileSync(join(this.root, "host-stderr.log"), "utf8")
      .trimEnd()
      .split("\n")
      .slice(-20)
      .join("\n");
    throw new Error(
      `The host of ${this.where()} ended with code ${exited}. Last lines of its host-stderr.log:\n${last}`
    );
  }
  async prompt(content: string): Promise<string | undefined> {
    for (;;) {
      const answer = await this.request("/prompt", { content });
      assert(answer.ok, await answer.clone().text());
      const { bridgePrompt: id } = (await answer.json()) as { bridgePrompt?: string };
      if (id === undefined) return undefined;
      const started = await until(
        `the bridge of ${this.where()} to start or refuse a prompt`,
        async () => {
          const rows = jsonl(await this.file("output"));
          const taken = rows.findIndex((row) => row.type === "response" && row.id === id);
          const next = taken < 0 ? undefined : rows[taken + 1];
          if (next === undefined) {
            await this.assertHostRuns();
            return undefined;
          }
          const refused = next.type === "response" && next.id === id;
          assert(
            !refused || next.code === "session_busy",
            `The bridge refused a prompt: ${JSON.stringify(next)}`
          );
          if (!refused) return { started: true };
          return rows.slice(taken + 2).some((row) => row.type === "agent_end")
            ? { started: false }
            : undefined;
        },
        120_000
      );
      if (started.started) return id;
    }
  }
  async escapeTurn(): Promise<void> {
    const answer = await this.request("/escape", {});
    assert(answer.ok, await answer.clone().text());
  }
  async closeTerminal(): Promise<void> {
    const answer = await this.request("/close", {});
    assert(answer.ok, await answer.clone().text());
    assert((await answer.json()).presses > 0, "The terminal had ended before Ctrl-C");
  }
  protected bundle(): string {
    return join(this.rig.plugin, "dist", "envoy-channel.js");
  }
  requireProofHook(): void {
    if (!readFileSync(this.bundle(), "utf8").includes("LEGION_HOST_RECORDS_PROOF_DIR"))
      throw new Refusal(
        "The packed plugin holds and refuses no step; apply the patch of its host in scripts/e2e/controls/host-records first"
      );
  }
  async control(operation: string, action = "hold", eventId?: string): Promise<void> {
    this.requireProofHook();
    assert(
      (await this.request("/control", { operation, action, ...(eventId ? { eventId } : {}) })).ok
    );
  }
  async clearControl(): Promise<void> {
    assert((await this.request("/clear-control", {})).ok);
  }
  async socket(kind: string, body: Json): Promise<Json> {
    const answer = await this.request("/socket", { kind, body });
    assert(answer.ok, await answer.clone().text());
    return answer.json();
  }
  recordsFile(): string {
    this.recordsEnding ??= readFileSync(this.bundle(), "utf8").includes(".ndjson")
      ? "ndjson"
      : "jsonl";
    return join(this.root, "config", `envoy-host-records-${this.id}.${this.recordsEnding}`);
  }
  recordsPath(): string | undefined {
    return this.localKeeper ? undefined : this.recordsFile();
  }
  async file(name: string): Promise<string> {
    const answer = await this.request(`/files?name=${encodeURIComponent(name)}`);
    if (answer.status === 404) return "";
    assert(answer.ok);
    return answer.text();
  }
  async saveFile(name: string, destination: string): Promise<void> {
    const answer = await this.request(`/files?name=${encodeURIComponent(name)}`);
    if (answer.status === 404) {
      writeFileSync(destination, "", { mode: 0o600 });
      return;
    }
    assert(answer.ok && answer.body, `The host refused evidence file ${name}: ${answer.status}`);
    await pipeline(Readable.from(answer.body), createWriteStream(destination, { mode: 0o600 }));
  }
  async saveSqlStored(path: string, destination: string): Promise<void> {
    const url = new URL(readFileSync(this.rig.databaseFile, "utf8").trim());
    const escaped = path.replaceAll("'", "''");
    const sql = `select content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path='${escaped}' union all select 1,start_offset,content from public.omp_session_files_parts where path='${escaped}') p order by kind,start_offset`;
    await commandToFile(
      ["psql", "-XAtq", "-R", "", "-v", "ON_ERROR_STOP=1", "-c", sql],
      destination,
      cleanEnvironment({
        PGHOST: url.hostname,
        PGPORT: url.port || "5432",
        PGUSER: decodeURIComponent(url.username),
        PGPASSWORD: decodeURIComponent(url.password),
        PGDATABASE: url.pathname.slice(1),
        PGCONNECT_TIMEOUT: "10",
        PGOPTIONS: `-c statement_timeout=${EVIDENCE_MS / 1_000 - 10}s`,
      }),
      EVIDENCE_MS
    );
  }
  async saveStored(name: "transcript" | "records", destination: string): Promise<void> {
    if (!this.localKeeper) {
      await this.saveFile(name, destination);
      return;
    }
    const path = name === "transcript" ? await this.sqlTranscriptPath() : this.recordsFile();
    await this.saveSqlStored(path, destination);
  }
  async sqlFile(file: string, sql: string): Promise<Json[]> {
    const dsn = readFileSync(file, "utf8").trim();
    const url = new URL(dsn);
    return jsonl(
      await this.execute(
        "psql",
        ["psql", "-XAtq", "-v", "ON_ERROR_STOP=1", "-f", "-"],
        cleanEnvironment({
          PGHOST: url.hostname,
          PGPORT: url.port || "5432",
          PGUSER: decodeURIComponent(url.username),
          PGPASSWORD: decodeURIComponent(url.password),
          PGDATABASE: url.pathname.slice(1),
          PGCONNECT_TIMEOUT: "10",
          PGOPTIONS: "-c statement_timeout=50s",
        }),
        60_000,
        sql
      )
    );
  }
  sql(sql: string): Promise<Json[]> {
    return this.sqlFile(this.rig.databaseFile, sql);
  }
  dispatchSql(sql: string): Promise<Json[]> {
    assert(
      this.rig.dispatchDatabaseFile,
      "The isolated scratch Dispatch database URL file is missing"
    );
    return this.sqlFile(this.rig.dispatchDatabaseFile, sql);
  }
  async sqlTranscriptPath(): Promise<string> {
    const { path } = await until(
      "the launcher's first save of the transcript",
      async () => {
        const rows = await this.sql(
          `select row_to_json(t) from (select path from public.omp_session_files where right(path,43)='/${this.id}.jsonl') t`
        );
        assert(rows.length <= 1, `The session database holds ${rows.length} transcripts`);
        return rows[0];
      },
      FIRST_SAVE_MS
    );
    return path;
  }
  async stored(name: "transcript" | "records"): Promise<string> {
    if (!this.localKeeper) {
      if (this.active) return this.file(name);
      const path = name === "transcript" ? this.localTranscript() : this.recordsFile();
      return existsSync(path) ? readFileSync(path, "utf8") : "";
    }
    const path = name === "transcript" ? await this.sqlTranscriptPath() : this.recordsFile();
    const escaped = path.replaceAll("'", "''");
    const rows = await this.sql(
      `select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path='${escaped}' union all select 1,start_offset,content from public.omp_session_files_parts where path='${escaped}') p order by kind,start_offset) t`
    );
    return rows.map((row) => row.content).join("");
  }
  async capture(label: string): Promise<void> {
    const failures: unknown[] = [];
    let silent = false;
    const save = async (name: string, read: () => Promise<string>): Promise<void> => {
      try {
        writeFileSync(join(this.dir, `${label}-${name}.jsonl`), await read(), { mode: 0o600 });
      } catch (error) {
        failures.push(error);
        silent ||=
          error instanceof DeadlineError ||
          (error instanceof Error && error.name === "TimeoutError");
      }
    };
    if (this.receiptEvidence) {
      for (const name of ["transcript", "records", "events", "output"]) {
        try {
          await this.saveFile(name, join(this.dir, `${label}-${name}.jsonl`));
        } catch (error) {
          failures.push(error);
        }
      }
      if (this.localKeeper)
        for (const name of ["transcript", "records"] as const) {
          try {
            await this.saveStored(name, join(this.dir, `${label}-sql-${name}.jsonl`));
          } catch (error) {
            failures.push(error);
          }
        }
      this.raise(`Capture ${label}`, failures);
      return;
    }
    for (const name of ["transcript", "records", "events", "output"]) {
      if (silent)
        failures.push(
          new Error(`${label}-${name} was not read, because the host had stopped answering`)
        );
      else await save(name, () => this.file(name));
    }
    if (this.localKeeper)
      for (const name of ["transcript", "records"] as const)
        await save(`sql-${name}`, () => this.stored(name));
    this.raise(`Capture ${label}`, failures);
  }
  localTranscript(): string {
    if (this.transcriptPath) return this.transcriptPath;
    const projects = join(this.root, "config", "projects");
    const paths = readdirSync(projects)
      .map((name) => join(projects, name, `${this.id}.jsonl`))
      .filter(existsSync);
    assert.equal(paths.length, 1);
    return paths[0]!;
  }
  replaceStored(name: "transcript" | "records", content?: string): void {
    const path = name === "transcript" ? this.localTranscript() : this.recordsFile();
    if (content === undefined) rmSync(path);
    else writeFileSync(path, content);
  }
  async killExecutables(): Promise<void> {
    const run = this.run;
    const pids = readdirSync("/proc")
      .filter((name) => /^\d+$/.test(name))
      .flatMap((name) => {
        try {
          return readFileSync(`/proc/${name}/environ`, "utf8")
            .split("\0")
            .includes(`HOST_RECORDS_RUN=${run}`)
            ? [Number(name)]
            : [];
        } catch (error) {
          if (
            ["ENOENT", "ESRCH", "EACCES", "EPERM"].includes(
              (error as NodeJS.ErrnoException).code ?? ""
            )
          )
            return [];
          throw error;
        }
      });
    record(join(this.dir, "killed-executables.jsonl"), { at: Date.now(), pids });
    for (const pid of pids)
      try {
        process.kill(pid, "SIGKILL");
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error;
      }
    const agent = this.process;
    if (agent)
      await agent.settle().catch(async (error: unknown) => {
        if (!(error instanceof DeadlineError)) throw error;
        await agent.kill();
      });
    const left = () =>
      pids.filter((pid) => {
        try {
          const raw = readFileSync(`/proc/${pid}/stat`, "utf8");
          return !["Z", "X"].includes(raw.slice(raw.lastIndexOf(")") + 2).split(" ")[0]!);
        } catch (error) {
          if (["ENOENT", "ESRCH"].includes((error as NodeJS.ErrnoException).code ?? ""))
            return false;
          throw error;
        }
      });
    await until(
      `the real Claude and plugin executables of ${this.where()} to end`,
      () => (left().length === 0 ? true : undefined),
      20_000,
      left
    );
  }
  private async closeServer(): Promise<void> {
    const server = this.server;
    if (server === undefined) return;
    const closed = Promise.withResolvers<void>();
    server.close(() => closed.resolve());
    server.unref();
    for (const socket of this.launcherSockets) socket.destroy();
    await bounded(
      `the launcher server of ${this.where()} to close`,
      closed.promise,
      10_000,
      () => ({ openConnections: this.launcherSockets.size })
    );
  }
  async kill(): Promise<void> {
    const failures: unknown[] = [];
    const step = async (work: () => Promise<unknown>): Promise<void> => {
      try {
        await work();
      } catch (error) {
        failures.push(error);
      }
    };
    await step(() => this.killExecutables());
    for (const name of ["host-stderr.log", ...(this.localKeeper ? ["host-output.log"] : [])])
      await step(async () => {
        const path = join(this.root, name);
        if (existsSync(path)) copyFileSync(path, join(this.dir, `launch-${this.generation}`, name));
      });
    await step(() => this.closeServer());
    this.active = false;
    this.raise("Cleanup", failures);
  }
  emptyRoot(): void {
    for (const name of readdirSync(this.root))
      rmSync(join(this.root, name), { recursive: true, force: true });
  }
  removeRoot(): void {
    rmSync(this.root, { recursive: true, force: true });
  }
}
