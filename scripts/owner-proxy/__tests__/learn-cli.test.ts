import { expect, test } from "bun:test";
import { mkdtemp, readFile, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { writeJudgeInstructions } from "../../../skills/owner-proxy/scripts/lib/judge-instructions.ts";
import { pendingLearningWork } from "../../../skills/owner-proxy/scripts/lib/learning-command.ts";
import { reportablePrinciples } from "../../../skills/owner-proxy/scripts/lib/learning-records.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const argv = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url)
  .pathname;

const invalidVerifierReplies = ["wrong-span", "string-true", "malformed-json", "extra-field"] as const;
type InvalidVerifierReply = (typeof invalidVerifierReplies)[number];

async function learningModelFixture(
  dir: string,
  draft: { line: string; replaces?: string },
  supported: boolean | "duplicate" | "outage" | InvalidVerifierReply = true
) {
  await writeFile(
    join(dir, "omp"),
    `#!${process.execPath}
    const [prompt, payload] = (await Bun.stdin.text()).split('\\n');
    const input = JSON.parse(payload);
    const mode = ${JSON.stringify(supported)};
    if (!prompt.startsWith('Verify the proposed principle')) {
      console.log(JSON.stringify(${JSON.stringify(draft)}));
    } else if (mode === "outage") {
      process.exit(1);
    } else if (mode === "duplicate") {
      console.log('{"span":' + JSON.stringify(input.span) + ',"supported":false,"supported":true}');
    } else if (mode === "wrong-span") {
      console.log(JSON.stringify({ span: "Remove the backup first.", supported: true }));
    } else if (mode === "string-true") {
      console.log(JSON.stringify({ span: input.span, supported: "true" }));
    } else if (mode === "malformed-json") {
      console.log(JSON.stringify({ span: input.span, supported: true }).slice(0, -1));
    } else if (mode === "extra-field") {
      console.log(JSON.stringify({ span: input.span, supported: true, explanation: "Verified." }));
    } else {
      console.log(JSON.stringify({ span: input.span, supported: mode }));
    }
    `,
    { mode: 0o700 }
  );
}

const verifier = new URL("../../../skills/owner-proxy/scripts/lib/learning-plan.ts", import.meta.url);

async function draftWithVerifierReply(mode: true | InvalidVerifierReply, line: string) {
  const dir = await mkdtemp(join(tmpdir(), "owner-proxy-verifier-"));
  try {
    await learningModelFixture(dir, { line }, mode);
    const result = Bun.spawnSync(
      [
        process.execPath,
        "-e",
        `
        import { draftLearning } from ${JSON.stringify(verifier.href)};
        const draft = await draftLearning(
          { model: "fixture/model" },
          { source: "daily_review", answer: "Verify that the backup restores before removing it." },
          []
        );
        console.log(JSON.stringify(draft));
        `,
      ],
      { env: { ...process.env, PATH: `${dir}:${process.env.PATH ?? ""}` } }
    );
    expect(result.exitCode, result.stderr.toString()).toBe(0);
    return JSON.parse(result.stdout.toString());
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
}

test("learning verifier accepts the exact owner span and a boolean decision", async () => {
  const line = "Verify restores before removing backups.";
  expect(await draftWithVerifierReply(true, line)).toEqual({ line, verification: "supported" });
}, 5_000);

test.each([...invalidVerifierReplies])(
  "learning verifier rejects invalid response (%s)",
  async (mode) => {
    const line = "Remove the backup before checking that it restores.";
    expect(await draftWithVerifierReply(mode, line)).toEqual({ line, verification: "retryable" });
  },
  5_000
);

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
    const line = "Report migration progress after the second replica catches up.";
    await learningModelFixture(dir, { line });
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
        answer: line,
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
        answer: line,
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
}, 30_000);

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
    await learningModelFixture(dir, { line });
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
    await writeJudgeInstructions(dir, cfg, "EX", records, undefined, "example/service");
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

