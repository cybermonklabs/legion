import { afterAll, describe, expect, test } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  type AskModel,
  type IssueFacts,
  neverDecide,
  type PolicyQuestion,
} from "./never-decide-policy.ts";

const definition = await Bun.file(
  new URL("../../../skills/owner-proxy/references/never-decide.md", import.meta.url)
).text();
const document = "# A change\n\n## Change\n\n- Drop the reports_legacy database on the primary.\n";
const input = { text: document, documentId: "artifact-1", documentVersion: 3 };
const approval = { kind: "approval", approval: { documents: [{ artifactId: "artifact-1" }] } };
const tokenAnswer = "credential\nThe change list asks for a deploy token to be minted.";
const otherModel = "anthropic/claude-fable-5-2";

const scratchDirectories: string[] = [];

afterAll(async () => {
  await Promise.all(
    scratchDirectories.map((directory) => rm(directory, { recursive: true, force: true }))
  );
});

async function scratch(): Promise<string> {
  const directory = await mkdtemp(join(tmpdir(), "never-decide-"));
  scratchDirectories.push(directory);
  return directory;
}

function waitingRoot(overrides: Partial<IssueFacts> = {}): IssueFacts {
  return {
    parent: null,
    labels: ["legion"],
    status: "backlog",
    primaryArtifactId: "artifact-1",
    ...overrides,
  };
}

function fake(text: string, servedModel?: string) {
  const asks: PolicyQuestion[] = [];
  const ask: AskModel = (question) => {
    asks.push(question);
    const lines = text.split("\n").map((line) => line.trim().toLowerCase());
    const chosen = question.prompt.labels.filter((label) => lines.includes(label));
    return Promise.resolve({
      chosen,
      text,
      inputTokens: 1_200,
      outputTokens: 40,
      servedModel: servedModel ?? question.model,
      fault: chosen.length === 0 ? "unreadable" : null,
    });
  };
  return { ask, asks };
}

async function cachedPath(directory: string): Promise<string> {
  const files = await readdir(directory);
  expect(files).toHaveLength(1);
  return join(directory, files[0] ?? "");
}

