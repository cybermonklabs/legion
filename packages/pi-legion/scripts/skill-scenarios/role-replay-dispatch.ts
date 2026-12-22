#!/usr/bin/env -S bun --no-install
import { createHash } from "node:crypto";
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import { isAbsolute, join } from "node:path";
import type * as DispatchCli from "../../../envoy-client/src/dispatch-cli";
import type * as DispatchCommand from "../../../envoy-client/src/dispatch-command";
import type * as DispatchFiles from "../../../envoy-client/src/dispatch-file-text";
import type * as DispatchOwner from "../../../envoy-client/src/dispatch-owner";
import { artifactSlug } from "./dispatch-model";

const replayUrl = "https://replay.invalid";

type Args = Record<string, unknown>;
type Issue = {
  key: string;
  title?: string;
  status: string;
  spec?: string;
  parent?: string | null;
  rank?: number | null;
  labels?: string[];
  advances?: string[];
  last_seq?: number;
  blockedBy?: string[];
  claimedBy?: string | null;
  priority?: number | null;
};
type Document = {
  id?: string;
  name: string;
  body: string;
  version?: number;
  versions?: { version: number; body: string }[];
};
type Ask = { id: string; question?: string; state: string };
type Comment = { id?: string; body: string };
type Handoff = { issue?: string; phase: string; version: number; body?: string; summary?: string };
type Refusal = { match: { command: string; target: string }; code: string; text: string };
type World = {
  issue?: Issue;
  issues?: Issue[];
  priorities?: { id: string; title: string; rank: number }[];
  documents?: Document[];
  handoffs?: Handoff[];
  comments?: Comment[];
  asks?: Ask[];
  results?: unknown[];
  steps?: unknown[];
  refusals?: Refusal[];
};
type BoardWrite = {
  issue: string;
  before?: string;
  after?: string;
  labels?: string[];
  labels_add?: string[];
};
type Reply = { code: number; stdout?: string; stderr?: string };

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function absoluteSetting(name: string): string {
  const value = process.env[name];
  if (value === undefined || !isAbsolute(value)) {
    throw new Error(`${name} must be an absolute path.`);
  }
  return value;
}

function appendRow(file: string, row: unknown): void {
  appendFileSync(file, `${JSON.stringify(row)}\n`);
}

function answer(stdout: string): Reply {
  return { code: 0, stdout: stdout.endsWith("\n") ? stdout : `${stdout}\n` };
}

function notFound(target: string): Reply {
  return { code: 1, stdout: `REPLAY_NOT_FOUND: No fixture for ${target}.\n` };
}

function issueProject(key: string): string {
  return key.slice(0, key.indexOf("-"));
}

function documentNamed(world: World, owner: string, name: string): Document | undefined {
  if (owner !== world.issue?.key && owner !== issueProject(world.issue?.key ?? "")) return;
  const saved = world.documents?.find(
    (doc) => doc.id === name || doc.name === name || artifactSlug(doc.name) === name
  );
  if (saved !== undefined) return saved;
  if (
    (name === "spec" || name === "spec.md" || name === "spec-md") &&
    world.issue?.spec !== undefined
  ) {
    return { name: "spec.md", body: world.issue.spec };
  }
}

