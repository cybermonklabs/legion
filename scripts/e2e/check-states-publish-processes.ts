import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

export interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

export interface DispatchSession {
  readonly url: string;
  readonly session: string;
  readonly token: string;
}

const dispatchCommand = join(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts");

export function dispatchRunner(
  target: DispatchSession
): (argv: readonly string[], stdin?: string) => Promise<DispatchRun> {
  return async (argv, stdin) => {
    const home = mkdtempSync(join(tmpdir(), "check-states-publish-cli-"));
    try {
      const child = Bun.spawn([process.execPath, dispatchCommand, ...argv], {
        env: {
          DISPATCH_HOST: "omp",
          DISPATCH_SESSION_ID: target.session,
          DISPATCH_TOKEN: target.token,
          DISPATCH_URL: target.url,
          HOME: home,
          PATH: process.env.PATH ?? "",
        },
        stderr: "pipe",
        stdin: stdin === undefined ? "ignore" : new Blob([stdin]),
        stdout: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, stderr, stdout };
    } finally {
      rmSync(home, { force: true, recursive: true });
    }
  };
}

export function commandText(argv: readonly string[]): string {
  return `dispatch ${argv.join(" ")}`;
}

export function printed(run: DispatchRun): string {
  return `stdout ${JSON.stringify(run.stdout.trim())}, stderr ${JSON.stringify(run.stderr.trim())}`;
}

export interface Stored {
  readonly repo: string;
  readonly state: string;
  readonly reason: string;
  readonly roles: string[];
  readonly event_seq: number;
  readonly pull_requests: number[] | null;
  readonly set_event_seq: number | null;
}

export interface HeldLease {
  run(statements: string): Promise<void>;
  release(): Promise<void>;
}

export interface RunDatabase {
  sql(statement: string): Promise<string>;
  storedState(check: string, head: string): Promise<Stored | undefined>;
  owedMarks(): Promise<number>;
  eventSeq(id: number): Promise<number | undefined>;
  checkStatesSerial(): Promise<number>;
  holdSettlerLease(): Promise<HeldLease>;
}

export interface RunDatabaseOptions {
  readonly url: string;
  readonly issue: string;
  readonly pollMs: number;
  readonly note: (line: string) => void;
}

const leaseNamespace = 0x4c4f4f50;

const leaseHolderName = "check-states-publish-lease";

export function runDatabase(options: RunDatabaseOptions): RunDatabase {
  const { issue, note, pollMs, url } = options;
  const settlerLease = `check-states:${issue}`;
  const leaseHeldQuery = `select count(*) from pg_locks l join pg_stat_activity a on a.pid = l.pid
  where l.locktype = 'advisory' and l.granted and l.objsubid = 2
    and l.database = (select oid from pg_database where datname = current_database())
    and l.classid = ${leaseNamespace}::oid and l.objid = hashtext('${settlerLease}')::oid
    and a.application_name = '${leaseHolderName}'`;

  async function sql(statement: string): Promise<string> {
    const child = Bun.spawn(
      ["psql", url, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement],
      { stderr: "pipe", stdout: "pipe" }
    );
    const [code, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    if (code !== 0) throw new Error(`psql exited ${code}: ${stderr.trim()}`);
    return stdout.trim();
  }

  async function storedState(check: string, head: string): Promise<Stored | undefined> {
    const rows = await sql(`select json_build_object('repo', s.repo, 'state', s.state,
      'reason', s.reason, 'roles', s.roles, 'event_seq', s.event_seq, 'pull_requests', t.pull_requests,
      'set_event_seq', t.event_seq)
    from check_states s left join check_state_sets t
      on t.issue_key = s.issue_key and t.repo = s.repo and t.head_sha = s.head_sha
    where s.issue_key = '${issue}' and s.head_sha = '${head}' and s.check_block_id = '${check}'`);
    if (rows === "") return undefined;
    const lines = rows.split("\n");
    if (lines.length !== 1) {
      throw new Error(
        `check_states holds ${lines.length} rows of ${check} at ${head.slice(0, 12)}, want 1: ${rows}`
      );
    }
    return JSON.parse(lines[0] as string) as Stored;
  }

  async function owedMarks(): Promise<number> {
    return Number(await sql(`select count(*) from check_states_owed where issue_key = '${issue}'`));
  }

  async function eventSeq(id: number): Promise<number | undefined> {
    if (!Number.isSafeInteger(id)) throw new Error(`${id} is no event id`);
    const seq = await sql(`select seq from events where id = ${id} and issue_key = '${issue}'`);
    return seq === "" ? undefined : Number(seq);
  }

  async function checkStatesSerial(): Promise<number> {
    return Number(
      await sql(
        `select coalesce((select serial from check_state_serials where issue_key = '${issue}'), 0)`
      )
    );
  }

  async function holdSettlerLease(): Promise<HeldLease> {
    const child = Bun.spawn(["psql", url, "-X", "-q", "-v", "ON_ERROR_STOP=1"], {
      env: { ...process.env, PGAPPNAME: leaseHolderName },
      stderr: "pipe",
      stdin: "pipe",
      stdout: "pipe",
    });
    let output = "";
    const reader = child.stdout.getReader();
    const decoder = new TextDecoder();
    void (async () => {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) return;
        output += decoder.decode(value, { stream: true });
      }
    })();
    child.stdin.write(`select pg_advisory_lock(${leaseNamespace}, hashtext('${settlerLease}'));\n`);
    await child.stdin.flush();
    const deadline = Date.now() + 10_000;
    while ((await sql(leaseHeldQuery)) !== "1") {
      if (child.exitCode !== null) {
        throw new Error(
          `psql ended before it held ${settlerLease}: ${await new Response(child.stderr).text()}`
        );
      }
      if (Date.now() >= deadline) {
        child.kill();
        throw new Error(`the driver's psql session does not hold ${settlerLease} after 10 s`);
      }
      await Bun.sleep(pollMs);
    }
    note(`holding the settler's lease ${settlerLease} on a psql session of the driver's own`);
    let runs = 0;
    let released = false;
    return {
      async run(statements) {
        runs++;
        const ran = `${leaseHolderName} ran ${runs}\n`;
        child.stdin.write(`${statements}\n\\echo ${ran}`);
        await child.stdin.flush();
        const ranBy = Date.now() + 10_000;
        while (!output.includes(ran)) {
          if (child.exitCode !== null) {
            throw new Error(
              `psql exited ${child.exitCode} before it ran the statements on the lease's session: ${await new Response(child.stderr).text()}`
            );
          }
          if (Date.now() >= ranBy) {
            throw new Error("psql has not run the statements on the lease's session after 10 s");
          }
          await Bun.sleep(pollMs);
        }
      },
      async release() {
        if (released) return;
        released = true;
        if (child.exitCode === null) {
          child.stdin.write(
            `select pg_advisory_unlock(${leaseNamespace}, hashtext('${settlerLease}'));\n\\q\n`
          );
          await child.stdin.end();
        }
        const code = await child.exited;
        const left = await sql(leaseHeldQuery);
        note(
          `let the settler's lease go (psql exited ${code}; sessions of the driver holding it: ${left})`
        );
        if (left !== "0") throw new Error(`the driver's psql session still holds ${settlerLease}`);
      },
    };
  }

  return { checkStatesSerial, eventSeq, holdSettlerLease, owedMarks, sql, storedState };
}
