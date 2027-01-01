import { expect, test } from "bun:test";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { captureEnvironment } from "@legion/test-fixtures/environment";
import type { JsonValue } from "../../../skills/owner-proxy/scripts/kinds/registry.ts";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import {
  entrySection,
  newEntry,
  type ProxyEntry,
  renderEntry,
} from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { insertInDay } from "../../../skills/owner-proxy/scripts/lib/entry-format.ts";
import { observeDispatchAnswer } from "../../../skills/owner-proxy/scripts/lib/learning-corrections.ts";
import { ownerWords } from "../../../skills/owner-proxy/scripts/lib/learning-daily-sources.ts";
import { learningAnswer } from "../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import {
  admitsLearningSample,
  readLearningSamples,
  recordSampleLearning,
} from "../../../skills/owner-proxy/scripts/lib/learning-samples.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  runSampleWake,
  type SampleCandidate,
} from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { withSampleJournal } from "../../../skills/owner-proxy/scripts/lib/sample-journal-file.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";

const owner = "owner@example.test";
const project = "SMOKE";
const issue = `${project}-1`;
const id = "10000000-0000-0000-0000-0000000000ab";
const sampleAsk = `dispatch://${issue}/ask/${id}`;
const target = `dispatch://${issue}/ask/10000000-0000-0000-0000-000000000002`;
const actor = { actor: "agent:fixture", session: "fixture" };
const times = {
  arrived: "2026-01-01T00:00:00Z",
  verdict: "2026-01-01T00:00:01Z",
  wake: "2026-01-01T00:00:02Z",
  fixed: "2026-01-01T00:00:03Z",
  opened: "2026-01-01T00:00:04.000003Z",
  answered: "2026-01-01T00:00:05.000387Z",
  later: "2026-01-01T00:00:06Z",
};
const judgeSession = "original-judge";
const publisher = "sample-publisher";

async function seedLedger(path: string, entries: readonly ProxyEntry[]) {
  const markdown = entries.reduce(
    (text, entry) =>
      insertInDay(
        text,
        (entry.arrived ?? entry.at).slice(0, 10),
        entrySection(entry),
        renderEntry(entry)
      ),
    ""
  );
  await writeFile(path, markdown, { mode: 0o600 });
}

async function captureSample(
  configPath: string,
  item: SampleCandidate,
  first: string,
  last: string,
  firstText: string | null,
  fault: { legacy?: boolean; delegated?: boolean; unreadable?: boolean } = {}
) {
  return withSampleJournal(configPath, async (journal) => {
    let opened = false;
    const answers = [
      { user: owner, at: times.later, selected: [last], text: null },
      {
        user: owner,
        at: times.answered,
        selected: fault.legacy ? [] : [first],
        text: firstText,
      },
    ].map((answer) => ({
      ...answer,
      ...(fault.delegated && { act: { session: publisher, session_proven: true } }),
    }));
    const result = runSampleWake(
      {
        wakeId: "sample-fixture",
        wokeAt: times.wake,
        share: 1,
        owner,
        issue,
        authScope: "fixture",
        session: publisher,
        candidates: [item],
      },
      {
        journal: {
          read: journal.read,
          append(record) {
            if (fault.legacy && record.type === "answer") {
              const { selected: _selected, text: _text, ...answer } = record.answer;
              return journal.append({ ...record, answer });
            }
            return journal.append(record);
          },
        },
        now: () => times.fixed,
        random: () => 0,
        dispatch: {
          async open(request, key) {
            expect(opened).toBe(false);
            expect(key).toMatch(/^[A-Za-z0-9_.:-]{1,128}$/);
            expect(request).toEqual({
              issue,
              kind: "question",
              asked_of: owner,
              question: item.question,
              options: item.options.map((label) => ({ label })),
              multiple: false,
            });
            opened = true;
            const outcome = { status: "opened", id } as const;
            await journal.saveOutcome(key, "fixture", issue, outcome);
            return outcome;
          },
          async read(askId) {
            if (!opened || askId !== id || fault.unreadable) {
              throw new Error("Dispatch GET ask: 404 ASK_NOT_FOUND");
            }
            return {
              id,
              ref: sampleAsk,
              issue_key: issue,
              artifact_id: null,
              block_id: null,
              author: { kind: "session", id: publisher, proven: true },
              kind: "question",
              question: item.question,
              options: item.options.map((label) => ({ label })),
              multiple: false,
              urgency: "med",
              anchor: null,
              state: "answered",
              answer: answers[1],
              created_at: times.opened,
              opened_event_id: 3,
              edited_at: null,
              asked_of: owner,
              asked_of_at: null,
              asked_of_by: null,
              issue: { key: issue, title: "Sample decisions", assignee: owner },
              document: null,
              priority: null,
              last_reply: null,
              thread: {
                replies: [],
                edits: [],
                answers,
                followers: [],
                claimant: null,
                route: null,
                route_holder: null,
              },
            };
          },
        },
      }
    );
    if (fault.unreadable) {
      await expect(result).rejects.toThrow("404 ASK_NOT_FOUND");
    } else if (fault.delegated) {
      expect((await result).answers).toEqual([]);
    } else {
      expect((await result).answers).toMatchObject([
        {
          ask: sampleAsk,
          choice: first,
          selected: fault.legacy ? [] : [first],
          text: firstText,
        },
      ]);
    }
  });
}

