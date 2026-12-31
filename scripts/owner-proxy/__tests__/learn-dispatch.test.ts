import { expect, test } from "bun:test";
import { chmod, mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { newEntry, type ProxyEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import {
  dispatchLesson,
  learningAnswer,
} from "../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { t7AnswerRegressions } from "./fixtures/t7-answer-regressions.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const owner = "owner@example.test";
const issue = "SMOKE-297";
const ask = "861ed017-ac56-4ae6-9b40-65f4da98dd6b";
const item = `dispatch://${issue}/ask/${ask}`;
const sourceText = "Keep the old replica until the replacement passes the restore check.";
const sampleId = "5db91406-967a-40d8-b3d0-d166be1050fa";
const sampleDraw = new URL(
  "../../../skills/owner-proxy/scripts/lib/sample-draw.ts",
  import.meta.url
).pathname;
const sampleJournal = new URL(
  "../../../skills/owner-proxy/scripts/lib/sample-journal-file.ts",
  import.meta.url
).pathname;

const dispatchRoutes = {
  "/api/v1/events/log?view=ids&after=10&limit=1000": "index",
  "/api/v1/events/log?view=ids&after=11&limit=1000": "empty",
  "/api/v2/events/11?assignee=me&kind=ask": "event",
  [`/api/v1/issues/${issue}/events?ids=10`]: "repair",
  "/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&view=keys&confirm_empty=true": "inbox",
  "/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&confirm_empty=true": "inbox",
  [`/api/v1/asks/${ask}`]: "ask",
};

const dispatchFixture = `#!/bin/sh
if [ "$#" -ne 5 ] || [ "$1" != api ] || [ "$2" != --expect-owner ] ||
   [ "$3" != '${owner}' ] || [ "$4" != --path ]; then
  printf '%s\\n' 'Unexpected Dispatch command' >&2
  exit 2
fi
case "$5" in
${Object.entries(dispatchRoutes)
  .map(([path, response]) => `  '${path}') response=${response} ;;`)
  .join("\n")}
  *) printf 'Unserved fixture request %s\\n' "$5" >&2; exit 2 ;;
esac
if [ "$response" = empty ]; then printf '%s\\n' '[]'; exit 0; fi
if [ "$response" = repair ]; then printf '%s' "$5" > "$T7_DISPATCH_FIXTURE.repair-read"; fi
IFS= read -r body < "$T7_DISPATCH_FIXTURE.$response" || exit 2
printf '%s\\n' "$body"
`;

const dispatchPreload = `
const routes = ${JSON.stringify(dispatchRoutes)};
const spawn = Bun.spawn;
Bun.spawn = (options, ...rest) => {
  const command = options?.cmd;
  if (command?.[0] !== "agent-secrets" && command?.[0] !== "dispatch")
    return Reflect.apply(spawn, Bun, [options, ...rest]);
  const read = async () => {
    const denied = (stderr) => ({ code: 2, stdout: "", stderr });
    let args = command;
    if (command[0] === "agent-secrets") {
      const separator = command.indexOf("--");
      if (command[1] !== "FIXTURE_READ=DISPATCH_TOKEN" || separator < 0)
        return denied("Unexpected fixture credential request");
      args = command.slice(separator + 1);
    }
    const [binary, method, expectOwner, owner, pathFlag, path] = args;
    if (args.length !== 6 || binary !== "dispatch" || method !== "api" ||
        expectOwner !== "--expect-owner" || owner !== ${JSON.stringify(owner)} || pathFlag !== "--path")
      return denied("Unexpected Dispatch command");
    if (!Object.hasOwn(routes, path)) return denied("Unserved fixture request " + path);
    const response = routes[path];
    const file = process.env.T7_DISPATCH_FIXTURE;
    if (response === "repair") await Bun.write(file + ".repair-read", path);
    const stdout = response === "empty" ? "[]\\n" : await Bun.file(file + "." + response).text();
    return { code: 0, stdout, stderr: "" };
  };
  const result = read().catch((error) => ({ code: 2, stdout: "", stderr: String(error) }));
  const output = (channel) => new ReadableStream({
    async start(controller) {
      controller.enqueue(Buffer.from((await result)[channel]));
      controller.close();
    },
  });
  return { exited: result.then(({ code }) => code), stdout: output("stdout"), stderr: output("stderr"), kill() {} };
};
`;

test("the native answer fixture refuses unscoped reads and malformed event selectors", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-dispatch-refusal-"));
  try {
    const dispatch = join(dir, "dispatch");
    await executable(dispatch, dispatchFixture);
    for (const path of [
      "/api/v1/events/log?view=ids&after=-1&limit=1000",
      "/api/v2/events/11?assignee=me&kind=approval",
      `/api/v1/issues/${issue}/events?ids=ten`,
      "/api/v1/inbox?assignee=me&kind=ask&waiting_on=robot&view=keys&confirm_empty=true",
      "/api/v1/asks/invalid",
    ]) {
      const result = Bun.spawnSync([dispatch, "api", "--expect-owner", owner, "--path", path]);
      expect(result.exitCode).toBe(2);
      expect(result.stderr.toString()).toContain(`Unserved fixture request ${path}`);
    }
    const accepted = Bun.spawnSync([
      dispatch,
      "api",
      "--expect-owner",
      owner,
      "--path",
      "/api/v1/events/log?view=ids&after=11&limit=1000",
    ]);
    expect(accepted.exitCode).toBe(0);
    expect(JSON.parse(accepted.stdout.toString())).toEqual([]);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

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
] as const)("wake records native Dispatch answers for %s", async (variant) => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-dispatch-fixture-"));
  try {
    await symlink(process.execPath, join(dir, "bun"));
    await Promise.all([
      executable(join(dir, "dispatch"), dispatchFixture),
      writeFile(join(dir, "dispatch-preload.mjs"), dispatchPreload),
      executable(
        join(dir, "agent-secrets"),
        '#!/bin/sh\nwhile [ "$#" -gt 0 ] && [ "$1" != -- ]; do shift; done\nshift\nexec "$@"\n'
      ),
    ]);
    const now = new Date();
    const opened = new Date(now.getTime() - 500).toISOString().replace("Z", "123Z");
    const answered = now.toISOString().replace("Z", "456Z");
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
      completionOnly ||
      recoverCheckpoint;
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
    const configText = `owner:\n  email: ${owner}\n  github: example-owner\nmodel: example/model\nledger: ${ledgerPath}\nreport_to: file:${join(dir, "reports.jsonl")}\ncredentials:\n  dispatch: FIXTURE_READ\nprinciples:\n  text: Keep the rollout reversible.\nkinds:\n  approvals: off\n  questions: shadow\n  code_owner_reviews: off\n  deployments: off\n`;
    await writeFile(config, configText);
    const actor = { kind: "user", id: owner, proven: true, ...(delegated && { act: tokenAct }) };
    const payload = {
      id: ask,
      kind: "question",
      issue_key: issue,
      artifact_id: null,
      created_at: opened,
      edited_at: null,
      state: "answered",
      question: "When should the rollout remove the old replica?",
      answer,
    };
    const event = {
      id: 11,
      type: "ask.answered",
      project: "SMOKE",
      issue_key: issue,
      artifact_id: null,
      seq: 4,
      notify: false,
      created_at: answered,
      actor,
      payload: {
        ...payload,
        ...(correcting && { previous_answer: predecessor }),
      },
    };
    const responses = {
      index: empty ? [] : [{ id: 11, type: "ask.answered", kind: "question", project: "SMOKE" }],
      event,
      inbox: empty ? { status: "none_waiting" } : [],
      ask: {
        ask: payload,
        replies: [],
        edits: [],
        answers: [answer],
        followers: [],
        claimant: null,
        route: null,
        route_holder: null,
      },
      repair: [
        {
          ...event,
          id: 10,
          seq: 3,
          created_at: opened,
          actor: { ...actor, act: predecessor.act },
          payload: { ...payload, answer: predecessor },
        },
      ],
    };
    await Promise.all(
      Object.entries(responses).map(([route, response]) =>
        writeFile(`${statePath}.${route}`, `${JSON.stringify(response)}\n`)
      )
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
          at:
            variant === "late_confirmation"
              ? new Date(Date.parse(answered) + 1).toISOString()
              : opened,
          session: "confirmation-recovery-agent",
          judge_session: tokenAct.session,
          actor: "agent:fixture",
          ...(nativeReceipt
            ? {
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
    let checkpoint: ProxyEntry | undefined;
    if (repair && confirmed && !completionOnly) {
      const attempt = await ledger.append(
        newEntry({
          ...confirmed,
          id: undefined,
          type: "review_repair_attempt",
          stage: "repair",
          session: tokenAct.session,
          repair_of: confirmed.id,
          correction_id: repair.correction_id,
          write_request: {
            source: "dispatch",
            authority: "owner",
            path: `/api/v1/asks/${ask}/answer`,
          },
        })
      );
      const sender = {
        ...attempt,
        id: undefined,
        state: "final",
        attempt_id: attempt.id,
        judge_session: tokenAct.session,
        token_id: tokenAct.token_id,
      };
      if (recoverCheckpoint) {
        await ledger.append(newEntry({ ...sender, stage: "sending" }));
      } else {
        checkpoint = await ledger.append(
          newEntry({
            ...sender,
            write_request: undefined,
            stage: "repaired",
            receipt: repair.repair,
          })
        );
      }
    }
    const runBun = async (...args: string[]) => {
      const child = Bun.spawn(
        [process.execPath, "--preload", join(dir, "dispatch-preload.mjs"), ...args],
        {
          stdout: "pipe",
          stderr: "pipe",
          env: {
            PATH: `${dir}:/usr/bin:/bin`,
            T7_DISPATCH_FIXTURE: statePath,
            DISPATCH_URL: "http://127.0.0.1:1",
            OMP_SESSION_ID: "fixture",
            XDG_STATE_HOME: dir,
            TMPDIR: dir,
          },
        }
      );
      const [exit, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      if (exit !== 0) throw new Error(`${args[0]} fixture failed: ${stdout}${stderr}`);
      return JSON.parse(stdout);
    };
    const invoke = (...args: string[]) => runBun(cli, "--config", config, ...args);
    if (agreeingSample) {
      const verdictAt = new Date(now.getTime() - 400).toISOString();
      const verdict = await ledger.append(
        newEntry({
          type: "verdict",
          kind: "questions",
          item,
          project: "SMOKE",
          revision: null,
          mode: "shadow",
          at: verdictAt,
          session: "judge",
          actor: "agent:judge",
          verdict: "act",
          action: "answer",
          selected: ["Keep"],
          act_text: sourceText,
          judge_session: "judge",
        })
      );
      const candidate = {
        key: item,
        kind: "questions",
        project: "SMOKE",
        revision: "null",
        source: "dispatch",
        mode: "shadow",
        arrivedAt: opened,
        question: "When should the rollout remove the old replica?",
        options: ["Keep", "Remove"],
        verdict: { category: "act", choice: "Keep", text: sourceText },
        verdictEntry: verdict.id,
        judgeSession: "judge",
      };
      const wokeAt = new Date(now.getTime() - 300).toISOString();
      const fixedAt = new Date(now.getTime() - 200).toISOString();
      const openedAt = new Date(now.getTime() - 100).toISOString();
      const result = await runBun(
        "-e",
        `
          import { runSampleWake } from ${JSON.stringify(sampleDraw)};
          import { withSampleJournal } from ${JSON.stringify(sampleJournal)};
          const id = ${JSON.stringify(sampleId)};
          const issue = ${JSON.stringify(issue)};
          const ref = \`dispatch://\${issue}/ask/\${id}\`;
          const result = await withSampleJournal(${JSON.stringify(config)}, (journal) => {
            let request;
            return runSampleWake({
              wakeId: "sample-wake", wokeAt: ${JSON.stringify(wokeAt)}, share: 1,
              owner: ${JSON.stringify(owner)}, issue, authScope: "fixture",
              session: "publisher", candidates: [${JSON.stringify(candidate)}],
            }, {
              journal, now: () => ${JSON.stringify(fixedAt)}, random: () => 0,
              dispatch: {
                async open(value, key) {
                  request = value;
                  const outcome = { status: "opened", id };
                  await journal.saveOutcome(key, "fixture", issue, outcome);
                  return outcome;
                },
                async read() {
                  return {
                    ...request, id, ref, issue_key: issue, created_at: ${JSON.stringify(openedAt)},
                    opened_event_id: 9, author: { kind: "session", id: "publisher" },
                    options: request.options.map((option) => ({ ...option, description: "" })),
                    thread: { answers: [${JSON.stringify(answer)}] },
                  };
                },
              },
            });
          });
          console.log(JSON.stringify(result.answers));
        `
      );
      expect(result).toMatchObject([
        {
          ask: `dispatch://${issue}/ask/${sampleId}`,
          selected: ["Keep"],
          text: sourceText,
        },
      ]);
    }
    let wake = await invoke("wake");
    expect(wake.sources.questions).toMatchObject({
      ok: true,
      count: 0,
      reconcile: { ok: true, count: 0 },
    });
    if (seeded) {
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
    expect(wake.cursor, JSON.stringify(wake)).toBe(11);
    if (variant === "late_confirmation") {
      expect((await ledger.readDays()).filter((entry) => learningAnswer(entry, owner))).toEqual([]);
      confirmed = await confirm();
      wake = await invoke("wake");
      expect(wake.sources.questions).toMatchObject({ ok: true, count: 0 });
      expect(wake.cursor).toBe(11);
    }
    const afterWake = await ledger.readDays();
    expect(afterWake.find((entry) => entry.type === "handled")).toMatchObject({
      item,
      event_id: 11,
      state: "closed",
    });
    const teaching = afterWake.filter((entry) => learningAnswer(entry, owner));
    if (completionOnly) {
      expect(teaching).toEqual([]);
      expect(
        afterWake.filter((row) => row.stage === "repaired" || row.type === "principle_line")
      ).toEqual([]);
      if (!repair) throw new Error("The completion fixture needs a repair notice");
      const failureKey = `owner-proxy:dispatch-committed-unattributed:review-repair:completion:${repair.id}`;
      expect(await readFile(`${statePath}.repair-read`, "utf8")).toBe(
        `/api/v1/issues/${issue}/events?ids=10`
      );
      const rowsForReceipt = (entries: readonly ProxyEntry[]) =>
        entries.filter((entry) => entry.failure_key === failureKey);
      const reports = rowsForReceipt(afterWake);
      expect(reports).toMatchObject([
        {
          type: "report",
          state: "committed_unattributed",
          write_operation: "review_repair",
          failure_type: "dispatch_committed_unattributed",
          failure_item: item,
        },
      ]);
      const reportPath = join(dir, "legion", "owner-proxy", "reports.jsonl");
      const report = reports[0];
      if (!report) throw new Error("The completion needs exactly one attribution report");
      const privateReports = async (): Promise<Record<string, unknown>[]> =>
        (await readFile(reportPath, "utf8"))
          .trim()
          .split("\n")
          .map((row) => JSON.parse(row))
          .filter((row) => row.failure_key === failureKey);
      expect(await privateReports()).toEqual([report]);
      const legacy = {
        type: "dispatch_committed_unattributed",
        at: report.at,
        failure_key: failureKey,
        failure_item: item,
        write_operation: "review_repair",
      };
      await writeFile(reportPath, `${JSON.stringify(legacy)}\n`);
      await invoke("wake");
      const afterReplay = await ledger.readDays();
      expect(afterReplay.filter((entry) => learningAnswer(entry, owner))).toEqual([]);
      expect(rowsForReceipt(afterReplay)).toEqual([report]);
      expect(await privateReports()).toEqual([legacy]);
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
      expect(teaching[0]).toMatchObject({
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
          checkpoint = afterWake.find(
            (row) => row.type === "review_repair_attempt" && row.stage === "repaired"
          );
          expect(checkpoint).toMatchObject({
            judge_session: tokenAct.session,
            token_id: tokenAct.token_id,
          });
          expect(afterWake.filter((row) => row.state === "committed_unattributed")).toEqual([]);
        }
        if (repaired && !checkpoint) throw new Error("The correction needs a repair checkpoint");
        expect(teaching[0]).toMatchObject({
          corrects: repaired ? checkpoint?.id : confirmed.id,
          previous_answer: predecessor,
        });
      } else {
        expect(teaching[0]).toMatchObject({
          source: "dispatch",
          link: `${item}#b-${answer.id}`,
          selected: ["Keep"],
        });
      }
    }
    expect(await readFile(config, "utf8")).toBe(configText);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});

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
    `${ownerText}\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
    `${ownerText}\n\n${actFooter}\n\nWritten by the owner's proxy, an agent that acts for the owner.`,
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
  const changedText =
    `${ownerText}\n\nCheck replica readiness first.\n` +
    "Written by the owner's proxy, an agent that acts for the owner.";
  expect(
    dispatchLesson(
      {
        ...event,
        ownerAnswer: { ...event.ownerAnswer, selected: previousAnswer.selected, text: changedText },
      },
      "questions",
      owner,
      journal
    )
  ).toMatchObject({ answer: changedText, trigger: "correction", corrects: checkpoint.id });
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
  expect(
    dispatchLesson(event, "questions", owner, [...journal, repaired, recordedAlias])
  ).toBeUndefined();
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
});

for (const { name, run } of t7AnswerRegressions) {
  test(name, run);
}
