import assert from "node:assert/strict";
import { randomInt, randomUUID } from "node:crypto";
import {
  appendFileSync,
  existsSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { copyFile } from "node:fs/promises";
import { join } from "node:path";
import { Host, type Rig } from "./host-records-host";
import type { Model } from "./host-records-model";
import type { Placement } from "./host-records-options";
import {
  asJsonl,
  piEntries,
  piEntryRecords,
  piRecords,
  piRow,
  piRows,
} from "./host-records-pi-rows";
import {
  cleanEnvironment,
  type Json,
  jsonlFile,
  Process,
  present,
  Refusal,
  record,
  until,
  writeJsonlFile,
} from "./host-records-runtime";

export type PiRig = Rig & {
  omp: string;
  natives: string;
  ompPin: string;
  /** The Oh My Pi that the base's own tree pins. The base's plugin runs on it where it is there. */
  baseOmp?: string;
  baseNatives?: string;
  baseOmpPin?: string;
};
export type PiStart = {
  storage?: "file" | "sql";
  environment?: Readonly<Record<string, string>>;
  listener?: string;
  /** The tools of Oh My Pi itself that the agent has besides the plugin's. */
  tools?: readonly string[];
  /** The agent finds the skills under its own directory. */
  skills?: boolean;
};
/** A save into a session's journal that PostgreSQL holds. */
export interface SaveHold {
  /** Tells whether a save waits. */
  readonly isHeld: () => Promise<boolean>;
  /** Lets the save go, and holds no later one. */
  readonly release: () => Promise<void>;
}

export class PiHost extends Host {
  declare readonly rig: PiRig;
  readonly agentFile = "scripts/e2e/lib/host-records-pi-agent.ts";
  readonly podSetup = "";
  readonly storage: "file" | "sql";
  /** Extensions that Oh My Pi loads before the plugin, from the next start on. */
  extensionsBefore: readonly string[] = [];
  /** Whether the next start runs Oh My Pi in a terminal, as a person does, and not behind its RPC. */
  inATerminal = false;
  /** The conversation that the next start resumes, where it is not the one that the host began. */
  opens: string | undefined;
  private readonly tools: readonly string[];
  private readonly skills: boolean;
  private locks = 0;
  constructor(
    rig: PiRig,
    model: Model,
    readonly modelUrl: string,
    dir: string,
    placement: Placement,
    start: PiStart = {},
    id?: string,
    run?: string
  ) {
    super(rig, model, dir, placement, false, id, run);
    this.storage = placement === "pod" ? "sql" : (start.storage ?? (process.env.HOST_RECORDS_PI_STORAGE === "sql" ? "sql" : "file"));
    record(join(dir, "actual-storage.jsonl"), { storage: this.storage, placement });
    this.environment = start.environment ?? {};
    this.listener = start.listener ?? rig.listener;
    this.tools = start.tools ?? [];
    this.skills = start.skills === true;
  }
  podEnvironment(): string[] {
    return [];
  }
  launch(resume: boolean, plugin = this.rig.plugin): Json {
    const pod = this.placement === "pod";
    const { baseOmp, baseNatives, baseOmpPin, basePlugin } = this.rig;
    const { omp, natives, ompPin } =
      plugin === basePlugin && baseOmp !== undefined
        ? { omp: baseOmp, natives: baseNatives!, ompPin: baseOmpPin! }
        : this.rig;
    const pin = this.image === undefined ? ompPin.split("-")[0] : undefined;
    record(join(this.dir, "launched-with.jsonl"), { at: Date.now(), resume, plugin, omp, ompPin });
    return {
      session: this.opens ?? this.id,
      run: this.run,
      root: this.root,
      plugin,
      extensionsBefore: this.extensionsBefore,
      inATerminal: this.inATerminal,
      tools: this.tools,
      skills: this.skills,
      omp,
      natives,
      pin,
      model: this.modelUrl,
      listener: this.listener,
      nats: this.rig.nats,
      dispatch: this.dispatch,
      agentToken: this.rig.agentToken,
      resume,
      storage: this.storage,
      dsnFile: pod ? "/driver/dsn" : this.rig.databaseFile,
      environment: { ...this.native().environment, ...this.environment },
      envoyFile: this.native().file,
      files: this.files,
      bind: "127.0.0.1",
      controlPort: pod ? 8787 : 0,
    };
  }
  /** The keys of a person in the terminal. */
  async types(text: string): Promise<void> {
    const answer = await this.request("/type", { text });
    assert(answer.ok, await answer.clone().text());
  }
  journalFile(session = this.id): string | undefined {
    const directory = join(this.root, "sessions");
    const name = existsSync(directory)
      ? readdirSync(directory).find((file) => file.endsWith(`_${session}.jsonl`))
      : undefined;
    return name === undefined ? undefined : join(directory, name);
  }
  protected override bundle(): string {
    return this.rig.plugin;
  }
  override recordsPath(): string | undefined {
    return this.storage === "file" ? this.journalFile() : undefined;
  }
  async sqlTranscriptPath(session = this.id): Promise<string> {
    const rows = await this.sql(
      `select row_to_json(t) from (select path from public.omp_session_files where right(path,43)='_${session}.jsonl') t`
    );
    assert.equal(
      rows.length,
      1,
      `The session database holds ${rows.length} journals of ${session}`
    );
    return rows[0]!.path;
  }
  async journal(session = this.id): Promise<string> {
    if (this.storage === "file") {
      const file = this.journalFile(session);
      return file === undefined ? "" : present(file);
    }
    const path = (await this.sqlTranscriptPath(session)).replaceAll("'", "''");
    const rows = await this.sql(
      `select row_to_json(t) from (select kind,start_offset,content from (select 0 kind,0::bigint start_offset,content from public.omp_session_files where path='${path}' union all select 1,start_offset,content from public.omp_session_files_parts where path='${path}') p order by kind,start_offset) t`
    );
    return rows.map((row) => row.content).join("");
  }
  async stored(name: "transcript" | "records"): Promise<string> {
    const raw = await this.journal();
    return asJsonl(name === "transcript" ? piRows(raw, this.id) : piRecords(raw));
  }
  async saveJournal(destination: string): Promise<void> {
    if (this.storage === "sql") {
      await this.saveSqlStored(await this.sqlTranscriptPath(), destination);
      return;
    }
    const file = this.journalFile();
    assert(file !== undefined, "The session has no journal file");
    await copyFile(file, destination);
  }
  async saveStored(name: "transcript" | "records", destination: string): Promise<void> {
    const journal = `${destination}.journal`;
    const session = this.id;
    async function* projected(): AsyncGenerator<Json> {
      for await (const entry of jsonlFile(journal)) {
        if (name === "records") {
          yield* piEntryRecords(entry);
          continue;
        }
        const row = piRow(entry, session);
        if (row !== undefined) yield row;
      }
    }
    try {
      await this.saveJournal(journal);
      await writeJsonlFile(destination, projected());
    } finally {
      rmSync(journal, { force: true });
    }
  }
  async file(name: string): Promise<string> {
    return name === "transcript" || name === "records" ? this.stored(name) : super.file(name);
  }
  async capture(label: string): Promise<void> {
    if (this.receiptEvidence) {
      await this.saveJournal(join(this.dir, `${label}-journal.jsonl`));
      if (this.active)
        for (const name of ["events", "output", "stderr"])
          await this.saveFile(name, join(this.dir, `${label}-${name}.log`));
      return;
    }
    writeFileSync(join(this.dir, `${label}-journal.jsonl`), await this.journal(), { mode: 0o600 });
    if (this.active)
      for (const name of ["events", "output", "stderr"])
        writeFileSync(join(this.dir, `${label}-${name}.log`), await this.file(name), {
          mode: 0o600,
        });
  }
  async control(operation: string, action = "hold", eventId?: string): Promise<void> {
    const { proofControls } = await this.state();
    if (!proofControls.includes(operation))
      throw new Refusal(
        `The packed pi-envoy has no "${operation}" proof control under LEGION_HOST_RECORDS_PROOF_DIR; it has [${proofControls.join(", ")}]`
      );
    await super.control(operation, action, eventId);
  }
  async omp(command: Json): Promise<Json> {
    const answer = await this.request("/rpc", command);
    assert(answer.ok, await answer.clone().text());
    const row = (await answer.json()) as Json;
    assert.equal(row.success, true, `omp refused ${command.type}: ${row.error}`);
    return row.data ?? {};
  }
  async nats(online: boolean): Promise<void> {
    assert((await this.request("/nats", { online })).ok);
  }
  async holdDatabase(): Promise<() => Promise<void>> {
    const path = (await this.sqlTranscriptPath()).replaceAll("'", "''");
    return this.lock(`from public.omp_session_files where path='${path}' for update`);
  }
  /**
   * Holds each save that brings a piece with all of `parts` into a session's journal.
   * One that is held at its insert is lost if the program dies, and one that is held at its commit is kept.
   */
  async holdSave(parts: readonly string[], at: "insert" | "commit" = "insert"): Promise<SaveHold> {
    const key = randomInt(1, 2 ** 31);
    const name = `public.host_records_hold_${key}`;
    const release = await this.lock(`from pg_advisory_lock(${key})`);
    const holds = parts
      .map((part) => `position('${part.replaceAll("'", "''")}' in new.content) > 0`)
      .join(" and ");
    const trigger =
      at === "insert"
        ? `create trigger host_records_hold_${key} before insert on public.omp_session_files_parts`
        : `create constraint trigger host_records_hold_${key} after insert on public.omp_session_files_parts deferrable initially deferred`;
    try {
      await this.sql(
        `create function ${name}() returns trigger language plpgsql as $$ begin if ${holds} then perform pg_advisory_xact_lock(${key}); end if; return new; end $$; ${trigger} for each row execute function ${name}()`
      );
    } catch (error) {
      await release();
      throw error;
    }
    return {
      isHeld: async () => {
        const [row] = await this.sql(
          `select json_build_object('waiting', count(*)) from pg_locks where locktype='advisory' and objid=${key} and not granted`
        );
        return row?.waiting > 0;
      },
      release: async () => {
        await release();
        await this.sql(`drop function ${name}() cascade`);
      },
    };
  }
  private async lock(clause: string): Promise<() => Promise<void>> {
    assert.equal(this.storage, "sql");
    const url = new URL(readFileSync(this.rig.databaseFile, "utf8").trim());
    const lock = new Process(
      ["psql", "-XAtq", "-v", "ON_ERROR_STOP=1"],
      join(this.dir, `database-hold-${++this.locks}`),
      cleanEnvironment({
        PGHOST: url.hostname,
        PGPORT: url.port || "5432",
        PGUSER: decodeURIComponent(url.username),
        PGPASSWORD: decodeURIComponent(url.password),
        PGDATABASE: url.pathname.slice(1),
      })
    );
    lock.child.stdin.write(`begin; select json_build_object('held', true) ${clause};\n`);
    await until("PostgreSQL to give the lock", () => lock.rows.find((row) => row.held === true));
    return async () => {
      lock.child.stdin.end("rollback;\n");
      assert.equal(await lock.exited, 0, "The lock did not end cleanly");
    };
  }
  /** What Oh My Pi and its plugin wrote into the program's own log, over all starts of a local host. */
  programLog(): string {
    const directory = join(this.root, "home", ".omp", "logs");
    if (!existsSync(directory)) return "";
    return readdirSync(directory)
      .filter((name) => name.endsWith(".log"))
      .sort()
      .map((name) => readFileSync(join(directory, name), "utf8"))
      .join("");
  }
  /** How long each wait for a save lasted that the plugin gave up and wrote into the log, in milliseconds. */
  savesGivenUp(): number[] {
    return [...this.programLog().matchAll(/no save within ([\d.]+) seconds/g)].map(
      ([, seconds]) => Number(seconds) * 1_000
    );
  }
  appendStopped(additions: readonly { customType: string; data: Json }[]): void {
    const file = this.journalFile();
    assert(
      !this.active && this.storage === "file" && file !== undefined,
      "Only a stopped host's journal file can take earlier state"
    );
    let parentId = piEntries(readFileSync(file, "utf8")).at(-1)?.id ?? null;
    const lines = additions.map((addition) => {
      const id = randomUUID();
      const line = {
        type: "custom",
        id,
        parentId,
        timestamp: new Date().toISOString(),
        ...addition,
      };
      parentId = id;
      return line;
    });
    appendFileSync(file, asJsonl(lines));
  }
  /** Changes entries of a stopped host's journal. In PostgreSQL a changed line must keep its length. */
  async rewriteStopped(change: (entry: Json) => Json): Promise<void> {
    assert(!this.active, "Only a stopped host's journal can be changed");
    const changed = (raw: string): string =>
      raw
        .split("\n")
        .map((line) => {
          if (line.trim() === "") return line;
          const entry = JSON.parse(line) as Json;
          const next = change(entry);
          return next === entry ? line : JSON.stringify(next);
        })
        .join("\n");
    if (this.storage === "file") {
      const file = this.journalFile();
      assert(file !== undefined, "The session has no journal file");
      writeFileSync(file, changed(readFileSync(file, "utf8")));
      return;
    }
    const quoted = (value: string): string => `'${value.replaceAll("'", "''")}'`;
    const path = quoted(await this.sqlTranscriptPath());
    const pieces = await this.sql(
      `select row_to_json(t) from (select 'omp_session_files' as relation, null::bigint as start_offset, content from public.omp_session_files where path=${path} union all select 'omp_session_files_parts', start_offset, content from public.omp_session_files_parts where path=${path}) t`
    );
    for (const { relation, start_offset: offset, content } of pieces) {
      const next = changed(content);
      if (next === content) continue;
      assert.equal(
        Buffer.byteLength(next),
        Buffer.byteLength(content),
        "A piece of the journal in PostgreSQL changed its length"
      );
      await this.sql(
        `update public.${relation} set content=${quoted(next)} where path=${path}${offset === null ? "" : ` and start_offset=${offset}`}`
      );
    }
  }
  truncateStopped(last: (entry: Json) => boolean): void {
    const file = this.journalFile();
    assert(
      !this.active && this.storage === "file" && file !== undefined,
      "Only a stopped host's journal file can be cut"
    );
    const lines = readFileSync(file, "utf8").split("\n");
    const index = lines.findIndex((line) => line.trim() !== "" && last(JSON.parse(line) as Json));
    assert(index >= 0, "The journal holds no entry to cut it after");
    writeFileSync(file, `${lines.slice(0, index + 1).join("\n")}\n`);
  }
}
