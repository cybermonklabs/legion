import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeFacts } from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import {
  describeDispatchItem,
  dispatchArgument,
  dispatchAskTarget,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const project = "EXAMPLE";
const issue = `${project}-12`;
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const artifact = "843b4aec-2804-42a5-9459-c60603000003";
const slug = "notes-md";
const at = "2026-04-01T01:00:00Z";
const askPath = `/api/v1/asks/${askId}`;
const artifactPath = `/api/v1/artifacts/${artifact}`;
const ask = { id: askId, kind: "question", created_at: at };
const cutAt = "2026-04-01T00:59:59.999999Z";
const versionOne = {
  number: 1,
  named: true,
  summary: null,
  authors: [{ kind: "user", id: "owner@example.test", proven: true }],
  created_at: "2026-04-01T00:30:00.000123Z",
};
const versionTwo = { ...versionOne, number: 2, created_at: "2026-04-01T01:10:00.000345Z" };

function askRead(value: Record<string, unknown>) {
  return {
    ask: { ...ask, state: "open", ...value },
    replies: [],
    edits: [],
    answers: [],
    followers: [],
    claimant: null,
    route: null,
    route_holder: null,
  };
}

test("the judge command leaves a saved learning ask with the owner under either reference", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-judge-learning-"));
  try {
    const path = join(dir, "proxy.yaml");
    const ledgerPath = join(dir, "records.md");
    await writeFile(
      path,
      `owner:\n  email: owner@example.test\n  github: fixture-owner\nmodel: fixture/model\nledger: ${ledgerPath}\nreport_to: file\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`
    );
    await writeFile(join(dir, "dispatch"), "#!/bin/sh\nexit 79\n", { mode: 0o700 });
    const ledger = openLedger(ledgerPath);
    const uuidRef = `dispatch://${project}/artifact/${artifact}/ask/${askId}`;
    const slugRef = `dispatch://${project}/artifact/${slug}/ask/${askId}`;
    await ledger.append(
      newEntry({
        type: "learning_batch",
        kind: "proxy",
        actor: "agent:fixture",
        session: "fixture",
        state: "open",
        batch_key: `owner-proxy:${"a".repeat(64)}`,
        ask_id: askId,
        ask_ref: uuidRef,
        opened_event_id: 19,
      })
    );
    const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
      .pathname;
    const env = {
      ...process.env,
      DISPATCH_URL: "http://127.0.0.1:1",
      PATH: `${dir}:${process.env.PATH}`,
      XDG_STATE_HOME: dir,
    };
    const inputs = [
      { args: ["--item", slugRef, "--ledger", ledgerPath], stdin: undefined },
      {
        args: ["--work-json", "-"],
        stdin: Buffer.from(
          JSON.stringify({
            kind: "questions",
            item: uuidRef,
            project,
            revision: null,
            arrived: at,
            free_at: at,
            entry_id: null,
            mode: "shadow",
          })
        ),
      },
    ];
    for (const { args, stdin } of inputs) {
      const response = Bun.spawnSync([process.execPath, cli, "judge", "--config", path, ...args], {
        env,
        stdin,
      });
      expect(response.exitCode).toBe(1);
      expect(JSON.parse(response.stdout.toString())).toEqual({
        error: "The owner answers the proxy's learning asks",
      });
    }
    expect((await ledger.readDays()).map(({ type }) => type)).toEqual(["learning_batch"]);
  } finally {
    await rm(dir, { force: true, recursive: true });
  }
}, 5_000);

