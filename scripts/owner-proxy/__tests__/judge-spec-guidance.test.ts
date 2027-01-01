import { expect, test } from "bun:test";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { readWork } from "../../../skills/owner-proxy/scripts/lib/judge-work.ts";
import {
  privateJudgeEnvironment,
  runInPrivateJudgeWorker,
} from "./fixtures/private-judge-environment.ts";

const cutoff = "2026-05-15T12:00:00.000Z";
const caseCutoff = "2026-05-15T11:15:00.000Z";
const approvedAt = "2026-05-14T12:00:00.000Z";
const serviceId = "11111111-1111-4111-8111-111111111111";
const loggingId = "22222222-2222-4222-8222-222222222222";
const service = "dispatch://SHARED/artifact/spec-service-md";
const logging = "dispatch://PILOT/artifact/spec-logging-md";
const approvedText = "## Deployments\n\nKeep the staged queue until the capacity review.";
const replayText = "## Deployments\n\nMove the staged queue after the capacity review.";
const principlesText = "Use the rollout configuration kept by the project.";
const owner = "owner@example.test";
const modules = new URL("../../../skills/owner-proxy/scripts/lib/", import.meta.url);

const cases: { name: string; approved: boolean; fail: boolean; replay?: "verified" | "stale" }[] = [
  { name: "uses only native owner-approved text in a mixed Spec set", approved: true, fail: false },
  {
    name: "uses configured principles when the document has no native approval",
    approved: false,
    fail: false,
  },
  { name: "retries when a configured Spec's approval history fails", approved: true, fail: true },
  {
    name: "reads the selected immutable version from a verified replay pin",
    approved: true,
    fail: false,
    replay: "verified",
  },
  {
    name: "refuses a replay pin with a different native baseline",
    approved: true,
    fail: false,
    replay: "stale",
  },
];

