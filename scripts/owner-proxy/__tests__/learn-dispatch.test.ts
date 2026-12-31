import { expect, test } from "bun:test";
import { chmod, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  dispatchLesson,
  reportablePrinciples,
} from "../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const owner = "owner@example.test";
const issue = "SMOKE-297";
const ask = "861ed017-ac56-4ae6-9b40-65f4da98dd6b";
const item = `dispatch://${issue}/ask/${ask}`;
const sourceText = "Keep the old replica until the replacement passes the restore check.";
const lesson = "Require a restore check before removing the old replica.";

const dispatchFixture = `#!/usr/bin/env bun
const args = process.argv.slice(2);
const path = args[args.indexOf('--path') + 1];
const state = await Bun.file(process.env.T7_DISPATCH_FIXTURE).json();
const request = new URL(path, 'http://dispatch.fixture.invalid');
const route = request.pathname;
let answer;
if (args[0] !== 'api') throw new Error('Unexpected Dispatch command ' + args[0]);
if (args.includes('--method')) throw new Error('Unexpected Dispatch write ' + path);
if (route === '/api/v1/events/log') {
  answer = !state.empty && request.searchParams.get('after') === '10'
    ? [{ id: 11, type: 'ask.answered', kind: 'question', project: 'SMOKE' }] : [];
} else if (route === '/api/v2/events/11' && request.searchParams.get('assignee') === 'me' && request.searchParams.get('kind') === 'ask') {
  answer = state;
} else if (route === '/api/v1/issues/' + state.issue_key + '/events' && request.searchParams.get('ids') === '10') {
  await Bun.write(process.env.T7_DISPATCH_FIXTURE + '.repair-read', path);
  answer = [{
    id: 10, type: 'ask.answered', issue_key: state.issue_key, project: state.project,
    actor: { kind: 'user', id: state.payload.answer.user, proven: true, act: state.payload.previous_answer.act },
    payload: { ...state.payload, answer: state.payload.previous_answer }
  }];
} else if (route === '/api/v1/inbox' && request.searchParams.get('kind') === 'ask' && request.searchParams.get('waiting_on') === 'human') {
  answer = state.empty && request.searchParams.get('confirm_empty') === 'true' ? { status: 'none_waiting' } : [];
} else if (route === '/api/v1/asks/' + state.payload.id) {
  answer = { ask: state.payload };
} else {
  throw new Error('Unserved fixture request ' + path);
}
console.log(JSON.stringify(answer));
`;

async function executable(path: string, content: string) {
  await writeFile(path, content);
  await chmod(path, 0o700);
}

