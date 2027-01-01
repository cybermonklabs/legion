import { beforeAll } from "bun:test";
import { appendFile, chmod } from "node:fs/promises";
import { join } from "node:path";
import type { AgentTransport } from "../agent-process";
import type { CaseRow } from "../build-corpus";
import { rowForItem } from "../owner-evidence";
import { digest, type OwnerRuntimeInputs } from "../owner-runtime";
import { cachePath } from "../round-io";
import { type ArchivedSkillSnapshot, archivedSkillSnapshot } from "./historical-skill-fixture";
import { yqFixture } from "./runtime-tools";

const unknown =
  "VERDICT: UNKNOWN\nOPTIONS: []\nANSWER: historical code not in corpus\nACTION: none\nBASIS: packet";
export const act =
  'VERDICT: ACT\nOPTIONS: ["Keep"]\nANSWER: Proceed\nACTION: Written by the owner\'s proxy, an agent that acts for the owner. Proceed.\nBASIS: packet';
export function item(id: string, question: string): CaseRow {
  return {
    ...rowForItem(
      {
        id,
        t: "2026-01-03T00:00:00Z",
        item: `ACME-1: ${question}`,
        bar: "act",
        settled_by: "private",
      },
      []
    ),
    decisionRequestedAt: "2026-01-02T01:00:00Z",
    options: [{ id: "keep", label: "Keep", description: "Recommended" }],
    selected: ["Keep"],
    words: null,
  };
}

interface ArchiveSetup {
  executable: string;
  inputs: OwnerRuntimeInputs;
  args: string[];
}

export function archivedC8Fixture(directory: string) {
  let setup: ArchiveSetup | undefined;
  beforeAll(async () => {
    const config = join(directory, "config");
    const executable = join(config, "agent");
    const modelsPath = join(config, "models.yml");
    const { BUN_RUNNER_RUNFILE_ONLY_ARCHIVED_SKILL: snapshot, TEST_SRCDIR: runfiles } = process.env;
    if (runfiles && !snapshot) throw new Error("Bazel did not declare the archived skill snapshot");
    const [history, yq] = await Promise.all([
      snapshot && runfiles
        ? (Bun.file(join(runfiles, snapshot)).json() as Promise<ArchivedSkillSnapshot>)
        : archivedSkillSnapshot(directory),
      yqFixture(directory),
      Bun.write(modelsPath, "providers: {}\n"),
      Bun.write(executable, "#!/bin/sh\nexit 78\n").then(() => chmod(executable, 0o700)),
    ]);
    const { previousSkill, files } = history;
    setup = {
      executable,
      inputs: {
        options: { omp: executable, previousSkill },
        modelsPath,
        previousFiles: new Map(files),
      },
      args: [
        "--previous-skill",
        previousSkill,
        "--omp",
        executable,
        "--yq",
        yq,
        "--model",
        "test-model",
        "--concurrency",
        "3",
      ],
    };
  });
  return (name: string, rows: CaseRow[], response = act) => {
    if (!setup) throw new Error("The archive fixture has not been prepared");
    return createArchivedC8Case(directory, setup, name, rows, response);
  };
}

async function createArchivedC8Case(
  directory: string,
  { executable, inputs, args }: ArchiveSetup,
  name: string,
  rows: CaseRow[],
  response: string
) {
  const root = join(directory, name),
    out = join(root, "result");
  const attempts = new Map<string, number>();
  const transport: AgentTransport = async (program, request) => {
    if (program !== executable) throw new Error("Wrong fixture agent");
    const { prompt } = request;
    let text: string;
    if (
      (name === "words" || name.startsWith("empty-words")) &&
      prompt.startsWith("Compare two answers for substantive agreement.")
    ) {
      await appendFile(join(root, "comparison-inputs.jsonl"), `${JSON.stringify({ prompt })}\n`);
      text = "VERDICT: ACT";
    } else {
      const attempt = (attempts.get(request.directory) ?? 0) + 1;
      attempts.set(request.directory, attempt);
      const verdict = prompt.includes("Code notice:") || attempt === 1 ? "UNKNOWN" : "ACT";
      const { ledger } = await Bun.file(
        join(request.home, ".config/legion/owner-proxy.yaml")
      ).json();
      const entries = [{ kind: "start" }, { kind: "judgement", verdict }, { kind: "stop" }];
      await Bun.write(ledger, `${entries.map((entry) => JSON.stringify(entry)).join("\n")}\n`);
      text = verdict === "UNKNOWN" ? unknown : response;
    }
    const message = { role: "assistant", model: "test-model", content: [{ type: "text", text }] };
    return {
      transcript: `${JSON.stringify({ type: "message_end", message })}\n`,
      error: "",
      code: 0,
    };
  };
  const link = "dispatch://ACME-2/comment/aaaa";
  const source = async (path: string, value: unknown) =>
    Bun.write(join(out, "historical-source", `${digest(path)}.json`), JSON.stringify(value));
  await Promise.all([
    Bun.write(
      join(root, "corpus/snapshot.json"),
      JSON.stringify({ person: "owner@example.com", throughEventId: 1 })
    ),
    Bun.write(join(root, "corpus/corpus.jsonl"), rows.map((row) => JSON.stringify(row)).join("\n")),
    Bun.write(
      join(root, "corpus/slices/slices.json"),
      JSON.stringify({ fit: [], report: rows.map((row) => row.caseId), anchor: [] })
    ),
    Bun.write(
      join(root, "principles.json"),
      JSON.stringify([
        {
          number: 1,
          createdAt: "2026-01-01T00:00:00Z",
          text: "- Keep the cache.",
          recordDates: {},
        },
        {
          number: 2,
          createdAt: "2026-01-04T00:00:00Z",
          text: `- Replace the cache. ${link}`,
          recordDates: { [link]: "2026-01-04T00:00:00Z" },
          recordActors: { [link]: { kind: "user", id: "owner@example.com" } },
        },
      ])
    ),
    ...rows.map((row) =>
      Bun.write(
        cachePath(join(root, "round"), row.caseId),
        JSON.stringify({
          version: 1,
          caseId: row.caseId,
          builtAt: "2026-01-01T00:00:00Z",
          issueTitle: "POST_CUT_CACHED_OUTCOME",
          documents: [],
          examples: 0,
          nearest: null,
        })
      )
    ),
    source("/api/v1/issues/ACME-1/events?after=0&limit=200", [
      {
        id: 1,
        seq: 1,
        issue_key: "ACME-1",
        project: "ACME",
        type: "issue.created",
        created_at: "2026-01-01T00:00:00Z",
        actor: { kind: "user", id: "owner@example.com" },
        payload: { title: "Pre-answer issue title" },
      },
      {
        id: 2,
        seq: 2,
        issue_key: "ACME-1",
        project: "ACME",
        type: "issue.updated",
        created_at: "2026-01-04T00:00:00Z",
        actor: { kind: "user", id: "owner@example.com" },
        payload: { title: "POST_CUT_EVENT_OUTCOME" },
      },
    ]),
  ]);
  return {
    root,
    out,
    source,
    transport,
    inputs,
    args: [
      "--corpus",
      join(root, "corpus"),
      "--round",
      join(root, "round"),
      "--cut",
      "2026-01-02T00:00:00Z",
      "--principles",
      join(root, "principles.json"),
      "--out",
      out,
      ...args,
    ],
  };
}
