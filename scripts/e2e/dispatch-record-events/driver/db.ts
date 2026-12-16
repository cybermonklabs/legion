// The run's database, read and written through psql. The driver connects to the run's own
// database (ACC_DATABASE_NAME) on the server the caller's postgres:// URL names
// (ACC_DATABASE_URL). psql takes that URL without its password as its argument and the password
// in PGPASSWORD, so no process's arguments hold it: splitDatabaseUrl splits the URL as libpq reads
// it, and refuses a URL whose password it could not take out.
import { splitDatabaseUrl, withDatabase } from "../../../../packages/dispatch/e2e/pg-url";
import type { Json } from "./http";
import { options } from "./options";

export async function sql(statement: string): Promise<string> {
  const { url, password } = splitDatabaseUrl(
    withDatabase(options.databaseUrl, options.databaseName)
  );
  const child = Bun.spawn(
    ["psql", url, "-X", "-q", "-v", "ON_ERROR_STOP=1", "-tA", "-c", statement],
    {
      env: password === undefined ? process.env : { ...process.env, PGPASSWORD: password },
      stderr: "pipe",
      stdout: "pipe",
    }
  );
  const [out, err, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) throw new Error(`psql: ${err.trim()}`);
  return out.trim();
}

export async function sqlJson(statement: string): Promise<Json[]> {
  return JSON.parse(
    (await sql(`select coalesce(json_agg(t), '[]') from (${statement}) t`)) || "[]"
  );
}

export const recordRows = (afterId: number) =>
  sqlJson(
    `select id, type, issue_key, created_at, published_at, published_destinations from events where type in ('step.recorded', 'plan.recorded') and id > ${afterId} order by id`
  );

export async function outboxHolder(): Promise<string> {
  return sql(
    `select coalesce((select holder::text from duty_holds where name = 'dispatch-outbox' and expires_at > now()), '')`
  );
}