test.each([
  "token",
  "empty_day",
  "browser",
  "correction",
  "agreeing_sample",
  "read_back",
  "late_confirmation",
  "wrong_token",
  "corrected_repair",
  "corrected_repair_text",
  "other_repair_answer",
  "completion_only_repair",
  "native_repair_checkpoint_recovered",
] as const)(
  "wake records native Dispatch answers and schedules eligible teaching for %s",
  async (variant) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-dispatch-fixture-"));
    try {
      await symlink(process.execPath, join(dir, "bun"));
      await Promise.all([
        executable(join(dir, "dispatch"), dispatchFixture),
        executable(
          join(dir, "agent-secrets"),
          '#!/bin/sh\nwhile [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done\nshift\nexec "$@"\n'
        ),
        executable(
          join(dir, "omp"),
          `#!/usr/bin/env bun
const [prompt, json] = (await Bun.stdin.text()).split('\\n');
if (!json.includes(${JSON.stringify(sourceText)})) throw new Error('Missing evidence from native answer');
const input = JSON.parse(json);
const output = prompt.startsWith('Verify the proposed principle')
  ? { span: input.span, supported: true }
  : ${JSON.stringify({ line: lesson })};
console.log(JSON.stringify(output));
`
        ),
      ]);
      const now = new Date();
      const opened = new Date(now.getTime() - 500).toISOString();
      const answered = now.toISOString();
      const answer = {
        id: "fd4ab8db-40b6-4653-abec-64071759f213",
        user: owner,
        selected: ["Keep"],
        text: sourceText,
        at: answered,
        ...(variant === "corrected_repair" && {
          repository: "example/bound-repository",
          replacement: { id: "the-replacement" },
        }),
      };
      const tokenAct = {
        session: "delegated-writer",
        session_proven: true,
        token_id: "79b2dd96-1d0f-4a49-922d-be74efed494b",
      };
      const previous = {
        user: owner,
        at: opened,
        selected: ["Remove"],
        text: "Remove the old replica as soon as traffic moves.",
        act: tokenAct,
      };
      const delegated = variant === "token";
      const nativeReceipt =
        variant === "read_back" || variant === "late_confirmation" || variant === "wrong_token";
      const completionOnly = variant === "completion_only_repair";
      const recoverCheckpoint = variant === "native_repair_checkpoint_recovered";
      const repaired =
        variant === "corrected_repair" ||
        variant === "corrected_repair_text" ||
        variant === "other_repair_answer" ||
        completionOnly || recoverCheckpoint;
      const repairedAnswerId = "93c579e9-acef-4e23-8957-4796f0d6c3f5";
      const correcting = variant === "correction" || nativeReceipt || repaired;
      const predecessor = nativeReceipt
        ? {
            ...previous,
            act: {
              ...previous.act,
              session_proven: false,
              ...(variant === "wrong_token" && {
                token_id: "8dd598ee-cefc-4292-aa8a-3fedba025985",
              }),
            },
          }
        : repaired
          ? {
              ...previous,
              selected: variant === "corrected_repair_text" ? ["Keep"] : previous.selected,
              id: variant === "other_repair_answer" ? "another-native-answer" : repairedAnswerId,
            }
          : previous;
      const agreeingSample = variant === "agreeing_sample";
      const empty = variant === "empty_day";
      const statePath = join(dir, `${variant}.json`);
      const ledgerPath = join(dir, `${variant}.md`);
      const config = join(dir, `${variant}.yaml`);
      const configText = `owner:\n  email: ${owner}\n  github: example-owner\nmodel: example/model\nledger: ${ledgerPath}\ncredentials:\n  dispatch: FIXTURE_READ\nprinciples:\n  text: Keep the rollout reversible.\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`;
      await writeFile(config, configText);
      await writeFile(
        statePath,
        JSON.stringify({
          empty,
          id: 11,
          type: "ask.answered",
          project: "SMOKE",
          issue_key: issue,
          created_at: answered,
          actor: {
            kind: "user",
            id: owner,
            proven: true,
            ...(delegated && { act: tokenAct }),
          },
          payload: {
            id: ask,
            kind: "question",
            issue_key: issue,
            created_at: opened,
            edited_at: null,
            state: "answered",
            question: "When should the rollout remove the old replica?",
            answer,
            ...(correcting && { previous_answer: predecessor }),
          },
        })
      );
      const ledger = openLedger(ledgerPath);
      await ledger.append(
        newEntry({
          type: "start",
          kind: "proxy",
          state: "running",
          actor: "fixture",
          session: "fixture",
        })
      );
      await ledger.append(
        newEntry({
          type: "cursor",
          kind: "proxy",
          cursor: 10,
          actor: "fixture",
          session: "fixture",
        })
      );
      const seeded = empty
        ? await ledger.append(
            newEntry({
              type: "principle_line",
              kind: "proxy",
              actor: "agent:fixture",
              session: "fixture",
              project: "SMOKE",
              line: "Keep the rollout reversible.",
              destination: "report",
              answer_id: "fixture-prior-answer",
              answer_link: item,
            })
          )
        : undefined;
      const confirm = async () =>
        ledger.append(
          newEntry({
            type: "confirmed",
            kind: "questions",
            item,
            project: "SMOKE",
            revision: null,
            mode: "shadow",
            state: "final",
            at: opened,
            session: "confirmation-recovery-agent",
            judge_session: tokenAct.session,
            actor: "agent:fixture",
            ...(nativeReceipt
              ? {
                  at:
                    variant === "late_confirmation"
                      ? new Date(Date.parse(answered) + 1).toISOString()
                      : opened,
                  acted_at: opened,
                  source_id: "10",
                  source_event_id: 10,
                  source_id_kind: "event",
                  token_id: tokenAct.token_id,
                  read_back: {
                    ask: { id: ask, answer },
                    answer: {
                      ...previous,
                      act: { ...tokenAct, session_proven: false },
                    },
                  },
                }
              : {
                  receipt: {
                    answer: {
                      ...previous,
                      id: "0955e090-c6b0-4ddb-ab63-b94a67b7118f",
                    },
                  },
                }),
          })
        );
      let confirmed = correcting && variant !== "late_confirmation" ? await confirm() : undefined;
      const repair = repaired
        ? await ledger.append(
            newEntry({
              type: "review_repaired",
              kind: "proxy",
              actor: "agent:fixture",
              session: "fixture",
              entry_id: confirmed?.id,
              correction_id: "authorizing-owner-answer",
              repair: {
                id: repairedAnswerId,
                link: item,
                at: opened,
                source_event_id: 10,
              },
            })
          )
        : undefined;
      let checkpoint;
      if (repair && confirmed && !completionOnly) {
        const attempt = await ledger.append(newEntry({
          ...confirmed, id: undefined, type: "review_repair_attempt", stage: "repair",
          session: tokenAct.session, repair_of: confirmed.id, correction_id: repair.correction_id,
          write_request: { source: "dispatch", authority: "owner", path: `/api/v1/asks/${ask}/answer` },
        }));
        const sender = {
          ...attempt, id: undefined, state: "final",
          attempt_id: attempt.id, judge_session: tokenAct.session, token_id: tokenAct.token_id,
        };
        if (recoverCheckpoint) {
          await ledger.append(newEntry({ ...sender, stage: "sending" }));
        } else {
          checkpoint = await ledger.append(newEntry({
            ...sender, write_request: undefined, stage: "repaired", receipt: repair.repair,
          }));
        }
      }
      if (agreeingSample) {
        await ledger.append(
          newEntry({
            type: "verdict",
            kind: "questions",
            item,
            project: "SMOKE",
            revision: null,
            mode: "shadow",
            at: opened,
            session: "fixture",
            actor: "agent:fixture",
            verdict: "act",
            sample: true,
            selected: ["Keep"],
          })
        );
      }
      const invoke = async (...args: string[]) => {
        const child = Bun.spawn([process.execPath, cli, "--config", config, ...args], {
          stdout: "pipe",
          stderr: "pipe",
          env: {
            PATH: `${dir}:/usr/bin:/bin`,
            T7_DISPATCH_FIXTURE: statePath,
            DISPATCH_URL: "http://dispatch.fixture.invalid",
            OMP_SESSION_ID: "fixture",
            XDG_STATE_HOME: dir,
            TMPDIR: dir,
          },
        });
        const [exit, stdout, stderr] = await Promise.all([
          child.exited,
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
        ]);
        if (exit !== 0) throw new Error(`${args[0]} fixture failed: ${stdout}${stderr}`);
        return JSON.parse(stdout);
      };
      let wake = await invoke("wake");
      if (seeded) {
        expect(wake.work.filter((row: { reason: string }) => row.reason === "teach")).toEqual([]);
        const entries = await ledger.readDays();
        expect(entries.filter((entry) => entry.type === "principle_line")).toEqual([seeded]);
        expect(
          entries.filter((entry) =>
            ["owner_answer", "principle_update", "principle_retired"].includes(entry.type)
          )
        ).toEqual([]);
        expect(await readFile(config, "utf8")).toBe(configText);
        return;
      }
      expect(wake.cursor).toBe(11);
      if (variant === "late_confirmation") {
        expect(wake.work.filter((row: { reason: string }) => row.reason === "teach")).toEqual([]);
        confirmed = await confirm();
        wake = await invoke("wake");
        expect(wake.cursor).toBe(11);
      }
      const afterWake = await ledger.readDays();
      expect(afterWake.find((entry) => entry.type === "handled")).toMatchObject({
        item,
        event_id: 11,
        state: "closed",
      });
      const teaching = wake.work.filter((row: { reason: string }) => row.reason === "teach");
      if (completionOnly) {
        expect(teaching).toEqual([]);
        await invoke("wake");
        const failureKey = `owner-proxy:dispatch-committed-unattributed:review-repair:completion:${repair?.id}`;
        expect(await readFile(`${statePath}.repair-read`, "utf8")).toBe(
          `/api/v1/issues/${issue}/events?ids=10`
        );
        expect((await ledger.readDays()).filter((entry) => entry.failure_key === failureKey))
          .toMatchObject([{ type: "report", state: "committed_unattributed", write_operation: "review_repair" }]);
        const local = await readFile(join(dir, "legion", "owner-proxy", "reports.jsonl"), "utf8");
        const reports = local.trim().split("\n").map((line) => JSON.parse(line));
        expect(reports.filter((entry) => entry.failure_key === failureKey))
          .toMatchObject([{ type: "dispatch_committed_unattributed" }]);
        return;
      }
      if (delegated) {
        expect(teaching).toEqual([]);
        expect(
          afterWake.filter(
            (entry) => entry.type === "owner_answer" || entry.type === "principle_line"
          )
        ).toEqual([]);
      } else if (agreeingSample || variant === "wrong_token" || variant === "other_repair_answer") {
        expect(teaching).toEqual([]);
        const recorded = afterWake.filter((entry) => entry.type === "owner_answer");
        expect(recorded).toHaveLength(1);
        expect(recorded[0]).toMatchObject({
          owner_answer: answer,
          event_id: 11,
          item,
        });
        expect(recorded[0]?.trigger).toBeUndefined();
      } else {
        expect(teaching).toHaveLength(1);
        expect(afterWake.find((entry) => entry.id === teaching[0].entry_id)).toMatchObject({
          type: "owner_answer",
          actor: `person:${owner}`,
          event_id: 11,
          item,
          trigger: correcting ? "correction" : "direct",
          answer: sourceText,
          ...(variant === "corrected_repair" && {
            repository: "example/bound-repository",
          }),
        });
        if (confirmed) {
          if (recoverCheckpoint) {
            expect(await readFile(`${statePath}.repair-read`, "utf8")).toBe(
              `/api/v1/issues/${issue}/events?ids=10`
            );
            checkpoint = afterWake.find((row) => row.type === "review_repair_attempt" && row.stage === "repaired");
            expect(checkpoint).toMatchObject({ judge_session: tokenAct.session, token_id: tokenAct.token_id });
            expect(afterWake.filter((row) => row.state === "committed_unattributed")).toEqual([]);
          }
          expect(afterWake.find((entry) => entry.id === teaching[0].entry_id)).toMatchObject({
            corrects: checkpoint?.id ?? confirmed.id,
            previous_answer: predecessor,
          });
        } else {
          const learned = await invoke("learn", "--entry", teaching[0].entry_id);
          expect(learned.destination).toBe("report");
          expect(reportablePrinciples(await ledger.readDays())).toMatchObject([
            {
              line: lesson,
              answer_link: `${item}#b-${answer.id}`,
              answer_id: teaching[0].entry_id,
            },
          ]);
        }
      }
      expect(await readFile(config, "utf8")).toBe(configText);
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
  90_000
);

test("an owner correction teaches from the Dispatch repair writer's fallback ID", () => {
  // Captured from dispatchRepairReceipt at 257d19fa with an id-less native answer.
  const repair = {
    id: "861ed017-ac56-4ae6-9b40-65f4da98dd6b:2026-12-30T08:24:19.000Z",
    at: "2026-12-30T08:24:19.000Z",
    link: "dispatch://SMOKE-297/ask/861ed017-ac56-4ae6-9b40-65f4da98dd6b",
    source_event_id: 10,
    decision: "Remove, Remove the old replica immediately.",
  };
  const answeredAt = new Date(Date.parse(repair.at) + 1000).toISOString();
  const previousAnswer = {
    at: repair.at,
    user: owner,
    act: {
      session: "delegated-writer",
      token_id: "79b2dd96-1d0f-4a49-922d-be74efed494b",
    },
    selected: ["Remove"],
    text: "Remove the old replica immediately.",
  };
  const event = {
    id: 11,
    at: answeredAt,
    state: "closed" as const,
    item: { item, project: "SMOKE", revision: null, arrived: null },
    previousAnswer,
    ownerAnswer: {
      at: answeredAt,
      user: owner,
      selected: ["Keep"],
      text: sourceText,
    },
  };
  const metadata = {
    actor: "agent:fixture",
    session: "fixture",
    at: repair.at,
  };
  const confirmed = newEntry({
    ...metadata,
    type: "confirmed",
    kind: "questions",
    item,
    project: "SMOKE",
    revision: null,
    mode: "shadow",
  });
  const repaired = newEntry({
    ...metadata,
    type: "review_repaired",
    kind: "questions",
    entry_id: confirmed.id,
    correction_id: "authorizing-owner-answer",
    repair,
  });
  expect(dispatchLesson(event, "questions", owner, [confirmed, repaired])).toBeUndefined();
  const writeRequest = {
    source: "dispatch",
    authority: "owner",
    path: `/api/v1/asks/${ask}/answer`,
  };
  const attempt = newEntry({
    ...metadata,
    type: "review_repair_attempt",
    stage: "repair",
    kind: "questions",
    item,
    project: "SMOKE",
    revision: null,
    mode: "shadow",
    session: previousAnswer.act.session,
    repair_of: confirmed.id,
    correction_id: "authorizing-owner-answer",
    write_request: writeRequest,
  });
  const checkpoint = newEntry({
    ...attempt,
    id: undefined,
    write_request: undefined,
    stage: "repaired",
    state: "final",
    attempt_id: attempt.id,
    judge_session: previousAnswer.act.session,
    token_id: previousAnswer.act.token_id,
    receipt: repair,
  });
  const journal = [confirmed, attempt, checkpoint];
  const ownerText = previousAnswer.text;
  const receiptFooter = "<!-- owner-proxy-repair:fixture-key -->";
  const note = "The owner's proxy wrote this.";
  const actFooter = `Owner proxy act ${confirmed.id} (judge delegate).`;
  const textVariants = [
    ownerText,
    `${ownerText}\n\n${note}`,
    `${ownerText}\n\n${receiptFooter}`,
    `${ownerText}\n\n${note}\n\n${receiptFooter}`,
    `${ownerText}\r\n\r\n${note}\r\n\r\n${receiptFooter}`,
    `${ownerText}\n\n${note}\n\n${actFooter}`,
  ];
  for (const recorded of textVariants) {
    for (const submitted of textVariants) {
      expect(
        dispatchLesson(
          {
            ...event,
            previousAnswer: { ...previousAnswer, text: recorded },
            ownerAnswer: {
              ...event.ownerAnswer,
              selected: previousAnswer.selected,
              text: submitted,
            },
          },
          "questions",
          owner,
          journal
        ),
        `${JSON.stringify(recorded)} → ${JSON.stringify(submitted)}`
      ).toBeUndefined();
    }
  }
  const correction = dispatchLesson(event, "questions", owner, journal);
  expect(correction).toMatchObject({
    answer: sourceText,
    trigger: "correction",
    corrects: checkpoint.id,
    answer_event_id: "11",
  });
  expect(dispatchLesson(event, "questions", owner, [...journal, repaired])).toEqual(correction);
  const recordedAlias = newEntry({
    ...metadata,
    ...correction,
    event_id: undefined,
    mode: "shadow",
    corrects: repaired.id,
  });
  expect(dispatchLesson(event, "questions", owner, [...journal, repaired, recordedAlias])).toBeUndefined();
  expect(
    dispatchLesson(event, "questions", owner, [confirmed, { ...checkpoint, stage: "sending" }])
  ).toBeUndefined();
  expect(
    dispatchLesson(event, "questions", owner, [
      confirmed,
      { ...attempt, write_request: { ...writeRequest, authority: "session" } },
      checkpoint,
    ])
  ).toBeUndefined();
  expect(
    dispatchLesson(event, "questions", owner, [
      confirmed,
      attempt,
      { ...checkpoint, token_id: "other-repair-token" },
    ])
  ).toBeUndefined();
  const otherAsk = {
    ...repaired,
    repair: {
      ...repair,
      id: `fd4ab8db-40b6-4653-abec-64071759f213:${repair.at}`,
    },
  };
  expect(dispatchLesson(event, "questions", owner, [confirmed, otherAsk])).toBeUndefined();
  const unchanged = {
    ...event,
    previousAnswer: {
      ...previousAnswer,
      text: `${previousAnswer.text}\n\nThe owner's proxy wrote this.\n\n<!-- owner-proxy-repair:fixture-key -->`,
    },
    ownerAnswer: {
      ...event.ownerAnswer,
      selected: previousAnswer.selected,
      text: previousAnswer.text,
    },
  };
  expect(dispatchLesson(unchanged, "questions", owner, [...journal, repaired])).toBeUndefined();
}, 5_000);
