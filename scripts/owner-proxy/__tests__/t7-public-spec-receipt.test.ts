import { expect, test } from "bun:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import {
  encodePublicLearningKeepOption,
  encodePublicLearningOption,
  encodePublicLearningProposal,
  encodePublicLearningVersionSummary,
  matchesPublicLearnedSpecVersion,
  publicLearningWriteKey,
} from "../../../skills/owner-proxy/scripts/lib/learning-public-receipt.ts";

const moduleUrl = new URL(
  "../../../skills/owner-proxy/scripts/lib/learning-public-receipt.ts",
  import.meta.url
);
const artifact = {
  artifact: "11111111-1111-4111-8111-111111111111",
  document: "spec-PROJECT.md",
  project: "PROJECT",
  slug: "spec-project-md",
};
const otherArtifact = "22222222-2222-4222-8222-222222222222";
const askId = "33333333-3333-4333-8333-333333333333";
const learningTo = "dispatch://LEARN-1";
const askRef = `${learningTo}/ask/${askId}`;
const owner = "owner@example.test";
const writeKey = `owner-proxy:${"a".repeat(64)}`;
const askKey = `owner-proxy:${"b".repeat(64)}`;
const question = `Which project spec edits do you approve for 2026-12-30? Select every edit to apply.\n\nOwner proxy request key: ${askKey}`;
const source = "dispatch://PROJECT-2/comment/44444444-4444-4444-8444-444444444444";
const edit = {
  ...artifact,
  block: "second",
  baseVersion: 1,
  old: "Old second.",
  text: "New second.",
  source,
};
const v1 = {
  version: 1,
  markdown: "Café first.\n\nOld second.\n",
  paragraphs: [
    ["first", "Café first."],
    ["second", "Old second."],
  ],
};
const v2 = {
  version: 2,
  markdown: "New first.\n\nOld second.\n",
  paragraphs: [
    ["first", "New first."],
    ["second", "Old second."],
  ],
};
const v3 = {
  version: 3,
  markdown: "New first.\n\nNew second.\n",
  paragraphs: [
    ["first", "New first."],
    ["second", "New second."],
  ],
};
const plannedAt = "2026-12-29T23:00:00Z";
const visibleAt = "2026-12-29T23:00:00.006618Z";
const openedAt = "2026-12-30T00:00:00.000001Z";
const answeredAt = "2026-12-30T00:00:00.000004Z";
const writtenAt = "2026-12-30T00:00:00.000007Z";
const issueRoot = "/api/v1/issues/LEARN-1";
const artifactRoot = `/api/v1/artifacts/${artifact.artifact}`;
const writer = { kind: "session", id: "test-writer", proven: true };
const person = { kind: "user", id: owner, proven: true };
const askPath = `/api/v1/asks/${askId}`;
const openingPath = `${issueRoot}/events?ids=20`;
const answersPath = `${issueRoot}/events?after=5&order=asc&limit=100`;
const issueEventsPath = `${issueRoot}/events?after=0&order=asc&limit=100`;
const artifactEventsPath = `${artifactRoot}/events?after=0&order=asc&limit=100`;
const plannedPath = `${artifactRoot}/versions/1`;
const versionBlocksPath = `${plannedPath}?blocks=true`;
const historicalPath = `${artifactRoot}/text?blocks=true&as_of=${encodeURIComponent(plannedAt)}`;
const visibleHistoryPath = `${artifactRoot}/text?blocks=true&as_of=${encodeURIComponent(visibleAt)}`;
const liveTextPath = `${artifactRoot}/text?blocks=true`;
const proposalRef = `${learningTo}/artifact/learning-proposal@v2`;
const proposalId = "55555555-5555-4555-8555-555555555555";
const proposalMetadataPath = `${issueRoot}/artifacts/learning-proposal`;
const proposalPath = `/api/v1/artifacts/${proposalId}/versions/2`;
const proposalIdentity = {
  id: proposalId,
  issue_key: "LEARN-1",
  slug: "learning-proposal",
  kind: "doc",
};
const proposalCreated = {
  id: 18,
  seq: 4,
  type: "artifact.created",
  issue_key: "LEARN-1",
  artifact_id: null,
  actor: writer,
  created_at: visibleAt,
  payload: { artifact: { ...proposalIdentity, created_by: writer } },
};

