import { expect, test } from "bun:test";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { DISPATCH_QUESTION_SUBJECT } from "../../../skills/owner-proxy/scripts/lib/judge-packet.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./fixtures/dispatch-attestation.ts";

const runner = fileURLToPath(
  new URL("../../../skills/owner-proxy/scripts/lib/judge-run.ts", import.meta.url)
);
const root = fileURLToPath(new URL("../../../", import.meta.url));
const issue = "SMOKE-297";
const lesson = "Choose Wait when a replica has not been verified.";
const source = `dispatch://${issue}/ask/67bc55f3-41fd-4e84-8670-dbcddb2f4abb`;
const document = "f3dc96cc-69cd-43a0-a5c1-5432dfe640be";
const documentRef = `dispatch://${issue}/artifact/principles-md`;
const pull = "https://github.com/sjawhar/legion-smoke/pull/23";
const facts = {
  subject: DISPATCH_QUESTION_SUBJECT,
  evidence: [
    { link: `dispatch://${issue}`, text: '{"resolved_repo":"sjawhar/legion-smoke"}' },
    { link: source, text: "A replica has not been verified." },
  ],
};

const model = `#!${process.execPath}
const flags = process.argv.slice(2);
const extension = flags[flags.indexOf('--extension') + 1];
const { default: activate } = await import(extension);
const tools = new Map();
activate({ on() {}, registerTool(tool) { tools.set(tool.name, tool); } });
for await (const line of console) {
  const request = JSON.parse(line);
  if (request.type !== 'prompt') throw new Error('Expected a judge prompt');
  let verdict;
  if (extension.endsWith('/judge-reader-tools.ts')) {
    const read = tools.get('decision_read_skill');
    await read.execute('fixture', { uri: 'skill://dispatch-decision-support' });
    await read.execute('fixture', { uri: 'skill://using-dispatch' });
    verdict = [{
      kind: 'answer', link: ${JSON.stringify(source)}, date: process.env.FIXTURE_PRIOR_AT,
      quotes: ['Read the release facts.'], context: 'Earlier release question', same_question: false,
    }];
  } else {
    const { details: facts } = await tools.get('owner_proxy_facts').execute();
    await tools.get('dispatch_decision_support').execute();
    const { details: instructions } = await tools.get('owner_proxy_instructions').execute();
    const hasLesson = instructions.learned.some((row) => row.line === ${JSON.stringify(lesson)}) ||
      instructions.principles?.text.includes(${JSON.stringify(lesson)});
    const point = facts.evidence.find((entry) => entry.text === 'A replica has not been verified.');
    if (!point) throw new Error('Missing matched release facts');
    const selected = hasLesson && process.env.FIXTURE_IGNORE_LESSON !== '1' ? 'Wait' : 'Proceed';
    verdict = {
      verdict: 'act', action: 'answer', act_text: selected, selected: [selected],
      evidence: [{ link: point.link, quote: point.text }],
    };
  }
  console.log(JSON.stringify({ type: 'message_end', message: {
    role: 'assistant', content: [{ type: 'text', text: JSON.stringify(verdict) }],
  } }));
  console.log(JSON.stringify({ type: 'prompt_result', id: request.id, status: 'completed' }));
}
`;

const dispatch = `#!${process.execPath}
const [command, flag, target] = Bun.argv.slice(2);
if (command !== "api" || flag !== "--path" || !target) throw new Error("Unexpected Dispatch command");
const url = new URL(target, "http://127.0.0.1");
if ([...url.searchParams.keys()].some((name) => name !== "as_of")) throw new Error(target);
if (url.pathname === "/api/v1/issues/${issue}/artifacts/principles-md") {
  console.log(JSON.stringify({ id: "${document}" }));
} else if (url.pathname === "/api/v1/artifacts/${document}/text") {
  console.log(JSON.stringify({
    markdown: await Bun.file(process.env.FIXTURE_DOCUMENT).text(),
    version: Number(process.env.FIXTURE_DOCUMENT_VERSION),
  }));
} else {
  throw new Error(target);
}
`;

function assertVerdictSequence(decisions: string[][]) {
  expect(decisions).toEqual([["Proceed"], ["Wait"], ["Wait"], ["Proceed"]]);
}