test("binds an issue ask to the issue and its project", async () => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const get = async (path: string, cut?: string) => {
    expect(path).toBe(askPath);
    expect(cut).toBeUndefined();
    return askRead({ issue_key: issue });
  };
  expect(dispatchAskTarget(ref)).toEqual({ issue, project, id: askId });
  expect(await describeDispatchItem(ref, get)).toMatchObject({ issue, project, item: ref });
  const documentRef = `dispatch://${issue}/artifact/${slug}/ask/${askId}`;
  expect(await describeDispatchItem(documentRef, get)).toMatchObject({
    issue,
    project,
    artifact: slug,
    item: documentRef,
  });
  await expect(describeDispatchItem(`dispatch://${project}-13/ask/${askId}`, get)).rejects.toThrow(
    "Dispatch returned an ask other than the requested item"
  );
});

test("binds a project-document ask to the artifact ID or slug within its project", async () => {
  function documentRead(anchor: number) {
    return async (path: string, cut?: string) => {
      switch (path) {
        case askPath:
          expect(cut).toBeUndefined();
          return askRead({
            issue_key: null,
            artifact_id: artifact,
            anchor: { version: anchor },
            question: "Publish these notes?",
          });
        case artifactPath:
          expect([undefined, cutAt]).toContain(cut);
          return {
            id: artifact,
            project,
            issue_key: null,
            slug,
            name: "notes.md",
            versions: cut ? [versionOne] : [versionOne, versionTwo],
          };
        case `${artifactPath}/versions/1`:
          expect(cut).toBe(cutAt);
          return { ...versionOne, markdown: "A fact from the anchored document." };
        case `${artifactPath}/versions/2`:
          expect(cut).toBe(cutAt);
          throw new Error("404 VERSION_NOT_FOUND: notes.md has no version 2 at the cutoff");
        case `${artifactPath}/versions/3`:
          expect(cut).toBe(cutAt);
          throw new Error("404 VERSION_NOT_FOUND: notes.md has no version 3");
        case `${artifactPath}/comments`:
          expect(cut).toBe(cutAt);
          return [];
        default:
          throw new Error(`Unexpected read ${path}`);
      }
    };
  }
  const get = documentRead(1);
  const ref = `dispatch://${project}/artifact/${artifact}/ask/${askId}`;
  expect(dispatchAskTarget(ref)).toEqual({ project, artifact, id: askId });
  const described = await describeDispatchItem(ref, get);
  expect(described).toMatchObject({ project, id: askId, item: ref });
  expect(await dispatchFacts(described, "owner", get)).toEqual({
    subject: "Answer the Dispatch question.",
    evidence: [
      {
        link: `dispatch://${project}/artifact/${artifact}`,
        text: JSON.stringify({ name: "notes.md", project, slug }),
      },
      {
        link: `dispatch://${project}/artifact/${artifact}@v1`,
        text: "A fact from the anchored document.",
      },
    ],
  });
  for (const [anchor, reason] of [
    [2, "404 VERSION_NOT_FOUND: notes.md has no version 2 at the cutoff"],
    [3, "404 VERSION_NOT_FOUND: notes.md has no version 3"],
  ] as const) {
    expect(await dispatchFacts(described, "owner", documentRead(anchor))).toEqual({
      subject: "Answer the Dispatch question.",
      evidence: [
        {
          link: `dispatch://${project}/artifact/${artifact}`,
          text: JSON.stringify({ name: "notes.md", project, slug }),
        },
      ],
      cannotRead: reason,
    });
  }
  const withoutHistory = async (path: string, cut?: string) => {
    if (path === artifactPath && cut)
      throw new Error("The document had no readable version at the cutoff");
    return get(path);
  };
  const dated = { ...described, evidence_at: "2026-04-01T00:59:59.999Z" };
  expect(await dispatchFacts(dated, "owner", withoutHistory)).toEqual({
    subject: "Answer the Dispatch question.",
    evidence: [],
    cannotRead: "The document had no readable version at the cutoff",
  });
  expect(await dispatchArgument(dated, withoutHistory)).toBe("Publish these notes?");
  const slugRef = `dispatch://${project}/artifact/${slug}/ask/${askId}`;
  expect(await describeDispatchItem(slugRef, get)).toMatchObject({
    project,
    artifact,
    item: slugRef,
  });
  for (const [owner, document] of [
    ["OTHER", artifact],
    [project, "wrong-document"],
  ]) {
    await expect(
      describeDispatchItem(`dispatch://${owner}/artifact/${document}/ask/${askId}`, get)
    ).rejects.toThrow("Dispatch returned an ask other than the requested item");
  }
  expect(() => dispatchAskTarget(`dispatch://${project}/ask/${askId}`)).toThrow();
});