async function checkDailySampleCutoff(
  directory: string,
  config: ProxyConfig,
  verdict: ProxyEntry,
  recorded: readonly ProxyEntry[],
  legacy: readonly ProxyEntry[]
) {
  const spawn = Bun.spawn;
  Bun.spawn = ((command: string[] | { cmd: string[]; stdin: Blob }, ...args: unknown[]) => {
    if (Array.isArray(command) || command.cmd[0] !== "tq")
      return Reflect.apply(spawn, Bun, [command, ...args]);
    const { cmd, stdin } = command;
    expect(cmd.slice(0, 4)).toEqual(["tq", "sql", "--format", "JSONEachRow"]);
    expect(cmd.slice(4, 9)).toEqual([
      "--param",
      "owner=owner@example.test",
      "--param",
      "from=2026-01-01 00:00:00.000",
      "--param",
    ]);
    expect(cmd[9]).toMatch(/^to=2026-01-01 00:00:0(?:5\.00[01]|6\.000)$/);
    expect(cmd.slice(10)).toEqual(["--param", "after=0", "--param", "head=0", "-"]);
    expect(stdin).toBeInstanceOf(Blob);
    return {
      stdout: new Response("").body,
      stderr: new Response("").body,
      exited: Promise.resolve(0),
    };
  }) as typeof Bun.spawn;
  try {
    const from = new Date(times.arrived);
    const collect = (
      records: readonly ProxyEntry[],
      to: string,
      seen: ReadonlySet<string> = new Set(),
      input = config
    ) =>
      ownerWords(
        input,
        records,
        from,
        0,
        0,
        seen,
        (_project, _ref, error) => {
          throw error;
        },
        { ids: new Set(), unreadableRoots: [] },
        { storeFrom: from, storeTo: new Date(to) }
      );

    const missing = join(directory, "without-sample-journal.yaml");
    await Bun.write(missing, Bun.file(config.path));
    const unproved = await collect(
      legacy,
      "2026-01-01T00:00:05.000Z",
      new Set(),
      loadConfig(missing)
    );
    expect(unproved.words).toEqual([]);

    for (const records of [legacy, [verdict], recorded]) {
      const deferred = await collect(records, "2026-01-01T00:00:05.000Z");
      expect(deferred.words, `cutoff with ${records.length} rows`).toEqual([]);
      expect(deferred.consumed.has(sampleAsk)).toBe(false);
      const settled = await collect(records, "2026-01-01T00:00:05.001Z");
      expect(settled.words.map(({ link, at }) => ({ link, at }))).toEqual([
        { link: sampleAsk, at: times.answered },
      ]);
      expect(settled.consumed.get(sampleAsk)).toBe(project);
      const replay = await collect(
        records,
        "2026-01-01T00:00:06.000Z",
        new Set(settled.consumed.keys())
      );
      expect(replay.words).toEqual([]);
      expect(replay.consumed.has(sampleAsk)).toBe(false);
    }
  } finally {
    Bun.spawn = spawn;
  }
}

