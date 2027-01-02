import { afterAll, expect, test } from "bun:test";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import type { PiApi } from "@legion/pi-shared/pi-types";
import { z } from "zod";
import { createLegionTool } from "./tools";

const ROOT = path.resolve(import.meta.dir, "../../..");
const GUIDE = "docs/site/src/content/docs/legion/troubleshooting.md";
const BUILD_DISPATCH_CLI = "packages/envoy-client/scripts/build-dispatch-cli.sh";
const REGISTER_PLAN_FIELDS = ["artifactId", "version", "cancellations", "archives"];

const scratch: string[] = [];
afterAll(() => {
  for (const dir of scratch.splice(0)) rmSync(dir, { recursive: true, force: true });
});

function scratchDir(prefix: string): string {
  const dir = mkdtempSync(path.join(tmpdir(), prefix));
  scratch.push(dir);
  return dir;
}

const LAST_TASK_CANCELLATION = [
  {
    fact: "only the holder can amend the selected task plan",
    words: [/\b(only|must)\b/, /\b(own|owns|owner|hold|holds|holder)\b/, /\bplan\b/],
  },
  {
    fact: "the cancellation gives the task ID and the reason",
    words: [/\bcancellations\b/, /\btasks?\b/, /\b(id|ids)\b/, /\breason\b/],
  },
  {
    fact: "the amended plan can have zero tasks",
    words: [/\b(version|plan)\b/, /\b(no|zero) tasks\b|\bwithout (any )?tasks\b|\bempty\b/],
  },
  {
    fact: "cancelling unmerged work needs an archive",
    words: [
      /\barchives?\b/,
      /\bunmerged\b|\bnot (yet )?merged\b|\bnot reached the default branch\b/,
    ],
  },
  {
    fact: "the archive is a remote tag that reaches the reported revision",
    words: [/\btag\b/, /\bremote\b/, /\breach(es)?\b/, /\b(commit|revision)\b/],
  },
] as const;

function sentences(text: string): string[] {
  return text
    .replace(/`/g, "")
    .split(/(?<=[.!?])\s+|\n+/)
    .map((sentence) => sentence.trim().toLowerCase())
    .filter((sentence) => sentence !== "");
}

function untold(text: string): string[] {
  const said = sentences(text);
  return LAST_TASK_CANCELLATION.filter(
    ({ words }) => !said.some((sentence) => words.every((word) => word.test(sentence)))
  ).map(({ fact }) => fact);
}

const pi = {
  zod: z,
  sendMessage: () => undefined,
  appendEntry: () => undefined,
  getActiveTools: () => [],
  setActiveTools: async () => undefined,
  on: () => undefined,
  registerTool: () => undefined,
  registerCommand: () => undefined,
  registerMessageRenderer: () => undefined,
} as unknown as PiApi;

function refused(what: string): () => never {
  return () => {
    throw new Error(`reading the help calls no ${what}`);
  };
}

function legionToolRegisterPlanHelp(): string {
  const tool = createLegionTool({
    pi,
    daemon: refused("daemon"),
    controllerGrant: refused("controller grant"),
    onUpdateAnswered: () => undefined,
    handoffReport: refused("handoff report"),
    branchHead: refused("branch head"),
    dispatch: refused("Dispatch"),
    session: refused("session"),
  });
  const lines = tool.description.split("\n");
  const start = lines.findIndex((line) => line.startsWith("- `register_plan"));
  expect(start, "the Legion tool's description has no register_plan item").toBeGreaterThanOrEqual(
    0
  );
  const end = lines.findIndex((line, index) => index > start && /^(- |#)/.test(line));
  const item = lines.slice(start, end === -1 ? undefined : end).join("\n");
  const schema = z.toJSONSchema(tool.parameters as z.ZodType) as {
    properties: Record<string, { description?: string }>;
  };
  const fields = REGISTER_PLAN_FIELDS.map(
    (field) => `${field}: ${schema.properties[field]?.description ?? ""}`
  );
  return [item, ...fields].join("\n");
}

function shippedDispatchPlanRegisterHelp(): string {
  const bundle = scratchDir("register-plan-help-bundle-");
  const bunDir = path.dirname(process.execPath);
  const env = {
    PATH: `${bunDir}:${process.env.PATH ?? ""}`,
    HOME: scratchDir("register-plan-help-home-"),
  };
  const build = Bun.spawnSync(["bash", path.join(ROOT, BUILD_DISPATCH_CLI), bundle], { env });
  expect(build.exitCode, build.stderr.toString()).toBe(0);
  const help = Bun.spawnSync(
    [process.execPath, path.join(bundle, "dispatch.js"), "plan", "register", "--help"],
    { env: { ...env, TMPDIR: scratchDir("register-plan-help-tmp-") } }
  );
  expect(help.exitCode, help.stderr.toString()).toBe(0);
  return help.stdout.toString();
}

function guideOnCancellations(): string {
  const guide = readFileSync(path.join(ROOT, GUIDE), "utf8");
  const passages = guide
    .split(/\n\s*\n/)
    .filter((paragraph) => /\bcancellations\b/.test(paragraph.replace(/`/g, "")));
  expect(passages, `${GUIDE} says nothing of cancellations`).not.toEqual([]);
  return passages.join("\n\n");
}

test("the register_plan help of the Legion tool tells how to cancel the last task of a selected task plan", () => {
  expect(untold(legionToolRegisterPlanHelp()), "the register_plan help does not tell").toEqual([]);
});

test("the shipped dispatch plan register --help tells how to cancel the last task of a selected task plan", () => {
  expect(
    untold(shippedDispatchPlanRegisterHelp()),
    "dispatch plan register --help does not tell"
  ).toEqual([]);
});

test("the troubleshooting guide tells how to cancel the last task of a selected task plan", () => {
  expect(untold(guideOnCancellations()), `${GUIDE} does not tell`).toEqual([]);
});
