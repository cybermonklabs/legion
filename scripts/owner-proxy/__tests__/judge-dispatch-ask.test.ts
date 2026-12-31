import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { readJudgeFacts } from "../../../skills/owner-proxy/scripts/lib/judge-files.ts";
import { writeJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import {
  describeDispatchItem,
  dispatchArgument,
  dispatchAskTarget,
  dispatchFacts,
} from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";

const project = "EXAMPLE";
const issue = `${project}-12`;
const askId = "843b4aec-2804-42a5-9459-c60603000001";
const artifact = "843b4aec-2804-42a5-9459-c60603000003";
const slug = "notes-md";
const at = "2026-04-01T01:00:00Z";
const askPath = `/api/v1/asks/${askId}`;
const artifactPath = `/api/v1/artifacts/${artifact}`;
const ask = { id: askId, kind: "question", created_at: at };

test("binds an issue ask to the issue and its project", async () => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const get = async (path: string) => {
    expect(path).toBe(askPath);
    return { ask: { ...ask, issue_key: issue } };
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
  const get = async (path: string) => {
    switch (path) {
      case askPath:
        return {
          ask: {
            ...ask,
            issue_key: null,
            artifact_id: artifact,
            anchor: { version: 1 },
            question: "Publish these notes?",
          },
        };
      case artifactPath:
        return {
          id: artifact,
          project,
          issue_key: null,
          slug,
          name: "notes.md",
          versions: [{ number: 1 }, { number: 2 }],
        };
      case `${artifactPath}/versions/1`:
        return { number: 1, markdown: "A fact from the anchored document." };
      case `${artifactPath}/comments`:
        return [];
      default:
        throw new Error(`Unexpected read ${path}`);
    }
  };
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
  const get = async (path: string) => {
    if (path === askPath)
      return {
        ask: {
          ...ask,
          issue_key: issue,
          question,
          options: [{ label: "A", description: "The asker recommends A instead." }, { label: "B" }],
        },
      };
    if (path === `/api/v1/issues/${issue}`) return { title: "Build selection", status: "active" };
    if (path === `/api/v1/issues/${issue}/comments`) return [];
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

test("refuses a dated question whose wording is absent from the historical response", async () => {
  const ref = `dispatch://${issue}/ask/${askId}`;
  const cuts: (string | undefined)[] = [];
  const get = async (path: string, cut?: string) => {
    expect(path).toBe(askPath);
    cuts.push(cut);
    return {
      ask: {
        ...ask,
        issue_key: issue,
        state: "answered",
        ...(cut === undefined ? { question: "Later restored wording" } : {}),
      },
    };
  };
  const work = await describeDispatchItem(ref, get);
  await expect(dispatchArgument(work, get)).rejects.toThrow(
    "The dated Dispatch question has no readable wording"
  );
  expect(cuts).toEqual([undefined, at]);
});

test.each([
  { name: "edited", editedAt: "2026-04-01T03:00:00.000Z", askedOfAt: null },
  {
    name: "re-asked after its edit",
    editedAt: "2026-04-01T01:30:00.000Z",
    askedOfAt: "2026-04-01T03:00:00.000Z",
  },
])(
  "a question $name serves only evidence available before the revised request",
  async ({ editedAt, askedOfAt }) => {
    const ref = `dispatch://${issue}/ask/${askId}`;
    const created = "2026-04-01T01:00:00.000Z";
    const comments = [
      {
        id: "before-request",
        created_at: "2026-04-01T02:00:00.000Z",
        author: { id: "owner" },
        body: "Use B.",
      },
      {
        id: "at-request",
        created_at: "2026-04-01T03:00:00.000Z",
        author: { id: "owner" },
        body: "Use C.",
      },
      {
        id: "after-request",
        created_at: "2026-04-01T04:00:00.000Z",
        author: { id: "owner" },
        body: "Use D.",
      },
    ];
    const get = async (path: string, cut?: string) => {
      if (path === askPath)
        return {
          ask: {
            ...ask,
            issue_key: issue,
            created_at: created,
            edited_at: editedAt,
            asked_of_at: askedOfAt,
          },
        };
      if (path === `/api/v1/issues/${issue}`) return { title: "Build selection", status: "active" };
      if (path === `/api/v1/issues/${issue}/comments`)
        return comments.filter(
          (comment) => cut === undefined || Date.parse(comment.created_at) <= Date.parse(cut)
        );
      throw new Error(`Unexpected read ${path}`);
    };
    const work = await describeDispatchItem(ref, get);
    expect(work.revision).toBe(editedAt);
    const facts = await dispatchFacts(work, "owner", get);
    expect(facts.cannotRead).toBeUndefined();
    const links = facts.evidence.map((evidence) => evidence.link);
    expect(links).toContain(`dispatch://${issue}/comment/before-request`);
    expect(links).not.toContain(`dispatch://${issue}/comment/at-request`);
    expect(links).not.toContain(`dispatch://${issue}/comment/after-request`);
  }
);

const microsecondCreation = "2026-04-01T01:00:00.123450Z";
const microsecondEdit = "2026-04-01T01:00:00.123453Z";
const microsecondReask = "2026-04-01T01:00:00.123456Z";
const creationWithoutTrailingZero = "2026-04-01T01:00:00.12345Z";
const creationWithExtraZero = "2026-04-01T01:00:00.1234500Z";

test.each([
  {
    name: "a later re-ask",
    editedAt: microsecondEdit,
    askedOfAt: microsecondReask,
    arrived: microsecondReask,
    requestTime: microsecondReask,
    evidenceCut: "2026-04-01T01:00:00.123455Z",
  },
  {
    name: "an edit later than the re-ask",
    editedAt: microsecondReask,
    askedOfAt: microsecondEdit,
    arrived: microsecondReask,
    requestTime: microsecondReask,
    evidenceCut: "2026-04-01T01:00:00.123455Z",
  },
  {
    name: "an edit tied with creation",
    editedAt: creationWithoutTrailingZero,
    askedOfAt: null,
    arrived: creationWithoutTrailingZero,
    requestTime: microsecondCreation,
    evidenceCut: "2026-04-01T01:00:00.123449Z",
  },
  {
    name: "a re-ask tied with the edit and creation",
    editedAt: creationWithoutTrailingZero,
    askedOfAt: creationWithExtraZero,
    arrived: creationWithExtraZero,
    requestTime: microsecondCreation,
    evidenceCut: "2026-04-01T01:00:00.123449Z",
  },
])(
  "a question selects $name at microsecond precision",
  async ({ editedAt, askedOfAt, arrived, requestTime, evidenceCut }) => {
    const comments = [
      { id: "latest-sibling", created_at: evidenceCut, body: "Keep the existing queue." },
      { id: "at-request", created_at: requestTime, body: "The request just changed." },
      { id: "after-request", created_at: "2026-04-01T01:00:00.123457Z", body: "Use a new queue." },
    ];
    let commentsCut: string | undefined;
    const get = async (path: string, cut?: string) => {
      if (path === askPath)
        return {
          ask: {
            ...ask,
            issue_key: issue,
            created_at: microsecondCreation,
            edited_at: editedAt,
            asked_of_at: askedOfAt,
          },
        };
      if (path === `/api/v1/issues/${issue}`) return { title: "Build selection", status: "active" };
      if (path === `/api/v1/issues/${issue}/comments`) {
        commentsCut = cut;
        return comments
          .filter((comment) => cut === undefined || comment.created_at <= cut)
          .map((comment) => ({ ...comment, author: { id: "owner" } }));
      }
      throw new Error(`Unexpected read ${path}`);
    };
    const work = await describeDispatchItem(`dispatch://${issue}/ask/${askId}`, get);
    const facts = await dispatchFacts(work, "owner", get);
    expect(facts.cannotRead).toBeUndefined();
    expect(work.revision).toBe(editedAt);
    expect({
      arrived: work.arrived,
      commentsCut,
      links: facts.evidence.map(({ link }) => link),
    }).toEqual({
      arrived,
      commentsCut: evidenceCut,
      links: [`dispatch://${issue}`, `dispatch://${issue}/comment/latest-sibling`],
    });
  }
);

test("dated instructions exclude a principle learned one microsecond after the cutoff", async () => {
  const directory = await mkdtemp(join(tmpdir(), "owner-proxy-dated-instructions-"));
  try {
    const configPath = join(directory, "config.json");
    await writeFile(
      configPath,
      JSON.stringify({
        owner: { email: "owner@example.test", github: "fixture-owner" },
        model: "fixture/model",
        ledger: join(directory, "ledger.md"),
        report_to: `file:${join(directory, "reports.jsonl")}`,
        kinds: {
          approvals: "off",
          questions: "shadow",
          code_owner_reviews: "off",
          deployments: "off",
        },
      })
    );
    const fields = {
      type: "principle_line",
      kind: "proxy",
      session: "learning-session",
      actor: "learning-session",
      project,
    };
    const prior = newEntry({
      ...fields,
      at: "2026-04-01T01:00:00.123455Z",
      line: "Use the existing queue.",
    });
    const later = newEntry({
      ...fields,
      at: "2026-04-01T01:00:00.123456Z",
      line: "Move to the new queue.",
    });
    await writeJudgeInstructions(
      directory,
      loadConfig(configPath),
      project,
      [prior, later],
      prior.at
    );
    const { learned } = await Bun.file(join(directory, "instructions.json")).json();
    expect(learned).toEqual([prior]);
  } finally {
    await rm(directory, { recursive: true });
  }
});

test("a saved question packet cannot expose the asker's prose to the early reader", async () => {
  const packetDir = await mkdtemp(join(tmpdir(), "owner-proxy-old-question-"));
  try {
    const item = {
      item: `dispatch://${issue}/ask/${askId}`,
      kind: "questions" as const,
      project,
      arrived: at,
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
        arrived: at,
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
    const dated = { ...packet, item: { ...item, evidence_at: "2026-04-01T00:59:59.999Z" }, facts };
    await writeFile(path, JSON.stringify({ ...dated, facts: { ...facts, options: ["Choose B"] } }));
    await expect(readJudgeFacts(job)).rejects.toThrow("contains withheld options");
    await writeFile(path, JSON.stringify(dated));
    expect((await readJudgeFacts(job)).facts.subject).toBe("Answer the Dispatch question.");
  } finally {
    await rm(packetDir, { recursive: true });
  }
});
