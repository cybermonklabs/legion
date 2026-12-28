import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { resolve } from "node:path";

const SCRIPTS = import.meta.dir;

/** A document, a recording and a fixture's data post nothing, so only these files are read. */
const SOURCES = new Bun.Glob("**/*.{go,js,mjs,py,sh,ts}");
const NO_SCRIPT = /(^|\/)(node_modules|__fixtures__|fixtures|testdata)\//;

/**
 * What a step names when it writes text as a message: a message route of Dispatch, spelled whole or
 * through a script's path helper, or a `dispatch` command or tool that writes there. The listener's
 * `/v1/messages/send` and a model provider's `/v1/messages` are none of them.
 */
const MESSAGE_ROUTES = [
  /\/api\/v[12]\/messages\b/g,
  /\b(?:issues|agents)\/[^\s"'`]*\/messages\b/g,
  /\b(?:issue|agent)Path\([^;]{0,200}?["'`]\/?messages\b/g,
  /\bdispatch_message\b/g,
  /\bdispatch message\b/g,
  /\bsend-to-agent\b/g,
  /\bmessage --[a-z]/g,
  /["']message["'],\s*["']--[a-z]/g,
];

/** What the scripts name on purpose, by script. */
const LEFT_OUT = {
  // A kind of write of the daemon, in the list of them all.
  "e2e/daemon-writes.ts": ["dispatch_message"],
  // It starts the build before this one, and searches for a message that build stores.
  "e2e/dispatch-historical-search-two-builds.sh": ["issues/$meaning_key/messages"],
};

function messageRoutesIn(source: string): string[] {
  return MESSAGE_ROUTES.flatMap((route) => [...source.matchAll(route)].map(([named]) => named));
}

// If this test fails because it is brittle, delete it.
test("no script posts at a message route, but the one that starts an older build", async () => {
  const scripts = [...SOURCES.scanSync(SCRIPTS)].filter(
    (file) => !NO_SCRIPT.test(file) && resolve(SCRIPTS, file) !== import.meta.path
  );
  const named = await Promise.all(
    scripts.map(
      async (file) =>
        [file, messageRoutesIn(await readFile(resolve(SCRIPTS, file), "utf8"))] as const
    )
  );

  expect(Object.fromEntries(named.filter(([, routes]) => routes.length > 0))).toEqual(LEFT_OUT);
});

// Each is a posting step as a script had it before Dispatch stored a message as a comment.
for (const step of [
  "const path = `/api/v1/messages/${encodeURIComponent(String((created as Json).id))}`;",
  "return asPerson('POST', `/api/v1/agents/${encodeURIComponent(session)}/messages`, {",
  'dispatch_human POST "issues/$issue/messages" "$body" >/dev/null',
  '("Send", "POST", "/api/v1/agents/{session_id}/messages", True),',
  'const message = (await asPerson("POST", issuePath(claimedKey, "/messages"), {',
  'const messages = issuePath(issue, "messages");',
  'response=$(person send-to-agent --session "$session" --delivery aside --body-file - 2>&1)',
  'dispatch message --issue "$issue" --body "$text"',
  'person message --issue "$issue" --body-file -',
  'await dispatch(["message", "--issue", issue, "--body", text]);',
  'await call("dispatch_message", { issue, body });',
]) {
  // If this test fails because it is brittle, delete it.
  test(`a script with the step ${step} is found`, () => {
    expect(messageRoutesIn(step)).not.toEqual([]);
  });
}

// If this test fails because it is brittle, delete it.
test("a step that posts a comment, or that calls the listener or a model, is not found", () => {
  for (const step of [
    'dispatch_human POST "issues/$issue/comments" "$body" >/dev/null',
    'response=$(person comment --session "$session" --delivery aside --body-file - 2>&1)',
    'await call(origin, session, "POST", "/v1/messages/send", { body });',
    'const messagesPath = "/anthropic/v1/messages";',
  ]) {
    expect(messageRoutesIn(step), step).toEqual([]);
  }
});
