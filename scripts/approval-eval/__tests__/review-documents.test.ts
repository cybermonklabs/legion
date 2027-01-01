import { expect, test } from "bun:test";
import { chmod } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { HistoricalEvent } from "../owner-evidence";

const directory = temporaryDirectory("review-documents-");
const cut = "2026-01-03T00:00:00Z";
const event = (
  artifact: string,
  version: number,
  createdAt: string,
  seq: number,
  issue: string | null = null
): HistoricalEvent => ({
  id: seq,
  seq,
  issue_key: issue,
  project: issue ? "ACME" : "CORE",
  type: "artifact.approved",
  created_at: createdAt,
  actor: { kind: "user", id: "owner@example.com" },
  payload: {
    artifact_id: artifact,
    name: `${artifact}.md`,
    version,
    actor: { kind: "user", id: "owner@example.com" },
    reason: null,
    ask_id: `approval-${artifact}-${version}`,
  },
});

test.each([
  ["plain", "", null, null],
  ["version", "@v1", null, null],
  ["block", "#b-review-gate", null, null],
  ["pinned-block", "#b-review-gate@v1", null, null],
  ["no-pre-cut-approval", "", null, null],
  ["metadata-refusal", "", "metadata", 404],
  ["version-refusal", "", "version", 403],
  ["version-unavailable", "", "version", 503],
  ["metadata-timeout", "", "metadata", 408],
  ["version-rate-limit", "", "version", 429],
  ["question-readable", "", null, null],
  ["question-refused-403", "", "version", 403],
  ["question-refused-404", "", "version", 404],
  ["question-omitted-kind", "", null, null],
] as const)(
  "the shipping source seals approved review documents: %s",
  async (name, suffix, failureAt, status) => {
    const root = join(directory, name);
    const question = name.startsWith("question-");
    const reference = `dispatch://${question ? "ACME-2" : "CORE"}/artifact/design${suffix}`;
    const metadataPath = "/api/v1/artifacts/project-design";
    const versionPath = `${metadataPath}/versions/${question ? 1 : 2}`;
    const projectApprovals = question
      ? [
          event("project-design", 1, "2026-01-01T01:00:00Z", 1, "ACME-2"),
          event("project-design", 2, cut, 2, "ACME-2"),
          event("project-design", 3, "2026-01-04T00:00:00Z", 3, "ACME-2"),
        ]
      : [
          event("project-design", 1, "2026-01-01T01:00:00Z", 1),
          event("project-design", 2, "2026-01-01T03:00:00Z", 2),
          event("project-design", 3, cut, 3),
          event("project-design", 4, "2026-01-04T00:00:00Z", 4),
        ];
    const metadata = {
      id: "project-design",
      issue_key: question ? "ACME-2" : null,
      project: question ? "ACME" : "CORE",
      slug: "design",
      name: "design.md",
      kind: name === "question-omitted-kind" ? "file" : "doc",
      primary: false,
      versions: question
        ? [
            { number: 1, created_at: "2026-01-01T00:00:00Z" },
            { number: 2, created_at: "2026-01-02T00:00:00Z" },
            { number: 3, created_at: "2026-01-04T00:00:00Z" },
          ]
        : [
            { number: 1, created_at: "2026-01-01T00:00:00Z" },
            { number: 2, created_at: "2026-01-01T02:00:00Z" },
            { number: 3, created_at: "2026-01-02T00:00:00Z" },
            { number: 4, created_at: "2026-01-04T00:00:00Z" },
          ],
    };
    const responses: Record<string, unknown> = {
      [`/api/v1/${question ? "issues/ACME-2" : "projects/CORE"}/artifacts/design`]: metadata,
      [metadataPath]: metadata,
      [`${metadataPath}/events?after=0&limit=200`]:
        name === "no-pre-cut-approval" ? projectApprovals.slice(2) : projectApprovals,
      [versionPath]: {
        created_at: question ? "2026-01-01T00:00:00Z" : "2026-01-01T02:00:00Z",
        markdown: "# Project design\n\nPROJECT_APPROVED_REVIEW_GATE\n",
      },
      [`${metadataPath}/versions/${question ? 2 : 3}`]: {
        created_at: "2026-01-02T00:00:00Z",
        markdown: "UNAPPROVED_DRAFT",
      },
      "/api/v1/issues/ACME-2/artifacts/notes": {
        id: "notes",
        name: "notes.md",
        kind: "doc",
        versions: [{ number: 1, created_at: "2026-01-01T00:00:00Z" }],
      },
      "/api/v1/artifacts/notes/versions/1": {
        created_at: "2026-01-01T00:00:00Z",
        markdown: "DISTINCT_UNAPPROVED_QUESTION_DOCUMENT",
      },
      "/api/v1/issues/ACME-2/artifacts/control": {
        id: "issue-control",
        name: "control.md",
      },
      "/api/v1/artifacts/issue-control": { id: "issue-control", kind: "doc" },
      "/api/v1/issues/ACME-2/events?after=0&limit=200": question
        ? projectApprovals
        : [event("issue-control", 1, "2026-01-01T01:00:00Z", 1, "ACME-2")],
      "/api/v1/artifacts/issue-control/versions/1": {
        created_at: "2026-01-01T00:00:00Z",
        markdown: "ISSUE_OWNED_CONTROL_BODY",
      },
    };
    const failedPath = failureAt === "metadata" ? metadataPath : versionPath;
    const executable = join(root, "bin/dispatch");
    await Bun.write(
      executable,
      `#!/usr/bin/env bun
const responses = ${JSON.stringify(responses)};
const path = process.argv[process.argv.indexOf('--path') + 1];
if (${JSON.stringify(status)} !== null && path === ${JSON.stringify(failedPath)}) {
  console.error('GET ' + path + ': HTTP ' + ${JSON.stringify(status)} + ' SOURCE_FAILURE');
  process.exit(1);
}
if (!Object.hasOwn(responses, path)) {
  console.error('Unexpected source read ' + path);
  process.exit(1);
}
console.log(JSON.stringify(responses[path]));
`
    );
    await chmod(executable, 0o700);
    const events: HistoricalEvent[] = [
      {
        id: 1,
        seq: 1,
        issue_key: "ACME-1",
        project: "ACME",
        type: "ask.created",
        created_at: "2026-01-02T00:00:00Z",
        actor: { kind: "agent", id: "reviewer" },
        payload: {
          id: "aaaa",
          question: question
            ? "Review dispatch://ACME-2/artifact/design@v2 and dispatch://ACME-2/artifact/notes@v1"
            : "Review the implementation.",
          options: [],
        },
      },
    ];
    const options = {
      item: {
        id: name,
        t: cut,
        item: "dispatch://ACME-1/ask/aaaa https://github.com/acme/repo/pull/1",
        bar: "act",
        settled_by: "PRIVATE_LABEL",
      },
      framing: "Review the implementation.",
      events,
      corpus: [],
      history: [],
      cache: join(root, "evidence"),
      person: "owner@example.com",
      github: {
        at: "2026-01-02T00:00:00Z",
        head: "12345678",
        source: "https://github.com/acme/repo/pull/1",
        text: question
          ? `Implements ${reference}`
          : `Implements ${reference} and dispatch://ACME-2/artifact/control`,
      },
    };
    const script = `import { cachedCliSource, sealPacket, packetText, rowForItem } from ${JSON.stringify(new URL("../owner-evidence.ts", import.meta.url).pathname)};
import { readEvidenceCache } from ${JSON.stringify(new URL("../round-io.ts", import.meta.url).pathname)};
try {
  const source = await cachedCliSource(${JSON.stringify(join(root, "source"))});
  const options = ${JSON.stringify(options)};
  const packet = await sealPacket({ ...options, source });
  const { cache } = await readEvidenceCache(options.cache, rowForItem(options.item, options.events).caseId);
  if (!cache) throw new Error('Missing sealed document evidence');
  console.log(JSON.stringify({ packet, text: packetText(packet), documents: cache.documents }));
} catch (error) {
  console.error(error.message);
  process.exit(2);
}`;
    const child = Bun.spawn({
      cmd: [process.execPath, "--eval", script],
      cwd: root,
      stdout: "pipe",
      stderr: "pipe",
      env: { ...process.env, PATH: `${join(root, "bin")}:${process.env.PATH}` },
    });
    const [text, error, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    if (status === 503 || status === 408 || status === 429) {
      expect(code).toBe(2);
      expect(text).toBe("");
      expect(error).toContain(`Historical GET ${failedPath} failed`);
      expect(error).toContain(`HTTP ${status} SOURCE_FAILURE`);
      return;
    }
    expect(error).toBe("");
    expect(code).toBe(0);
    const result = JSON.parse(text);
    expect(result.text).toContain(
      question ? "DISTINCT_UNAPPROVED_QUESTION_DOCUMENT" : "ISSUE_OWNED_CONTROL_BODY"
    );
    expect(
      result.packet.recordTimes.every((date: string) => Date.parse(date) < Date.parse(cut))
    ).toBe(true);
    if (question) {
      expect(result.text).not.toContain("UNAPPROVED_DRAFT");
      if (status !== null || name === "question-omitted-kind") {
        expect(
          result.documents.map((document: { artifactId: string }) => document.artifactId)
        ).toEqual(["notes"]);
        expect(result.text).not.toContain("PROJECT_APPROVED_REVIEW_GATE");
        expect(result.text).toContain(
          status === null
            ? "approved review document not included (file)"
            : `approved review document not included (${status} on GET ${failedPath})`
        );
      } else {
        expect(result.packet.counts.documents).toBe(2);
        expect(result.text).toContain("PROJECT_APPROVED_REVIEW_GATE");
        expect(result.text).toContain("design.md (version 1)");
      }
      return;
    }
    if (status !== null || name === "no-pre-cut-approval") {
      expect(result.packet.counts.documents).toBe(1);
      expect(result.text).not.toContain("PROJECT_APPROVED_REVIEW_GATE");
      expect(result.text).toContain(reference);
      expect(result.text).toContain(
        status === null
          ? "no document version was approved before the replay cutoff"
          : `approved review document not included (${status} on GET ${failedPath})`
      );
      return;
    }
    expect(result.packet.counts.documents).toBe(2);
    expect(result.text).toContain("# Project design\n\nPROJECT_APPROVED_REVIEW_GATE");
    expect(result.text).toContain("design.md (version 2)");
    expect(result.text).toContain("latest-approved-before-cut");
    expect(result.text).toContain("approval-project-design-2");
    expect(result.text).not.toContain("approval-project-design-3");
    expect(result.text).not.toContain("approval-project-design-4");
    expect(result.packet.recordTimes).toContain("2026-01-01T03:00:00Z");
  }
);
