import { expect, test } from "bun:test";
import { chmod, mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  observeDispatchAnswer,
  pendingLearningWork,
} from "../../../skills/owner-proxy/scripts/lib/learning-command.ts";
import { learnEntry } from "../../../skills/owner-proxy/scripts/lib/learning.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import {
  type NeutralSampleAsk,
  type SampleCandidate,
  runSampleWake,
} from "../../../skills/owner-proxy/scripts/lib/sample-draw.ts";
import { withSampleJournal } from "../../../skills/owner-proxy/scripts/lib/sample-journal-file.ts";
import { WakeState } from "../../../skills/owner-proxy/scripts/lib/wake-state.ts";

const owner = "owner@example.test";
const project = "SMOKE";
const issue = `${project}-1`;
const id = "10000000-0000-0000-0000-000000000001";
const sampleAsk = `dispatch://${issue}/ask/${id}`;
const target = `dispatch://${issue}/ask/10000000-0000-0000-0000-000000000002`;
const actor = { actor: "agent:fixture", session: "fixture" };
const times = {
  arrived: "2026-01-01T00:00:00Z",
  verdict: "2026-01-01T00:00:01Z",
  wake: "2026-01-01T00:00:02Z",
  fixed: "2026-01-01T00:00:03Z",
  opened: "2026-01-01T00:00:04Z",
  answered: "2026-01-01T00:00:05Z",
  later: "2026-01-01T00:00:06Z",
};
const judgeSession = "original-judge";
const publisher = "sample-publisher";
const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;

