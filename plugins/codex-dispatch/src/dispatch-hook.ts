import { messageFor } from "@legion/envoy-client/errors";
import { z } from "zod";
import { codexDispatchSummary } from "../../../packages/claude-envoy/hooks/codex-dispatch-summary";
import { hookDeadline } from "../../../packages/claude-envoy/hooks/codex-hook-bounds";
import { version } from "../package.json" with { type: "json" };
import { noNativeAsk } from "./dispatch-question";

const CODEX_DISPATCH_NOTE =
  "This Codex session reaches Dispatch through the `dispatch` tool of the `dispatch` MCP server, not a shell command: Codex puts no plugin command on the shell's PATH, and its sandbox keeps shell commands off the network. Wherever a skill shows `dispatch <command> <flags>`, call the `dispatch` tool with `args` set to the words after `dispatch`, as a list, and `stdin` set to what the command would read on standard input (a here-document's text). It runs the same command, as this session, and answers with what the command prints and its exit code.";

const HOOK_TIMEOUT_MS = 20_000;

const SessionStartInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().min(1),
});

async function sessionStart(raw: unknown): Promise<void> {
  await codexDispatchSummary(
    SessionStartInput.parse(raw),
    hookDeadline(HOOK_TIMEOUT_MS),
    CODEX_DISPATCH_NOTE,
    `codex-dispatch-hooks/${version}`,
    "dispatch"
  );
}

if (import.meta.main) {
  const [mode] = process.argv.slice(2);
  try {
    if (mode === "session-start") await sessionStart(JSON.parse(await Bun.stdin.text()));
    else if (mode === "no-native-ask") await noNativeAsk(JSON.parse(await Bun.stdin.text()));
    else {
      throw new Error(
        `unknown mode ${JSON.stringify(mode)}; codex-dispatch hooks use session-start or no-native-ask`
      );
    }
  } catch (error) {
    process.stderr.write(`dispatch: codex-dispatch-hook: ${messageFor(error)}\n`);
  }
  process.exit(0);
}
