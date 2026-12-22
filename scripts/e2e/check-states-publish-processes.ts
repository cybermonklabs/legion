// The child processes of check-states-publish.ts, the driver of check-states-publish.sh: psql on
// the run's own database, which reads what the check states settler stored and holds the settler's
// lease of the run's issue as another process's settle holds it, writing on that lease's own
// session what such a settle writes, and this checkout's `dispatch` command
// (packages/envoy-client/bin/dispatch.ts), run as the run's session.
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

/** What one run of the `dispatch` command answered: its exit code and what it printed. */
export interface DispatchRun {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

/** The server a run of the `dispatch` command calls, and the session it acts as: the session's id
 *  and its agent token. */
export interface DispatchSession {
  readonly url: string;
  readonly session: string;
  readonly token: string;
}

/** This checkout's `dispatch` command. */
const dispatchCommand = join(import.meta.dir, "../../packages/envoy-client/bin/dispatch.ts");

/** The runner of the `dispatch` command against `target`'s server as its session: it runs the
 *  command with `argv`, with `stdin` on its standard input, and answers its exit code and what it
 *  printed, whatever the code. Each run gets a home of its own and the variables that name its
 *  host, its session and the server, so no envoy.json, token file or session state of the caller's
 *  is read. */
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

/** The command line `dispatch` with `argv`, as a FAIL line names it. */
export function commandText(argv: readonly string[]): string {
  return `dispatch ${argv.join(" ")}`;
}

/** What a run printed, as one FAIL line carries it. */
export function printed(run: DispatchRun): string {
  return `stdout ${JSON.stringify(run.stdout.trim())}, stderr ${JSON.stringify(run.stderr.trim())}`;
}

/** What the settler stored of a check at a head: its row of check_states, and the pull requests
 *  and the event_seq of the row of check_state_sets at that head (null where there is no such
 *  row). */
export interface Stored {
  readonly repo: string;
  readonly state: string;
  readonly reason: string;
  readonly roles: string[];
  readonly event_seq: number;
  readonly pull_requests: number[] | null;
  readonly set_event_seq: number | null;
}

/** A connection of the driver's own that holds the settler's lease of the issue, as another
 *  process's settle holds it: one psql session, alive until `release`. */
export interface HeldLease {
  /** Runs `statements` on the session that holds the lease, as the settle holding it would, and
   *  answers once psql has run them all. It throws where psql stops on a statement that fails
   *  (ON_ERROR_STOP), which ends the session and so lets the lease go. */
  run(statements: string): Promise<void>;
  release(): Promise<void>;
}

/** The run's own database, as the driver reads and locks it with psql. */
export interface RunDatabase {
  /** Runs one statement and answers what psql printed, rows bare and columns separated by `|`
   *  (`-tA`). */
  sql(statement: string): Promise<string>;
  /** The state of `check` at `head` of the issue as the settler stored it; undefined where
   *  nothing is stored. */
  storedState(check: string, head: string): Promise<Stored | undefined>;
  /** How many marks of check_states_owed the issue holds, due or not. */
  owedMarks(): Promise<number>;
  /** The seq of the event `id` in the issue's log; undefined where the issue holds no such event. */
  eventSeq(id: number): Promise<number | undefined>;
  /** The issue's check states serial: how many check.state_changed events it holds, 0 for none. */
  checkStatesSerial(): Promise<number>;
  /** Takes the settler's lease of the issue on a psql session of its own (holdSettlerLease). */
  holdSettlerLease(): Promise<HeldLease>;
}

/** What the run's database is reached by and read for: its DSN, the run's issue, how long a wait
 *  sleeps between its reads, and where a line of what the driver did is printed. */
export interface RunDatabaseOptions {
  readonly url: string;
  readonly issue: string;
  readonly pollMs: number;
  readonly note: (line: string) => void;
}

/** duty.Exclusive's lease, a session-level two-key advisory lock: the namespace "LOOP"
 *  (duty's leaseNamespace, 0x4C4F4F50) and the hashtext of the lease's name, which for a settle
 *  of an issue is "check-states:" and the issue's key (api's checkStatesLeasePrefix). */
const leaseNamespace = 0x4c4f4f50;

/** The application_name of the connection that holds the settler's lease, by which the lock's
 *  holder is told from a settle's own lease connection in pg_locks. */
const leaseHolderName = "check-states-publish-lease";

/** The run's own database at `options.url`, for the run's issue `options.issue`. */
export function runDatabase(options: RunDatabaseOptions): RunDatabase {
  const { issue, note, pollMs, url } = options;
  const settlerLease = `check-states:${issue}`;
  /** How many sessions named `leaseHolderName` hold the settler's lease of the issue in the run's
   *  own database, which is the lock duty's leaseHeld reads (pg_locks' objsubid 2 for a two-key
   *  advisory lock). pg_locks shows every database of the server, and an advisory lock is a
   *  database's own, so a run beside this one on the same server, in a database of its own, is not
   *  counted. */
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

  /** Takes the settler's lease of the issue on a psql session of its own and answers once
   *  pg_locks shows that session holding it. It takes the lock with pg_advisory_lock, the waiting
   *  form of the pg_try_advisory_lock a settle takes, so a settle running at that moment ends
   *  first and the session holds the lease the moment it is free. The hold is read from pg_locks,
   *  by the session's application_name, since psql prints nothing of a lock it took. A run of
   *  statements on the session ends with a line psql echoes once it has run them, which the
   *  driver reads from the session's output: a reader on another connection cannot tell a
   *  transaction psql has yet to commit from one it never sent. */
  async function holdSettlerLease(): Promise<HeldLease> {
    const child = Bun.spawn(["psql", url, "-X", "-q", "-v", "ON_ERROR_STOP=1"], {
      env: { ...process.env, PGAPPNAME: leaseHolderName },
      stderr: "pipe",
      stdin: "pipe",
      stdout: "pipe",
    });
    // Read whatever psql prints as it prints it, so a full pipe never stalls the session.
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
