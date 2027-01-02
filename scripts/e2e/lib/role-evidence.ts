import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

async function comments(origin: string, headerFile: string, issue: string) {
  const base = new URL(origin);
  if (
    base.protocol !== "http:" ||
    base.hostname !== "127.0.0.1" ||
    !/^SN[A-Z0-9]{8}-[1-9]\d*$/.test(issue)
  ) {
    throw new Error("comments require the single-node loopback Dispatch and its test issue");
  }
  const headers = readFileSync(headerFile, "utf8").trimEnd();
  if (!/^Authorization: Bearer [^\s]+$/.test(headers)) throw new Error("invalid rig bearer header");
  const rows: unknown[] = [];
  for (;;) {
    const url = new URL(`/api/v2/issues/${issue}/comments`, base.origin);
    url.search = new URLSearchParams({ limit: "200", offset: String(rows.length) }).toString();
    const response = await fetch(url, {
      headers: { Authorization: headers.slice("Authorization: ".length) },
      redirect: "error",
      signal: AbortSignal.timeout(20_000),
    });
    if (!response.ok) throw new Error(`Dispatch comments answered HTTP ${response.status}`);
    const page = await response.json();
    if (
      !Array.isArray(page.items) ||
      !Number.isSafeInteger(page.total) ||
      page.offset !== rows.length
    ) {
      throw new Error("Dispatch comments answered with an invalid page");
    }
    rows.push(...page.items);
    if (rows.length === page.total) break;
    if (rows.length > page.total || page.items.length === 0)
      throw new Error("Dispatch comments pagination did not complete");
  }
  console.log(JSON.stringify(rows));
}

function turns(path: string, session: string, out: string) {
  if (!/^[a-zA-Z0-9_-]+$/.test(session)) throw new Error("invalid session identifier");
  const text = readFileSync(path, "utf8");
  const lines = text
    .slice(0, text.lastIndexOf("\n") + 1)
    .trimEnd()
    .split("\n");
  const entries = lines.map((line) => JSON.parse(line));
  const header = entries.find((entry) => entry?.type !== "title");
  if (header?.type !== "session" || header.id !== session) {
    throw new Error(`rig session file does not identify launch session ${session}`);
  }
  const prompt = entries.filter((entry) => entry.message?.role === "user");
  if (prompt.length === 0) throw new Error(`rig session ${session} has no delivered user message`);
  writeFileSync(join(out, `${session}.jsonl`), `${lines.join("\n")}\n`, {
    flag: "wx",
    mode: 0o600,
  });
  writeFileSync(join(out, `${session}.prompt.json`), JSON.stringify(prompt, null, 2), {
    flag: "wx",
    mode: 0o600,
  });
}

const [mode, first, second, third] = process.argv.slice(2);
if (!first || !second || !third)
  throw new Error("usage: role-evidence.ts comments ORIGIN HEADER ISSUE | turns PATH SESSION OUT");
if (mode === "comments") await comments(first, second, third);
else if (mode === "turns") turns(first, second, third);
else throw new Error(`unknown evidence operation ${mode}`);