test.each([
  ["earliest verified disagreement", "Hold", "Ship", judgeSession, "null", true],
  ["earliest verified agreement", "Ship", "Hold", judgeSession, "null", false],
  ["same choice with different instructions", "Ship", "Hold", judgeSession, "null", true],
  ["footer-only difference", "Ship", "Hold", judgeSession, "null", false],
  ["delegated reply", "Hold", "Ship", judgeSession, "null", false],
  ["different judge session", "Hold", "Ship", publisher, "null", false],
  ["missing original judge session", "Hold", "Ship", undefined, "null", false],
  ["different original item", "Hold", "Ship", judgeSession, "null", false],
  ["different original revision", "Hold", "Ship", judgeSession, '"edited"', false],
  ["native receipt before its opened row", "Hold", "Ship", judgeSession, "null", false],
  ["legacy held category agreement", "hold", "Hold", judgeSession, "null", false],
  ["legacy held verdict agreement", "Ship it.", "Hold", judgeSession, "null", false],
  ["legacy held verdict disagreement", "Wait for backup.", "Hold", judgeSession, "null", true],
] as const)(
  "C9 learning intake uses the durable journal for %s",
  async (name, first, last, session, revision, teaches) => {
    const directory = await mkdtemp(join(tmpdir(), "t7-sample-learning-"));
    const restore = captureEnvironment(["OMP_SESSION_ID"]);
    try {
      process.env.OMP_SESSION_ID = publisher;
      const path = join(directory, "proxy.yaml");
      const ledgerPath = join(directory, "records.md");
      await Bun.write(
        path,
        `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: fixture/model\nledger: ${ledgerPath}\nreport_to: file:${join(directory, "reports.jsonl")}\nprinciples:\n  text: Keep rollouts reversible.\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`
      );
      const config = loadConfig(path);
      const ledger = openLedger(ledgerPath);
      const legacy = name.startsWith("legacy held");
      const verdict = newEntry({
        ...actor,
        type: "verdict",
        kind: "questions",
        item: target,
        project,
        revision: null,
        at: times.verdict,
        mode: "shadow",
        state: "final",
        judge_session: judgeSession,
        ...(legacy
          ? { verdict: "hold", hold_reason: "Ship it." }
          : { verdict: "act", action: "answer", selected: ["Ship"], act_text: "Ship it." }),
      });
      const later = newEntry({
        ...verdict,
        id: undefined,
        judge_session: "later-judge",
        at: times.later,
      });
      const old = newEntry({
        ...actor,
        type: "owner_answer",
        kind: "questions",
        actor: `person:${owner}`,
        item: sampleAsk,
        project,
        revision: null,
        trigger: "direct",
        link: sampleAsk,
        mode: "shadow",
        state: "final",
        source: "dispatch",
        answer: last,
        answered_at: times.later,
      });
      const alias = `dispatch://OTHER/artifact/spec-smoke-md/ask/${id.toUpperCase()}#b-answer`;
      const fromGeneratedLink = newEntry({
        ...old,
        id: undefined,
        item: `dispatch://${issue}/ask/10000000-0000-0000-0000-000000000004`,
        link: alias,
      });
      await seedLedger(ledgerPath, [verdict, later, old, fromGeneratedLink]);
      const item: SampleCandidate = {
        key:
          name === "different original item"
            ? `dispatch://${issue}/ask/10000000-0000-0000-0000-000000000003`
            : target,
        kind: "questions",
        project,
        revision,
        source: "dispatch",
        mode: "shadow",
        arrivedAt: times.arrived,
        question: "How should this ship?",
        options: ["Ship", "Hold"],
        verdict: legacy
          ? { choice: "hold", text: "Ship it.", category: "hold" }
          : { choice: "Ship", text: "Ship it.", category: "act" },
        verdictEntry: verdict.id,
        ...(session !== undefined && { judgeSession: session }),
      };
      const firstText = legacy
        ? first
        : name === "same choice with different instructions"
          ? "Verify the backup before shipping."
          : name === "footer-only difference"
            ? "Ship it.\n\nThe owner's proxy wrote this."
            : first === "Ship"
              ? "Ship it."
              : null;
      await captureSample(path, item, first, last, firstText, {
        legacy,
        delegated: name === "delegated reply",
        unreadable: name === "native receipt before its opened row",
      });
      const intake = async () => {
        const records = await ledger.readDays();
        const samples = await readLearningSamples(config, records);
        await recordSampleLearning(config, ledger, samples, records);
        return { records, samples };
      };
      const firstIntake = await intake();
      const sampled = firstIntake.records.filter(
        (entry) => entry.trigger === "sampled_disagreement"
      );
      expect(sampled).toMatchObject(
        teaches
          ? [
              {
                item: target,
                project,
                revision: null,
                corrects: verdict.id,
                link: sampleAsk,
                answer: firstText ?? first,
                sample_judge_session: judgeSession,
                ...(legacy ? {} : { selected: [first] }),
              },
            ]
          : []
      );
      if (name === "earliest verified disagreement") {
        const persisted = sampled[0];
        const rounded = { ...persisted, answered_at: "2026-01-01T00:00:05.000Z" };
        const oldRecords = firstIntake.records.map((entry) =>
          entry.id === persisted.id ? rounded : entry
        );
        await checkDailySampleCutoff(directory, config, verdict, firstIntake.records, oldRecords);
        expect(persisted.answered_at).toBe(times.answered);
        expect(admitsLearningSample(rounded, firstIntake.samples, oldRecords)).toBe(true);
        await recordSampleLearning(config, ledger, firstIntake.samples, oldRecords);
        expect(oldRecords).toContain(rounded);
        expect(oldRecords).toHaveLength(firstIntake.records.length);
      }

      const scope = {
        kind: "questions",
        mode: () => "shadow" as const,
        waiting: async () => {
          throw new Error("Unexpected source read");
        },
        full: async () => {
          throw new Error("Unexpected source read");
        },
      };
      const state = new WakeState({
        now: new Date(times.later),
        records: await ledger.readDays(),
        sources: [scope],
        alwaysAsk: [],
        append: (fields) => ledger.append(newEntry({ ...actor, ...fields })),
        report: async () => {
          throw new Error("Unexpected report");
        },
      });
      expect(
        await observeDispatchAnswer(
          state,
          {
            id: 5,
            at: times.later,
            state: "closed",
            item: { item: alias, project, revision: null, arrived: null },
            ownerAnswer: { user: owner, at: times.later, selected: [last] },
          },
          scope,
          config
        )
      ).toBe(true);
      const { records, samples } = await intake();
      const answers = records.filter(({ type }) => type === "owner_answer");
      expect(answers).toEqual(expect.arrayContaining([old, fromGeneratedLink, ...sampled]));
      expect(answers).toHaveLength(2 + sampled.length);
      expect(learningAnswer(old, owner)).toBe(true);
      expect(admitsLearningSample(old, samples, records)).toBe(false);
      expect(admitsLearningSample(fromGeneratedLink, samples, records)).toBe(false);
      for (const entry of sampled) {
        expect(learningAnswer(entry, owner)).toBe(true);
        expect(admitsLearningSample(entry, samples, records)).toBe(true);
        expect(
          admitsLearningSample(
            {
              ...entry,
              sample_judge_session: publisher,
            },
            samples,
            records
          )
        ).toBe(false);
      }
    } finally {
      restore();
      await rm(directory, { recursive: true, force: true });
    }
  }
);