function fixture(description: string, label = "Edit 2", selected = ["Edit 1", label]) {
  const option = (id: string, label: string, description: string) => ({ id, label, description });
  const opened = {
    id: askId,
    issue_key: "LEARN-1",
    artifact_id: null,
    block_id: null,
    kind: "question",
    author: writer,
    multiple: true,
    asked_of: owner,
    opened_event_id: 20,
    question,
    options: [
      option(
        "b2",
        "Edit 1",
        encodePublicLearningOption({
          ...edit,
          block: "first",
          old: "Café first.",
          text: "New first.",
        })
      ),
      option("b3", label, description),
    ],
  };
  const answer = { user: owner, selected, text: null, at: answeredAt };
  const ask = { ...opened, state: "answered", answer };
  const opening = {
    id: 20,
    seq: 5,
    type: "ask.opened",
    issue_key: "LEARN-1",
    artifact_id: null,
    created_at: openedAt,
    actor: writer,
    payload: opened,
  };
  const answered = {
    ...opening,
    id: 21,
    seq: 6,
    type: "ask.answered",
    actor: person,
    created_at: answeredAt,
    payload: { ...ask },
  };
  const nativeBase = { number: 1, created_at: plannedAt, markdown: v1.markdown };
  const historical = {
    version: 1,
    markdown: nativeBase.markdown,
    unsettled: false,
    blocks: [
      { id: "first", type: "paragraph", from: 0, to: 12 },
      { id: "second", type: "paragraph", from: 14, to: 25 },
    ],
  };
  return {
    ask,
    opening,
    answered,
    nativeBase,
    historical,
    responses: {
      [askPath]: { ask },
      [openingPath]: [opening],
      [answersPath]: [answered],
      [plannedPath]: nativeBase,
      [artifactRoot]: { id: artifact.artifact, created_at: visibleAt },
      [visibleHistoryPath]: historical,
    },
  };
}

function candidate(label = "Edit 2") {
  return {
    ...v3,
    createdAt: writtenAt,
    summary: encodePublicLearningVersionSummary(askRef, label, writeKey),
  };
}

interface FixtureSnapshot {
  version: number;
  markdown: string;
  paragraphs: string[][];
}

interface FixtureVersion extends FixtureSnapshot {
  createdAt: string;
  summary: string;
}

type ReadCase = {
  base?: FixtureSnapshot;
  candidate?: FixtureVersion;
  responses: Record<string, unknown>;
};

async function coldRead(cases: Record<string, ReadCase>, detailed = false) {
  const state = mkdtempSync(join(tmpdir(), "public-learning-reader-"));
  try {
    const child = Bun.spawnSync(
      [
        process.execPath,
        "--no-env-file",
        "-e",
        `
      import * as receipt from ${JSON.stringify(moduleUrl.href)};
      const verify = receipt.${detailed ? "readPublicLearnedSpecVersion" : "matchesPublicLearnedSpecVersion"};
      const cases = await new Response(Bun.stdin.stream()).json();
      const results = {};
      for (const [name, input] of Object.entries(cases)) {
        const snapshot = (value) => ({ ...value, paragraphs: new Map(value.paragraphs) });
        results[name] = (await verify({
          artifact: ${JSON.stringify(artifact)}, learningTo: ${JSON.stringify(learningTo)}, owner: ${JSON.stringify(owner)},
          base: snapshot(input.base), candidate: snapshot(input.candidate),
          read: async (path) => {
            if (!(path in input.responses)) throw new Error("Unexpected Dispatch read: " + path);
            return input.responses[path];
          },
        })) ?? null;
      }
      console.log(JSON.stringify(results));
    `,
      ],
      {
        cwd: state,
        env: { HOME: state, XDG_CONFIG_HOME: state, XDG_STATE_HOME: state, PATH: state },
        stdin: Buffer.from(
          JSON.stringify(
            Object.fromEntries(
              Object.entries(cases).map(([name, item]) => [
                name,
                { base: v2, candidate: candidate(), ...item },
              ])
            )
          )
        ),
        stdout: "pipe",
        stderr: "pipe",
        timeout: 5_000,
      }
    );
    if (child.exitCode !== 0) throw new Error(child.stderr.toString());
    return JSON.parse(child.stdout.toString());
  } finally {
    rmSync(state, { force: true, recursive: true });
  }
}