test.each([
  "Which build should run? Recommendation: choose B because it is faster.",
  "Which build should run? I would choose B because it is faster.",
])("withholds the entire free-text question before judgement: %s", async (question) => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const get = async (path: string, cut?: string) => {
    if (path === askPath) {
      expect(cut).toBeUndefined();
      return askRead({
        issue_key: issue,
        question,
        options: [{ label: "A", description: "The asker recommends A instead." }, { label: "B" }],
      });
    }
    if (path === `/api/v1/issues/${issue}`) {
      expect(cut).toBe(cutAt);
      return { key: issue, project, title: "Build selection", status: "active", open_asks: [] };
    }
    if (path === `/api/v1/issues/${issue}/comments`) {
      expect(cut).toBe(cutAt);
      return [];
    }
    throw new Error(`Unexpected read ${path}`);
  };
  const work = await describeDispatchItem(ref, get);
  const facts = await dispatchFacts(work, "owner", get);
  expect(facts.subject).toBe("Answer the Dispatch question.");
  expect(facts).not.toHaveProperty("options");
  expect(facts).not.toHaveProperty("multiple");
  expect(facts.evidence[0]?.text).toContain("Build selection");
  expect(JSON.stringify(facts)).not.toContain("faster");
  expect(JSON.stringify(facts)).not.toContain("recommends");
  expect(await dispatchArgument(work, get)).toBe(
    `${question}\n\nOffered options (choose one)\n- A: The asker recommends A instead.\n- B`
  );
});

test("a saved question packet cannot expose the asker's prose to the early reader", async () => {
  const packetDir = await mkdtemp(join(tmpdir(), "owner-proxy-old-question-"));
  try {
    const item = {
      item: `dispatch://${issue}/ask/${askId}`,
      kind: "questions" as const,
      project,
      arrived: "2026-04-01T01:00:00.000001Z",
      revision: null,
    };
    const job = {
      checkout: packetDir,
      configPath: join(packetDir, "config.yaml"),
      ledger: join(packetDir, "ledger.md"),
      session: askId,
      standalone: false,
      started: at,
      work: {
        ...item,
        packetDir,
        entry_id: null,
        free_at: null,
        mode: "shadow" as const,
      },
    };
    const path = join(packetDir, "facts.json");
    const packet = {
      item,
      facts: { subject: "I would choose B because it is faster.", evidence: [] },
      withheld: [],
    };
    await writeFile(path, JSON.stringify(packet));
    await expect(readJudgeFacts(job)).rejects.toThrow(
      "The question facts packet contains an unsealed subject"
    );
    const facts = { ...packet.facts, subject: "Answer the Dispatch question." };
    await writeFile(path, JSON.stringify({ ...packet, facts }));
    await expect(readJudgeFacts(job)).rejects.toThrow("does not use the decision evidence cutoff");
    const dated = {
      ...packet,
      item: { ...item, evidence_at: "2026-04-01T01:00:00.000000Z" },
      facts,
    };
    await writeFile(path, JSON.stringify({ ...dated, facts: { ...facts, options: ["Choose B"] } }));
    await expect(readJudgeFacts(job)).rejects.toThrow("contains withheld options");
    await writeFile(path, JSON.stringify(dated));
    expect((await readJudgeFacts(job)).facts.subject).toBe("Answer the Dispatch question.");
  } finally {
    await rm(packetDir, { recursive: true });
  }
});
