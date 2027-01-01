import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { field, stringField } from "../../lib/json.ts";
import { requestBinding } from "../../lib/request-binding.ts";
import type { WorkItem } from "../registry.ts";

export interface ArgumentEntry {
  source: string;
  id: string;
  field: string;
  text: string;
}

function repositoryFromItem(item: string): string {
  return new URL(item).pathname.split("/").slice(1, 3).join("/");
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
    repository: repositoryFromItem(work.item),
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

export async function withGitHubResumePacket<T>(
  item: string,
  source: string,
  resume: (readPacket: () => Promise<string>) => Promise<T>
): Promise<T> {
  let directory: string | undefined;
  try {
    return await resume(async () => {
      const facts = await readFile(join(source, "facts.json"), "utf8");
      const repository = stringField(field(JSON.parse(facts), "item"), "repository");
      if (
        !/^[\w.-]+\/[\w.-]+$/.test(repository) ||
        repository.toLowerCase() !== repositoryFromItem(item).toLowerCase()
      ) {
        throw new Error("The facts packet does not bind to the work item's GitHub repository");
      }
      const argument = await readFile(join(source, "argument.json"), "utf8");
      directory = await mkdtemp(join(tmpdir(), "owner-proxy-github-resume-"));
      await writeFile(join(directory, "facts.json"), facts, { mode: 0o600 });
      await writeFile(join(directory, "argument.json"), argument, { mode: 0o600 });
      return directory;
    });
  } finally {
    if (directory) await rm(directory, { recursive: true, force: true });
  }
}
