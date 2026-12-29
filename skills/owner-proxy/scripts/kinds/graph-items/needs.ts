import { readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { field, isStrings } from "../../lib/json.ts";
import { MAX_NEEDED_ISSUES, type Search } from "./answer.ts";
import { type DispatchRead, knownIssueKeys } from "./packet.ts";
import { issueText } from "./packet-text.ts";

export const SEARCH_BYTES = 8_000;

export type DispatchSearch = (
  query: string,
  project: string | null
) => Promise<{ ok: boolean; text: string }>;

export interface NeedsDeps {
  search: DispatchSearch;
  read: DispatchRead;
  projects: ReadonlySet<string>;
}

async function addPacketStatus(dir: string, skipped: string[], cut: string[]): Promise<void> {
  if (skipped.length === 0 && cut.length === 0) return;
  const path = join(dir, "packet-status.json");
  const status: unknown = JSON.parse(await readFile(path, "utf8"));
  const before = { skipped: field(status, "skipped"), cut: field(status, "cut") };
  if (!isStrings(before.skipped) || !isStrings(before.cut)) {
    throw new Error(`${path} holds no skipped and cut lists`);
  }
  await writeFile(
    path,
    `${JSON.stringify({ skipped: [...before.skipped, ...skipped], cut: [...before.cut, ...cut] }, null, 2)}\n`
  );
}

function firstLine(text: string): string {
  return text.trim().split("\n")[0] as string;
}

export async function serveNeeds(
  searches: readonly Search[],
  issues: readonly string[],
  dir: string,
  deps: NeedsDeps
): Promise<void> {
  const skipped: string[] = [];
  const cut: string[] = [];
  const discovered: string[] = [];
  for (const [i, search] of searches.entries()) {
    const project =
      search.project !== null && deps.projects.has(search.project) ? search.project : null;
    const r = await deps.search(search.query, project);
    const name = `search-${i + 1}.md`;
    if (!r.ok) skipped.push(`${name}: ${firstLine(r.text)}`);
    if (r.ok && r.text.length > SEARCH_BYTES) {
      cut.push(`${name}: only its first ${SEARCH_BYTES} characters`);
    }
    const text = r.ok ? r.text.slice(0, SEARCH_BYTES) : `error: ${r.text}`;
    await writeFile(
      join(dir, name),
      `# dispatch search ${search.query}${project === null ? "" : ` (project ${project})`}\n\n${text}\n`
    );
    if (r.ok) discovered.push(...(r.text.match(/\b[A-Z][A-Z0-9]*-\d+\b/g) ?? []));
  }
  const keys = knownIssueKeys(
    [...new Set([...issues, ...discovered])],
    deps.projects,
    MAX_NEEDED_ISSUES
  );
  for (const key of keys) {
    const r = await deps.read(key);
    if (!r.ok) skipped.push(`dispatch ${key}: ${firstLine(r.text)}`);
    await writeFile(
      join(dir, `dispatch-${key}.md`),
      r.ok ? issueText(r.text) : `error: ${firstLine(r.text)}\n`
    );
  }
  await addPacketStatus(dir, skipped, cut);
}