test.each([
  ["earliest verified disagreement", "Hold", "Ship", judgeSession, "null", true],
  ["earliest verified agreement", "Ship", "Hold", judgeSession, "null", false],
  ["same choice with different instructions", "Ship", "Hold", judgeSession, "null", true],
  ["footer-only difference", "Ship", "Hold", judgeSession, "null", false],
  ["delegated reply", "Hold", "Ship", judgeSession, "null", false],
  ["different judge session", "Hold", "Ship", publisher, "null", false],
  ["different original revision", "Hold", "Ship", judgeSession, '"edited"', false],
  ["native receipt before its opened row", "Hold", "Ship", judgeSession, "null", false],
] as const)("C9 learning intake uses the durable journal for %s", async (name, first, last, session, revision, teaches) => {
  const directory = await mkdtemp(join(tmpdir(), "t7-sample-learning-"));
  try {
    const path = join(directory, "proxy.yaml");
    const ledgerPath = join(directory, "records.md");
    await Bun.write(path, `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: fixture/model\nledger: ${ledgerPath}\nprinciples:\n  text: Keep rollouts reversible.\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`);
    const config = loadConfig(path);
    const ledger = openLedger(ledgerPath);
    const verdict = await ledger.append(newEntry({
      ...actor,
      type: "verdict", kind: "questions", item: target, project, revision: null, at: times.verdict,
      mode: "shadow", state: "final",
      verdict: "act", judge_session: judgeSession, action: "answer", selected: ["Ship"], act_text: "Ship it.",
    }));
    await ledger.append(newEntry({ ...verdict, id: undefined, judge_session: "later-judge", at: times.later }));
    const item: SampleCandidate = {
      key: target, kind: "questions", project, revision, source: "dispatch", mode: "shadow",
      arrivedAt: times.arrived, question: "How should this ship?", options: ["Ship", "Hold"],
      verdict: { choice: "Ship", text: "Ship it.", category: "act" },
      verdictEntry: verdict.id, judgeSession: session,
    };
    const firstText =
      name === "same choice with different instructions"
        ? "Verify the backup before shipping."
        : name === "footer-only difference"
          ? "Ship it.\n\nThe owner's proxy wrote this."
          : first === "Ship" ? "Ship it." : null;
    await withSampleJournal(path, async (journal) => {
      let request: NeutralSampleAsk | undefined;
      const result = runSampleWake({
        wakeId: "sample-fixture", wokeAt: times.wake, share: 1, owner, issue,
        authScope: "fixture", session: publisher, candidates: [item],
      }, {
        journal,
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
            if (!request || name === "native receipt before its opened row") throw new Error("Fixture read denied");
            return {
              ...request, id, ref: sampleAsk, issue_key: issue, created_at: times.opened,
              opened_event_id: 3, author: { kind: "session", id: publisher },
              options: request.options.map((option) => ({ ...option, description: "" })),
              thread: {
                answers: [[times.later, last], [times.answered, first]].map(([at, choice]) => ({
                  user: owner, at, selected: [choice],
                  text: at === times.answered ? firstText : null,
                  ...(name === "delegated reply" && { act: { session: publisher, token_id: "token" } }),
                })),
              },
            };
          },
        },
      });
      if (name === "native receipt before its opened row") {
        await expect(result).rejects.toThrow("Fixture read denied");
      } else if (name === "delegated reply") {
        expect((await result).answers).toEqual([]);
      } else {
        expect((await result).answers).toMatchObject([{ ask: sampleAsk, choice: first }]);
      }
    });
    const work = await pendingLearningWork(config, ledger, new Date(times.later));
    expect(work.filter((entry) => entry.reason === "teach").map((entry) => entry.item)).toEqual(
      teaches ? [target] : []
    );


    const old = await ledger.append(newEntry({
      ...actor, type: "owner_answer", kind: "questions", actor: `person:${owner}`,
      item: sampleAsk, project, revision: null, trigger: "direct", link: sampleAsk,
      mode: "shadow", state: "final",
      source: "dispatch",
      answer: last, answered_at: times.later,
    }));
    const scope = {
      kind: "questions", mode: () => "shadow" as const,
      waiting: async () => { throw new Error("Unexpected source read"); },
      full: async () => { throw new Error("Unexpected source read"); },
    };
    const state = new WakeState({
      now: new Date(times.later), records: await ledger.readDays(), sources: [scope], alwaysAsk: [],
      append: (fields) => ledger.append(newEntry({ ...actor, ...fields })),
      report: async () => { throw new Error("Unexpected report"); },
    });
    await observeDispatchAnswer(state, {
      id: 5, at: times.later, state: "closed",
      item: { item: sampleAsk, project, revision: null, arrived: null },
      ownerAnswer: { user: owner, at: times.later, selected: [last] },
    }, scope, config);
    const again = await pendingLearningWork(config, ledger, new Date(times.later));
    expect(again).toEqual(work);
    const answers = (await ledger.readDays()).filter((entry) => entry.type === "owner_answer");
    expect(answers.filter((entry) => entry.item === sampleAsk)).toEqual([old]);
    expect(answers.filter((entry) => entry.trigger === "sampled_disagreement")).toMatchObject(teaches ? [{
      item: target, project, revision: null, corrects: verdict.id, link: sampleAsk, answer: firstText ?? first,
    }] : []);
    await ledger.append(newEntry({
      ...actor, kind: "proxy", type: "learning_skipped", answer_id: old.id, reason: "fixture",
    }));
    await expect(learnEntry(config, ledger, old.id)).rejects.toThrow("not a teaching answer");
    if (name === "earliest verified disagreement") {
      const lesson = "Verify the backup before shipping.";
      const model = join(directory, "omp");
      await Bun.write(model, `#!${process.execPath}\nconst [prompt, json] = (await Bun.stdin.text()).split("\\n");\nconst input = JSON.parse(json);\nif (prompt.startsWith("Verify the proposed principle")) {\n  console.log(JSON.stringify({span: input.span, supported: true}));\n} else {\n  if (input.answer !== "Hold") throw new Error("Expected the earliest owner answer");\n  console.log(JSON.stringify({line: ${JSON.stringify(lesson)}}));\n}`);
      await chmod(model, 0o700);
      const entry = work.find(({ reason }) => reason === "teach")?.entry_id;
      if (!entry) throw new Error("The C9 disagreement gave no teaching entry");
      for (const _ of [1, 2]) {
        const child = Bun.spawn([process.execPath, cli, "--config", path, "learn", "--entry", entry], {
          env: { ...process.env, PATH: `${directory}:${process.env.PATH}`, OMP_SESSION_ID: "sample-learn" },
          stdout: "pipe", stderr: "pipe",
        });
        const [status, stdout, stderr] = await Promise.all([
          child.exited, new Response(child.stdout).text(), new Response(child.stderr).text(),
        ]);
        expect(status, stdout + stderr).toBe(0);
        expect(JSON.parse(stdout)).toMatchObject({ destination: "report" });
      }
      expect((await ledger.readDays()).filter(({ type }) => type === "principle_line")).toMatchObject([
        { answer_id: entry, answer_link: sampleAsk, line: lesson, verification: "supported" },
      ]);
    }
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});