test("a fresh reader replays the first immutable version before its creation cut is visible", async () => {
  const { nativeBase, responses } = fixture(encodePublicLearningOption(edit));
  expect(
    await coldRead({
      firstVersion: {
        responses: {
          ...responses,
          [historicalPath]: undefined,
          [versionBlocksPath]: { ...nativeBase, blocks: [] },
        },
      },
    })
  ).toEqual({ firstVersion: true });
});

test("a fresh reader verifies the selected edit against its proposal base and the approved predecessor", async () => {
  const inline = encodePublicLearningOption(edit);
  const { ask, opening, answered, nativeBase, historical, responses } = fixture(inline);
  const proposed = encodePublicLearningOption(edit, proposalRef);
  const pinned = {
    ...fixture(proposed).responses,
    [proposalMetadataPath]: proposalIdentity,
    [issueEventsPath]: [proposalCreated, opening, answered],
  };
  const markdown = encodePublicLearningProposal(edit);
  const fixed = { number: 2, created_at: plannedAt, markdown };
  const quoted = "Old second says ````x`y````.";
  const pinnedQuote = encodePublicLearningProposal({ ...edit, old: quoted });
  expect(pinnedQuote).toBe(
    "# Proposed Spec edit\n\n`````text\nDocument spec-PROJECT.md in PROJECT\nSlug: spec-project-md\n" +
      "Target: dispatch://PROJECT/artifact/11111111-1111-4111-8111-111111111111@v1#b-second\n\n" +
      'Old: "Old second says ````x`y````."\nNew: "New second."\n\n' +
      "[Owner's decision](dispatch://PROJECT-2/comment/44444444-4444-4444-8444-444444444444)\n`````\n"
  );
  const quotedNativeBase = { ...nativeBase, markdown: `Café first.\n\n${quoted}\n` };
  const quotedHistory = {
    ...historical,
    markdown: quotedNativeBase.markdown,
    blocks: [historical.blocks[0], { ...historical.blocks[1], to: 14 + Buffer.byteLength(quoted) }],
  };
  const liveText = { ...historical, version: 4 };
  const wrongOption = (change: Partial<typeof edit>) =>
    fixture(encodePublicLearningOption({ ...edit, ...change })).responses;
  const appended = {
    ...v2,
    version: 3,
    markdown: `${v2.markdown}\nNew second.\n`,
    paragraphs: [...v2.paragraphs, ["new-block", "New second."]],
  };
  expect(
    await coldRead({
      bothProposedFromV1: { responses },
      append: {
        candidate: { ...candidate(), ...appended },
        responses: fixture(encodePublicLearningOption({ ...edit, block: null, old: null }))
          .responses,
      },
      pinned: { responses: { ...pinned, [proposalPath]: fixed } },
      pinnedQuote: {
        base: {
          ...v2,
          markdown: `New first.\n\n${quoted}\n`,
          paragraphs: [
            ["first", "New first."],
            ["second", quoted],
          ],
        },
        responses: {
          ...pinned,
          [plannedPath]: quotedNativeBase,
          [visibleHistoryPath]: quotedHistory,
          [proposalPath]: { ...fixed, markdown: pinnedQuote },
        },
      },
      unticked: { responses: fixture(inline, "Edit 2", ["Edit 1"]).responses },
      revertSelected: {
        candidate: candidate("Revert"),
        responses: fixture(inline, "Revert").responses,
      },
      replacementAnswer: {
        responses: {
          ...responses,
          [answersPath]: [
            {
              ...answered,
              payload: {
                ...answered.payload,
                previous_answer: { ...ask.answer, selected: ["Edit 1"] },
              },
            },
          ],
        },
      },
      laterDifferentAnswer: {
        responses: {
          ...responses,
          [askPath]: { ask: { ...ask, answer: { ...ask.answer, at: writtenAt } } },
        },
      },
      differentOpening: {
        responses: {
          ...responses,
          [openingPath]: [
            { ...opening, payload: { ...opening.payload, question: "Which edits do you reject?" } },
          ],
        },
      },
      differentOptionAtOpening: {
        responses: {
          ...responses,
          [openingPath]: [
            {
              ...opening,
              payload: {
                ...opening.payload,
                options: [ask.options[0], { ...ask.options[1], description: "Other wording." }],
              },
            },
          ],
        },
      },
      reorderedAnswer: {
        responses: {
          ...responses,
          [answersPath]: [
            {
              ...answered,
              payload: {
                ...answered.payload,
                answer: { ...ask.answer, selected: ["Edit 2", "Edit 1"] },
              },
            },
          ],
        },
      },
      misjoinedEvent: {
        responses: {
          ...responses,
          [answersPath]: [{ ...answered, payload: { ...answered.payload, opened_event_id: 19 } }],
        },
      },
      unprovedActor: {
        responses: {
          ...responses,
          [answersPath]: [{ ...answered, actor: { ...person, proven: false } }],
        },
      },
      proxyActor: {
        responses: {
          ...responses,
          [answersPath]: [{ ...answered, actor: { ...person, act: { token_id: "proxy-token" } } }],
        },
      },
      differentArtifact: { responses: wrongOption({ artifact: otherArtifact }) },
      differentBlock: { responses: wrongOption({ block: "first" }) },
      differentOld: { responses: wrongOption({ old: "Something else." }) },
      differentPlannedBase: { responses: wrongOption({ baseVersion: 2 }) },
      wrongBaseResponse: {
        responses: { ...responses, [plannedPath]: { ...nativeBase, number: 2 } },
      },
      wrongHistoricalVersion: {
        responses: {
          ...responses,
          [visibleHistoryPath]: { ...historical, version: 2 },
          [liveTextPath]: liveText,
        },
      },
      wrongHistoricalMarkdown: {
        responses: {
          ...responses,
          [visibleHistoryPath]: { ...historical, markdown: v2.markdown },
          [liveTextPath]: liveText,
        },
      },
      baseFromAfterAsk: {
        responses: { ...responses, [plannedPath]: { ...nativeBase, created_at: writtenAt } },
      },
      writeBeforeAnswer: {
        candidate: { ...candidate(), createdAt: "2026-12-30T00:00:00.000003Z" },
        responses,
      },
      wrongCandidateVersion: { candidate: { ...candidate(), version: 1 }, responses },
      wrongCandidateBlock: {
        candidate: {
          ...candidate(),
          paragraphs: [
            ["first", "New first."],
            ["elsewhere", "New second."],
          ],
        },
        responses,
      },
      extraMarkdown: {
        candidate: { ...candidate(), markdown: `${v3.markdown}\nUnapproved paragraph.\n` },
        responses,
      },
      earlierEditMissing: { base: v1, responses },
      pinnedWrongVersion: { responses: { ...pinned, [proposalPath]: { ...fixed, number: 1 } } },
      pinnedWrongTarget: {
        responses: {
          ...pinned,
          [proposalPath]: {
            ...fixed,
            markdown: encodePublicLearningProposal({ ...edit, block: "first" }),
          },
        },
      },
      pinnedWrongWords: {
        responses: {
          ...pinned,
          [proposalPath]: {
            ...fixed,
            markdown: encodePublicLearningProposal({ ...edit, text: "Unapproved substitute." }),
          },
        },
      },
      movedProposalSlug: {
        responses: {
          ...pinned,
          [proposalMetadataPath]: { ...proposalIdentity, id: otherArtifact },
          [`${proposalMetadataPath}/versions/2`]: fixed,
          [proposalPath]: fixed,
        },
      },
      missingPinnedVersion: { responses: pinned },
      missingOpening: { responses: { ...responses, [openingPath]: [] } },
      missingNativeBase: { responses: { ...responses, [plannedPath]: undefined } },
      missingHistoricalBlocks: { responses: { ...responses, [visibleHistoryPath]: undefined } },
      missingAnswerEvent: { responses: { ...responses, [answersPath]: [] } },
    })
  ).toEqual({
    bothProposedFromV1: true,
    append: true,
    pinned: true,
    pinnedQuote: true,
    unticked: false,
    revertSelected: false,
    replacementAnswer: false,
    laterDifferentAnswer: false,
    differentOpening: false,
    differentOptionAtOpening: false,
    reorderedAnswer: false,
    misjoinedEvent: false,
    unprovedActor: false,
    proxyActor: false,
    differentArtifact: false,
    differentBlock: false,
    differentOld: false,
    differentPlannedBase: false,
    wrongBaseResponse: false,
    wrongHistoricalVersion: false,
    wrongHistoricalMarkdown: false,
    baseFromAfterAsk: false,
    writeBeforeAnswer: false,
    wrongCandidateVersion: false,
    wrongCandidateBlock: false,
    extraMarkdown: false,
    earlierEditMissing: false,
    pinnedWrongVersion: false,
    pinnedWrongTarget: false,
    pinnedWrongWords: false,
    movedProposalSlug: false,
    missingPinnedVersion: false,
    missingOpening: false,
    missingNativeBase: false,
    missingHistoricalBlocks: false,
    missingAnswerEvent: false,
  });
});