const c9Items: Record<
  "approvals" | "deployments",
  {
    item: string;
    revision: Record<string, JsonValue>;
    stableRevision: string;
    source: SampleCandidate["source"];
    question: string;
    options: [string, string];
  }
> = {
  approvals: {
    item: "dispatch://SMOKE/artifact/51111111-1111-4111-8111-111111111111/ask/61111111-1111-4111-8111-111111111111",
    revision: { documents: [{ artifact_id: "51111111-1111-4111-8111-111111111111", version: 2 }] },
    stableRevision:
      '{"documents":[{"artifact_id":"51111111-1111-4111-8111-111111111111","version":2}]}',
    source: "dispatch",
    question: "Do you approve this version of the Spec?",
    options: ["Approve", "Request changes"],
  },
  deployments: {
    item: "https://github.com/example/service/actions/runs/81#environment-2",
    revision: {
      run_id: 81,
      run_attempt: 3,
      environment_id: 2,
      environment: "SMOKE",
      head: "1111111111111111111111111111111111111111",
    },
    stableRevision:
      '{"environment":"SMOKE","environment_id":2,"head":"1111111111111111111111111111111111111111","run_attempt":3,"run_id":81}',
    source: "github",
    question: "Do you approve this deployment?",
    options: ["Approve", "Reject"],
  },
};

