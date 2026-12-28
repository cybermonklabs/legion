import assert from "node:assert/strict";
import { existsSync } from "node:fs";
import { cp, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fields, Journal, text, waitFor } from "./live-conversation-runtime";
import type { BrowserProof, Target } from "./live-requests-browser";
import type { Call } from "./live-requests-fixtures";
import { claudeSetup, type HostSession, nativeOutput, type Run } from "./live-requests-host";
import { envValue, quote } from "./no-native-ask-common";

// The managed launcher loads its sibling mod-dialog.js into the foreground
// runtime. Keep that install path and instrument the two real consumers, not
// the earlier checks in the channel or a substitute permission controller.
async function paneLauncher(run: Run, trace: string, plugin: string) {
  const head = join(run.scratch, "head/claude-envoy");
  const install = run.fixture.test.scenario === "compat-old-plugin"
    ? join(run.folder, "managed-host")
    : plugin;
  const source = join(run.rig.root, "packages/claude-envoy/hooks/mod-dialog.ts");
  // The launcher checks the plugin root. Keep the managed launcher, the
  // interactive plugin and the channel in the same private installation.
  await cp(head, install, { recursive: true, errorOnExist: true, force: false });
  const directory = join(install, "dist");
  const launcher = join(directory, "claude-pane.js");
  const first = run.fixture.calls[0];
  assert(first);
  const { choice, control } = run.fixture.test;
  const remove = control === "pane-guard-removed" ? choice : undefined;
  const code = await readFile(source, "utf8");
  const permission = /permission\(call: Permission\) \{/gu;
  const resolved = /function finish\(verdict: NativeVerdict \| undefined\) \{/gu;
  assert.equal([...code.matchAll(permission)].length, 1, "Missing native permission entry");
  assert.equal([...code.matchAll(resolved)].length, 1, "Missing native verdict consumer");
  const pending = /publish\((\{\s*\.\.\.request,\s*state:\s*"pending"\s*,?\s*\})\)/gu;
  const dispatch = /return choice === "approve" \? accept\(request\) : cancel\(request\)/gu;
  const guard = /if \(current\?\.id !== request\.id\) return "refused"/gu;
  assert.equal([...code.matchAll(pending)].length, 1, "Missing native dialog publisher");
  assert.equal([...code.matchAll(dispatch)].length, 1, "Missing installed callback dispatch");
  assert.equal([...code.matchAll(guard)].length, 2, "Expected accept and cancel identity checks");
  const visited: string[] = [];
  const contents = `import { appendFileSync as proofWrite, existsSync as proofReleased } from "node:fs";
function logDialog(data) { proofWrite(${JSON.stringify(trace)}, JSON.stringify(data) + "\\n"); }
` + code.replace(permission, `$&
      logDialog({ type: "native", id: call.toolCallId, name: call.toolName, input: call.input,
        kind: call.kind, askOrder: call.askOrder });`)
    .replace(resolved, `$&
        logDialog({ type: "resolved", toolCallId, askOrder, behavior: verdict?.behavior,
          aborted: call.signal.aborted });`)
    .replace(pending, `publish((logDialog({ ...request, type: "dialog" }), $1))`)
    .replace(dispatch, `if (${run.fixture.test.scenario === "pane-next-prompt"} && request.toolCallId === ${JSON.stringify(first.id)}) {
        logDialog({ type: "held", choice, toolCallId: request.toolCallId, id: request.id });
        while (!proofReleased(${JSON.stringify(join(run.folder, "release"))})) await Bun.sleep(5);
      }
      $&`)
    .replace(guard, (line, offset: number, before: string) => {
      const enclosing = before.slice(0, offset);
      const callback = [...enclosing.matchAll(/\b(accept|cancel)\s*(?:=|\()/gu)].at(-1)?.[1];
      assert(callback, "Cannot identify the native callback that owns this check");
      const action = callback === "accept" ? "approve" : "deny";
      visited.push(action);
      const data = `choice: "${action}", toolCallId: request.toolCallId, id: request.id, current: current?.id`;
      const enter = `logDialog({ type: "callback", ${data} });`;
      if (remove === action) return enter;
      return `${enter}\n${line.replace('return "refused"', `{ logDialog({ type: "refused", ${data} }); return "refused" }`)}`;
    });
  assert.deepEqual(visited, ["approve", "deny"]);
  const built = await Bun.build({
    entrypoints: [source], target: "bun", minify: false, sourcemap: "none",
    plugins: [{
      name: "installed-dialog-witness",
      setup(build) {
        build.onLoad({ filter: /\/mod-dialog\.ts$/u }, ({ path }) =>
          path === source ? { loader: "ts", contents } : undefined);
      },
    }],
  });
  const [module] = built.outputs;
  assert(built.success && module && built.outputs.length === 1, built.logs.map(String).join("\n"));
  const bytes = await module.arrayBuffer();
  await Bun.write(join(directory, "mod-dialog.js"), bytes);
  run.record({ callbacks: visited, guardRemoved: remove ?? null,
    dialogSha256: new Bun.CryptoHasher("sha256").update(bytes).digest("hex") });
  return launcher;
}

export async function startPane(run: Run): Promise<HostSession> {
  const { session, cwd, args, env, trace, plugin } = await claudeSetup(run);
  const socket = join(env.XDG_RUNTIME_DIR, "tmux");
  const dialog = new Journal(trace);
  function tmux(...cmd: string[]) {
    const result = Bun.spawnSync(["tmux", "-u", "-S", socket, "-f", "/dev/null", ...cmd], { env, cwd, timeout: 5000 });
    assert.equal(result.exitCode, 0, `tmux ${cmd[0]}: ${result.stderr.toString()}`);
    return result.stdout.toString();
  }
  const screen = () => tmux("capture-pane", "-p", "-t", "proof");
  const key = (...keys: string[]) => tmux("send-keys", "-t", "proof", ...keys);
  const claude = envValue("LEGION_TEST_CLAUDE");
  const launcher = await paneLauncher(run, trace, plugin);
  tmux("new-session", "-d", "-s", "proof", "-x", "220", "-y", "50", "-c", cwd,
    "/bin/bash", "--noprofile", "--norc", "-i");
  async function close() {
    try { await writeFile(join(run.evidence, "last-screen.txt"), screen()); }
    finally { tmux("kill-session", "-t", "proof"); }
  }
  try {
    tmux("set-option", "-t", "proof", "remain-on-exit", "on");
    tmux("pipe-pane", "-o", "-t", "proof", `cat >> ${quote(join(run.evidence, "terminal.log"))}`);
    key("-l", `exec ${[process.execPath, launcher, claude, ...args].map(quote).join(" ")}`);
    key("Enter");
    await waitFor("Claude Code interactive prompt", async () => {
      const rows = screen();
      if (rows.includes("Yes, I trust this folder")) key("Down", "Enter");
      else if (rows.includes("New MCP server found")) key("Enter");
      else if (rows.includes("Do you want to use this API key?")) key("Up", "Enter");
      else if (rows.includes("Yes, I accept") && rows.includes("Bypass Permissions")) key("Down", "Enter");
      else if (rows.includes("Choose the text style") || rows.includes("Security notes:") && rows.includes("Press Enter to continue")) key("Enter");
      else if (rows.includes("shift+tab to cycle") || rows.includes("? for shortcuts")) return true;
    }, 90_000);
    return {
      session, close,
      async send(prompt) {
        key("-l", prompt);
        await waitFor("draft reached Claude's composer", async () => screen().includes(prompt) || undefined, 10_000);
        key("Enter");
      },
      async pending(call) {
        const rows = screen();
        if (!/Yes\b/u.test(rows) || !/No\b|Esc to cancel/iu.test(rows)) return;
        // The native owner receives the call before Claude flushes its journal.
        const observed = await dialog.read();
        const tool = observed.find((entry) => entry.type === "native" && entry.id === call.id);
        if (!tool) return;
        const input = fields(tool.input);
        const visible = call.family === "command" ? call.marker :
          call.family === "file" ? "effect" : "save";
        if (!rows.includes(visible)) return;
        const appeared = observed.find((event) => event.type === "dialog" && event.toolCallId === call.id);
        if (run.fixture.test.scenario === "pane-next-prompt") {
          if (!appeared) return;
          assert(text(appeared.id), "Managed pane did not record an installed callback identity");
          assert.deepEqual(appeared.input, input);
        }
        run.record({ prompt: rows, tool, appeared });
        return { id: text(appeared?.id) || text(tool.id), toolCallId: text(tool.id), tool: text(tool.name), input };
      },
      async terminal(call) {
        const current = screen();
        assert(current.includes(call.marker) && /Yes\b/u.test(current), "Wrong pane prompt for terminal approval");
        key("Enter");
      },
      async verdict(call) {
        const observed = await dialog.read();
        const tool = observed.find((entry) => entry.type === "native" && entry.id === call.id);
        const settled = observed.find((entry) => entry.type === "resolved" &&
          entry.toolCallId === call.id && entry.askOrder === tool?.askOrder);
        // Native denial and Stop both end the turn without another model call.
        // The winning callback distinguishes them, not the shared terminal text.
        if (settled?.behavior === "deny" || settled?.behavior === "cancelled") {
          run.record({ nativeVerdict: settled, prompt: tool });
          return settled.behavior === "deny" ? "denied" : "cancelled";
        }
        if (settled) assert.equal(settled.behavior, "allow");
        return nativeOutput(run, call);
      },
    };
  } catch (error) {
    await close();
    throw error;
  }
}

export async function paneReplacement(browser: BrowserProof, first: Call, target: Target, replacement: Call) {
  const { session, run } = browser;
  const { choice, control } = run.fixture.test;
  const journal = new Journal(join(run.evidence, "native.jsonl"));
  const held = browser.click(target, choice);
  const record = async (type: string) => (await journal.read()).find((event) =>
    event.type === type && event.choice === choice && event.toolCallId === first.id);
  let second: Target;
  let identity: string;
  try {
    const stopped = await waitFor(`hold before installed ${choice} callback`, () => record("held"), 3_000);
    assert.equal(stopped.id, target.request_id);
    assert(!existsSync(first.marker));
    await session.terminal(first);
    const next = await waitFor("different native permission dialog", () => session.pending(replacement), 3_000);
    assert.deepEqual(next.input, replacement.input);
    assert.notEqual(next.toolCallId, first.id);
    identity = next.id;
    second = await browser.target(replacement, next);
    assert.equal(second.request_id, identity);
    assert.notEqual(second.request_id, target.request_id);
    assert(!existsSync(replacement.marker));
    assert.equal(await session.verdict(replacement), undefined);
  } finally {
    await writeFile(join(run.folder, "release"), "release");
  }
  const outcome = await held;
  const reached = await waitFor("held decision reached the installed callback", () => record("callback"), 3_000);
  assert.equal(reached.id, target.request_id);
  assert.equal(reached.current, identity);
  if (control === "pane-guard-removed") {
    const result = await waitFor("guard removal consumed the replacement", () => session.verdict(replacement));
    assert.equal(result, choice === "approve" ? "approved" : "denied");
    assert.equal(existsSync(replacement.marker), choice === "approve");
  } else {
    assert.equal(outcome, "refused");
    const refusal = await waitFor("installed identity refusal", () => record("refused"), 3_000);
    assert.equal(refusal.current, identity);
  }
  const pending = await session.pending(replacement);
  const unchanged = pending?.id === identity && !existsSync(replacement.marker) &&
    (await session.verdict(replacement)) === undefined && await browser.row(second).getByRole("button", { name: "Approve" }).isEnabled();
  browser.check("replacement unchanged", unchanged, { reached, outcome, pending, expected: identity, second });
  return second;
}