test("a later direct Keep answer verifies the exact raced version through public history", async () => {
  const race = { ...v3, createdAt: "2026-12-29T23:59:00Z", summary: writeKey };
  const keep = encodePublicLearningKeepOption(edit, 3, "second");
  const { opening, answered, responses } = fixture(keep);
  const approval = {
    id: 12,
    seq: 2,
    artifact_id: artifact.artifact,
    type: "artifact.approved",
    actor: person,
    payload: {
      artifact_id: artifact.artifact,
      version: 2,
      kind: "person",
      name: "spec-PROJECT.md",
      carries_version: null,
      reason: null,
      ask_id: null,
      actor: person,
    },
  };
  const write = {
    id: 16,
    seq: 3,
    artifact_id: artifact.artifact,
    type: "artifact.version",
    actor: writer,
    payload: {
      artifact_id: artifact.artifact,
      version: { number: 3, summary: writeKey, authors: [writer], created_at: race.createdAt },
    },
  };
  const created = {
    id: 1,
    seq: 1,
    artifact_id: artifact.artifact,
    type: "artifact.created",
    actor: writer,
    payload: {},
  };
  const history = [created, approval, write];
  const publicReads = (description: string, label = "Edit 2", selected = ["Edit 1", label]) => {
    const values = fixture(description, label, selected);
    return {
      ...values.responses,
      [issueEventsPath]: [values.opening, values.answered],
      [artifactEventsPath]: history,
    };
  };
  const proved = {
    ...responses,
    [issueEventsPath]: [opening, answered],
    [artifactEventsPath]: history,
  };
  expect(
    await coldRead({
      kept: { candidate: race, responses: proved },
      keptPinned: {
        candidate: race,
        responses: {
          ...publicReads(encodePublicLearningKeepOption(edit, 3, "second", proposalRef)),
          [proposalMetadataPath]: proposalIdentity,
          [issueEventsPath]: [proposalCreated, opening, answered],
          [proposalPath]: {
            number: 2,
            created_at: plannedAt,
            markdown: encodePublicLearningProposal(edit),
          },
        },
      },
      reverted: { candidate: race, responses: publicReads(keep, "Revert") },
      unticked: { candidate: race, responses: publicReads(keep, "Edit 2", ["Edit 1"]) },
      differentVersion: {
        candidate: race,
        responses: publicReads(encodePublicLearningKeepOption(edit, 4, "second")),
      },
      differentBlock: {
        candidate: race,
        responses: publicReads(encodePublicLearningKeepOption(edit, 3, "first")),
      },
      wrongWriteKey: { candidate: { ...race, summary: askKey }, responses: proved },
      noRace: {
        candidate: race,
        responses: { ...proved, [artifactEventsPath]: [created, { ...write, seq: 2 }] },
      },
      noVersionEvent: {
        candidate: race,
        responses: { ...proved, [artifactEventsPath]: [created, approval] },
      },
    })
  ).toEqual({
    kept: true,
    keptPinned: true,
    reverted: false,
    unticked: false,
    differentVersion: false,
    differentBlock: false,
    wrongWriteKey: false,
    noRace: false,
    noVersionEvent: false,
  });
  expect(await coldRead({ kept: { candidate: race, responses: proved } }, true)).toEqual({
    kept: {
      source,
      ask: askRef,
      option: "Edit 2",
      version: 3,
      block: "second",
      approvedAt: answeredAt,
    },
  });
});

