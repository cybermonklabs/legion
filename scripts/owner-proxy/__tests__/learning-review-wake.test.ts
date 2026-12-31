import { expect, test } from "bun:test";
import { mkdtemp, rm, symlink, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { dispatchCreateKey } from "../../../skills/owner-proxy/scripts/lib/commands.ts";
import { newEntry } from "../../../skills/owner-proxy/scripts/lib/entry.ts";
import { openLedger } from "../../../skills/owner-proxy/scripts/lib/ledger.ts";

const cli = new URL("../../../skills/owner-proxy/scripts/owner-proxy.ts", import.meta.url).pathname;
const owner = "operator@example.test";
const artifact = "c1a87d82-945a-44b1-97c3-33392922fa00";
const reviewId = "01ceb2ec-6329-435f-8a64-a39f7c9e45f9";
const ordinaryId = "11d0ef6b-cc0f-48a9-a6e1-edd5390f87bb";
const author = { kind: "session", id: "publication-agent", proven: true };
const question = "Restore the previous text if the learned principle is incorrect.";
const directRef = "dispatch://SMOKE-297";
const documentRef = "dispatch://SMOKE/artifact/principles-md";
const directParent = "/api/v1/issues/SMOKE-297/asks";
const documentParent = `/api/v1/artifacts/${artifact}/asks`;

const dispatch = `#!/usr/bin/env bun
const args = process.argv.slice(2);
const route = new URL(args[args.indexOf('--path') + 1], 'http://dispatch.fixture.invalid');
const state = await Bun.file(process.env.LEARNING_REVIEW_FIXTURE).json();
const { review, ordinary, parent, closed, unreadable, originalQuestion, history } = state;
let body;
if (route.pathname === '/api/v1/events/log') {
  body = route.searchParams.get('after') === '20' ? [
    {id:21,project:'SMOKE',kind:'question',type:'ask.opened'},
    {id:22,project:'SMOKE',kind:'question',type:closed ? 'ask.answered' : 'ask.opened'}
  ] : [];
} else if (route.pathname === '/api/v2/events/21') {
  body = { id:21, project:'SMOKE', type:'ask.opened', created_at:ordinary.created_at, actor:ordinary.author, payload:ordinary };
} else if (route.pathname === '/api/v2/events/22') {
  body = { id:22, project:'SMOKE', type:closed ? 'ask.answered' : 'ask.opened', created_at:review.answer?.at ?? review.created_at,
    actor:closed ? {kind:'user',id:review.asked_of,proven:true} : review.author, payload:review };
} else if (route.pathname === '/api/v1/inbox') {
  body = closed ? [ordinary] : [review, ordinary];
} else if (route.pathname === parent && route.searchParams.get('state') === 'all') {
  if (unreadable) {
    console.error('dispatch: status: 500');
    process.exit(1);
  }
  body = ordinary.issue_key === review.issue_key && ordinary.artifact_id === review.artifact_id
    ? [ordinary, review] : [review];
} else if (route.pathname === parent.slice(0, -5) + '/events') {
  const id = Number(route.searchParams.get('ids'));
  const ask = [review, ordinary].find((candidate) => candidate.opened_event_id === id);
  if (!ask) throw new Error('Expected the native opening event ID');
  body = [{ id, type: 'ask.opened', issue_key: ask.issue_key, artifact_id: ask.artifact_id,
    actor: ask.author, payload: { ...ask, question: ask.id === review.id
      ? originalQuestion : "Review the handoff notes." } }];
} else if (route.pathname.startsWith('/api/v1/asks/')) {
  const id = route.pathname.split('/').at(-1);
  const ask = [review, ordinary].find((candidate) => candidate.id === id);
  const edits = history?.[id];
  if (!ask || !edits || route.search)
    throw new Error('The ask history request did not bind the native ask ID');
  body = { ask, edits };
} else {
  throw new Error('Unserved Dispatch fixture request ' + route.pathname);
}
console.log(JSON.stringify(body));
`;

const broker = `#!/bin/sh
case "$1 $2" in
  'self --json')
    printf '%s\\n' '{"grants":[{"request_id":"fixture-write-request","grant_id":"fixture-write-grant","session_id":"fixture","expires_at":null}],"pending_requests":[]}' ;;
  '--grant fixture-write-grant')
    [ "$3" = FIXTURE_WRITE=OWNER_PROXY_GRANT_CHECK ] || exit 91
    shift 3
    [ "$1" = --reason ] && [ "$3" = -- ] && [ "$4" = /bin/true ] || exit 92 ;;
  'FIXTURE_READ=DISPATCH_TOKEN --reason')
    [ "$4" = --ttl ] && [ "$6" = --wait ] || exit 93
    shift 7
    [ "$1" = -- ] && [ "$2" = dispatch ] || exit 93
    shift
    exec "$@" ;;
  *) exit 94 ;;
esac
`;

for (const scenario of [
  "published file",
  "pending document",
  "answered before receipt",
  "answered after a wording edit",
  "unreadable document listing",
] as const) {
  test(`wake leaves ${scenario} review ask with the owner`, async () => {
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-review-wake-"));
    try {
      const path = join(dir, "ledger.md");
      const config = join(dir, "config.yaml");
      const state = join(dir, "dispatch.json");
      const file = scenario === "published file";
      const edited = scenario === "answered after a wording edit";
      const closed = scenario === "answered before receipt" || edited;
      const unreadable = scenario === "unreadable document listing";
      const parent = file ? directParent : documentParent;
      const ref = file ? directRef : documentRef;
      const now = new Date();
      const opened = new Date(now.getTime() - 2000).toISOString();
      const bindings = file ? { issue_key: "SMOKE-297" } : { artifact_id: artifact };
      const review = {
        ...bindings,
        project: "SMOKE",
        id: reviewId,
        opened_event_id: 12,
        kind: "question",
        created_at: opened,
        question: edited ? "Restore the old text if this principle is incorrect." : question,
        asked_of: owner,
        author,
        edited_at: edited ? new Date(now.getTime() - 1000).toISOString() : null,
        state: closed ? "answered" : "open",
        waiting_on: "human",
        ...(closed && { answer: { user: owner, at: now.toISOString(), selected: ["Revert"] } }),
      };
      const ordinary = {
        ...review,
        id: ordinaryId,
        opened_event_id: 11,
        state: "open",
        author: edited ? author : { ...author, proven: false },
        question,
        answer: undefined,
        ...(unreadable && { artifact_id: undefined, issue_key: "SMOKE-297" }),
      };
      await symlink(process.execPath, join(dir, "bun"));
      await writeFile(join(dir, "dispatch"), dispatch, { mode: 0o700 });
      await writeFile(join(dir, "envoy"), "#!/bin/sh\nexit 1\n", { mode: 0o700 });
      await writeFile(join(dir, "agent-secrets"), broker, { mode: 0o700 });
      const history = edited
        ? {
            [reviewId]: [
              { previous: { question } },
              { previous: { question: "Confirm the earlier text can be restored." } },
            ],
            [ordinaryId]: [
              { previous: { question: "Review the handoff notes." } },
              { previous: { question } },
            ],
          }
        : undefined;
      const ledger = openLedger(path);
      const agent = { session: author.id, actor: `agent:${author.id}` };
      const report = "dispatch://SMOKE/artifact/test-shadow-round-md@v1";
      await ledger.append(
        newEntry({
          ...agent,
          type: "round",
          kind: "questions",
          state: "met",
          measurement: "historical",
          at: opened,
        })
      );
      const round = await ledger.append(
        newEntry({
          ...agent,
          type: "round",
          kind: "questions",
          state: "met",
          measurement: "shadow",
          report,
          owner_answers: 1000,
          at: opened,
        })
      );
      await ledger.append(
        newEntry({
          ...agent,
          type: "shadow_report",
          kind: "questions",
          round_id: round.id,
          report,
          answered_at: opened,
        })
      );
      await ledger.append(newEntry({ ...agent, kind: "proxy", type: "cursor", cursor: 20 }));
      await ledger.append(
        newEntry({
          kind: "proxy",
          type: "start",
          state: "running",
          session: "fixture",
          actor: "fixture",
          grants: [
            { secret: "FIXTURE_WRITE", permission: "write", request_id: "fixture-write-request" },
          ],
        })
      );
      await ledger.append(
        newEntry({
          ...agent,
          kind: "proxy",
          type: "daily_report",
          day: now.toISOString().slice(0, 10),
          state: "local",
        })
      );
      const key = dispatchCreateKey("learning-review", round.id, round.id);
      const originalQuestion = `${question}\n\nOwner proxy review key: ${key}`;
      if (!edited) review.question = originalQuestion;
      await writeFile(
        state,
        JSON.stringify({ review, ordinary, parent, closed, unreadable, history, originalQuestion })
      );
      const plan = await ledger.append(
        newEntry({
          ...agent,
          kind: "proxy",
          type: "principle_target",
          project: "SMOKE",
          principle_id: round.id,
          publication_id: round.id,
          target: file
            ? { kind: "file", path: join(dir, "principles.md") }
            : { kind: "document", ref },
          review_intent: { parent, ref, question: originalQuestion, owner, session: author.id },
        })
      );
      if (file) {
        await ledger.append(
          newEntry({
            ...agent,
            kind: "proxy",
            type: "principle_update",
            project: "SMOKE",
            principle_id: plan.principle_id,
            destination: "file",
            link: "dispatch://SMOKE-297/artifact/principles-md",
            review_ask: `${ref}/ask/${reviewId}`,
          })
        );
      }
      await writeFile(
        config,
        `owner:\n  email: ${owner}\n  github: example-owner\nmodel: fixture/model\nledger: ${path}\ncredentials:\n  dispatch: { read: FIXTURE_READ, write: FIXTURE_WRITE }\nkinds:\n  approvals: off\n  questions: decide\n  code_owner_reviews: off\n  deployments: off\n`
      );
      const wake = async () => {
        const result = Bun.spawnSync([process.execPath, cli, "wake", "--config", config], {
          env: {
            PATH: `${dir}:/usr/bin:/bin`,
            LEARNING_REVIEW_FIXTURE: state,
            DISPATCH_URL: "http://dispatch.fixture.invalid",
            OMP_SESSION_ID: "fixture",
            XDG_STATE_HOME: dir,
          },
        });
        if (result.exitCode !== 0)
          throw new Error(result.stdout.toString() + result.stderr.toString());
        return JSON.parse(result.stdout.toString());
      };
      const result = await wake();
      if (unreadable) {
        expect(result.reports).toMatchObject([
          { type: "source_unreadable", kind: "questions", item: documentRef },
        ]);
      } else {
        expect(result.reports).toEqual([]);
      }
      expect(result.work).toMatchObject([
        {
          item: expect.stringMatching(new RegExp(`/ask/${ordinaryId}$`)),
          mode: "decide",
          reason: "new",
        },
      ]);
      expect(result.work).toHaveLength(1);
      const rows = await ledger.readDays();
      expect(rows).toContainEqual(expect.objectContaining({ type: "wake", id: result.wake }));
      expect(rows).toContainEqual(
        expect.objectContaining({
          type: "grant_status",
          write_grants: { FIXTURE_WRITE: "fixture-write-grant" },
          write_grant_expiries: { FIXTURE_WRITE: null },
        })
      );
      if (closed) {
        expect(result.cursor).toBe(22);
        expect(rows).toContainEqual(expect.objectContaining({ type: "handled", event_id: 22 }));
        expect(rows.some((row) => row.type === "owner_answer" && row.trigger !== undefined)).toBe(
          false
        );
        const replay = await wake();
        expect(replay.work.some((row: { reason: string }) => row.reason === "teach")).toBe(false);
      }
      if (unreadable) {
        expect(rows).toContainEqual(
          expect.objectContaining({
            type: "found",
            item: `dispatch://SMOKE/artifact/${artifact}/ask/${reviewId}`,
          })
        );
        expect(rows.some((row) => row.review_ask !== undefined)).toBe(false);
        await writeFile(state, JSON.stringify({ review, ordinary, parent, closed, originalQuestion }));
        const recovered = await wake();
        expect(
          recovered.work.some((row: { item: string }) => row.item.endsWith(`/ask/${reviewId}`))
        ).toBe(false);
      }
      expect(await ledger.readDays()).toContainEqual(
        expect.objectContaining({ review_ask: `${ref}/ask/${reviewId}` })
      );
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  }, 30_000);
}

test.each(["published file", "interrupted file", "globally stopped"])(
  "wake checks a file review with every source off (%s)",
  async (scenario) => {
    const stopped = scenario === "globally stopped";
    const interrupted = scenario === "interrupted file";
    const dir = await mkdtemp(join(tmpdir(), "owner-proxy-off-review-"));
    try {
      const record = join(dir, "ledger.md");
      const config = join(dir, "config.yaml");
      const filePath = join(dir, "principles.md");
      const readLog = join(dir, "dispatch-reads");
      const line = "Verify a restore before removing its backup.";
      const answerLinks = ["https://github.com/example/repo/pull/7"];
      const publishedLine = `- ${line} [Owner answer](${answerLinks[0]})`;
      const originalText = "# Principles\n";
      await writeFile(filePath, `${originalText}${publishedLine}\n`);
      await writeFile(readLog, "");
      await symlink(process.execPath, join(dir, "bun"));
      await writeFile(
        join(dir, "dispatch"),
        `#!/usr/bin/env bun
      import { appendFile } from 'node:fs/promises';
      const [action, pathFlag, route, extra] = process.argv.slice(2);
      await appendFile(${JSON.stringify(readLog)}, route + '\\n');
      if (action !== 'api' || pathFlag !== '--path' || extra !== undefined) process.exit(91);
      const ask = ${JSON.stringify({
        id: reviewId,
        kind: "question",
        issue_key: "SMOKE-297",
        artifact_id: null,
        opened_event_id: 12,
        author,
        asked_of: owner,
        state: "answered",
        answer: { user: owner, selected: ["Revert"] },
      })};
      ask.question = process.env.FIXTURE_REVIEW_QUESTION;
      if (route === ${JSON.stringify(`${directParent}?state=all`)}) console.log(JSON.stringify([ask]));
      else if (route === ${JSON.stringify(`${directParent.slice(0, -5)}/events?ids=12`)})
        console.log(JSON.stringify([{ id: 12, type: 'ask.opened', issue_key: ask.issue_key, actor: ask.author, payload: ask }]));
      else if (route === ${JSON.stringify(`/api/v1/asks/${reviewId}`)}) console.log(JSON.stringify({ ask }));
      else process.exit(91);
    `,
        { mode: 0o700 }
      );
      await writeFile(
        config,
        `owner:\n  email: ${owner}\n  github: example-owner\nmodel: fixture/model\nledger: ${record}\nkinds:\n  approvals: off\n  questions: off\n  code_owner_reviews: off\n  deployments: off\n`
      );
      const ledger = openLedger(record);
      const agent = { session: "fixture", actor: "agent:fixture" };
      await ledger.append(newEntry({ ...agent, type: "start", kind: "proxy", state: "running" }));
      const principle = await ledger.append(
        newEntry({
          ...agent,
          type: "principle_line",
          kind: "proxy",
          project: "SMOKE",
          answer_kind: "code_owner_reviews",
          line,
          answer_links: answerLinks,
        })
      );
      const key = dispatchCreateKey("learning-review", principle.id, principle.id);
      const originalQuestion = `${question}\n\nOwner proxy review key: ${key}`;
      const destination = { kind: "file", path: filePath };
      if (interrupted) {
        await ledger.append(
          newEntry({
            ...agent,
            type: "principle_target",
            kind: "proxy",
            principle_id: principle.id,
            project: "SMOKE",
            publication_id: principle.id,
            target: destination,
            review_intent: {
              parent: directParent,
              ref: directRef,
              question: originalQuestion,
              owner,
              session: author.id,
            },
          })
        );
      } else {
        await ledger.append(
          newEntry({
            ...agent,
            type: "principle_update",
            kind: "proxy",
            principle_id: principle.id,
            destination: "file",
            link: documentRef,
            receipt: { destination, publishedLine, reviewAsk: `${directRef}/ask/${reviewId}` },
          })
        );
      }
      if (stopped)
        await ledger.append(newEntry({ ...agent, type: "stop", kind: "proxy", state: "stopped" }));
      const result = Bun.spawnSync([process.execPath, cli, "wake", "--config", config], {
        env: {
          PATH: `${dir}:/usr/bin:/bin`,
          XDG_STATE_HOME: dir,
          OMP_SESSION_ID: "fixture",
          FIXTURE_REVIEW_QUESTION: originalQuestion,
        },
      });
      expect(result.exitCode, result.stderr.toString() + result.stdout.toString()).toBe(0);
      expect(JSON.parse(result.stdout.toString())).toMatchObject({
        wake: null,
        sources: {},
        work: [],
        stopped,
      });
      const retired = (await ledger.readDays()).filter(
        (entry) => entry.type === "principle_retired"
      );
      if (stopped) {
        expect(retired).toEqual([]);
        expect(await Bun.file(filePath).text()).toBe(`${originalText}${publishedLine}\n`);
        expect(await Bun.file(readLog).text()).toBe("");
      } else {
        expect(retired).toMatchObject([
          { principle_id: principle.id, reason: "owner_reverted_file" },
        ]);
        expect(await Bun.file(filePath).text()).toBe(originalText);
        expect((await Bun.file(readLog).text()).trim().split("\n")).toEqual([
          ...(interrupted
            ? [`${directParent}?state=all`, `${directParent.slice(0, -5)}/events?ids=12`]
            : []),
          `/api/v1/asks/${reviewId}`,
        ]);
      }
    } finally {
      await rm(dir, { recursive: true, force: true });
    }
  },
  30_000
);
