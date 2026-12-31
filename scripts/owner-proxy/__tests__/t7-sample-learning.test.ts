import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig, type ProxyConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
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
  type NeutralSampleAsk,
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
  opened: "2026-01-01T00:00:04Z",
  answered: "2026-01-01T00:00:05.000387Z",
  later: "2026-01-01T00:00:06Z",
};
const judgeSession = "original-judge";
const publisher = "sample-publisher";

async function checkDailySampleCutoff(
  directory: string,
  config: ProxyConfig,
  verdict: ProxyEntry,
  recorded: readonly ProxyEntry[],
  legacy: readonly ProxyEntry[]
) {
  const spawn = Bun.spawn;
  Bun.spawn = ((options: { cmd?: string[] }, ...rest: unknown[]) => {
    if (options.cmd?.[0] !== "tq") return Reflect.apply(spawn, Bun, [options, ...rest]);
    expect(options.cmd.slice(1, 4)).toEqual(["sql", "--format", "JSONEachRow"]);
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
    try {
      const path = join(directory, "proxy.yaml");
      const ledgerPath = join(directory, "records.md");
      await Bun.write(
        path,
        `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: fixture/model\nledger: ${ledgerPath}\nprinciples:\n  text: Keep rollouts reversible.\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`
      );
      const config = loadConfig(path);
      const ledger = openLedger(ledgerPath);
      const legacy = name.startsWith("legacy held");
      const verdict = await ledger.append(
        newEntry({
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
        })
      );
      await ledger.append(
        newEntry({ ...verdict, id: undefined, judge_session: "later-judge", at: times.later })
      );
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
      await withSampleJournal(path, async (journal) => {
        let request: NeutralSampleAsk | undefined;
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
                if (legacy && record.type === "answer") {
                  const { selected: _selected, text: _text, ...answer } = record.answer;
                  return journal.append({ ...record, answer });
                }
                return journal.append(record);
              },
            },
            now: () => times.fixed,
            random: () => 0,
            dispatch: {
              async open(ask, key) {
                request = ask;
                const outcome = { status: "opened", id } as const;
                await journal.saveOutcome(key, "fixture", issue, outcome);
                return outcome;
              },
              async read() {
                if (!request || name === "native receipt before its opened row")
                  throw new Error("Fixture read denied");
                return {
                  ...request,
                  id,
                  ref: sampleAsk,
                  issue_key: issue,
                  created_at: times.opened,
                  opened_event_id: 3,
                  author: { kind: "session", id: publisher },
                  options: request.options.map((option) => ({ ...option, description: "" })),
                  thread: {
                    answers: [
                      [times.later, last],
                      [times.answered, first],
                    ].map(([at, choice]) => ({
                      user: owner,
                      at,
                      selected: legacy && at === times.answered ? [] : [choice],
                      text: at === times.answered ? firstText : null,
                      ...(name === "delegated reply" && {
                        act: { session: publisher, token_id: "token" },
                      }),
                    })),
                  },
                };
              },
            },
          }
        );
        if (name === "native receipt before its opened row") {
          await expect(result).rejects.toThrow("Fixture read denied");
        } else if (name === "delegated reply") {
          expect((await result).answers).toEqual([]);
        } else {
          expect((await result).answers).toMatchObject([
            {
              ask: sampleAsk,
              choice: first,
              selected: legacy ? [] : [first],
              text: firstText,
            },
          ]);
        }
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

      const old = await ledger.append(
        newEntry({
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
        })
      );
      const alias = `dispatch://OTHER/artifact/spec-smoke-md/ask/${id.toUpperCase()}#b-answer`;
      const fromGeneratedLink = await ledger.append(
        newEntry({
          ...old,
          id: undefined,
          item: `dispatch://${issue}/ask/10000000-0000-0000-0000-000000000004`,
          link: alias,
        })
      );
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
      await rm(directory, { recursive: true, force: true });
    }
  }
);
