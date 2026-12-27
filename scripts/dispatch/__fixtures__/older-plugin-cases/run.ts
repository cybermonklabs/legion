import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { ownDatabase } from "@legion/test-fixtures/postgres";
import { SQL } from "bun";
import type { Report } from "../../older-plugin-cases/report.ts";
import { DATABASE_VARIABLE } from "../../older-plugin-cases.ts";
import {
  COUNTED_AT,
  commentId,
  makeTables,
  PLANTED,
  plant,
  RELEASE_AT,
  SESSION_LIST,
  SEVEN_DAYS,
  TRANSCRIPTS,
} from "./planted.ts";

const SCRIPT = join(import.meta.dir, "../../older-plugin-cases.ts");

async function count(url: string, args: readonly string[]): Promise<string> {
  const child = Bun.spawn([process.execPath, SCRIPT, ...args], {
    env: { ...process.env, [DATABASE_VARIABLE]: url },
    stdout: "pipe",
    stderr: "inherit",
  });
  const [stdout, code] = await Promise.all([new Response(child.stdout).text(), child.exited]);
  if (code !== 0) throw new Error(`older-plugin-cases.ts exited ${code}`);
  return stdout;
}

function verdicts(report: Report): { readonly name: string; readonly passed: boolean }[] {
  return PLANTED.map(({ name, session, outcome, list, before }) => {
    const window = before ? report.before : report.after;
    const found = window?.pairs.find(
      (pair) => pair.commentId === commentId(name) && pair.sessionId === session
    );
    return { name, passed: found?.outcome === outcome && found.list === list };
  });
}

const database = await ownDatabase("older_plugin_cases");
const scratch = await mkdtemp(join(tmpdir(), "older-plugin-cases-"));
try {
  const sql = new SQL(database.url, { max: 1 });
  try {
    await makeTables(sql, "after");
    await plant(sql);
  } finally {
    await sql.close();
  }
  const sessions = join(scratch, "sessions.json");
  const transcripts = join(scratch, "transcripts.json");
  await writeFile(sessions, JSON.stringify({ sessions: SESSION_LIST }));
  await writeFile(transcripts, JSON.stringify(TRANSCRIPTS));
  const args = [
    ...["--release-at", RELEASE_AT, "--from", SEVEN_DAYS.from, "--to", SEVEN_DAYS.to],
    ...["--counted-at", COUNTED_AT, "--transcripts", transcripts],
    ...["--sessions-attached", sessions, "--sessions-now", sessions],
  ];
  console.log(await count(database.url, args));
  const rows = verdicts(JSON.parse(await count(database.url, [...args, "--json"])));
  for (const { name, passed } of rows) console.log(`${passed ? "pass" : "FAIL"} ${name}`);
  if (rows.some(({ passed }) => !passed)) process.exitCode = 1;
} finally {
  await database.drop();
  await rm(scratch, { recursive: true });
}