test.each(cases)("approved Spec guidance $name", async ({ approved, fail, replay }) => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-spec-guidance-"));
  try {
    const configPath = join(directory, "config.json");
    const refs = approved ? [service, logging] : [logging];
    const calls = join(directory, "reads");
    const artifact = (id: string, project: string, slug: string, name: string) => ({
      id,
      project,
      slug,
      name,
      issue_key: null,
      kind: "doc",
      session_id: null,
      created_at: "2026-05-10T12:00:00.000Z",
      versions: [
        { number: 1, created_at: "2026-05-11T12:00:00.000Z" },
        { number: 2, created_at: "2026-05-13T12:00:00.000Z" },
        { number: 3, created_at: "2026-05-15T10:00:00.000Z", summary: "Unapproved manual edit" },
      ],
    });
    const path = (route: string, at: string) =>
      `${route}${route.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(at)}`;
    const quote = (text: string) => `'${text.replaceAll("'", "'\\''")}'`;
    const serviceEvents = `/api/v1/artifacts/${serviceId}/events?order=desc&limit=100`;
    const loggingEvents = `/api/v1/artifacts/${loggingId}/events?order=desc&limit=100`;
    const approvedVersion = `/api/v1/artifacts/${serviceId}/versions/2?blocks=true`;
    const specRoutes = [
      [
        "/api/v1/projects/SHARED/artifacts/spec-service-md",
        artifact(serviceId, "SHARED", "spec-service-md", "spec-service.md"),
      ],
      [
        "/api/v1/projects/PILOT/artifacts/spec-logging-md",
        artifact(loggingId, "PILOT", "spec-logging-md", "spec-logging.md"),
      ],
      [
        serviceEvents,
        [
          {
            seq: 5,
            type: "artifact.approved",
            created_at: "2026-05-15T11:05:00.000Z",
            payload: {
              artifact_id: serviceId,
              version: 3,
              actor: { kind: "user", id: owner, act: { token_id: "fixture-proxy" } },
              kind: "person",
              carries_version: null,
            },
          },
          {
            seq: 4,
            type: "artifact.approved",
            created_at: "2026-05-15T11:00:00.000Z",
            payload: {
              artifact_id: serviceId,
              version: 3,
              actor: { kind: "user", id: "someone-else@example.test" },
              kind: "person",
              carries_version: null,
            },
          },
          {
            seq: 3,
            type: "artifact.approved",
            created_at: approvedAt,
            payload: {
              artifact_id: serviceId,
              version: 2,
              actor: { kind: "user", id: owner },
              kind: "person",
              carries_version: null,
            },
          },
        ],
      ],
      [loggingEvents, []],
      [
        approvedVersion,
        { number: 2, created_at: "2026-05-13T12:00:00.000Z", markdown: approvedText, blocks: [] },
      ],
      [
        `/api/v1/artifacts/${serviceId}/versions/3?blocks=true`,
        { number: 3, created_at: "2026-05-15T10:00:00.000Z", markdown: replayText, blocks: [] },
      ],
    ] as const;
    const routes = specRoutes.map(([route, response]) => {
      const action =
        fail && route === serviceEvents
          ? "printf 'dispatch: status: 503\\n' >&2; exit 1"
          : `printf '%s\\n' ${quote(JSON.stringify(response))}`;
      return `${quote(path(route, cutoff))}|${quote(path(route, caseCutoff))}) ${action} ;;`;
    });
    await Promise.all([
      Bun.write(
        configPath,
        JSON.stringify({
          owner: { email: owner, github: "fixture-owner" },
          model: "fixture/model",
          ledger: "./ledger.md",
          report_to: "file:./notices.jsonl",
          kinds: {
            approvals: "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
          instructions: "Quote the exact provision governing the outcome.",
          principles: { text: principlesText },
          specs: { PILOT: refs },
        })
      ),
      writeFile(
        join(directory, "dispatch"),
        `#!/bin/sh
printf '%s\\n' "$3" >> ${quote(calls)}
case "$3" in
${routes.join("\n")}
*) printf 'unexpected read: %s\\n' "$3" >&2; exit 2 ;;
esac
`,
        { mode: 0o700 }
      ),
    ]);
    const work = readWork({
      kind: "questions",
      project: "PILOT",
      revision: null,
      item: "dispatch://PILOT-1/ask/33333333-3333-4333-8333-333333333333",
      entry_id: null,
      free_at: null,
      mode: "shadow",
      arrived: "2026-05-15T10:00:00.000Z",
    });
    const replayGuidance = replay
      ? {
          guidanceAt: cutoff,
          replayPins: [
            {
              ref: service,
              artifact: serviceId,
              nativeVersion: replay === "verified" ? 2 : 1,
              version: 3,
              approvedAt: "2026-05-15T11:30:00.000Z",
            },
          ],
        }
      : undefined;
    const decision = runInPrivateJudgeWorker<void>(
      `import { loadConfig } from ${JSON.stringify(new URL("config.ts", modules).href)};
import { writeJudgeInstructions } from ${JSON.stringify(new URL("judge-instructions.ts", modules).href)};
const { directory, configPath, refs, work, at, replay } = workerData;
const config = { ...loadConfig(configPath), specs: { PILOT: refs } };
await writeJudgeInstructions(directory, config, work.project, [], at, work, replay);
parentPort.postMessage(undefined);`,
      privateJudgeEnvironment(directory),
      {
        directory,
        configPath,
        refs,
        work,
        at: replay ? caseCutoff : cutoff,
        replay: replayGuidance,
      }
    );
    const packet = Bun.file(join(directory, "instructions.json"));
    if (fail) {
      await expect(decision).rejects.toThrow("/events");
      expect(await packet.exists()).toBe(false);
      return;
    }
    if (replay === "stale") {
      await expect(decision).rejects.toThrow("native approval");
      expect(await packet.exists()).toBe(false);
      return;
    }
    await decision;
    const decoded = await packet.json();
    expect(decoded.instructions).toBe("Quote the exact provision governing the outcome.");
    expect(decoded.missing_approved_specs).toEqual([logging]);
    if (approved) {
      expect(decoded.guidance).toEqual([
        {
          artifact: serviceId,
          ref: service,
          version: replay ? 3 : 2,
          markdown: replay ? replayText : approvedText,
        },
      ]);
      expect(decoded.principles).toBeUndefined();
      const called = await Bun.file(calls).text();
      if (replay) {
        expect(called).toContain(`as_of=${encodeURIComponent(cutoff)}`);
        expect(called).not.toContain(`as_of=${encodeURIComponent(caseCutoff)}`);
        expect(called).toContain("/versions/3");
        expect(called).not.toContain("/versions/2");
      } else {
        expect(called).not.toContain("/versions/3");
      }
    } else {
      expect(decoded.guidance).toEqual([]);
      expect(decoded.principles?.text).toBe(principlesText);
      expect(await Bun.file(calls).text()).not.toContain("/versions/");
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

test.each(["shadow", "decide", "different project"] as const)(
  "the standalone replay command binds its guidance for %s",
  async (scope) => {
    const directory = await mkdtemp(join(tmpdir(), "spec-replay-"));
    const socket = join(directory, "read.sock");
    const server = createServer();
    try {
      await new Promise<void>((resolve, reject) => {
        server.once("error", reject);
        server.listen(socket, resolve);
      });
      const config = join(directory, "config.json");
      const pinsFile = join(directory, "pins.json");
      const packetDir = join(directory, "packet");
      const binding = {
        kind: "code_owner_reviews",
        item: "https://github.com/example/repo/pull/21",
        revision: "a".repeat(40),
        project: "PILOT",
        arrived: "2026-05-15T11:30:00.000Z",
      };
      const work = {
        ...binding,
        mode: scope === "decide" ? "decide" : "shadow",
        entry_id: null,
        free_at: null,
        packetDir,
      };
      const documents = [
        { ref: service, artifact: serviceId, nativeVersion: 2, version: 2, approvedAt },
      ];
      await mkdir(packetDir);
      await Promise.all([
        Bun.write(
          config,
          JSON.stringify({
            owner: { email: owner, github: "fixture-owner" },
            model: "fixture/model",
            ledger: "./ledger.md",
            report_to: "file:./notices.jsonl",
            kinds: {
              approvals: "off",
              questions: "off",
              code_owner_reviews: "shadow",
              deployments: "off",
            },
          })
        ),
        writeFile(
          pinsFile,
          JSON.stringify({
            project: scope === "different project" ? "OTHER" : binding.project,
            at: cutoff,
            documents,
          }),
          { mode: 0o600 }
        ),
        Bun.write(
          join(packetDir, "facts.json"),
          JSON.stringify({
            item: { ...binding, repository: "example/repo", evidence_at: caseCutoff },
            facts: { subject: "Review", evidence: [], cannotRead: "No patch in fixture" },
            withheld: [],
          })
        ),
        Bun.write(
          join(packetDir, "argument.json"),
          JSON.stringify({ binding, argument: "", entries: [] })
        ),
      ]);
      const cli = fileURLToPath(new URL("../owner-proxy.ts", modules));
      const child = Bun.spawn(
        [process.execPath, cli, "judge", "--config", config, "--work-json", "-"],
        {
          env: privateJudgeEnvironment(directory, {
            OWNER_PROXY_REPLAY_SOCKET: socket,
            OWNER_PROXY_REPLAY_GUIDANCE_AT: cutoff,
            OWNER_PROXY_REPLAY_SPEC_PINS: pinsFile,
          }),
          stdin: new Blob([JSON.stringify(work)]),
          stdout: "pipe",
          stderr: "pipe",
        }
      );
      const [status, output, error] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (scope === "different project") {
        expect(status).not.toBe(0);
        expect(JSON.parse(output).error).toContain("replay pin project or cutoff");
        return;
      }
      if (status !== 0) throw new Error(`${output}\n${error}`);
      const { session } = JSON.parse(output);
      const job = await Bun.file(
        join(directory, "state", "legion", "owner-proxy", "judges", session, "job.json")
      ).json();
      expect(job.work.mode).toBe("shadow");
      expect(job.replayGuidance).toEqual(
        scope === "shadow" ? { guidanceAt: cutoff, replayPins: documents } : undefined
      );
    } finally {
      server.close();
      await rm(directory, { recursive: true, force: true });
    }
  }
);
