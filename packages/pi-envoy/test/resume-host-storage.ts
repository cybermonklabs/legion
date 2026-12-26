import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { PaneTranscriptStorage } from "@legion/pi-shared/test/omp-harness";
import { SQL } from "bun";

interface HostStorage {
  refresh(): Promise<void>;
  listFilesSync(dir: string, pattern: string): string[];
  listDirsSync(dir: string): string[];
  readText(file: string): Promise<string>;
  writeText(file: string, text: string): Promise<void>;
  openWriter(file: string): { append(text: string): Promise<void>; close(): Promise<void> };
  drain(): Promise<void>;
}
interface SqlStorageModule {
  SqlSessionStorage: { create(options: { client: SQL; claims: boolean }): Promise<HostStorage> };
}

/** A client of the actual storage API, outside every measured child manager. The source is the
 * same integrated source the supplied binary was built from. It never supplies an SDK to a child:
 * the child selects the same disposable store through its own config.yml settings
 * (`session.storage: sql`, `session.sql.dsnFile`), so no session-store environment variable is
 * set for it, and an inherited one never reaches it (the harness builds the child's environment). */
export async function sqlTranscriptStorage(options: {
  source: string;
  root: string;
  backend: "sqlite" | "postgres";
  cleanup: (() => Promise<void>)[];
}): Promise<PaneTranscriptStorage> {
  const { source, root, backend, cleanup } = options;
  let dsn: string;
  if (backend === "sqlite") {
    dsn = `sqlite://${path.join(root, "sessions.db")}`;
  } else {
    const supplied = process.env.LEGION_TEST_RESUME_PG_DSN_FILE;
    if (!supplied || process.env.LEGION_TEST_RESUME_PG_DISPOSABLE !== "1") {
      throw new Error(
        "PostgreSQL proof needs LEGION_TEST_RESUME_PG_DSN_FILE naming a disposable database and LEGION_TEST_RESUME_PG_DISPOSABLE=1"
      );
    }
    dsn = (await readFile(supplied, "utf8")).trim();
    if (!/^postgres(?:ql)?:\/\//.test(dsn))
      throw new Error("the disposable PostgreSQL DSN must use postgres:// or postgresql://");
    const inspect = new SQL(dsn, { max: 1 });
    try {
      const rows = await inspect.unsafe(
        "SELECT tablename FROM pg_catalog.pg_tables WHERE schemaname = 'public'"
      );
      if (rows.length !== 0)
        throw new Error("the PostgreSQL proof requires an empty disposable public schema");
      const locale = await inspect.unsafe(
        "SELECT datcollate FROM pg_catalog.pg_database WHERE datname = current_database()"
      );
      const row = locale[0];
      if (
        typeof row !== "object" ||
        row === null ||
        !("datcollate" in row) ||
        typeof row.datcollate !== "string" ||
        !/^en_US\.UTF-?8$/i.test(row.datcollate)
      ) {
        throw new Error("the disposable PostgreSQL proof database must be collated en_US.UTF-8");
      }
    } finally {
      await inspect.end();
    }
  }
  const dsnFile = path.join(root, "owned-session-dsn");
  await writeFile(dsnFile, `${dsn}\n`, { mode: 0o600 });
  const client = new SQL(dsn, { max: 1 });
  cleanup.push(() => client.end());
  const module: SqlStorageModule = await import(
    path.join(source, "packages/coding-agent/src/session/sql-session-storage.ts")
  );
  const storage = await module.SqlSessionStorage.create({ client, claims: false });
  cleanup.push(() => storage.drain());
  return {
    config: ["session:", "  storage: sql", "  sql:", `    dsnFile: ${JSON.stringify(dsnFile)}`],
    async list(sessions) {
      await storage.refresh();
      const found: string[] = [];
      const visit = (dir: string) => {
        found.push(...storage.listFilesSync(dir, "*.jsonl"));
        for (const name of storage.listDirsSync(dir)) visit(path.join(dir, name));
      };
      visit(sessions);
      return found.sort();
    },
    async read(file) {
      await storage.refresh();
      return storage.readText(file);
    },
    async write(file, text) {
      await storage.refresh();
      const bytes = Buffer.from(text, "utf8");
      let at = 0;
      for (let line = 0; line < 2; line++) {
        const newline = bytes.indexOf(10, at);
        if (newline < 0)
          throw new Error("a stored proof transcript needs its complete header lines");
        at = newline + 1;
      }
      await storage.writeText(file, bytes.toString("utf8", 0, at));
      const writer = storage.openWriter(file);
      try {
        while (at < bytes.length) {
          const newline = bytes.indexOf(10, Math.min(at + 64 * 1024, bytes.length) - 1);
          const end = newline < 0 ? bytes.length : newline + 1;
          await writer.append(bytes.toString("utf8", at, end));
          at = end;
        }
      } finally {
        await writer.close();
      }
      await storage.drain();
    },
  };
}