test.each([
  ["approvals", "Approve", "Approve", "approve", false],
  ["approvals", "Approve", "Request changes", "approve", true],
  ["approvals", "Request changes", "Approve", "request_changes", true],
  ["approvals", "Request changes", "Request changes", "request_changes", false],
  ["deployments", "Approve", "Approve", "approve", false],
  ["deployments", "Approve", "Reject", "approve", true],
  ["deployments", "Reject", "Approve", "reject", true],
  ["deployments", "Reject", "Reject", "reject", false],
] as const)(
  "C9 %s sample with proxy choice %s and owner choice %s",
  async (kind, proxyChoice, ownerChoice, action, teaches) => {
    const directory = await mkdtemp(join(tmpdir(), "t7-sample-learning-"));
    const restore = captureEnvironment(["OMP_SESSION_ID"]);
    try {
      process.env.OMP_SESSION_ID = publisher;
      const path = join(directory, "proxy.yaml");
      const ledgerPath = join(directory, "records.md");
      await Bun.write(
        path,
        `owner:
  email: ${owner}
  github: fixture-owner
model: fixture/model
ledger: ${ledgerPath}
report_to: file:${join(directory, "reports.jsonl")}
principles:
  text: Keep rollouts reversible.
kinds:
  approvals: ${kind === "approvals" ? "shadow" : "off"}
  questions: off
  code_owner_reviews: off
  deployments: ${kind === "deployments" ? "shadow" : "off"}
`
      );
      const config = loadConfig(path);
      const ledger = openLedger(ledgerPath);
      const { item, revision, stableRevision, source, question, options } = c9Items[kind];
      const text = "The rollback is ready.";
      const verdict = newEntry({
        ...actor,
        type: "verdict",
        kind,
        item,
        project,
        revision,
        at: times.verdict,
        mode: "shadow",
        state: "final",
        judge_session: judgeSession,
        verdict: "act",
        action,
        act_text: text,
      });
      const later = newEntry({
        ...verdict,
        id: undefined,
        judge_session: "later-judge",
        at: times.later,
      });
      await seedLedger(ledgerPath, [verdict, later]);
      await captureSample(
        path,
        {
          key: item,
          kind,
          project,
          revision: stableRevision,
          source,
          mode: "shadow",
          arrivedAt: times.arrived,
          question,
          options: [...options],
          verdict: { choice: proxyChoice, text, category: "act" },
          verdictEntry: verdict.id,
          judgeSession,
        },
        ownerChoice,
        options[0] === ownerChoice ? options[1] : options[0],
        text
      );
      const records = await ledger.readDays();
      if (teaches) {
        const laterOnly = records.filter(({ id }) => id !== verdict.id);
        expect((await readLearningSamples(config, laterOnly)).lessons.has(sampleAsk)).toBe(false);
      }
      const samples = await readLearningSamples(config, records);
      await recordSampleLearning(config, ledger, samples, records);
      const replay = await ledger.readDays();
      await recordSampleLearning(config, ledger, samples, replay);
      const answers = (await ledger.readDays()).filter(({ type }) => type === "owner_answer");
      expect(answers).toMatchObject(
        teaches
          ? [
              {
                actor: "person:owner@example.test",
                kind,
                item,
                project,
                revision,
                corrects: verdict.id,
                sample_judge_session: judgeSession,
                link: sampleAsk,
                selected: [ownerChoice],
                answer: text,
                answered_at: times.answered,
                source: "sample",
                trigger: "sampled_disagreement",
                feedback: "disagree",
              },
            ]
          : []
      );
    } finally {
      restore();
      await rm(directory, { recursive: true, force: true });
    }
  }
);