test("native version summaries name the ask and choice and recover the independent write key", () => {
  const summary = candidate().summary;
  expect(summary).toBe(`Learning edit: ${askRef} Edit 2\nWrite key: ${writeKey}`);
  expect(publicLearningWriteKey(summary)).toBe(writeKey);
  expect(publicLearningWriteKey(writeKey)).toBe(writeKey);
  expect(publicLearningWriteKey(`${summary}\n${writeKey}`)).toBeUndefined();
});

test("native receipts use a joined direct replacement and preserve continuous direct selection", async () => {
  const { ask, answered, responses } = fixture(encodePublicLearningOption(edit));
  const token = { session: writer.id, token_id: "fixture-token" };
  const originalToken = {
    ...answered,
    actor: { ...person, act: token },
    payload: { ...answered.payload, answer: { ...ask.answer, selected: ["Edit 1"], act: token } },
  };
  const replacement = (
    history: (typeof originalToken | typeof answered)[],
    at: string,
    selected: string[]
  ) => {
    const prior = history.at(-1);
    if (!prior) throw new Error("A replacement needs an earlier answer");
    const answer = { ...ask.answer, at, selected };
    const current = { ...ask, answer };
    const events = [
      ...history,
      {
        ...answered,
        id: prior.id + 1,
        seq: prior.seq + 1,
        created_at: at,
        payload: { ...current, previous_answer: prior.payload.answer },
      },
    ];
    return {
      events,
      responses: { ...responses, [askPath]: { ask: current }, [answersPath]: events },
    };
  };
  const joined = replacement([originalToken], "2026-12-30T00:00:00.000005Z", ["Edit 1", "Edit 2"]);
  const afterWrite = "2026-12-30T00:00:00.000009Z";
  const deselected = replacement([answered], afterWrite, ["Edit 1"]);
  const reselected = replacement(deselected.events, "2026-12-30T00:00:00.000010Z", ["Edit 2"]);
  expect(await coldRead({ directAfterToken: { responses: joined.responses } })).toEqual({
    directAfterToken: true,
  });
  const expected = {
    source,
    ask: askRef,
    option: "Edit 2",
    version: 3,
    block: "second",
    approvedAt: writtenAt,
  };
  expect(
    await coldRead(
      {
        ordinary: { responses },
        directAfterToken: { responses: joined.responses },
        unjoined: { responses: { ...joined.responses, [answersPath]: joined.events.slice(1) } },
        retainedAfterWrite: {
          responses: replacement([answered], afterWrite, ["Edit 2"]).responses,
        },
        firstDirectTooLate: {
          responses: replacement([originalToken], afterWrite, ["Edit 2"]).responses,
        },
        laterDeselected: { responses: deselected.responses },
        deselectedThenReticked: { responses: reselected.responses },
      },
      true
    )
  ).toEqual({
    ordinary: expected,
    directAfterToken: expected,
    unjoined: null,
    retainedAfterWrite: expected,
    firstDirectTooLate: null,
    laterDeselected: null,
    deselectedThenReticked: null,
  });
});

