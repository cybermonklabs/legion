import assert from "node:assert/strict";
import { mkdir, mkdtemp, readFile, rm, rmdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { learnEntry } from "../../../../skills/owner-proxy/scripts/lib/learning.ts";
import { recoverReviewAsks } from "../../../../skills/owner-proxy/scripts/lib/learning-review-ask.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { attestDispatchFixture } from "./dispatch-attestation.ts";

const issue = "CASE-2";
const project = "CASE";
const owner = "owner@example.test";
const session = "learning-keyed-fixture";
const source = `dispatch://${issue}/ask/c67d25b2-2620-4bf9-9516-654cdd53378a`;
const ask = "d67d25b2-2620-4bf9-9516-654cdd53378a";
const document = "f3dc96cc-69cd-43a0-a5c1-5432dfe640be";
const documentRef = `dispatch://${issue}/artifact/principles-md`;
const line = "Verify the backup before removing the old replica.";
const publishedLine = `- ${line} [Owner answer](${source})`;
const collection = `/api/v1/issues/${issue}/artifacts`;
const askRoute = `/api/v1/issues/${issue}/asks`;
const askRef = `dispatch://${issue}/ask/${ask}`;
const committed = /\bcommitted\b.*\b(attribut\w*|read back)\b/i;
const scenarios = [
  ["snapshot attributes exact normalized content", "snapshot-match"],
  ["snapshot requires an exact named document and resumes by reading", "snapshot-mismatch"],
  ["snapshot rejects a mismatched artifact name", "snapshot-wrong-name"],
  ["snapshot rejects a malformed document response", "snapshot-bad-schema"],
  ["snapshot holds when the source is unavailable and resumes by reading", "snapshot-unavailable"],
  [
    "snapshot recovers a private report interrupted after the ledger append",
    "snapshot-report-interrupted",
  ],
  ["review ask attributes the proven session, owner, and original question", "ask-match"],
  ["review ask rejects other sessions, owners, and original questions", "ask-mismatch"],
  ["review ask records a missing native ask once and resumes by reading", "ask-missing"],
  ["review ask holds when the source is unavailable and resumes by reading", "ask-unavailable"],
  [
    "review ask wake recovery records an interrupted private report before attributing",
    "ask-report-interrupted",
  ],
  [
    "snapshot preserves a definitive refusal without crediting existing readback",
    "snapshot-refused",
  ],
  ["review ask preserves a definitive refusal without crediting existing readback", "ask-refused"],
  ["snapshot keeps an in-flight outcome distinct from a committed create", "snapshot-in-flight"],
  ["review ask keeps an in-flight outcome distinct from a committed create", "ask-in-flight"],
] as const;

type Scenario = (typeof scenarios)[number][1];

async function fixture(scenario: Scenario, directory: string) {
  const snapshotCase = scenario.startsWith("snapshot-");
  const ledgerPath = join(directory, "record.md");
  const configPath = join(directory, "owner-proxy.yaml");
  const reportPath = join(directory, "legion", "owner-proxy", "reports.jsonl");
  await writeFile(
    configPath,
    `owner:\n  email: ${owner}\n  github: fixture-owner\nmodel: example/model\nledger: ${ledgerPath}\n` +
      "kinds:\n  questions: shadow\n  approvals: off\n  code_owner_reviews: off\n  deployments: off\n"
  );
  const config = loadConfig(configPath);
  const ledger = openLedger(ledgerPath);
  const fields = { session, actor: `agent:${session}`, project };
  const answer = await ledger.append(
    newEntry({
      ...fields,
      actor: `person:${owner}`,
      type: "owner_answer",
      kind: "questions",
      item: source,
      revision: null,
      mode: "shadow",
      answer: line,
      link: source,
      source: "daily_review",
      trigger: "direct",
      answered_at: new Date().toISOString(),
    })
  );
  const proposal = await ledger.append(
    newEntry({
      ...fields,
      kind: "proxy",
      type: "principle_line",
      answer_kind: "questions",
      answer_id: answer.id,
      answer_link: source,
      answer_links: [source],
      line,
      destination: snapshotCase ? "review" : "document",
      verification: snapshotCase ? "unverified" : "supported",
      verification_outcome: snapshotCase ? "rejected" : undefined,
      intended_target: { kind: "document", ref: documentRef },
    })
  );
  if (snapshotCase) {
    await ledger.append(
      newEntry({
        ...fields,
        kind: "proxy",
        type: "report",
        failure_key: `learning-verification:${proposal.id}`,
      })
    );
  }

  const name = `owner-proxy-lesson-${answer.id.toLowerCase()}-unverified.md`;
  const slug = name.replace(/\.md$/, "-md");
  const ref = `dispatch://${issue}/artifact/${slug}`;
  const snapshotText = `# Unverified principle\n\n${publishedLine}`;
  const publicationLink = snapshotCase ? ref : `${documentRef}@v2`;
  const question = snapshotCase
    ? `Does this unverified proposed principle follow from your answer?\n\n[Proposed principle](${ref})`
    : `Review the learned principle. Keep it if it reflects your answer, or restore the previous version if it does not.\n\n[Principles edit](${publicationLink})`;
  const typed = scenario.endsWith("refused")
    ? "refused"
    : scenario.endsWith("in-flight")
      ? "in_flight"
      : "committed_no_receipt";
  let visibility = scenario.endsWith("unavailable")
    ? "unavailable"
    : scenario.endsWith("mismatch") ||
        scenario.endsWith("wrong-name") ||
        scenario.endsWith("bad-schema")
      ? "decoy"
      : scenario.endsWith("interrupted") || scenario.endsWith("missing")
        ? "missing"
        : "exact";
  let snapshotSent = false;
  let askSent = false;
  const creates: { route: string; key: string; optedIn: boolean }[] = [];
  const reads: string[] = [];
  const matchingAsk = {
    id: ask,
    kind: "question",
    waiting_on_person: owner,
    issue_key: issue,
    artifact_id: null,
    author: { kind: "session", id: session, proven: true },
    question: "The owner edited the visible wording.",
    edited_at: new Date().toISOString(),
  };
  const decoy = { ...matchingAsk, edited_at: undefined, question };
  const wrongQuestion = "d67d25b2-2620-4bf9-9516-654cdd53378d";
  const encoded = (body: object, status = 200, exitCode = status >= 400 ? 1 : 0) => ({
    body,
    status,
    exitCode,
  });
  const spawn = Bun.spawn;
  const ledgerWorker = new URL(
    "../../../../skills/owner-proxy/scripts/lib/ledger-file.ts",
    import.meta.url
  ).pathname;
  Bun.spawn = ((
    options: string[] | { cmd: string[]; stdin: Blob },
    spawnOptions?: { stdin: Blob | "pipe"; stdout: "pipe"; stderr: "pipe" }
  ) => {
    if (Array.isArray(options)) {
      if (options[5] === `${reportPath}.lock`) {
        assert.deepEqual(options, [
          "flock",
          "--exclusive",
          "--wait",
          "30",
          "--no-fork",
          `${reportPath}.lock`,
          "sh",
          "-c",
          "printf 'locked\\n' && exec cat >/dev/null",
        ]);
        return spawn(options, spawnOptions);
      }
      assert.deepEqual(options, [
        "flock",
        "--exclusive",
        "--wait",
        "5",
        "--conflict-exit-code",
        "75",
        "--no-fork",
        `${ledgerPath}.lock`,
        process.execPath,
        ledgerWorker,
        ledgerPath,
      ]);
      return spawn(options, spawnOptions);
    }
    const { cmd, stdin } = options;
    const arg = (key: string) => cmd[cmd.indexOf(key) + 1];
    const route = arg("--path");
    const response = (async () => {
      assert.deepEqual(cmd.slice(0, 2), ["dispatch", "api"]);
      if (cmd.includes("POST")) {
        const key = arg("--idempotency-key");
        assert.match(key, /^owner-proxy:[0-9a-f]{64}$/);
        creates.push({ route, key, optedIn: cmd.includes("--keyed-outcome") });
        assert.equal(arg("--body-file"), "-");
        const payload = JSON.parse(await stdin.text());
        if (route === collection) {
          assert(snapshotCase);
          assert.deepEqual(payload, { name, content: snapshotText });
          snapshotSent = true;
        } else {
          assert.equal(route, askRoute);
          assert.deepEqual(payload, {
            asked_of: owner,
            question,
            actor: { kind: "session", id: session },
          });
          assert.equal(
            (await ledger.readDays()).filter(
              (row) => row.type === "principle_target" && row.review_intent && !row.review_ask
            ).length,
            1,
            "the original ask and current session must be saved before starting Dispatch"
          );
          askSent = true;
        }
        const status = route === askRoute && snapshotCase ? "created" : typed;
        if (status === "refused") return encoded({ status, code: "FORBIDDEN" }, 200, 1);
        if (status === "created") return encoded({ status, receipt: matchingAsk });
        return encoded({ status });
      }
      reads.push(route);
      if (route === `${collection}/${slug}`) {
        if (!snapshotSent || visibility === "missing") return encoded({}, 404);
        if (visibility === "unavailable") return encoded({}, 503);
        return encoded({
          id: document,
          name: scenario.endsWith("wrong-name") && visibility === "decoy" ? "other.md" : name,
          slug,
          issue_key: issue,
          project,
          kind: "doc",
          versions: [
            { number: scenario.endsWith("bad-schema") && visibility === "decoy" ? "1" : 1 },
          ],
        });
      }
      if (route === `${collection}/principles-md`) {
        return encoded({
          id: document,
          name: "principles.md",
          kind: "doc",
          versions: [{ number: 2, summary: `Review owner principle ${answer.id}` }],
        });
      }
      if (route === `/api/v1/artifacts/${document}/text?blocks=true`) {
        const markdown = snapshotCase
          ? scenario === "snapshot-mismatch" && visibility === "decoy"
            ? `${snapshotText}\n\nUnrelated material in the same named artifact.\n`
            : `${snapshotText.replaceAll("\n", "\r\n")}\r\n`
          : `# Principles\n\n${publishedLine}\n`;
        return encoded({ markdown, token: "revision", blocks: [] });
      }
      if (route === `${askRoute}?state=all`) {
        if (!askSent || visibility === "missing") return encoded([]);
        if (visibility === "unavailable") return encoded({}, 503);
        if (visibility === "decoy") {
          return encoded([
            {
              ...decoy,
              id: "d67d25b2-2620-4bf9-9516-654cdd53378b",
              author: { ...decoy.author, proven: false },
            },
            {
              ...decoy,
              id: "d67d25b2-2620-4bf9-9516-654cdd53378e",
              author: { ...decoy.author, id: "another-session" },
            },
            {
              ...decoy,
              id: "d67d25b2-2620-4bf9-9516-654cdd53378c",
              waiting_on_person: "other@example.test",
            },
            { ...decoy, id: "d67d25b2-2620-4bf9-9516-654cdd53378f", issue_key: "OTHER-2" },
            { ...matchingAsk, id: wrongQuestion },
          ]);
        }
        return encoded([matchingAsk]);
      }
      if (route === `/api/v1/asks/${ask}` || route === `/api/v1/asks/${wrongQuestion}`) {
        const id = route.split("/").at(-1);
        return encoded({
          ask: { ...matchingAsk, id },
          edits: [
            { previous: { question: id === ask ? question : "A different original question." } },
          ],
        });
      }
      throw new Error(`Unexpected Dispatch fixture read ${route}`);
    })();
    return {
      stdout: new ReadableStream({
        async start(controller) {
          controller.enqueue(new TextEncoder().encode(JSON.stringify((await response).body)));
          controller.close();
        },
      }),
      stderr: new ReadableStream({
        async start(controller) {
          const { status } = await response;
          if (status >= 400)
            controller.enqueue(new TextEncoder().encode(`dispatch: status: ${status}\n`));
          controller.close();
        },
      }),
      exited: response.then(({ exitCode }) => exitCode),
    };
  }) as unknown as typeof Bun.spawn;

  const learn = () => learnEntry(config, openLedger(ledgerPath), answer.id);
  const updates = async () =>
    (await ledger.readDays()).filter((row) => row.type === "principle_update");
  const commits = async () =>
    (await ledger.readDays()).filter(
      (row) => row.type === "report" && row.failure_type === "dispatch_committed_unattributed"
    );
  const reports = async () => {
    const text = await readFile(reportPath, "utf8").catch((error: NodeJS.ErrnoException) => {
      if (error.code === "ENOENT") return "";
      throw error;
    });
    return text
      .trim()
      .split("\n")
      .filter(Boolean)
      .map((entry) => JSON.parse(entry));
  };
  const successfulReadback = async () => {
    const result = await learn();
    assert.deepEqual(result, {
      principle: proposal.id,
      destination: "document",
      link: publicationLink,
      ...(snapshotCase && { verification: "unverified" }),
    });
    const [update] = await updates();
    assert.equal(update?.review_ask, askRef);
    assert.equal((await updates()).length, 1);
    assert.deepEqual(await learn(), result);
    assert(reads.includes(`${askRoute}?state=all`));
    assert(reads.includes(`/api/v1/asks/${ask}`));
    if (snapshotCase) assert(reads.includes(`/api/v1/artifacts/${document}/text?blocks=true`));
    assert.deepEqual(
      creates.map(({ route }) => route),
      snapshotCase ? [collection, askRoute] : [askRoute]
    );
    assert(
      creates.every(({ optedIn }) => optedIn),
      "each real call site must request the typed outcome"
    );
  };

  if (typed !== "committed_no_receipt") {
    const error = typed === "refused" ? /FORBIDDEN/ : /in.flight/i;
    await assert.rejects(learn(), error);
    assert.equal(creates.length, 1);
    assert.equal(creates[0]?.optedIn, true);
    assert.equal((await updates()).length, 0);
    assert.equal((await commits()).length, 0);
    assert.equal((await reports()).length, 0);
    return;
  }
  if (visibility === "exact") {
    await successfulReadback();
    assert.equal((await commits()).length, 0);
    assert.equal((await reports()).length, 0);
    return;
  }

  if (scenario.endsWith("interrupted")) {
    await mkdir(reportPath, { recursive: true, mode: 0o700 });
    await assert.rejects(learn(), committed);
    assert.equal((await commits()).length, 1);
    assert.equal(creates.length, 1);
    await rmdir(reportPath);
    visibility = "exact";
    if (!snapshotCase) {
      await recoverReviewAsks(ledger, await ledger.readDays(), { item: askRef });
      assert.equal((await reports()).length, 1, "the wake itself must record the private report");
      assert.equal(creates.length, 1);
      assert((await ledger.readDays()).some((row) => row.review_ask === askRef));
    }
    await successfulReadback();
    assert.equal((await commits()).length, 1);
    assert.equal((await reports()).length, 1);
    return;
  }
  await assert.rejects(learn(), committed);
  assert.equal((await updates()).length, 0);
  assert.equal((await commits()).length, 1);
  assert.equal((await reports()).length, 1);
  const [commit] = await commits();
  const [report] = await reports();
  assert.equal(commit?.state, "committed_unattributed");
  assert.equal(commit?.failure_key, creates[0]?.key);
  assert.equal(report?.type, "dispatch_committed_unattributed");
  assert.equal(report?.failure_key, commit?.failure_key);
  assert.equal(creates.length, 1);
  await assert.rejects(learn(), committed);
  assert.equal((await reports()).length, 1);
  assert.equal(creates.length, 1);
  visibility = "exact";
  await successfulReadback();
  assert.equal((await commits()).length, 1);
  assert.equal((await reports()).length, 1);
}

export const t7KeyedRegressions: { name: string; run: () => void | Promise<void> }[] =
  scenarios.map(([name, scenario]) => ({
    name: `Keyed learning ${name}`,
    async run() {
      const directory = await mkdtemp(join(tmpdir(), "owner-proxy-keyed-learning-"));
      try {
        const result = Bun.spawnSync([process.execPath, import.meta.path, scenario, directory], {
          env: {
            ...process.env,
            ...attestDispatchFixture(directory, "http://127.0.0.1:1"),
            OMP_SESSION_ID: session,
            XDG_STATE_HOME: directory,
          },
        });
        assert.equal(result.exitCode, 0, result.stderr.toString() || result.stdout.toString());
      } finally {
        await rm(directory, { recursive: true, force: true });
      }
    },
  }));

if (import.meta.main) {
  const selected = scenarios.find(([, scenario]) => scenario === process.argv[2]);
  const directory = process.argv[3];
  assert(selected && directory);
  await fixture(selected[1], directory);
}