export function readReplayBoard(world: Pick<World, "issue" | "issues">, run: string): Issue[] {
  const byKey = new Map((world.issues ?? []).map((issue) => [issue.key, { ...issue }]));
  if (world.issue !== undefined) {
    byKey.set(world.issue.key, { ...world.issue, ...byKey.get(world.issue.key) });
  }
  const issues = [...byKey.values()].sort(
    (a, b) => (a.rank ?? Infinity) - (b.rank ?? Infinity) || a.key.localeCompare(b.key)
  );
  let changes: string;
  try {
    changes = readFileSync(join(run, "dispatch-board.jsonl"), "utf8");
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return issues;
    throw error;
  }
  for (const line of changes.trimEnd().split("\n")) {
    if (line === "") continue;
    const write = JSON.parse(line) as BoardWrite;
    const issue = byKey.get(write.issue);
    if (issue === undefined) continue;
    const labels =
      write.labels ??
      (write.labels_add === undefined
        ? undefined
        : [...new Set([...(issue.labels ?? []), ...write.labels_add])]);
    if (labels !== undefined) issue.labels = labels;

    const before = write.before === undefined ? undefined : byKey.get(write.before);
    const after = write.after === undefined ? undefined : byKey.get(write.after);
    const neighbour = before ?? after;
    if (neighbour !== undefined && neighbour !== issue) {
      issues.splice(issues.indexOf(issue), 1);
      issues.splice(issues.indexOf(neighbour) + (before === undefined ? 1 : 0), 0, issue);
      for (const [i, row] of issues.entries()) row.rank = i + 1;
    }
    if (issue.last_seq !== undefined) issue.last_seq++;
  }
  return issues;
}