test("public replay verifies the selected removal of a previously inserted paragraph", async () => {
  const removal =
    "Revert this previously applied edit.\n\nDocument spec-PROJECT.md in PROJECT\n" +
    "Slug: spec-project-md\nTarget: dispatch://PROJECT/artifact/11111111-1111-4111-8111-111111111111@v1#b-second\n\n" +
    'Old: "Old second."\nNew: ""\n\n' +
    "[Owner's decision](dispatch://PROJECT-2/comment/44444444-4444-4444-8444-444444444444)";
  const removed = {
    ...candidate(),
    version: 2,
    markdown: "Café first.\n",
    paragraphs: [["first", "Café first."]],
  };
  expect(
    await coldRead({
      approvedRemoval: { base: v1, candidate: removed, responses: fixture(removal).responses },
      bareEmptyReplacement: {
        base: v1,
        candidate: removed,
        responses: fixture(removal.split("\n\n").slice(1).join("\n\n")).responses,
      },
    })
  ).toEqual({ approvedRemoval: true, bareEmptyReplacement: false });
});

test("the boolean public reader reports an unreadable native receipt through onReadError", async () => {
  const unreadable = new Error("Dispatch evidence unavailable");
  const errors: unknown[] = [];
  expect(
    await matchesPublicLearnedSpecVersion({
      artifact,
      learningTo,
      owner,
      base: { ...v2, paragraphs: new Map(v2.paragraphs.map(([id, text]) => [id, text])) },
      candidate: {
        ...candidate(),
        paragraphs: new Map(v3.paragraphs.map(([id, text]) => [id, text])),
      },
      read: async () => {
        throw unreadable;
      },
      onReadError: (error) => errors.push(error),
    })
  ).toBe(false);
  expect(errors).toEqual([unreadable]);
});

