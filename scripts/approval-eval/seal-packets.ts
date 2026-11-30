import { join } from "node:path";
import { parseArgs } from "node:util";
import { z } from "zod";
import { outDirectory, pool, readCorpus } from "./corpus-io";
import {
  BlindInput,
  cachedCliSource,
  corpusFromIssues,
  fetchPrinciplesHistory,
  GithubRecord,
  type HistoricalEvent,
  originalFraming,
  packetDatingControl,
  packetText,
  readIssueEvents,
  sealPacket,
} from "./owner-evidence";

export function historicalPullRequestDescription(
  pr: { title: string; body: string | null; created_at: string; updated_at: string },
  before: string
): string {
  if (Date.parse(pr.created_at) >= Date.parse(before))
    throw new Error("Pull request did not exist before the cut");
  return Date.parse(pr.updated_at) < Date.parse(before)
    ? `${pr.title}\n${pr.body ?? ""}`
    : "Title and description: use the pre-cut request quoted in the issue record; live metadata has later edits.";
}

async function githubAt(url: string, before: string): Promise<GithubRecord> {
  const match = /^https:\/\/github.com\/([^/]+\/[^/]+)\/pull\/(\d+)/.exec(url);
  if (!match) throw new Error("Not a pull-request URL");
  const route = `repos/${match[1]}/pulls/${match[2]}`;
  const read = async (path: string, diff = false) => {
    const child = Bun.spawn({
      cmd: ["gh", "api", path, ...(diff ? ["-H", "Accept: application/vnd.github.diff"] : [])],
      stdout: "pipe",
      stderr: "pipe",
    });
    const [text, error, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    if (code !== 0) throw new Error(`GitHub read failed: ${error.trim()}`);
    return text;
  };
  const pr = z
    .object({
      title: z.string(),
      body: z.string().nullable(),
      head: z.object({ sha: z.string() }),
      updated_at: z.string(),
      created_at: z.string(),
    })
    .parse(JSON.parse(await read(route)));
  const commits = z
    .array(
      z.object({ sha: z.string(), commit: z.object({ committer: z.object({ date: z.string() }) }) })
    )
    .parse(JSON.parse(await read(`${route}/commits?per_page=100`)));
  if (commits.length >= 100)
    throw new Error(
      "Pull request has a full commit page; supply a verified historical GitHub component"
    );
  const beforeCommits = commits.filter(
    (commit) => Date.parse(commit.commit.committer.date) < Date.parse(before)
  );
  const head = beforeCommits.at(-1);
  if (!head || head.sha !== pr.head.sha)
    throw new Error(
      "Current pull-request head is not its provable pre-cut head; supply the historical description and diff"
    );
  const description = historicalPullRequestDescription(pr, before);
  const text = `Pull request ${url}\nHead at the cut: ${head.sha}\n${description}\n\nDiff at ${head.sha}:\n${await read(route, true)}`;
  return { at: head.commit.committer.date, head: head.sha, text, source: url };
}

export async function runSealPackets(argv: string[]): Promise<number> {
  const { values } = parseArgs({
    args: argv,
    options: {
      cases: { type: "string" },
      framing: { type: "string" },
      out: { type: "string" },
      person: { type: "string" },
      "owner-github": { type: "string" },
      corpus: { type: "string" },
      "principles-path": { type: "string" },
      manual: { type: "string" },
      "source-cache": { type: "string" },
      "case-ids": { type: "string" },
    },
  });
  if (
    !values.cases ||
    !values.framing ||
    !values.out ||
    !values.person ||
    !values["principles-path"]
  )
    throw new Error("--cases, --framing, --out, --person and --principles-path are required");
  if (!values.corpus && !values["case-ids"])
    throw new Error(
      "Full packet sealing requires --corpus with the owner's full build-corpus output"
    );
  const out = await outDirectory(values.out);
  const all = z.array(BlindInput).parse(await Bun.file(values.cases).json());
  const tests = z
    .array(z.object({ task: z.string() }))
    .parse(await Bun.file(values.framing).json());
  const source = await cachedCliSource(values["source-cache"] ?? join(out, "source-cache"));
  const issueMap = new Map<string, HistoricalEvent[]>();
  const issues = [
    ...new Set(all.flatMap((item) => /\b[A-Z][A-Z0-9]+-\d+\b/.exec(item.item)?.[0] ?? [])),
  ];
  await pool(issues, 4, async (issue) => {
    issueMap.set(issue, await readIssueEvents(source, issue));
    console.log(`Read ${issue}: ${issueMap.get(issue)?.length} events`);
  });
  const corpus = values.corpus
    ? (await readCorpus(values.corpus)).rows
    : await corpusFromIssues(join(out, "issue-scope-corpus"), issueMap, values.person);
  const history = await fetchPrinciplesHistory(
    source,
    values["principles-path"],
    all.map((item) => item.t)
  );
  await Bun.write(join(out, "principles-history.json"), JSON.stringify(history, null, 2));
  const selected = values["case-ids"]?.split(",") ?? all.map((item) => item.id);
  if (
    new Set(selected).size !== selected.length ||
    selected.some((id) => !all.some((item) => item.id === id))
  )
    throw new Error("Unknown or repeated case id");
  const manifest = [];
  for (const item of all.filter((item) => selected.includes(item.id))) {
    const issue = /\b[A-Z][A-Z0-9]+-\d+\b/.exec(item.item)?.[0];
    if (!issue) throw new Error(`No issue record named for ${item.id}`);
    const events = issueMap.get(issue) ?? [];
    let github: GithubRecord | undefined;
    const manual: string[] = [];
    const url = /https:\/\/github.com\/[^/]+\/[^/]+\/pull\/\d+/.exec(item.item)?.[0];
    if (url) {
      const file = values.manual ? Bun.file(join(values.manual, `${item.id}-github.json`)) : null;
      if (file && (await file.exists())) {
        github = GithubRecord.parse(await file.json());
        manual.push(`Historical GitHub component: ${github.source}`);
      } else github = await githubAt(url, item.t);
    }
    const spec = /\bspec v(\d+)\b/.exec(item.item);
    if (spec && !/\/ask\//.test(item.item)) {
      const artifacts = z
        .array(z.object({ id: z.string(), primary: z.boolean().optional(), name: z.string() }))
        .parse(await source.read(`/api/v1/issues/${issue}/artifacts`));
      const artifact = artifacts.find(
        (value) => value.primary || /^spec(?:\.md)?$/.test(value.name)
      );
      if (!artifact) throw new Error(`No spec artifact for ${item.id}`);
      const version = z
        .object({ created_at: z.iso.datetime({ offset: true }) })
        .parse(await source.read(`/api/v1/artifacts/${artifact.id}/versions/${Number(spec[1])}`));
      events.push({
        id: 0,
        issue_key: issue,
        project: issue.split("-")[0],
        seq: 0,
        type: "sealed.document-item",
        actor: null,
        created_at: version.created_at,
        payload: {
          id: `sealed-${item.id}`,
          question: item.item,
          kind: "approval",
          approval: {
            documents: [
              {
                artifact_id: artifact.id,
                name: artifact.name,
                requested_version: Number(spec[1]),
                version: Number(spec[1]),
              },
            ],
          },
        },
      });
      manual.push(
        "Mapped the original document-only framing to its explicitly named version; body fetched by replay machinery"
      );
    }
    const options = {
      item,
      framing: originalFraming(item, tests),
      events,
      corpus,
      history,
      source,
      cache: join(out, "evidence"),
      person: values.person,
      ownerGithub: values["owner-github"],
      github,
      manual,
    };
    const packet = await sealPacket(options);
    await Bun.write(join(out, `${item.id}.json`), JSON.stringify(packet, null, 2));
    await Bun.write(join(out, `${item.id}.md`), packetText(packet));
    const uncut = await sealPacket({
      ...options,
      cache: join(out, "negative-control-evidence"),
      datingRule: false,
    });
    let control: ReturnType<typeof packetDatingControl> | null = null;
    try {
      control = packetDatingControl(packet, uncut);
    } catch (error) {
      if (!(error instanceof Error) || !error.message.startsWith("No later owner decision"))
        throw error;
    }
    await Bun.write(
      join(out, `${item.id}-negative-control.json`),
      JSON.stringify(control, null, 2)
    );
    manifest.push({
      id: item.id,
      at: item.t,
      newestAt: packet.newestAt,
      counts: packet.counts,
      size: packet.size,
      fileBytes: Buffer.byteLength(JSON.stringify(packet, null, 2)),
      principlesVersion: packet.principles.version,
      manual,
      control,
    });
    console.log(
      `${item.id}: ${packet.size.bytes} model-input bytes; ${packet.size.estimatedTokens} estimated tokens; ${JSON.stringify(packet.counts)}; principles v${packet.principles.version ?? "none"}; newest ${packet.newestAt} < ${item.t}; control ${control ? `${control.source} at ${control.laterAt}: ${control.text}` : "no later owner decision in this issue"}`
    );
  }
  await Bun.write(join(out, "manifest.json"), JSON.stringify(manifest, null, 2));
  if (manifest.every((item) => item.counts.principles === 0))
    console.warn("WARNING: every sealed packet has zero principles entries");
  if (manifest.every((item) => !item.control))
    throw new Error("Dating negative control failed: no later owner decision was exposed");
  return 0;
}
if (import.meta.main) {
  try {
    process.exit(await runSealPackets(Bun.argv.slice(2)));
  } catch (error) {
    console.error(error instanceof Error ? error.message : "Packet build failed");
    process.exit(2);
  }
}
