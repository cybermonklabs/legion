import { expect, test } from "bun:test";
import { chmod, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { writeJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { pendingLearningWork } from "../../../skills/owner-proxy/scripts/lib/learning-command.ts";
import { reportablePrinciples } from "../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const argv = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;

test("learn records an owner correction once and leaves report-only principles in the config untouched", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learn-cli-"));
  try {
    const ledgerPath = join(dir, "record.md");
    const config = join(dir, "owner-proxy.yaml");
    const configText = `owner:
  email: owner@example.test
  github: example-owner
model: example/model
ledger: ${ledgerPath}
principles:
  text: Choose a consistent timeout.
kinds:
  approvals: off
  questions: shadow
  code_owner_reviews: off
  deployments: off
`;
    await writeFile(config, configText);
    const runner = join(dir, "omp");
    const line = "Report migration progress after the second replica catches up.";
    await writeFile(
      runner,
      `#!/bin/sh\ncat > /dev/null\nprintf '%s\\n' '${JSON.stringify({ line })}'\n`
    );
    await chmod(runner, 0o700);
    const ledger = openLedger(ledgerPath);
    const item = "dispatch://EX-7/ask/891c55f0-a8ad-4da7-a7de-e42f4af12594";
    const timing = new Date().toISOString();
    const link = "dispatch://EX-7/comment/615e6586-8e40-43f4-a341-a5a74e14b663";
    const answer = await ledger.append(
      newEntry({
        type: "owner_answer",
        kind: "questions",
        item,
        project: "EX",
        revision: null,
        mode: "shadow",
        session: "observed-source",
        actor: "person:owner@example.test",
        trigger: "correction",
        answer: "The lagging replica still needs to catch up.",
        link,
        answered_at: timing,
        source: "daily_review",
      })
    );
    const command = (id = answer.id) =>
      Bun.spawnSync([process.execPath, argv, "learn", "--config", config, "--entry", id], {
        env: {
          ...process.env,
          OMP_SESSION_ID: "test-learn",
          XDG_STATE_HOME: dir,
          PATH: `${dir}:${process.env.PATH ?? ""}`,
        },
      });
    const first = command();
    expect(first.stdout.toString()).not.toContain('"error"');
    expect(first.exitCode).toBe(0);
    const second = command();
    expect(second.exitCode).toBe(0);
    expect(JSON.parse(second.stdout.toString())).toEqual(JSON.parse(first.stdout.toString()));
    const records = await ledger.readDays();
    expect(
      reportablePrinciples(records).map((entry) => ({
        text: entry.line,
        source: entry.answer_link,
      }))
    ).toEqual([{ text: line, source: link }]);

    const previous = reportablePrinciples(records)[0];
    if (!previous) throw new Error("The first lesson was not recorded");
    const replacementAnswer = await ledger.append(
      newEntry({
        ...answer,
        id: undefined,
        answer: "Require the replica to pass a replay before switching traffic.",
        link: `${item}#b-3`,
      })
    );
    const replacement = await ledger.append(
      newEntry({
        ...previous,
        id: undefined,
        at: new Date(Date.parse(previous.at) + 1).toISOString(),
        line: "Require a successful replay before switching traffic.",
        answer_id: replacementAnswer.id,
        answer_link: replacementAnswer.link,
        answer_links: [link, replacementAnswer.link],
        answer_text: replacementAnswer.answer,
        replaces: previous.id,
      })
    );
    expect(reportablePrinciples(await ledger.readDays()).map((entry) => entry.id)).toEqual([
      replacement.id,
    ]);
    const judgeConfig = loadConfig(config);
    const instructions = join(dir, "instructions.json");
    const judgedLines = async () =>
      (await Bun.file(instructions).json()).learned.map((entry: { id: string }) => entry.id);
    await writeJudgeInstructions(dir, judgeConfig, "EX", await ledger.readDays(), previous.at);
    expect(await judgedLines()).toEqual([previous.id]);
    await writeJudgeInstructions(dir, judgeConfig, "EX", await ledger.readDays(), replacement.at);
    expect(await judgedLines()).toEqual([replacement.id]);
    const next = await pendingLearningWork(loadConfig(config), ledger, new Date());
    expect(next.map((work) => work.entry_id)).toEqual([replacementAnswer.id]);
    expect(command(replacementAnswer.id).exitCode).toBe(0);
    const recovered = await ledger.readDays();
    expect(recovered.filter((entry) => entry.type === "principle_retired")).toMatchObject([
      { principle_id: previous.id, replaced_by: replacement.id, reason: "replaced" },
    ]);
    expect(reportablePrinciples(recovered).map((entry) => entry.id)).toEqual([replacement.id]);
    expect(await pendingLearningWork(loadConfig(config), ledger, new Date())).toEqual([]);

    await ledger.append(
      newEntry({
        kind: "proxy",
        type: "principle_retired",
        actor: "agent:fixture",
        session: "fixture",
        principle_id: replacement.id,
        reason: "owner_rejected_pull_request",
      })
    );
    const sameSource = await ledger.append(newEntry({ ...replacementAnswer, id: undefined }));
    const retried = command(sameSource.id);
    expect(retried.exitCode).toBe(0);
    expect(JSON.parse(retried.stdout.toString())).toMatchObject({
      skipped: true,
      principle: replacement.id,
    });
    const differentSource = await ledger.append(
      newEntry({
        ...replacementAnswer,
        id: undefined,
        link: `${item}#b-4`,
      })
    );
    const different = command(differentSource.id);
    expect(different.exitCode).toBe(0);
    expect(JSON.parse(different.stdout.toString()).destination).toBe("report");
    expect(reportablePrinciples(await ledger.readDays())).toMatchObject([
      { answer_id: differentSource.id, answer_link: differentSource.link },
    ]);
    expect(await readFile(config, "utf8")).toBe(configText);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 20_000);

test("a standalone ledger reader accepts learning receipts and rejects a malformed receipt", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learn-reader-"));
  try {
    const path = join(dir, "record.md");
    const ledger = openLedger(path);
    const actor = { kind: "proxy", actor: "agent:fixture", session: "fixture" };
    const publication = await ledger.append(
      newEntry({
        ...actor,
        type: "principle_update",
        principle_id: "previous",
        destination: "github",
        link: "https://github.com/example/service/pull/4",
      })
    );
    const skipped = await ledger.append(
      newEntry({
        ...actor,
        type: "learning_skipped",
        answer_id: "known-answer",
        reason: "owner_rejected_lesson",
      })
    );
    const module = new URL("../../../skills/owner-proxy/scripts/lib/ledger.ts", import.meta.url);
    const read = () =>
      Bun.spawnSync([
        process.execPath,
        "-e",
        `
      import { openLedger } from ${JSON.stringify(module.href)};
      console.log(JSON.stringify(await openLedger(${JSON.stringify(path)}).readDays()));
    `,
      ]);
    const valid = read();
    if (valid.exitCode !== 0) throw new Error(valid.stderr.toString());
    expect(JSON.parse(valid.stdout.toString())).toEqual(
      expect.arrayContaining([publication, skipped])
    );
    const markdown = await readFile(path, "utf8");
    const blocks = Array.from(markdown.matchAll(/^```json\n([\s\S]*?)\n```$/gm));
    const receipts = blocks.filter(([, json]) => JSON.parse(json).type === "learning_skipped");
    expect(receipts).toHaveLength(1);
    const [receipt] = receipts;
    if (!receipt) throw new Error("The learning receipt was not written");
    const [receiptBlock, payload] = receipt;
    expect(JSON.parse(payload)).toMatchObject({
      id: skipped.id,
      answer_id: "known-answer",
      reason: "owner_rejected_lesson",
    });
    const reason = /"reason"\s*:\s*"owner_rejected_lesson"/g;
    expect(Array.from(payload.matchAll(reason))).toHaveLength(1);
    await writeFile(
      path,
      markdown.replace(receiptBlock, receiptBlock.replace(reason, '"reason":""'))
    );
    const malformed = read();
    expect(malformed.exitCode).toBe(1);
    expect(malformed.stderr.toString()).toContain("learning_skipped needs reason");
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 20_000);

test("an unreadable GitHub destination leaves a usable same-day lesson and pending publication", async () => {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-learning-outage-"));
  try {
    const path = join(dir, "ledger.md");
    const config = join(dir, "owner-proxy.yaml");
    await writeFile(
      config,
      `owner:\n  email: owner@example.test\n  github: example-owner\nmodel: example/model\nledger: ${path}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: shadow\n  deployments: off\n`
    );
    const ledger = openLedger(path);
    const item = "https://github.com/example/service/pull/4";
    const answer = await ledger.append(
      newEntry({
        type: "owner_answer",
        actor: "person:owner@example.test",
        session: "fixture",
        kind: "code_owner_reviews",
        item,
        revision: "corrected-head",
        project: "EX",
        mode: "shadow",
        trigger: "direct",
        source: "github",
        answered_at: new Date().toISOString(),
        answer: "Verify recovery from a snapshot before shipping.",
        link: `${item}#pullrequestreview-25`,
      })
    );
    const line = "Verify recovery from a snapshot before shipping.";
    await writeFile(
      join(dir, "omp"),
      `#!/bin/sh\ncat > /dev/null\nprintf '%s\\n' '${JSON.stringify({ line })}'\n`,
      { mode: 0o700 }
    );
    await writeFile(
      join(dir, "gh"),
      `#!/bin/sh\nprintf 'HTTP/2.0 503 Service Unavailable\\n\\n{}\\n'\nexit 1\n`,
      { mode: 0o700 }
    );
    const attempt = () =>
      Bun.spawnSync([process.execPath, argv, "learn", "--config", config, "--entry", answer.id], {
        env: { PATH: `${dir}:/usr/bin:/bin`, OMP_SESSION_ID: "fixture", XDG_STATE_HOME: dir },
      });
    const first = attempt();
    expect(first.exitCode).toBe(1);
    expect(first.stdout.toString() + first.stderr.toString()).toContain("503");
    const records = await ledger.readDays();
    const saved = records.filter((row) => row.type === "principle_line");
    expect(saved).toMatchObject([{ answer_id: answer.id, answer_link: answer.link, line }]);
    expect(records.filter((row) => row.type === "principle_update")).toEqual([]);
    const cfg = loadConfig(config);
    await writeJudgeInstructions(dir, cfg, "EX", records);
    expect((await Bun.file(join(dir, "instructions.json")).json()).learned).toEqual(saved);
    expect(
      (await pendingLearningWork(cfg, ledger, new Date())).map((work) => work.entry_id)
    ).toEqual([answer.id]);
    expect(attempt().exitCode).toBe(1);
    expect((await ledger.readDays()).filter((row) => row.type === "principle_line")).toEqual(saved);
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}, 20_000);
