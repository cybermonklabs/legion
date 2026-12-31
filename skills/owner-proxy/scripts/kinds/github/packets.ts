import { mkdtemp, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { requestBinding } from "../../lib/request-binding.ts";
import type { WorkItem } from "../registry.ts";

export interface ArgumentEntry {
  source: string;
  id: string;
  field: string;
  text: string;
}

export async function writeGitHubPackets(
  work: WorkItem,
  facts: Record<string, unknown> & { evidence: unknown[] },
  entries: readonly ArgumentEntry[],
  decisionIssue?: string
): Promise<string> {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-github-"));
  const binding = requestBinding(work);
  const item = {
    ...binding,
    id: work.item,
    observed_at: work.observed_at,
    observation_source: work.observation_source,
    issue: decisionIssue,
    repository: new URL(work.item).pathname.split("/").slice(1, 3).join("/"),
  };
  const withheld = entries.map(({ source, id, field }) => ({ source, id, field }));
  const argument = entries.map(({ text }) => text).join("\n\n");
  await Promise.all([
    writeFile(join(directory, "facts.json"), JSON.stringify({ item, facts, withheld }), {
      mode: 0o600,
      flag: "wx",
    }),
    writeFile(join(directory, "argument.json"), JSON.stringify({ binding, argument, entries }), {
      mode: 0o600,
      flag: "wx",
    }),
  ]);
  return directory;
}
