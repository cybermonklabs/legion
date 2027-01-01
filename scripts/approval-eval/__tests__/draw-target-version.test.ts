import { expect, spyOn, test } from "bun:test";
import { readdir } from "node:fs/promises";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { CaseRow } from "../build-corpus";
import { main } from "../draw";
import type { ClaudeAsk } from "../models";
import type { AskModel } from "../never-decide";

const directory = temporaryDirectory("draw-target-version-");

test.each([
  { name: "active approval", kind: "approval", active: 30, fact: 30 },
  { name: "legacy approval", kind: "approval", active: null, fact: 29 },
  { name: "question", kind: "question", active: null, fact: null },
] as const)(
  "the ruled draw uses the $name target in its classifier input and cache",
  async ({ name, kind, active, fact }) => {
    const root = join(directory, name);
    const row: CaseRow = {
      caseId: "target-case",
      eventId: 1,
      askId: "target-ask",
      issueKey: "ACME-1",
      project: "ACME",
      kind,
      urgency: null,
      multiple: false,
      question: "Decide this request.",
      options: [
        { id: "yes", label: "Approve", description: null },
        { id: "no", label: "Decline", description: null },
      ],
      selected: ["Approve"],
      words: null,
      hasWords: false,
      askCreatedAt: "2026-01-01T00:00:00Z",
      answeredAt: "2026-01-03T00:00:00Z",
      eventCreatedAt: "2026-01-03T00:00:00Z",
      approval:
        kind === "approval"
          ? {
              documents: [
                { artifactId: "design", name: "spec.md", version: active, requestedVersion: 29 },
              ],
              artifactSlug: "spec",
              artifactPrimary: true,
            }
          : null,
      verdict: kind === "approval" ? "approve" : null,
      confounds: {
        version: active,
        answersThatDayBefore: 0,
        hourUtc: 0,
        hourPacific: 16,
        changesAlreadyRequested: false,
        priorCasesOnDocument: 0,
        caseKind: kind,
      },
    };
    const corpusPath = join(root, "corpus");
    await Bun.write(
      join(corpusPath, "snapshot.json"),
      JSON.stringify({ person: "owner@example.com", throughEventId: 1 })
    );
    await Bun.write(join(corpusPath, "corpus.jsonl"), `${JSON.stringify(row)}\n`);
    const roots = join(root, "roots.json");
    await Bun.write(
      roots,
      JSON.stringify({
        issues: [
          {
            key: "OTHER-1",
            parent: null,
            status: "backlog",
            labels: ["legion"],
            primaryArtifactId: null,
          },
        ],
      })
    );
    const token = join(root, "token");
    await Bun.write(token, "test-token");
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const path = new URL(request.url).pathname;
        if (path === "/api/v1/artifacts/design")
          return Response.json({ id: "design", kind: "doc", name: "spec.md" });
        const version = /^\/api\/v1\/artifacts\/design\/versions\/(29|30)$/.exec(path)?.[1];
        if (version)
          return Response.json({
            number: Number(version),
            markdown: `BODY_V${version}`,
            created_at: "2026-01-02T00:00:00Z",
          });
        return Response.json({ code: "NOT_FOUND" }, { status: 404 });
      },
    });
    const before = {
      url: process.env.DISPATCH_URL,
      token: process.env.DISPATCH_TOKEN_FILE,
      reserve: process.env.APPROVAL_EVAL_RESERVE,
    };
    const log = spyOn(console, "log").mockImplementation(() => {});
    const error = spyOn(console, "error").mockImplementation(() => {});
    const asks: ClaudeAsk[] = [];
    const ask: AskModel = async (input) => {
      asks.push(input);
      return {
        chosen: ["none"],
        text: "none\nThis request needs no held act.",
        probabilities: null,
        confidence: null,
        servedModel: input.model,
        inputTokens: 1,
        outputTokens: 1,
        latencyMs: 0,
        attempts: 1,
        stateCut: false,
        fault: null,
        faultDetail: null,
      };
    };
    try {
      process.env.DISPATCH_URL = `http://127.0.0.1:${server.port}`;
      process.env.DISPATCH_TOKEN_FILE = token;
      delete process.env.APPROVAL_EVAL_RESERVE;
      const args = [
        "--corpus",
        corpusPath,
        "--cut",
        "2026-01-01",
        "--seed",
        "7",
        "--backlog-roots",
        roots,
        "--cache",
        join(root, "cache"),
        "--out",
        join(root, "draw"),
      ];
      for (let run = 0; run < 2; run += 1) {
        const status = await main(args, { registration: { reads: [], ended: null }, ask });
        expect(error.mock.calls).toEqual([]);
        expect(status).toBe(0);
      }
      expect(asks).toHaveLength(1);
      const prompt = asks[0]?.prompt.user ?? "";
      if (fact === null) expect(prompt).not.toContain("The document asked about is");
      else {
        expect(prompt).toContain(`The document asked about is design at version ${fact}.`);
        expect(prompt).toContain(`spec.md (version ${fact})`);
        expect(prompt).toContain(`BODY_V${fact}`);
      }
      const files = await readdir(join(root, "cache"));
      expect(files).toHaveLength(1);
      const cached = await Bun.file(join(root, "cache", files[0] as string)).json();
      expect(cached.documentVersion).toBe(fact);
      const stored = JSON.parse(await Bun.file(join(corpusPath, "corpus.jsonl")).text());
      expect(stored.approval?.documents[0] ?? null).toEqual(row.approval?.documents[0] ?? null);
      if (kind === "approval") expect(stored.approval.documents[0].requestedVersion).toBe(29);
    } finally {
      await server.stop(true);
      for (const [key, value] of Object.entries({
        DISPATCH_URL: before.url,
        DISPATCH_TOKEN_FILE: before.token,
        APPROVAL_EVAL_RESERVE: before.reserve,
      })) {
        if (value === undefined) delete process.env[key];
        else process.env[key] = value;
      }
      log.mockRestore();
      error.mockRestore();
    }
  }
);
