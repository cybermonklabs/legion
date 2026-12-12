// database.ts - the one database connection of the production reads (production.ts, sizes.ts):
// a read-only statement through production.sh, the database's CPU, and the gate each read passes.
import { readFileSync, rmSync } from "node:fs";
import { join } from "node:path";
import type { Subprocess } from "bun";

/** The statement passed the login's statement timeout (SQLSTATE 57014). */
export class StatementTimeout extends Error {
  override name = "StatementTimeout";
}

/** The statement failed otherwise; production.sh printed its SQLSTATE alone. */
export class ReadFailed extends Error {
  override name = "ReadFailed";
}

/** One read-only statement through production.sh, which holds the run's only database
 *  connection while it runs: the caller runs one statement at a time. The answer, one row a line
 *  and tab-separated, goes to `answer`, which this reads and removes. `track` is told the running
 *  process, and then undefined, so a signal handler can kill it. */
export async function query(
  answer: string,
  statement: string,
  variables: Record<string, string>,
  track: (process: Subprocess | undefined) => void
): Promise<string[]> {
  const proc = Bun.spawn(
    [
      "bash",
      join(import.meta.dir, "production.sh"),
      answer,
      ...Object.entries(variables).map(([name, value]) => `${name}=${value}`),
    ],
    { stdin: new TextEncoder().encode(statement), stdout: "inherit", stderr: "inherit" }
  );
  track(proc);
  const code = await proc.exited;
  track(undefined);
  if (code === 4) throw new StatementTimeout();
  if (code !== 0) throw new ReadFailed();
  const rows = readFileSync(answer, "utf8").split("\n");
  rmSync(answer, { force: true });
  if (rows.at(-1) === "") rows.pop();
  return rows;
}

/** The database's CPU, in percent: ENGINE_PARITY_CPU_COMMAND's answer where set (the tests'
 *  stub), else the instance's latest cloudsql.googleapis.com/database/cpu/utilization point from
 *  Cloud Monitoring, read with this pod's account. Undefined where it cannot be read. */
export async function databaseCPU(): Promise<number | undefined> {
  const command = process.env.ENGINE_PARITY_CPU_COMMAND;
  if (command) {
    const answer = Bun.spawnSync(["bash", "-c", command], { stdout: "pipe", stderr: "ignore" });
    const value = Number(answer.stdout.toString().trim());
    return answer.exitCode === 0 && Number.isFinite(value) ? value : undefined;
  }
  try {
    const metadata = "http://metadata.google.internal/computeMetadata/v1";
    const token = await fetch(`${metadata}/instance/service-accounts/default/token`, {
      headers: { "Metadata-Flavor": "Google" },
    }).then((response) => response.json() as Promise<{ access_token: string }>);
    const end = new Date();
    const filter =
      'metric.type="cloudsql.googleapis.com/database/cpu/utilization" AND ' +
      'resource.labels.database_id="theorem-agent-infra:dispatch-60a4923"';
    const url = new URL(
      "https://monitoring.googleapis.com/v3/projects/theorem-agent-infra/timeSeries"
    );
    url.searchParams.set("filter", filter);
    url.searchParams.set("interval.startTime", new Date(end.getTime() - 600_000).toISOString());
    url.searchParams.set("interval.endTime", end.toISOString());
    const series = await fetch(url, {
      headers: { Authorization: `Bearer ${token.access_token}` },
    }).then(
      (response) =>
        response.json() as Promise<{
          timeSeries?: { points: { value: { doubleValue: number } }[] }[];
        }>
    );
    const latest = series.timeSeries?.[0]?.points?.[0]?.value.doubleValue;
    return latest === undefined ? undefined : latest * 100;
  } catch {
    return undefined;
  }
}

export const CPU_PAUSE = 80;
export const CPU_STOP = 85;
const PAUSE_MS = 30_000;

/** Returns once the database reads below CPU_PAUSE. While it reads at or above CPU_PAUSE it
 *  waits, 30 seconds at a time; it calls `stop` at CPU_STOP, where the CPU cannot be read, or
 *  where `canWait` refuses the next wait (the invocation's budget). */
export async function gate(
  say: (line: string) => void,
  stop: () => never,
  canWait: (milliseconds: number) => boolean
): Promise<void> {
  for (;;) {
    const cpu = await databaseCPU();
    if (cpu === undefined) {
      say("stopped: the database's CPU could not be read");
      stop();
    }
    if (cpu >= CPU_STOP) {
      say(`stopped: the database reads ${Math.round(cpu)}% CPU, at or above ${CPU_STOP}%`);
      stop();
    }
    if (cpu < CPU_PAUSE) return;
    say(`paused: the database reads ${Math.round(cpu)}% CPU, at or above ${CPU_PAUSE}%`);
    if (!canWait(PAUSE_MS)) stop();
    await Bun.sleep(PAUSE_MS);
  }
}