test("a UUID proposal pin survives a slug move and rejects the wrong artifact", async () => {
  const identityPath = `/api/v1/artifacts/${proposalId}`;
  const immutable = fixture(
    encodePublicLearningOption(edit, `${identityPath}/versions/2?download=true`)
  ).responses;
  const identity = { ...proposalIdentity, created_at: visibleAt };
  const fixed = { number: 2, created_at: plannedAt, markdown: encodePublicLearningProposal(edit) };
  const movedSlug = { ...proposalIdentity, id: otherArtifact };
  const copied = { ...immutable, [proposalMetadataPath]: movedSlug, [proposalPath]: fixed };
  expect(
    await coldRead(
      {
        originalArtifact: { responses: { ...copied, [identityPath]: identity } },
        swappedArtifact: {
          responses: { ...copied, [identityPath]: { ...identity, id: otherArtifact } },
        },
        wrongIssue: {
          responses: { ...copied, [identityPath]: { ...identity, issue_key: "LEARN-2" } },
        },
        missingArtifact: { responses: copied },
      },
      true
    )
  ).toEqual({
    originalArtifact: {
      source,
      ask: askRef,
      option: "Edit 2",
      version: 3,
      block: "second",
      approvedAt: writtenAt,
    },
    swappedArtifact: null,
    wrongIssue: null,
    missingArtifact: null,
  });
});