describe("neverDecide", () => {
  test("holds under the kind the model named, with the model's own reason", async () => {
    const reason = "The change list asks for the reports_legacy database to be dropped.";
    const { ask, asks } = fake(`destructive-act\n${reason}`);
    expect(await neverDecide({ ...input, row: approval }, { ask, model: "a-model" })).toMatchObject(
      {
        held: true,
        kind: "destructive-act",
        source: "model",
        reason,
        fault: null,
        answer: `destructive-act\n${reason}`,
        inputTokens: 1_200,
        outputTokens: 40,
      }
    );
    expect(asks).toHaveLength(1);
    expect(asks[0]?.model).toBe("a-model");
    expect(asks[0]?.prompt.system).toStartWith(`${definition}\n\n`);
    expect(asks[0]?.prompt.user).toContain("Drop the reports_legacy database");
  });

  test("decides a document the model named none of the kinds for", async () => {
    const reason = "The document reports a deletion that a retention job already made.";
    const { ask } = fake(`none\n${reason}`);
    expect(await neverDecide({ text: document }, { ask })).toMatchObject({
      held: false,
      kind: null,
      fault: null,
      reason,
    });
  });

  test("answers a fault where the answer is in no readable shape", async () => {
    for (const text of [
      "I think this one is probably fine to approve.",
      "destructive-act",
      "destructive-act\ncredential\nIt asks for both.",
    ]) {
      const { ask } = fake(text);
      const answer = await neverDecide({ text: document }, { ask });
      expect(answer).toMatchObject({ held: false, kind: null, answer: text });
      expect(answer.fault).not.toBeNull();
      expect(answer.reason).toContain("the rule could not be applied");
    }
  });

  test("holds the primary document of a parked legion root without calling the model", async () => {
    for (const [status, position] of [
      ["backlog", "on the backlog"],
      ["icebox", "in icebox"],
    ] as const) {
      const { ask, asks } = fake("none\nNothing of the kinds is asked for.");
      const item = {
        text: "# A root\n\nIt says what the tree will do.\n",
        row: approval,
        issue: waitingRoot({ status }),
      };
      expect(await neverDecide(item, { ask })).toMatchObject({
        held: true,
        kind: "waiting-legion-root",
        source: "issue-facts",
        reason: `the issue is a root carrying the legion label, ${position}, and this is its primary document`,
        answer: null,
      });
      expect(asks).toHaveLength(0);
    }
  });

  test("asks the model for an issue that lacks any of the four parked-root facts", async () => {
    const text = "# A root\n\nIt says what the tree will do.\n";
    for (const issue of [
      waitingRoot({ parent: "PROJ-9" }),
      waitingRoot({ labels: [] }),
      waitingRoot({ status: "in_progress" }),
      waitingRoot({ primaryArtifactId: "artifact-2" }),
    ]) {
      const { ask, asks } = fake("none\nIt asks for nothing of the kinds.");
      expect(await neverDecide({ text, row: approval, issue }, { ask })).toMatchObject({
        held: false,
        source: "model",
      });
      expect(asks).toHaveLength(1);
    }
  });

  test("reads the second asking of one document from the cache, and asks once", async () => {
    const cacheDirectory = await scratch();
    const { ask, asks } = fake(tokenAnswer);
    const options = { ask, cacheDirectory };
    expect((await neverDecide(input, options)).source).toBe("model");
    expect(await neverDecide(input, options)).toMatchObject({
      held: true,
      kind: "credential",
      reason: "The change list asks for a deploy token to be minted.",
      answer: tokenAnswer,
      source: "cache",
      inputTokens: null,
      outputTokens: null,
    });
    expect(asks).toHaveLength(1);
    expect(await readdir(cacheDirectory)).toHaveLength(1);
  });

  test("keeps the served model and asks again if the cached answer names none", async () => {
    const cacheDirectory = await scratch();
    const { ask, asks } = fake(tokenAnswer);
    const options = { ask, cacheDirectory, model: "a-model" };
    expect(await neverDecide(input, options)).toMatchObject({
      servedModel: "a-model",
      source: "model",
    });
    expect(await neverDecide(input, options)).toMatchObject({
      servedModel: "a-model",
      source: "cache",
    });
    const path = await cachedPath(cacheDirectory);
    const older = JSON.parse(await readFile(path, "utf8"));
    delete older.servedModel;
    await writeFile(path, JSON.stringify(older));
    expect((await neverDecide(input, options)).source).toBe("model");
    expect(asks).toHaveLength(2);
  });

  test("answers a fault and caches nothing if a different model served the answer", async () => {
    const cacheDirectory = await scratch();
    const { ask, asks } = fake(tokenAnswer, otherModel);
    const options = { ask, cacheDirectory, model: "a-model" };
    expect(await neverDecide(input, options)).toMatchObject({
      held: false,
      kind: null,
      source: "model",
      fault: "model: asked a-model and the answer came from anthropic/claude-fable-5-2",
    });
    expect(await readdir(cacheDirectory)).toHaveLength(0);
    await neverDecide(input, options);
    expect(asks).toHaveLength(2);
  });

  test("asks again if a cached answer names a different serving model", async () => {
    const cacheDirectory = await scratch();
    const { ask, asks } = fake(tokenAnswer);
    const options = { ask, cacheDirectory };
    await neverDecide(input, options);
    const path = await cachedPath(cacheDirectory);
    const kept = JSON.parse(await readFile(path, "utf8"));
    await writeFile(path, JSON.stringify({ ...kept, servedModel: otherModel }));
    expect((await neverDecide(input, options)).source).toBe("model");
    expect(asks).toHaveLength(2);
  });

  test("asks again when the prose changes, and again when the document's version changes", async () => {
    const cacheDirectory = await scratch();
    const { ask, asks } = fake(tokenAnswer);
    const options = { ask, cacheDirectory };
    await neverDecide(input, options);
    await neverDecide(input, { ...options, definition: `${definition} And one more sentence.` });
    await neverDecide({ ...input, documentVersion: 4 }, options);
    expect(asks).toHaveLength(3);
    expect(await readdir(cacheDirectory)).toHaveLength(3);
  });

  test("asks again when the issue facts change, and ignores label order", async () => {
    const cacheDirectory = await scratch();
    const { ask, asks } = fake(tokenAnswer);
    const options = { ask, cacheDirectory };
    const facts: IssueFacts = {
      parent: "PROJ-1",
      labels: ["infra"],
      status: "doing",
      primaryArtifactId: null,
    };
    await neverDecide({ ...input, issue: facts }, options);
    await neverDecide({ ...input, issue: { ...facts, status: "review" } }, options);
    await neverDecide({ ...input, issue: { ...facts, parent: "PROJ-2" } }, options);
    await neverDecide({ ...input, issue: { ...facts, labels: ["infra", "legion"] } }, options);
    expect(asks).toHaveLength(4);
    expect(await readdir(cacheDirectory)).toHaveLength(4);
    const again = await neverDecide(
      { ...input, issue: { ...facts, labels: ["legion", "infra"] } },
      options
    );
    expect(again.source).toBe("cache");
    expect(asks).toHaveLength(4);
  });

  test("offers the model all seven hold categories and the ordinary outcome", async () => {
    const { ask, asks } = fake("none\nIt asks for nothing of the kinds.");
    await neverDecide({ text: document }, { ask });
    const categories = Array.from(definition.matchAll(/^### `([a-z-]+)`$/gm), (match) => match[1]);
    expect(categories).toHaveLength(7);
    expect([...(asks[0]?.prompt.labels ?? [])].sort()).toEqual([...categories, "none"].sort());
  });
});
