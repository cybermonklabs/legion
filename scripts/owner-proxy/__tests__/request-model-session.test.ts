import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import type { ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";

const runner = join(import.meta.dir, "fixtures", "judge-request-resume.ts");

test.each(["changed", "same-act", "published", "expired", "read-failed"] as const)(
  "a %s question request selects its own model session and claim",
  async (request) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-judge-session-"));
    try {
      const child = Bun.spawn([process.execPath, runner, "questions", request], {
        cwd: directory,
        env: {
          HOME: directory,
          PATH: process.env.PATH,
          TMPDIR: directory,
          XDG_STATE_HOME: directory,
          OWNER_PROXY_OMP: join(directory, "omp"),
        },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [status, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      expect(status, stderr).toBe(0);
      const result: {
        entries: ProxyEntry[];
        completion?: { exitCode: number };
        oldSession: string;
        oldTranscript: string;
        transcriptIntact: boolean;
        launchedSession?: string;
      } = JSON.parse(stdout);
      expect(result.transcriptIntact).toBe(true);
      if (request === "published") {
        expect(result.launchedSession).toBeUndefined();
        expect(await Bun.file(join(directory, "model-session.json")).exists()).toBe(false);
        expect(result.entries.map(({ type }) => type)).toEqual(["verdict_before", "found"]);
        expect(result.entries[1]?.revision_arrived).toBe("2026-01-02T00:00:00.000001Z");
        return;
      }
      if (request === "read-failed") {
        expect(result.launchedSession).toBeUndefined();
        expect(await Bun.file(join(directory, "model-session.json")).exists()).toBe(false);
        expect(result.entries.map(({ type }) => type)).toEqual(["verdict_before", "retry"]);
        expect(result.entries[1]).toMatchObject({
          judge_session: result.oldSession,
          reason: "The judgement packet source read failed: Dispatch answered 503 for the ask",
          verdict_before: result.entries[0]?.verdict_before,
          verdict_before_hash: result.entries[0]?.verdict_before_hash,
        });
        return;
      }
      if (request === "expired") {
        expect(result.completion?.exitCode, stderr).toBe(1);
        expect(result.launchedSession).toBe(result.oldSession);
        expect(await Bun.file(join(directory, "model-session.json")).exists()).toBe(false);
        expect(result.entries.map(({ type }) => type)).toEqual(["verdict_before", "retry"]);
        expect(result.entries.at(-1)).toMatchObject({
          judge_session: result.oldSession,
          reason: expect.stringContaining("20-minute time limit"),
          verdict_before_hash: result.entries[0]?.verdict_before_hash,
        });
        return;
      }
      expect(result.completion?.exitCode, stderr).toBe(0);
      const model = await Bun.file(join(directory, "model-session.json")).json();
      const final = result.entries.at(-1);
      expect(model.session).toBe(result.launchedSession);
      expect(final?.judge_session).toBe(model.session);
      expect(final?.actor).toBe(model.session);
      expect(final?.session).toBe(model.session);
      if (request === "same-act") {
        expect(model.session).toBe(result.oldSession);
        expect(model.directory).toBe(dirname(result.oldTranscript));
        expect(model.restoresPriorArgument).toBe(true);
        expect(result.entries.map(({ type }) => type)).toEqual(["verdict_before", "verdict"]);
      } else {
        expect(model.session).not.toBe(result.oldSession);
        expect(model.directory).not.toBe(dirname(result.oldTranscript));
        expect(model.restoresPriorArgument).toBe(false);
        expect(result.entries.map(({ type }) => type)).toEqual([
          "verdict_before",
          "judging",
          "verdict_before",
          "verdict",
        ]);
        expect(result.entries[1]).toMatchObject({
          actor: model.session,
          session: model.session,
          judge_session: model.session,
          revision_arrived: "2026-01-02T00:00:00.000001Z",
        });
      }
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  }
);
