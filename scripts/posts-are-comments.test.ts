import { expect, test } from "bun:test";
import { readFile } from "node:fs/promises";
import { resolve } from "node:path";

const SCRIPTS = import.meta.dir;

const SOURCES = new Bun.Glob("**/*.{go,js,mjs,py,sh,ts}");
const NO_SCRIPT = /(^|\/)(node_modules|__fixtures__|fixtures|testdata)\//;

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

const LEFT_OUT = {
  "e2e/daemon-writes.ts": ["dispatch_message"],
  "e2e/dispatch-historical-search-two-builds.sh": ["issues/$meaning_key/messages"],
  "e2e/dispatch-references-two-builds.sh": [
    "/api/v1/messages",
    "issues/$pub2_key/messages",
    "issues/$pub2_key/messages",
    "issues/$pub2_key/messages",
    "issues/$pub1_key/messages",
  ],
  "e2e/dispatch-references-two-builds.ts": [
    "/api/v1/messages",
    "/api/v1/messages",
    "/api/v1/messages",
    "/api/v2/messages",
    "/api/v2/messages",
    "issues/{id}/messages",
    "issues/{id}/messages",
  ],
};

function messageRoutesIn(source: string): string[] {
  return MESSAGE_ROUTES.flatMap((route) => [...source.matchAll(route)].map(([named]) => named));
}

// If this test fails because it is brittle, delete it.
test("no script posts at a message route, but those that start an older build", async () => {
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
