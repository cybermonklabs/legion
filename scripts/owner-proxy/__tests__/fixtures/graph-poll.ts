import { chmodSync, mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { GraphDeps } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/deps.ts";
import { sha256Hex } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { recordName, recordSlug } from "../../../../skills/owner-proxy/scripts/lib/record-doc.ts";
import { DispatchDocuments } from "./dispatch-documents.ts";
import { type CtxStub, graphCtx, judgeRun, recordText } from "./graph-kind.ts";
import { PROJECTS, SESSION } from "./wake-harness.ts";

export interface Poll {
  dir: string;
  configPath: string;
  ledgerPath: string;
  calls: string[];
  docs: DispatchDocuments;
  ctx: CtxStub;
  answers: string[];
  deps: GraphDeps;
}

export const PARENT = "01930000-0000-7000-8000-0000000000ee";

// A PATH whose ctx, dispatch, envoy and gh only log and fail, so a read or report the
// test did not stub reaches no real server.
export function stubPath(dir: string): string {
  const bin = join(dir, "bin");
  mkdirSync(bin, { recursive: true });
  for (const tool of ["ctx", "dispatch", "envoy", "gh"]) {
    const path = join(bin, tool);
    writeFileSync(path, `#!/bin/sh\necho "$0 $*" >> "${join(dir, "tools.log")}"\nexit 1\n`);
    chmodSync(path, 0o700);
  }
  return bin;
}

export function pollConfig(dir: string, mode: string, ledgerPath: string): string {
  const path = join(dir, "owner-proxy.json");
  const config = {
    owner: { email: "ada@example.org", github: "ada" },
    model: "test-model",
    ledger: ledgerPath,
    records: "dispatch://REC",
    kinds: {
      approvals: "off",
      questions: "off",
      code_owner_reviews: "off",
      deployments: "off",
      graph_items: mode,
    },
    graph: {
      person: "Ada Lovelace",
      server: "http://ctx.example.ts.net",
      repository: "acme/graph",
    },
    due: { graph_item: "24h" },
  };
  writeFileSync(path, JSON.stringify(config));
  return path;
}

export function setMode(poll: Poll, mode: string): void {
  pollConfig(poll.dir, mode, poll.ledgerPath);
}

const DAYS = Array.from({ length: 40 }, (_, i) =>
  new Date(Date.now() - (i - 1) * 86_400_000).toISOString().slice(0, 10)
);

export function makePoll(mode: string, ctx: CtxStub): Poll {
  const dir = mkdtempSync(join(tmpdir(), "graph-poll-"));
  const ledgerPath = join(dir, "ledger.md");
  const calls: string[] = [];
  const docs = new DispatchDocuments();
  const answers: string[] = [];
  let n = 0;
  const poll: Poll = {
    dir,
    configPath: pollConfig(dir, mode, ledgerPath),
    ledgerPath,
    calls,
    docs,
    ctx,
    answers,
    deps: {
      state: join(dir, "graph-state"),
      run: graphCtx(ctx, calls),
      dispatchGet: async (path) => {
        calls.push(`GET ${path}`);
        if (path === "/api/v1/projects/REC/artifacts?unlinked=true") {
          const body = DAYS.filter(
            (day) => docs.markdown("REC", recordSlug(day)) !== undefined
          ).map((day) => ({ kind: "doc", name: recordName(day) }));
          return { status: 200, body };
        }
        if (path === "/api/v1/settings/project-default-assignees") {
          return { status: 200, body: [{ project: "REC", assignee: "ada@example.org" }] };
        }
        if (path.startsWith("/api/v1/asks/open")) return { status: 200, body: { asks: [] } };
        if (path === "/api/v1/projects") return { status: 200, body: { projects: PROJECTS } };
        return docs.answer(path) ?? { status: 404, body: {} };
      },
      dispatchRead: async (key) => ({ ok: true, text: `Key: ${key}\nStatus: todo` }),
      dispatchSearch: async () => ({ ok: true, text: "no results" }),
      whoami: async () => ({ ok: true, text: `Session ${SESSION} acts for ada@example.org.` }),
      gh: async () => ({ status: 404, body: {} }),
      metrics: async () => {
        throw new Error("no metrics in this test");
      },
      judge: async () => {
        calls.push("judge");
        return judgeRun({ text: answers.shift() ?? "no answer" });
      },
      checkJudge: async () => null,
      reference: async () => "REFERENCE\n",
      dispatchArtifact: docs.artifact,
      dispatchDocEdit: docs.docEdit,
      dispatch: async (argv) => {
        calls.push(`dispatch ${argv.join(" ")}`);
        return { code: 0, stdout: "Created ACME-9\n" };
      },
      graphCommand: async (argv) => {
        const planned = argv.includes("--dry-run");
        calls.push(`graph.ts ${argv[0]}${planned ? " --dry-run" : ""}`);
        if (argv[0] === "read") {
          const path = argv[argv.indexOf("--path") + 1] as string;
          return { code: 0, json: { sha256: sha256Hex(recordText(path)), front: {}, github: [] } };
        }
        const after = sha256Hex("written");
        if (planned)
          return { code: 0, json: { result: "planned", sha_expected: after, reverse: "undo" } };
        return { code: 0, json: { result: "written", sha_after: after, reverse: "undo" } };
      },
      now: () => new Date(),
      newId: () => `01930000-0000-7000-8000-${String(++n).padStart(12, "0")}`,
    },
  };
  return poll;
}