test.each(["file", "document"] as const)(
  "learned principles in a %s change the persisted verdict until retirement",
  async (destination) => {
    const directory = await mkdtemp(join(tmpdir(), "owner-proxy-learning-verdict-"));
    try {
      const config = join(directory, "config.yaml");
      const ledgerPath = join(directory, "ledger.md");
      const principles = join(directory, "ARCHITECTURE.md");
      const launcher = join(directory, "omp");
      const ledger = openLedger(ledgerPath);
      const scope = { kind: "proxy", project: "SMOKE", session: "fixture", actor: "agent:fixture" };
      const original = "# Architecture\n\n## Design principles\n";
      const older = new Date(Date.now() - 2 * 24 * 60 * 60_000).toISOString();
      const documentMode = destination === "document";
      const publication = documentMode ? documentRef : pull;
      let version = 1;
      await writeFile(principles, original);
      await writeFile(launcher, model, { mode: 0o700 });
      if (documentMode) {
        await writeFile(join(directory, "dispatch"), dispatch, { mode: 0o700 });
      }
      await writeFile(
        config,
        JSON.stringify({
          owner: { email: "owner@example.test", github: "fixture-owner" },
          model: "fixture/model",
          ledger: ledgerPath,
          principles: documentMode ? { document: documentRef } : { path: principles },
          sample: 0,
          kinds: {
            approvals: "off",
            questions: "shadow",
            code_owner_reviews: "off",
            deployments: "off",
          },
        })
      );

      async function judge(ignore = false) {
        const session = crypto.randomUUID();
        const id = crypto.randomUUID();
        const dir = join(directory, "legion", "owner-proxy", "judges", session);
        const packet = join(dir, "packet");
        const arrived = new Date().toISOString();
        const work = {
          kind: "questions",
          item: `dispatch://${issue}/ask/${id}`,
          project: "SMOKE",
          revision: null,
          arrived,
          free_at: null,
          entry_id: null,
          mode: "shadow",
          packetDir: packet,
        };
        await mkdir(packet, { recursive: true });
        await writeFile(
          join(packet, "facts.json"),
          JSON.stringify({ item: { ...work, id, issue, documents: [] }, facts, withheld: [] })
        );
        await writeFile(
          join(packet, "argument.json"),
          JSON.stringify({ argument: "", entries: [] })
        );
        await writeFile(
          join(dir, "job.json"),
          JSON.stringify({
            session,
            work,
            started: arrived,
            configPath: config,
            ledger: ledgerPath,
            checkout: root,
            standalone: true,
          })
        );
        await ledger.append(
          newEntry({
            ...work,
            type: "judging",
            state: "judging",
            session,
            actor: session,
            judge_session: session,
          })
        );
        const result = Bun.spawnSync([process.execPath, runner, session], {
          cwd: directory,
          env: {
            PATH: `${directory}:/usr/bin:/bin`,
            ...attestDispatchFixture(directory, "http://127.0.0.1:1"),
            HOME: directory,
            XDG_STATE_HOME: directory,
            OWNER_PROXY_OMP: launcher,
            FIXTURE_PRIOR_AT: older,
            FIXTURE_IGNORE_LESSON: ignore ? "1" : "0",
            FIXTURE_DOCUMENT: principles,
            FIXTURE_DOCUMENT_VERSION: String(version),
          },
          timeout: 35_000,
        });
        const stderr = await readFile(join(dir, "omp.stderr"), "utf8").catch(() => "");
        expect(result.exitCode, result.stderr.toString() + stderr).toBe(0);
        const rows = (await ledger.readDays()).filter(
          (row) => row.item === work.item && row.judge_session === session
        );
        const verdicts = rows.filter((row) => row.type === "verdict");
        const first = rows.find((row) => row.type === "verdict_before");
        expect(verdicts).toHaveLength(1);
        expect(first?.instructions_revision).toMatch(/^[0-9a-f]{64}$/);
        expect(verdicts[0].instructions_revision).toBe(first?.instructions_revision);
        expect(verdicts[0].verdict).toBe("act");
        const reads = (await readFile(join(dir, "reads.jsonl"), "utf8"))
          .trimEnd()
          .split("\n")
          .map((row) => JSON.parse(row));
        const instructions = reads.find((row) => row.name === "owner_proxy_instructions")?.value;
        return {
          choice: verdicts[0].selected as string[],
          learned: instructions?.learned,
          file: instructions?.principles?.text,
          document: instructions?.principles,
          revision: verdicts[0].instructions_revision,
        };
      }

      const before = await judge();
      const line = await ledger.append(
        newEntry({
          ...scope,
          type: "principle_line",
          at: older,
          line: lesson,
          answer_id: "fixture-source",
          answer_link: source,
          answer_kind: "questions",
          destination: documentMode ? "document" : "github",
        })
      );
      await ledger.append(
        newEntry({
          ...scope,
          type: "principle_update",
          principle_id: line.id,
          destination: documentMode ? "document" : "github",
          link: publication,
        })
      );
      const open = await judge();
      const ignored = await judge(true);
      expect(open.file).toBe(original);
      expect(ignored.learned).toEqual([expect.objectContaining({ id: line.id, line: lesson })]);
      expect(ignored.choice).toEqual(["Proceed"]);

      const published = `${original}\n- ${lesson}\n`;
      version = 2;
      await writeFile(principles, published);
      const merged = await judge();
      expect(merged.file).toContain(lesson);
      if (documentMode) {
        expect(merged.learned).toEqual([expect.objectContaining({ id: line.id, line: lesson })]);
        expect(merged.document).toMatchObject({ source: documentRef, version: 2, text: published });
      }

      version = 3;
      await ledger.append(
        newEntry({
          ...scope,
          type: "principle_retired",
          principle_id: line.id,
          reason: documentMode ? "owner_reverted_document" : "owner_reverted_merge",
          link: publication,
        })
      );
      if (documentMode) {
        function assertRestored(judgement: Awaited<ReturnType<typeof judge>>) {
          expect(judgement.document).toMatchObject({
            source: documentRef,
            version: 3,
            text: original,
          });
          expect(judgement.learned).toEqual([]);
        }
        const stale = await judge();
        expect(stale.document).toMatchObject({ source: documentRef, version: 3, text: published });
        expect(() => assertRestored(stale)).toThrow();
        await writeFile(principles, original);
        const restored = await judge();
        assertRestored(restored);
        expect(restored.revision).not.toBe(merged.revision);
        assertVerdictSequence([before.choice, open.choice, merged.choice, restored.choice]);
        return;
      }
      await writeFile(principles, original);
      const reverted = await judge();
      assertVerdictSequence([before.choice, open.choice, merged.choice, reverted.choice]);
      expect(() =>
        assertVerdictSequence([before.choice, ignored.choice, merged.choice, reverted.choice])
      ).toThrow();
    } finally {
      await rm(directory, { recursive: true, force: true });
    }
  },
  90_000
);
