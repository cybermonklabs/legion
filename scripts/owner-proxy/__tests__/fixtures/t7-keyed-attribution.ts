import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdir, mkdtemp, readFile, rm, rmdir, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { loadConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { newEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { learnEntry } from "../../../../skills/owner-proxy/scripts/lib/learning.ts";
import {
  recordReviewIntent,
  recoverReviewAsks,
} from "../../../../skills/owner-proxy/scripts/lib/learning-review-ask.ts";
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
  ["snapshot rejects a foreign document with the expected name and text", "snapshot-foreign"],
  [
    "snapshot population stays bound to the verified artifact when its slug changes",
    "snapshot-stale-slug",
  ],
  ["snapshot committed readback rejects the wrong checkpoint key", "snapshot-key-mismatch"],
  ["snapshot committed readback rejects a token-bearing writer", "snapshot-token-mismatch"],
  [
    "snapshot committed readback rejects an upload after the first version",
    "snapshot-receipt-mismatch",
  ],
  ["review ask ignores a foreign same-text row after a saved intent", "ask-foreign"],
  ["review ask sends a saved intent after a restart before POST", "ask-before-post"],
  ["review ask committed readback rejects the wrong checkpoint key", "ask-key-mismatch"],
  ["review ask committed readback rejects a token-bearing writer", "ask-token-mismatch"],
  ["review ask committed readback rejects an unrelated opening event", "ask-receipt-mismatch"],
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
  const expectedSnapshotKey = `owner-proxy:${createHash("sha256")
    .update(JSON.stringify(["learning-snapshot", issue, name]))
    .digest("hex")}`;
  const expectedPopulateKey = `owner-proxy:${createHash("sha256")
    .update(JSON.stringify(["learning-snapshot-populate", expectedSnapshotKey, document]))
    .digest("hex")}`;
  const askRestart = scenario === "ask-before-post" || scenario === "ask-foreign";
  const actor = { kind: "session", id: session, proven: true };
  const tokenAct = { session, session_proven: true, token_id: "foreign-token" };
  const openingEvent = 301;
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
  let snapshotMarkdown = "";
  let replacementMarkdown = "";
  let populateSummary: string | undefined;
  let populateCalls = 0;
  const staleSlug = scenario === "snapshot-stale-slug";
  const replacement = "760abf6c-00be-4906-9dad-ace2acba69d5";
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
    asked_of: owner,
    opened_event_id: openingEvent,
    author: actor,
    question: "The owner edited the visible wording.",
    edited_at: new Date().toISOString(),
  };
  const decoy = { ...matchingAsk, edited_at: undefined, question };
  let nativeQuestion = question;
  let nativeAskKey = "";
  const wrongQuestion = "d67d25b2-2620-4bf9-9516-654cdd53378d";
  const foreignAsk = "d67d25b2-2620-4bf9-9516-654cdd53378f";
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
      if (route === `/api/v1/artifacts/${document}/edits`) {
        populateCalls++;
        assert.equal(arg("--method"), "POST");
        assert.equal(arg("--idempotency-key"), expectedPopulateKey);
        assert.notEqual(arg("--idempotency-key"), expectedSnapshotKey);
        assert.equal(arg("--body-file"), "-");
        const payload = JSON.parse(await stdin.text());
        populateSummary = `Snapshot contents ${expectedSnapshotKey}`;
        assert.deepEqual(payload, {
          precondition: { document: "revision" },
          ops: [{ op: "insert", after: "end", markdown: snapshotText }],
          summary: populateSummary,
        });
        snapshotMarkdown = payload.ops[0].markdown;
        return encoded({});
      }
      if (staleSlug && cmd[1] === "doc-edit" && arg("--ref") === ref) {
        populateCalls++;
        assert.equal(arg("--precondition-json"), JSON.stringify({ document: "revision" }));
        const [edit] = JSON.parse(await stdin.text());
        replacementMarkdown = edit.markdown;
        return encoded({});
      }
      assert.deepEqual(cmd.slice(0, 2), ["dispatch", "api"]);
      if (cmd.includes("POST")) {
        const key = arg("--idempotency-key");
        assert.match(key, /^owner-proxy:[0-9a-f]{64}$/);
        creates.push({ route, key, optedIn: cmd.includes("--keyed-outcome") });
        assert.equal(arg("--body-file"), "-");
        const payload = JSON.parse(await stdin.text());
        if (route === collection) {
          assert(snapshotCase);
          assert.deepEqual(payload, { name, summary: expectedSnapshotKey });
          assert.equal(key, expectedSnapshotKey);
          assert(
            (await ledger.readDays()).some(
              (row) =>
                row.type === "learning_snapshot_intent" &&
                row.state === "create" &&
                row.session === session &&
                row.snapshot_key === key
            )
          );
          if (scenario === "snapshot-foreign")
            return encoded({ status: "refused", code: "ARTIFACT_INPUT" }, 200, 1);
          snapshotSent = true;
        } else {
          assert.equal(route, askRoute);
          assert.deepEqual(payload, {
            asked_of: owner,
            question: `${question}\n\nOwner proxy review key: ${key}`,
          });
          nativeQuestion = payload.question;
          nativeAskKey = key;
          assert.equal(
            (await ledger.readDays()).filter((row) => {
              const intent = row.review_intent as { session?: string; question?: string } | undefined;
              return (
                intent?.session === process.env.OMP_SESSION_ID &&
                intent?.question === payload.question
              );
            }).length,
            1,
            "the current writer and exact original question must be saved before starting Dispatch"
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
        if ((!snapshotSent && scenario !== "snapshot-foreign") || visibility === "missing")
          return encoded({}, 404);
        if (visibility === "unavailable") return encoded({}, 503);
        if (staleSlug && populateCalls) {
          const foreign = { ...actor, id: "another-session" };
          return encoded({
            id: replacement,
            name,
            slug,
            issue_key: issue,
            project,
            kind: "doc",
            created_by: foreign,
            versions: [{ number: 1, summary: "Another snapshot", authors: [foreign] }],
          });
        }
        const writer = scenario === "snapshot-foreign"
          ? { ...actor, id: "another-session" }
          : visibility === "decoy" && scenario === "snapshot-token-mismatch"
            ? { ...actor, act: tokenAct }
            : actor;
        return encoded({
          id: document,
          name: scenario.endsWith("wrong-name") && visibility === "decoy" ? "other.md" : name,
          slug,
          issue_key: issue,
          project,
          kind: "doc",
          created_by: writer,
          versions: [
            {
              number: visibility === "decoy" && scenario === "snapshot-bad-schema" ? "1" : 1,
              summary: visibility === "decoy" && (
                scenario === "snapshot-key-mismatch" || scenario === "snapshot-receipt-mismatch"
              ) ? "another-key" : expectedSnapshotKey,
              authors: [writer],
            },
            ...(visibility === "decoy" && scenario === "snapshot-receipt-mismatch"
              ? [{ number: 2, summary: expectedSnapshotKey, authors: [actor] }]
              : []),
            ...(populateSummary ? [{ number: 2, summary: populateSummary, authors: [actor] }] : []),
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
      if (route === `/api/v1/artifacts/${replacement}/text?blocks=true`) {
        return encoded({ markdown: replacementMarkdown, token: "revision", blocks: [] });
      }
      if (route === `/api/v1/artifacts/${document}/text?blocks=true`) {
        const markdown = snapshotCase
          ? scenario === "snapshot-mismatch" && visibility === "decoy"
            ? `${snapshotText}\n\nUnrelated material in the same named artifact.\n`
            : scenario === "snapshot-foreign"
              ? `${snapshotText}\n`
              : snapshotMarkdown.replaceAll("\n", "\r\n") + "\r\n"
          : `# Principles\n\n${publishedLine}\n`;
        return encoded({ markdown, token: "revision", blocks: [] });
      }
      if (route === `${askRoute}?state=all`) {
        const foreign = { ...decoy, id: foreignAsk };
        if (!askSent && scenario === "ask-foreign") return encoded([foreign]);
        if (!askSent || visibility === "missing") return encoded([]);
        if (visibility === "unavailable") return encoded({}, 503);
        if (visibility === "decoy") {
          if (scenario === "ask-token-mismatch")
            return encoded([matchingAsk]);
          if (scenario === "ask-key-mismatch" || scenario === "ask-receipt-mismatch")
            return encoded([matchingAsk]);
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
              asked_of: "other@example.test",
              waiting_on_person: "other@example.test",
            },
            { ...decoy, id: "d67d25b2-2620-4bf9-9516-654cdd53378f", issue_key: "OTHER-2" },
            { ...matchingAsk, id: wrongQuestion, opened_event_id: openingEvent + 1 },
          ]);
        }
        const current = { ...matchingAsk, author: { ...actor, id: process.env.OMP_SESSION_ID } };
        return encoded(scenario === "ask-foreign" ? [foreign, current] : [current]);
      }
      if (route.startsWith(`/api/v1/issues/${issue}/events?ids=`)) {
        const eventId = Number(route.split("=").at(-1));
        assert(eventId === openingEvent || eventId === openingEvent + 1);
        const fault = visibility === "decoy";
        const writer = {
          ...actor,
          id: process.env.OMP_SESSION_ID,
          ...(fault && scenario === "ask-token-mismatch" && { act: tokenAct }),
        };
        return encoded([
          {
            id: eventId,
            type: "ask.opened",
            issue_key: issue,
            artifact_id: null,
            actor: writer,
            payload: {
              ...decoy,
              id: eventId !== openingEvent || (fault && scenario === "ask-receipt-mismatch")
                ? wrongQuestion
                : ask,
              author: writer,
              question: eventId !== openingEvent
                ? "A different original question."
                : fault && scenario === "ask-key-mismatch"
                  ? nativeQuestion.replace(nativeAskKey, "another-key")
                  : nativeQuestion,
            },
          },
        ]);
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
    assert(reads.includes(`/api/v1/issues/${issue}/events?ids=${openingEvent}`));
    if (snapshotCase) {
      assert(reads.includes(`/api/v1/artifacts/${document}/text?blocks=true`));
      assert.equal(populateCalls, 1);
    }
    assert.deepEqual(
      creates.map(({ route }) => route),
      snapshotCase ? [collection, askRoute] : [askRoute]
    );
    assert(
      creates.every(({ optedIn }) => optedIn),
      "each real call site must request the typed outcome"
    );
  };

  if (scenario === "snapshot-foreign") {
    await assert.rejects(learn(), /ARTIFACT_INPUT/);
    assert.equal((await updates()).length, 0);
    assert.deepEqual(creates.map(({ route }) => route), [collection]);
    assert.equal(populateCalls, 0);
    return;
  }
  if (staleSlug) {
    await assert.rejects(learn(), /attributable review snapshot/);
    assert.equal(replacementMarkdown, "", "conditional population must leave the other document blank");
    assert.equal(snapshotMarkdown, snapshotText);
    assert.deepEqual(creates.map(({ route }) => route), [collection]);
    assert.equal(populateCalls, 1);
    assert.equal((await updates()).length, 0);
    return;
  }
  if (askRestart) {
    const plan = newEntry({
      ...fields,
      type: "principle_target",
      kind: "proxy",
      target: { kind: "document", ref: documentRef },
      principle_id: proposal.id,
      publication_id: answer.id,
    });
    const publish = () => recordReviewIntent(openLedger(ledgerPath), plan);
    const target = { email: owner, github: "fixture-owner" };
    await assert.rejects(
      publish()(askRoute, `dispatch://${issue}`, question, target, async () => {
        if ((await ledger.readDays()).some((row) => row.review_intent)) {
          throw new Error("Interrupted after saving the review intent");
        }
      }),
      /Interrupted after saving the review intent/
    );
    assert.equal(creates.length, 0);
    await recoverReviewAsks(ledger, await ledger.readDays(), { item: askRef });
    assert.equal((await ledger.readDays()).some((row) => row.review_ask), false);
    assert.equal(
      await publish()(
        askRoute,
        `dispatch://${issue}`,
        question,
        target,
        async () => {},
        undefined,
        true
      ),
      undefined
    );
    assert.equal(creates.length, 0);
    if (scenario === "ask-before-post") process.env.OMP_SESSION_ID = "restarted-learning-actor";
    assert.equal(
      await publish()(askRoute, `dispatch://${issue}`, question, target, async () => {}),
      askRef
    );
    assert.deepEqual(creates.map(({ route }) => route), [askRoute]);
    assert.equal((await commits()).length, 0);
    assert.equal((await reports()).length, 0);
    return;
  }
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