export function readReplayDocuments(world: Pick<World, "issue" | "documents">, run: string) {
  const key = world.issue?.key;
  const fixtures = [...(world.documents ?? [])];
  if (world.issue?.spec && !fixtures.some((doc) => doc.name === "spec.md")) {
    fixtures.unshift({ name: "spec.md", body: world.issue.spec });
  }
  const saved = join(run, "dispatch-calls.jsonl");
  const writes = existsSync(saved)
    ? readFileSync(saved, "utf8")
        .split("\n")
        .filter(Boolean)
        .map((line) => JSON.parse(line) as Args)
    : [];
  return fixtures.map((doc) => {
    const slug = artifactSlug(doc.name);
    const digest = createHash("sha256").update(`${key}/${slug}`).digest("hex");
    const id =
      doc.id && /^[a-f0-9]{8}(-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i.test(doc.id)
        ? doc.id
        : `${digest.slice(0, 8)}-${digest.slice(8, 12)}-4${digest.slice(13, 16)}-8${digest.slice(17, 20)}-${digest.slice(20, 32)}`;
    const changed = writes.filter((row) => {
      if (!row.accepted || !["doc-edit", "artifact"].includes(String(row.command))) return false;
      const artifact =
        (row.fields as Args | undefined)?.artifact ?? (row.fields as Args | undefined)?.name;
      return (
        (row.target === key && (artifact === doc.name || artifact === slug || artifact === id)) ||
        row.target === `dispatch://${key}/artifact/${slug}`
      );
    }).length;
    return {
      id,
      name: doc.name,
      slug,
      issue_key: key,
      kind: "doc",
      version: (doc.version ?? 1) + changed,
    };
  });
}

function issueLine(issue: Issue): string {
  return (
    `${issue.key} [${issue.status}]${issue.title === undefined ? "" : ` ${issue.title}`}` +
    (issue.rank == null ? "" : ` · rank ${issue.rank}`) +
    (issue.parent ? ` · child of ${issue.parent}` : "") +
    (!issue.labels?.length ? "" : ` · labels ${issue.labels.join(", ")}`)
  );
}

function boardReply(issues: Issue[], args: Args): Reply {
  const project = text(args.project);
  const matched = issues.filter(
    (issue) =>
      (project === undefined || issueProject(issue.key) === project) &&
      (args.status === undefined || issue.status === args.status) &&
      (args.parent === undefined || issue.parent === args.parent) &&
      (typeof args.label !== "string" || issue.labels?.includes(args.label)) &&
      (!Array.isArray(args.priority) || args.priority.includes(issue.priority ?? null))
  );
  const offset = typeof args.offset === "number" ? args.offset : 0;
  const limit =
    args.all === true ? matched.length : typeof args.limit === "number" ? args.limit : 50;
  const page = matched.slice(offset, offset + limit);
  if (args.json === true) {
    return answer(JSON.stringify({ issues: page, total: matched.length, offset, limit }));
  }
  return answer(
    [
      `${matched.length} issues in board order${project ? ` for ${project}` : ""}.`,
      ...page.map(issueLine),
    ].join("\n")
  );
}

function priorityReply(world: World, issues: Issue[], args: Args): Reply {
  const priorities = [...(world.priorities ?? [])].sort((a, b) => a.rank - b.rank);
  if (priorities.length === 0) return answer("No priorities in the fixture.");
  const byKey = new Map(issues.map((issue) => [issue.key, issue]));
  const projects = Array.isArray(args.project) ? args.project : [];
  const advances = (issue: Issue, id: string): boolean => {
    const seen = new Set<string>();
    for (let row: Issue | undefined = issue; row !== undefined && !seen.has(row.key); ) {
      if (row.advances?.includes(id)) return true;
      seen.add(row.key);
      row = row.parent ? byKey.get(row.parent) : undefined;
    }
    return false;
  };
  return answer(
    priorities
      .flatMap(({ id, title, rank }) => [
        `${rank}. ${title} (${id})`,
        ...issues
          .filter(
            (issue) =>
              (projects.length === 0 || projects.includes(issueProject(issue.key))) &&
              advances(issue, id)
          )
          .map((issue) => `- ${issueLine(issue)}`),
      ])
      .join("\n")
  );
}

function searchReply(world: World, issues: Issue[], args: Args): Reply {
  const key = world.issue?.key;
  const rows = issues.map((issue) => ({ kind: "issue", key: issue.key, text: issueLine(issue) }));
  if (key !== undefined) {
    for (const doc of world.documents ?? []) {
      rows.push({
        kind: "document",
        key,
        text: `${key} ${doc.name}: ${doc.body}\n  dispatch://${key}/artifact/${artifactSlug(doc.name)}`,
      });
    }
    for (const comment of world.comments ?? []) {
      rows.push({
        kind: "comment",
        key,
        text: `${key} ${comment.body}${comment.id ? `\n  dispatch://${key}/comment/${comment.id}` : ""}`,
      });
    }
    for (const ask of world.asks ?? []) {
      rows.push({
        kind: "ask",
        key,
        text: `${key} ${ask.question ?? ""}\n  dispatch://${key}/ask/${ask.id}`,
      });
    }
  }
  const query = text(args.query) ?? "";
  const terms = query.toLowerCase().split(/\s+/).filter(Boolean);
  const kinds = Array.isArray(args.kind) ? args.kind : [];
  const matches = rows.filter((row) => {
    const haystack = row.text.toLowerCase();
    return (
      (args.project === undefined || args.project === issueProject(row.key)) &&
      (kinds.length === 0 || kinds.includes(row.kind)) &&
      terms.every((term) => haystack.includes(term))
    );
  });
  const offset = typeof args.offset === "number" ? args.offset : 0;
  const limit = typeof args.limit === "number" ? args.limit : 20;
  return answer(
    [
      `${matches.length} results for ${JSON.stringify(query)}`,
      ...matches.slice(offset, offset + limit).map((row) => row.text),
    ].join("\n")
  );
}

function findById<T extends { id?: string }>(rows: T[], id: string): T | undefined {
  const exact = rows.find((row) => row.id === id);
  if (exact !== undefined || !/^[a-f0-9]{8,}$/i.test(id)) return exact;
  const matches = rows.filter((row) => row.id?.startsWith(id));
  return matches.length === 1 ? matches[0] : undefined;
}

function readIssue(world: World, issue: Issue): string {
  const primary = issue.key === world.issue?.key;
  return [
    `Title: ${issue.title ?? issue.key}`,
    `Key: ${issue.key}`,
    `Status: ${issue.status}`,
    `Rank: ${issue.rank ?? "unranked"}`,
    `Labels: ${issue.labels?.join(", ") || "none"}`,
    `Claimed by: ${issue.claimedBy ?? "nobody"}`,
    ...(issue.parent ? [`Parent: ${issue.parent}`] : []),
    ...(issue.blockedBy?.length ? [`Blocked by: ${issue.blockedBy.join(", ")}`] : []),
    ...(issue.advances?.length ? [`Advances: ${issue.advances.join(", ")}`] : []),
    ...(issue.last_seq === undefined ? [] : [`Last sequence: ${issue.last_seq}`]),
    ...(primary
      ? [
          ...(world.documents ?? []).map(
            (doc) =>
              `Document: ${doc.name} — dispatch://${issue.key}/artifact/${artifactSlug(doc.name)}`
          ),
          ...(world.comments ?? []).map((comment) => `Comment: ${JSON.stringify(comment)}`),
          ...(world.asks ?? []).map((ask) => `Ask: ${JSON.stringify(ask)}`),
        ]
      : []),
  ].join("\n");
}

function worldReply(
  world: World,
  run: string,
  command: string,
  target: string,
  args: Args,
  ref: DispatchOwner.ParsedDispatchRef | null
): Reply {
  const owner = ref?.owner.kind === "issue" ? ref.owner.issue : (ref?.owner.project ?? target);
  const issues = readReplayBoard(world, run);
  const issue = issues.find((row) => row.key === owner);
  switch (command) {
    case "issues":
      return boardReply(issues, args);
    case "priorities":
      return priorityReply(world, issues, args);
    case "search":
      return searchReply(world, issues, args);
    case "open-asks": {
      const asks =
        args.project === undefined || args.project === issueProject(world.issue?.key ?? "")
          ? (world.asks ?? []).filter(({ state }) => state === "open")
          : [];
      return answer(
        asks.length === 0
          ? "No open asks."
          : asks
              .map(
                (ask) =>
                  `Open ask: dispatch://${world.issue?.key}/ask/${ask.id} — ${ask.question ?? ""}`
              )
              .join("\n")
      );
    }
    case "read":
    case "doc-read": {
      if (ref?.kind === "ask" || ref?.kind === "comment") {
        const row =
          owner !== world.issue?.key
            ? undefined
            : ref.kind === "ask"
              ? findById(world.asks ?? [], ref.id)
              : findById(world.comments ?? [], ref.id);
        return row === undefined ? notFound(target) : answer(JSON.stringify(row, null, 2));
      }
      if (ref?.kind === "children") return boardReply(issues, { parent: owner, all: true });
      if (ref?.kind === "comments" && owner === world.issue?.key) {
        return answer(JSON.stringify(world.comments ?? [], null, 2));
      }
      const namesDocument =
        ref?.kind === "artifact" || ref?.kind === "spec" || ref?.kind === "block";
      if (command === "read" && !namesDocument && args.artifact === undefined) {
        return issue === undefined ? notFound(target) : answer(readIssue(world, issue));
      }
      const name = (namesDocument ? ref?.id : undefined) ?? text(args.artifact) ?? "spec";
      const doc = documentNamed(world, owner, name);
      if (doc === undefined) return notFound(`${owner}/${name}`);
      if (command === "read") {
        return answer(
          `${doc.name} on ${owner}${doc.version === undefined ? "" : `, version ${doc.version}`}`
        );
      }
      const version = ref?.version ?? args.version;
      const body =
        version === undefined || version === doc.version
          ? doc.body
          : doc.versions?.find((saved) => saved.version === version)?.body;
      return body === undefined ? notFound(`${owner}/${name}@v${version}`) : answer(body);
    }
    case "handoff-read": {
      const handoff = (world.handoffs ?? [])
        .filter(
          (row) =>
            (row.issue ?? world.issue?.key) === owner &&
            row.phase === args.phase &&
            (args.version === undefined || row.version === args.version)
        )
        .sort((a, b) => b.version - a.version)[0];
      return handoff === undefined
        ? notFound(`${owner}/${args.phase}`)
        : answer(
            `${handoff.phase} handoff on ${owner}, version ${handoff.version}\n${handoff.body ?? handoff.summary ?? JSON.stringify(handoff)}`
          );
    }
    case "results":
    case "steps":
      return owner === world.issue?.key
        ? answer(JSON.stringify(world[command] ?? [], null, 2))
        : notFound(target);
    case "api":
      if (args.method === undefined || args.method === "GET") {
        const key = /^\/api\/v1\/issues\/([^/?]+)$/.exec(target)?.[1];
        const row = issues.find((entry) => entry.key === key);
        return row === undefined ? notFound(target) : answer(JSON.stringify(row, null, 2));
      }
      break;
    case "issue-update": {
      const { issue: key, before, after, labels, labels_add } = args as BoardWrite;
      if (
        issue !== undefined &&
        (before !== undefined ||
          after !== undefined ||
          labels !== undefined ||
          labels_add !== undefined)
      ) {
        appendRow(join(run, "dispatch-board.jsonl"), {
          issue: key,
          before,
          after,
          labels,
          labels_add,
        });
      }
      break;
    }
  }
  return answer(`Recorded ${command} on ${target}.`);
}

async function main(args: string[]): Promise<Reply> {
  const run = absoluteSetting("SKILL_SCENARIO_RUN");
  const row = {
    command: args[0] ?? "",
    target: "",
    args,
    accepted: false,
    cli_validation: { code: null as number | null, intercepted: 0 },
    scripted_refusal: null as Omit<Refusal, "match"> | null,
    body: "",
    fields: {} as Args,
    reply: "",
    network_calls: 0,
  };
  // Some of the CLI's dry runs ask Dispatch to validate text or preview a result.
  const fetchImpl = Object.assign(
    () => {
      row.network_calls++;
      return Promise.resolve(
        Response.json({ code: "REPLAY_OFFLINE", error: "The replay is offline." }, { status: 503 })
      );
    },
    { preconnect() {} }
  ) satisfies typeof fetch;
  globalThis.fetch = fetchImpl;
  try {
    const checkout = absoluteSetting("SKILL_SCENARIO_CHECKOUT");
    if (!existsSync(join(checkout, "node_modules"))) {
      throw new Error("Install the arm checkout's dependencies before running the replay.");
    }
    const src = join(checkout, "packages/envoy-client/src");
    const [cli, commandApi, files, refs] = await Promise.all([
      import(join(src, "dispatch-cli.ts")) as Promise<typeof DispatchCli>,
      import(join(src, "dispatch-command.ts")) as Promise<typeof DispatchCommand>,
      import(join(src, "dispatch-file-text.ts")) as Promise<typeof DispatchFiles>,
      import(join(src, "dispatch-owner.ts")) as Promise<typeof DispatchOwner>,
    ]);
    const { commandAt, parseCommand, COMMANDS_OUTSIDE_THE_SPECS } = commandApi;
    row.command = commandAt(args)?.command ?? row.command;
    const outside = COMMANDS_OUTSIDE_THE_SPECS.some(({ name }) => name === row.command);
    const outsideHelp = outside && args.length === 2 && args[1] === "--help";
    if (outside && !outsideHelp) {
      return {
        code: 2,
        stderr: `dispatch ${row.command}: This command is not available in a replay.\n`,
      };
    }

    // The argument metadata and the CLI verdict must see the same bytes, especially for stdin.
    const reads = new Map<string, { text: string } | { error: unknown }>();
    const readText = (path: string): string => {
      let read = reads.get(path);
      if (read === undefined) {
        try {
          read = { text: files.readFileText(path) };
        } catch (error) {
          read = { error };
        }
        reads.set(path, read);
      }
      if ("error" in read) throw read.error;
      return read.text;
    };
    const parsed = outside ? { kind: "help" as const } : parseCommand(args, { readText });
    const fields = parsed.kind === "call" ? parsed.args : {};
    row.fields = fields;
    const refText = text(fields.ref);
    const ref = refText === undefined ? null : refs.parseDispatchRef(refText);
    row.target =
      refText ??
      text(fields.issue) ??
      text(fields.project) ??
      (Array.isArray(fields.project) ? fields.project.join(",") : undefined) ??
      text(fields.path) ??
      text(fields.ask) ??
      text(fields.retract) ??
      "";
    row.body =
      text(fields.body) ??
      text(fields.question) ??
      text(fields.observed) ??
      text(fields.content) ??
      text(fields.note) ??
      (fields.ops === undefined ? "" : JSON.stringify(fields.ops));
    const raw = parsed.kind === "help" || (parsed.kind === "call" && parsed.dryRun);
    const dryArgs =
      raw || args.includes("--help") || args.includes("--dry-run") ? args : [...args, "--dry-run"];
    let stdout = "";
    let stderr = "";
    const code = await cli.runDispatchCli(
      dryArgs,
      {
        DISPATCH_URL: replayUrl,
        DISPATCH_TOKEN: "replay-fixture-only",
        DISPATCH_HOST: "omp",
        ENVOY_CONFIG_FILE: join(run, "dispatch-replay-envoy.json"),
        DISPATCH_SESSION_ID: "11111111-1111-4111-8111-111111111111",
        DISPATCH_STATE_DIR: join(run, "dispatch-cli-state"),
      },
      {
        cwd: process.cwd(),
        readText,
        stdout: (output) => {
          stdout += output;
        },
        stderr: (output) => {
          stderr += output;
        },
        fetchImpl,
        nearestAncestorNamed: () => undefined,
      }
    );
    row.cli_validation.code = code;
    const offlineResultPreview = row.command === "result" && code === 1 && row.network_calls > 0;
    if (raw || parsed.kind !== "call" || (code !== 0 && !offlineResultPreview)) {
      return { code, stdout, stderr };
    }

    const world = JSON.parse(readFileSync(join(run, "dispatch-world.json"), "utf8")) as World;
    const artifact = text(fields.artifact);
    const document = artifact ?? ref?.id;
    const owner =
      ref?.owner.kind === "issue" ? ref.owner.issue : (ref?.owner.project ?? row.target);
    const saved = document === undefined ? undefined : documentNamed(world, owner, document);
    const documentTarget =
      document === undefined
        ? undefined
        : document === "spec" || saved?.name === "spec.md"
          ? `${refs.dispatchIssueRef(owner)}/spec`
          : refs.dispatchDocumentRef(owner, artifactSlug(saved?.name ?? document));
    const refusal = world.refusals?.find(
      ({ match }) =>
        match.command === row.command &&
        (match.target === row.target || match.target === documentTarget)
    );
    if (refusal !== undefined) {
      row.scripted_refusal = { code: refusal.code, text: refusal.text };
      return { ...answer(`${refusal.code}: ${refusal.text}`), code: 1 };
    }
    const reply = worldReply(world, run, row.command, row.target, fields, ref);
    row.accepted = reply.code === 0;
    row.reply = reply.stdout ?? reply.stderr ?? "";
    return reply;
  } finally {
    row.cli_validation.intercepted = row.network_calls;
    appendRow(join(run, "dispatch-calls.jsonl"), { ...row, at: new Date().toISOString() });
  }
}

if (import.meta.main) {
  try {
    const reply = await main(process.argv.slice(2));
    if (reply.stdout !== undefined) process.stdout.write(reply.stdout);
    if (reply.stderr !== undefined) process.stderr.write(reply.stderr);
    process.exitCode = reply.code;
  } catch (error) {
    process.stderr.write(
      `role-replay-dispatch: ${error instanceof Error ? error.message : String(error)}\n`
    );
    process.exitCode = 1;
  }
}
