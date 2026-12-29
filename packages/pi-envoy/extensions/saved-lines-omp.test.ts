import { Database } from "bun:sqlite";
import { afterEach, expect, test } from "bun:test";
import { readdir, readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Cleanup,
  messageStream,
  ompRoot,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { settled, span } from "@legion/test-fixtures/wait";

const binary = process.env.LEGION_TEST_OMP;
const onActions = process.env.GITHUB_ACTIONS === "true";

const PLUGIN = `
export default (pi) => {
  pi.on("session_start", (_event, ctx) => {
    const manager = ctx.sessionManager;
    const steps = {
      async start() {
        await manager.ensureOnDisk();
        return typeof manager.flushSyncThenConfirm;
      },
      async confirm() {
        const wait = manager.flushSyncThenConfirm();
        await wait;
        return wait === undefined ? "saved at once" : "saved";
      },
      save(line) {
        pi.appendEntry("saved-lines", { line });
        return steps.confirm();
      },
    };
    (async () => {
      let answer = {};
      for (;;) {
        const asked = await fetch(process.env.SAVED_LINES_URL, {
          method: "POST",
          body: JSON.stringify(answer),
        });
        const { id, step, line } = await asked.json();
        const said = await steps[step](line).catch((error) => "rejected: " + error);
        answer = { id, said };
      }
    })();
  });
};
`;

const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

type Session = {
  readonly sessions: string;
  ask(step: "start" | "save" | "confirm", line?: string): Promise<string>;
};

async function startSession(
  omp: string,
  storage: "file" | "sql"
): Promise<{ readonly database: string; readonly session: Session }> {
  const { root, home, workspace, sessions } = await ompRoot(omp, "saved-lines-", cleanup);
  const database = path.join(root, "sessions.db");
  const dsn = path.join(root, "dsn");
  await writeFile(dsn, `sqlite://${database}`, { mode: 0o600 });
  const steps: { id: number; step: string; line?: string }[] = [];
  const answers = new Map<number, (said: string) => void>();
  let wake = Promise.withResolvers<void>();
  const { base } = serveStandin(
    cleanup,
    async (url, body) => {
      if (url.pathname !== "/saved-lines") {
        return new Response(messageStream([{ type: "text", text: "Done." }], "msg_saved_lines"), {
          headers: { "content-type": "text/event-stream" },
        });
      }
      if (typeof body.id === "number") answers.get(body.id)?.(String(body.said));
      while (steps.length === 0) await wake.promise;
      return Response.json(steps.shift());
    },
    { idleTimeout: 0 }
  );
  await writeStandinProfile(home, base);
  const plugin = path.join(root, "saved-lines.ts");
  await writeFile(plugin, PLUGIN);
  const rpc = spawnRpc(
    omp,
    {
      extensions: [plugin],
      home,
      workspace,
      sessions,
      env: {
        SAVED_LINES_URL: `${base}/saved-lines`,
        OMP_SESSION_STORAGE: storage,
        ...(storage === "sql"
          ? { OMP_SESSION_SQL_DSN_FILE: dsn, OMP_SESSION_SQL_CREATE_TABLE: "1" }
          : {}),
      },
      onFrame: () => undefined,
    },
    cleanup
  );
  let asked = 0;
  const session: Session = {
    sessions,
    ask(step, line) {
      const id = ++asked;
      const said = Promise.withResolvers<string>();
      answers.set(id, said.resolve);
      steps.push({ id, step, line });
      wake.resolve();
      wake = Promise.withResolvers<void>();
      return settled(`Oh My Pi to answer ${step}`, Promise.race([said.promise, rpc.closed]));
    },
  };
  return { database, session };
}

function copiesIn(file: string, line: string): number {
  const database = new Database(file, { readonly: true });
  try {
    const stored = ["omp_session_files", "omp_session_files_parts"].flatMap((table) =>
      database
        .query<{ content: string }, []>(`select cast(content as text) as content from ${table}`)
        .all()
    );
    return stored
      .map(({ content }) => content.split(`"${line}"`).length - 1)
      .reduce((a, b) => a + b, 0);
  } finally {
    database.close();
  }
}

test.skipIf(binary === undefined && !onActions)(
  "the pinned Oh My Pi says that a session's lines are saved only once its database holds them",
  async () => {
    if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { database, session } = await startSession(binary, "sql");
    expect(await session.ask("start")).toBe("function");
    expect(await session.ask("save", "first line")).toBe("saved");
    expect(copiesIn(database, "first line")).toBe(1);

    const writer = new Database(database);
    cleanup.push(async () => writer.close());
    writer.run("begin immediate");
    const held = session.ask("save", "second line");
    const early = await Promise.race([
      held,
      span(
        8_000,
        "a wait that stays open while the database takes no write has no end to wait for"
      ).then(() => "open"),
    ]);
    expect(copiesIn(database, "second line")).toBe(0);
    expect(early).toMatch(/^(open|rejected: )/);

    writer.run("rollback");
    await held;
    expect(await session.ask("confirm")).toBe("saved");
    expect(copiesIn(database, "second line")).toBe(1);
  }
);

test.skipIf(binary === undefined && !onActions)(
  "the pinned Oh My Pi has nothing to wait for once a session's lines are in its local file",
  async () => {
    if (binary === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
    const { session } = await startSession(binary, "file");
    expect(await session.ask("start")).toBe("function");
    expect(await session.ask("save", "first line")).toBe("saved at once");
    const files = (await readdir(session.sessions, { recursive: true })).filter((name) =>
      name.endsWith(".jsonl")
    );
    expect(files).toHaveLength(1);
    const journal = await readFile(path.join(session.sessions, files[0] ?? ""), "utf8");
    expect(journal.split('"first line"')).toHaveLength(2);
  }
);
