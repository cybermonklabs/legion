import assert from "node:assert/strict";
import { randomUUID } from "node:crypto";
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
  until,
  writeJsonlFile,
} from "./host-records-runtime";

/** `confirms` is false for a release from before the confirmed calls. Such a release also reports its version without the build's suffix. */
export type PiRig = Rig & { omp: string; natives: string; ompPin: string; confirms: boolean };
export type PiStart = {
  storage?: "file" | "sql";
  environment?: Readonly<Record<string, string>>;
  listener?: string;
};

/**
 * A real pinned `omp --mode rpc` with the packed pi-envoy. Its journal is a file, or rows of the isolated
 * session database: always in a pod, and locally where a schedule asks for it.
 */
export class PiHost extends Host {
  declare readonly rig: PiRig;
  readonly agentFile = "scripts/e2e/lib/host-records-pi-agent.ts";
  readonly podSetup = "";
  readonly storage: "file" | "sql";
  environment: Readonly<Record<string, string>>;
  listener: string;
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
    this.storage = placement === "pod" ? "sql" : (start.storage ?? "file");
    this.environment = start.environment ?? {};
    this.listener = start.listener ?? rig.listener;
  }
  podEnvironment(): string[] {
    return [];
  }
  launch(resume: boolean, plugin = this.rig.plugin): Json {
    const pod = this.placement === "pod";
    const { omp, natives, ompPin, confirms } = this.rig;
    const pin = this.image !== undefined ? undefined : confirms ? ompPin : ompPin.split("-")[0];
    return {
      session: this.id,
      run: this.run,
      root: this.root,
      plugin,
      omp,
      natives,
      pin,
      model: this.modelUrl,
      listener: this.listener,
      nats: this.rig.nats,
      dispatch: this.rig.dispatch,
      agentToken: this.rig.agentToken,
      resume,
      storage: this.storage,
      dsnFile: pod ? "/driver/dsn" : this.rig.databaseFile,
      environment: this.environment,
      bind: "127.0.0.1",
      controlPort: pod ? 8787 : 0,
    };
  }
  journalFile(session = this.id): string | undefined {
    const directory = join(this.root, "sessions");
    const name = existsSync(directory)
      ? readdirSync(directory).find((file) => file.endsWith(`_${session}.jsonl`))
      : undefined;
    return name === undefined ? undefined : join(directory, name);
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
  /** What the store holds of a session, whether or not its process runs. */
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
  /**
   * Makes PostgreSQL hold each append of this session until the returned call. The store waits for the row's
   * lock without a limit, so this is a stalled database and not a refused write.
   */
  async holdDatabase(): Promise<() => Promise<void>> {
    assert.equal(this.storage, "sql");
    const path = (await this.sqlTranscriptPath()).replaceAll("'", "''");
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
    lock.child.stdin.write(
      `begin; select json_build_object('held', true) from public.omp_session_files where path='${path}' for update;\n`
    );
    await until("PostgreSQL to hold the session's row", () =>
      lock.rows.find((row) => row.held === true)
    );
    return async () => {
      lock.child.stdin.end("rollback;\n");
      assert.equal(await lock.exited, 0, "The row lock did not end cleanly");
    };
  }
  /** Adds state that an earlier build or a long life would have left. Only a stopped host's file can take it. */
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
  rewriteStopped(change: (entry: Json) => Json): void {
    const file = this.journalFile();
    assert(
      !this.active && this.storage === "file" && file !== undefined,
      "Only a stopped host's journal file can be changed"
    );
    writeFileSync(
      file,
      readFileSync(file, "utf8")
        .split("\n")
        .map((line) => {
          if (line.trim() === "") return line;
          const entry = JSON.parse(line) as Json;
          const next = change(entry);
          return next === entry ? line : JSON.stringify(next);
        })
        .join("\n")
    );
  }
  /** Leaves the file as a kill right after the first matching entry would have. */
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
