import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { writingRulesCompactions } from "@legion/envoy-client/dispatch-session-state";
import {
  RULES_MARKER,
  RULES_SESSION,
  writingRulesEnvironment,
  writingRulesStandin,
} from "@legion/envoy-client/test/writing-rules";
import { rulesCli } from "@legion/envoy-client/test/writing-rules-cli";
import { testAgentRoster } from "@legion/pi-shared/test/host-registry";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { EnvoyModule } from "../test/envoy-module";
import { createPi, sessionContext, useExtensionHarness } from "../test/extension-harness";

useExtensionHarness();
restoreEnvironment(["ENVOY_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "DISPATCH_PERSON_TYPED"]);
const makeRoot = temporaryDirectories("pi-written-rules");

async function started(row: string, refusal: "on" | "off" = "on") {
  const root = makeRoot(),
    dispatch = writingRulesStandin();
  dispatch.state.refusal = refusal;
  const env = writingRulesEnvironment(root, "http://dispatch.test");
  process.env.HOME = root;
  process.env.DISPATCH_STATE_DIR = env["DISPATCH_STATE_DIR"];
  process.env.DISPATCH_URL = env["DISPATCH_URL"];
  process.env.DISPATCH_TOKEN = env["DISPATCH_TOKEN"];
  delete process.env.ENVOY_SESSION_ID;
  delete process.env.CLAUDE_CODE_SESSION_ID;
  delete process.env.DISPATCH_PERSON_TYPED;
  const file = process.env.ENVOY_CONFIG_FILE;
  if (file === undefined) throw new Error("the extension harness supplied no configuration file");
  writeFileSync(file, JSON.stringify({ askgate: { enabled: false } }));
  globalThis.fetch = dispatch.fetch;
  // Each row needs fresh module-scoped session state and its own load-time configuration.
  const { default: extension }: EnvoyModule = await import(`./envoy.ts?written-rules-${row}`);
  const host = createPi();
  await extension(host.pi);
  const context = { ...sessionContext(RULES_SESSION, false), cwd: root };
  testAgentRoster().push({ id: "rules-main", kind: "main", session: context, sessionFile: null });
  await host.handlers.get("session_start")?.({}, context);
  return {
    root,
    dispatch,
    host,
    context,
    extension,
    run: (extra?: Record<string, string>) =>
      rulesCli(root, "http://dispatch.test", {
        fetchImpl: dispatch.fetch,
        ...(extra === undefined ? {} : { env: extra }),
      }),
    compact: () => host.handlers.get("session_compact")?.({}, context),
    stop: () => host.handlers.get("session_shutdown")?.({}, context),
  };
}

test("the first write is refused once with the rules, the second posts, and a compaction brings the refusal back once", async () => {
  const session = await started("on");
  try {
    const first = await session.run();
    expect(first.code).toBe(1);
    expect(first.stdout).toContain(RULES_MARKER);
    expect(session.dispatch.posted()).toHaveLength(0);
    expect((await session.run()).code).toBe(0);
    await session.compact();
    expect((await session.run()).code).toBe(1);
    expect((await session.run()).code).toBe(0);
    expect(session.dispatch.posted()).toHaveLength(2);
    expect(session.dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(1);
    expect(session.dispatch.asked("/api/v1/writing-rules")).toHaveLength(2);
  } finally {
    await session.stop();
  }
});

test("with the refusal off, nothing is refused, before or after a compaction", async () => {
  const session = await started("off", "off");
  try {
    expect((await session.run()).code).toBe(0);
    expect((await session.run()).code).toBe(0);
    await session.compact();
    expect((await session.run()).code).toBe(0);
    expect((await session.run()).code).toBe(0);
    expect(session.dispatch.posted()).toHaveLength(4);
    expect(session.dispatch.asked("/api/v1/writing-rules")).toHaveLength(0);
  } finally {
    await session.stop();
  }
});

test("a call a person typed (DISPATCH_PERSON_TYPED=1) is never refused, and asks nothing about the rules", async () => {
  const session = await started("typed");
  try {
    expect((await session.run({ DISPATCH_PERSON_TYPED: "1" })).code).toBe(0);
    expect(session.dispatch.asked("/api/v1/settings/writing-rules")).toHaveLength(0);
    expect(session.dispatch.asked("/api/v1/writing-rules")).toHaveLength(0);
    expect((await session.run()).code).toBe(1);
    expect(session.dispatch.posted()).toHaveLength(1);
  } finally {
    await session.stop();
  }
});

test("a roster-known subagent's compaction does not advance its parent's written-rules interval", async () => {
  const parent = await started("subagent");
  try {
    expect((await parent.run()).code).toBe(1);
    expect((await parent.run()).code).toBe(0);
    const child = createPi();
    await parent.extension(child.pi);
    // No agent.kind: the current host roster is the authority.
    const childContext = { ...sessionContext("rules-child", false), cwd: parent.root };
    testAgentRoster().push({
      id: "rules-child",
      kind: "sub",
      session: childContext,
      sessionFile: null,
    });
    await child.handlers.get("session_start")?.({}, childContext);
    await child.handlers.get("session_compact")?.({}, childContext);
    expect(writingRulesCompactions(join(parent.root, "state", "sessions", RULES_SESSION))).toBe(0);
    expect(writingRulesCompactions(join(parent.root, "state", "sessions", "rules-child"))).toBe(0);
    expect((await parent.run()).code).toBe(0);
    await parent.compact();
    expect((await parent.run()).code).toBe(1);
    await child.handlers.get("session_shutdown")?.({}, childContext);
  } finally {
    await parent.stop();
  }
});