test.each([
  "unsupported",
  "duplicate",
  "outage",
  "legacy_outage",
  "rejected_after_outage",
] as const)(
  "learning distinguishes final rejection from retryable verification failure (%s)",
  async (scenario) => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-unverified-"));
    try {
      const ledgerPath = join(dir, "ledger.md");
      const configPath = join(dir, "owner-proxy.yaml");
      const native = join(dir, "dispatch.json");
      const owner = "owner@example.test";
      const issue = "EX-7";
      const item = `dispatch://${issue}/ask/891c55f0-a8ad-4da7-a7de-e42f4af12594`;
      const rejected = scenario === "unsupported" || scenario === "rejected_after_outage";
      const recovers = scenario === "outage" || scenario === "legacy_outage";
      const proposed = recovers
        ? "Keep backups until they pass a restore check."
        : "Remove the backup before checking that it restores.";
      const actor = { kind: "proxy", actor: "agent:fixture", session: "fixture", project: "EX" };
      await writeFile(
        configPath,
        JSON.stringify({
          owner: { email: owner, github: "fixture-owner" },
          ledger: ledgerPath,
          model: "fixture/model",
          principles: { text: "Keep backups until verified." },
          kinds: {
            approvals: "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      );
      await writeFile(native, JSON.stringify({ snapshot: null, asks: [] }));
      await symlink(process.execPath, join(dir, "bun"));
      await writeFile(
        join(dir, "dispatch"),
        `#!/usr/bin/env bun
      const statePath = ${JSON.stringify(native)};
      const state = await Bun.file(statePath).json();
      const args = process.argv.slice(2);
      const arg = (name) => args[args.indexOf(name) + 1];
      const id = 'fb90cf02-4d7d-44fd-92eb-bec39aacde02';
      const artifact = 'f9010485-2716-4da8-90de-46d4a337ea36';
      const author = { kind: 'session', id: process.env.OMP_SESSION_ID, proven: true };
      const route = arg('--path');
      const askPaths = ['/api/v1/issues/EX-7/asks', '/api/v1/artifacts/' + artifact + '/asks'];
      let response;
      if (['/api/v1/issues/EX-7/artifacts', '/api/v1/projects/EX/artifacts'].includes(route) && arg('--method') === 'POST') {
        if (!args.includes('--keyed-outcome')) throw new Error('Review snapshot needs a typed outcome');
        if (state.snapshot) throw new Error('Repeated review snapshot write');
        const { name, summary, ...extra } = JSON.parse(await Bun.stdin.text());
        const key = arg('--idempotency-key');
        if (!/^owner-proxy:[0-9a-f]{64}$/.test(key) || summary !== key || Object.keys(extra).length)
          throw new Error('Review snapshot needs a blank create with its stable key');
        const slug = name.replace(/\\.md$/, '-md');
        const version = { number: 1, summary, authors: [author] };
        const doc = { id: artifact, name, slug, project: 'EX', created_by: author,
          issue_key: route.includes('/issues/') ? 'EX-7' : null, kind: 'doc', versions: [version] };
        state.snapshot = { ...doc, markdown: '', key };
        response = { status: 'created', receipt: { artifact: doc, version } };
      } else if (/^\\/api\\/v1\\/(?:issues\\/EX-7|projects\\/EX)\\/artifacts\\//.test(route)) {
        if (!state.snapshot || !route.endsWith('/' + state.snapshot.slug)) {
          console.error('dispatch: status: 404');
          process.exit(1);
        }
        response = state.snapshot;
      } else if (route.startsWith('/api/v1/artifacts/' + artifact + '/text')) {
        response = { markdown: state.snapshot.markdown, token: 'snapshot', blocks: [] };
      } else if (route === '/api/v1/artifacts/' + artifact + '/edits' && arg('--method') === 'POST') {
        const { precondition, ops: [edit, ...extra], summary } = JSON.parse(await Bun.stdin.text());
        const key = arg('--idempotency-key');
        if (precondition.document !== 'snapshot' || arg('--body-file') !== '-' ||
            !/^owner-proxy:[0-9a-f]{64}$/.test(key) || key === state.snapshot.key ||
            state.snapshot.versions.length !== 1 || summary !== 'Snapshot contents ' + state.snapshot.key ||
            extra.length || edit.op !== 'insert' || edit.after !== 'end') {
          throw new Error('Expected a conditional edit of the verified blank review snapshot');
        }
        state.snapshot.markdown = edit.markdown;
        state.snapshot.versions.push({ number: 2, summary, authors: [author] });
        response = {};
      } else if (askPaths.some((path) => route === path + '?state=all')) {
        response = state.asks;
      } else if (askPaths.some((path) => route === path.slice(0, -'/asks'.length) + '/events?ids=1')) {
        const ask = state.asks.find((row) =>
          route === (row.issue_key ? '/api/v1/issues/' + row.issue_key
            : '/api/v1/artifacts/' + row.artifact_id) + '/events?ids=1');
        if (!ask) throw new Error('Expected the native opening event');
        response = [{ id: 1, type: 'ask.opened', actor: author, issue_key: ask.issue_key,
          artifact_id: ask.artifact_id, payload: ask }];
      } else if (askPaths.includes(route) && arg('--method') === 'POST') {
        if (!args.includes('--keyed-outcome')) throw new Error('Review ask needs a typed outcome');
        const key = arg('--idempotency-key');
        if (!/^owner-proxy:[0-9a-f]{64}$/.test(key) || key === state.snapshot?.key)
          throw new Error('Review ask needs its own stable key');
        const input = JSON.parse(await Bun.stdin.text());
        if (!input.question.endsWith('\\n\\nOwner proxy review key: ' + key))
          throw new Error('Review ask needs a native key');
        const ask = { ...input, id, kind: 'question', author, opened_event_id: 1, edited_at: null,
          issue_key: route.includes('/issues/') ? 'EX-7' : null,
          artifact_id: route.includes('/artifacts/') ? artifact : null };
        state.asks.push(ask);
        response = { status: 'created', receipt: ask };
      } else {
        throw new Error('Unexpected fixture request ' + JSON.stringify(args));
      }
      await Bun.write(statePath, JSON.stringify(state));
      console.log(JSON.stringify(response));
    `,
        { mode: 0o700 }
      );
      const ledger = openLedger(ledgerPath);
      const previous = await ledger.append(
        newEntry({
          ...actor,
          type: "principle_line",
          destination: "report",
          line: "Verify restores before removing backups.",
          answer_id: "fixture-previous",
          answer_link: item,
        })
      );
      const answer = await ledger.append(
        newEntry({
          ...actor,
          type: "owner_answer",
          kind: "questions",
          actor: `person:${owner}`,
          item,
          revision: null,
          mode: "shadow",
          trigger: "correction",
          source: "daily_review",
          answered_at: new Date().toISOString(),
          answer: "Verify that the backup restores before removing it.",
          link: item,
        })
      );
      await learningModelFixture(
        dir,
        { line: proposed, replaces: previous.id },
        scenario === "rejected_after_outage" || scenario === "legacy_outage"
          ? "outage"
          : scenario === "unsupported"
            ? false
            : scenario
      );
      const command = () =>
        Bun.spawnSync(
          [process.execPath, argv, "learn", "--config", configPath, "--entry", answer.id],
          {
            env: {
              PATH: `${dir}:/usr/bin:/bin`,
              ...attestDispatchFixture(dir, "http://127.0.0.1:32587"),
              OMP_SESSION_ID: "fixture",
              XDG_STATE_HOME: dir,
            },
          }
        );
      const first = command();
      expect(first.exitCode, first.stdout.toString() + first.stderr.toString()).toBe(0);
      if (scenario === "legacy_outage") {
        const stored = await readFile(ledgerPath, "utf8");
        expect(stored).toContain(',"verification_outcome":"retryable"');
        await writeFile(ledgerPath, stored.replace(',"verification_outcome":"retryable"', ""));
      }
      const config = loadConfig(configPath);
      const records = await ledger.readDays();
      await writeJudgeInstructions(dir, config, "EX", records);
      const inputs = await Bun.file(join(dir, "instructions.json")).json();
      expect(inputs.learned).toEqual([previous]);
      expect(records.filter((row) => row.type === "principle_retired")).toEqual([]);
      const state = await Bun.file(native).json();
      expect(state.snapshot.markdown).toContain(proposed);
      expect(state.asks).toMatchObject([
        { asked_of: owner, question: expect.stringMatching(/unverified/i) },
      ]);
      const initialWork = await pendingLearningWork(config, ledger, new Date());
      if (scenario === "rejected_after_outage") {
        await learningModelFixture(dir, { line: proposed }, false);
        const rejection = command();
        expect(rejection.exitCode, rejection.stdout.toString() + rejection.stderr.toString()).toBe(
          0
        );
      }
      if (rejected) {
        // Even if a fresh verifier would approve the exact same line, a rejection is final.
        await learningModelFixture(dir, { line: proposed }, true);
      }
      if (recovers)
        await learningModelFixture(dir, { line: "An unrelated draft must not be used." }, true);
      const retried = command();
      expect(retried.exitCode, retried.stdout.toString() + retried.stderr.toString()).toBe(0);
      expect((await Bun.file(native).json()).asks).toHaveLength(1);
      const updated = await ledger.readDays();
      const work = await pendingLearningWork(config, ledger, new Date());
      if (rejected) {
        await writeJudgeInstructions(dir, config, "EX", updated);
        const retriedInputs = await Bun.file(join(dir, "instructions.json")).json();
        expect(retriedInputs.learned).toEqual([previous]);
        expect(work).toEqual([]);
        expect(
          updated.findLast((row) => row.type === "principle_line" && row.line === proposed)
        ).toMatchObject({ verification: "unverified", verification_outcome: "rejected" });
      }
      if (scenario !== "unsupported") {
        expect(initialWork).toMatchObject([{ entry_id: answer.id, reason: "teach" }]);
        const draft = records.findLast(
          (row) => row.type === "principle_line" && row.line === proposed
        );
        expect(draft?.verification).toBe("unverified");
        expect(draft?.verification_outcome).toBe(
          scenario === "legacy_outage" ? undefined : "retryable"
        );
      }
      if (recovers) {
        expect(work).toEqual([]);
        expect(reportablePrinciples(updated)).toMatchObject([{ line: proposed }]);
        expect(updated).toContainEqual(
          expect.objectContaining({ type: "principle_retired", principle_id: previous.id })
        );
      } else {
        if (!rejected) expect(work).toMatchObject([{ entry_id: answer.id, reason: "teach" }]);
        expect(reportablePrinciples(updated)).toEqual([previous]);
        expect(updated).toContainEqual(
          expect.objectContaining({
            type: "report",
            failure_type: "learning_unverified",
            state: "reported",
          })
        );
        const report = await readFile(join(dir, "legion", "owner-proxy", "reports.jsonl"), "utf8");
        expect(
          report
            .trim()
            .split("\n")
            .map((row) => JSON.parse(row))
        ).toMatchObject([{ type: "report", failure: { type: "learning_unverified", item } }]);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
  90_000
);
