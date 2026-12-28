/**
 * codex-dispatch session hook.
 *
 * SessionStart: tells the model about the dispatch tool and reads open asks.
 */
import { formatOpenAsksSummary } from "@legion/envoy-client/dispatch-execute"
import { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { messageFor } from "@legion/envoy-client/errors"
import { sessionConfigFile, sessionDispatchSettings } from "@legion/envoy-client/session-settings"
import type { OpenAsksResponse } from "@legion/contracts/dispatch-api"
import { z } from "zod"

const CODEX_DISPATCH_NOTE =
  "This Codex session reaches Dispatch through the `dispatch` tool of the `dispatch` MCP server, not a shell command: Codex puts no plugin command on the shell's PATH, and its sandbox keeps shell commands off the network. Wherever a skill shows `dispatch <command> <flags>`, call the `dispatch` tool with `args` set to the words after `dispatch`, as a list, and `stdin` set to what the command would read on standard input (a here-document's text). It runs the same command, as this session, and answers with what the command prints and its exit code."

const CODEX_DISPATCH_HOOKS_USER_AGENT = "codex-dispatch-hooks/1.0.0"
const HOOK_TIMEOUT_MS = 20_000
const OPEN_ASKS_TIMEOUT_MS = 15_000

const SessionStartInput = z.object({
  session_id: z.string().min(1),
  cwd: z.string().min(1),
})

async function sessionStart(raw: unknown): Promise<void> {
  const input = SessionStartInput.parse(raw)
  const deadline = performance.now() + HOOK_TIMEOUT_MS

  const chosen = sessionConfigFile("codex", process.env)
  const { dispatch, warnings } = await sessionDispatchSettings(chosen, process.env, {
    cwd: input.cwd,
    session: input.session_id,
  })
  for (const warning of warnings) process.stdout.write(`dispatch: ${warning}\n`)
  if (!dispatch.enabled) {
    if (dispatch.error !== null) {
      process.stdout.write(`Dispatch authored-ask summary unavailable: ${dispatch.error}\n`)
    }
    return
  }
  process.stdout.write(`${CODEX_DISPATCH_NOTE}\n\n`)

  const timeLeft = Math.max(0, deadline - performance.now())
  const asksMs = Math.min(OPEN_ASKS_TIMEOUT_MS, timeLeft)
  if (asksMs === 0) {
    process.stdout.write(
      "Dispatch authored-ask summary unavailable: this hook's time ran out before it could read the open asks\n",
    )
    return
  }

  try {
    const client = new DispatchClient(dispatch.url, dispatch.credential, fetch, {
      deadlineMs: asksMs,
      userAgent: CODEX_DISPATCH_HOOKS_USER_AGENT,
    })
    const snapshot = await client.openAsks(input.session_id, undefined)
    const linkBase = dispatch.publicUrl ?? dispatch.url
    process.stdout.write(
      `Dispatch authored-ask summary:\n${formatOpenAsksSummary(snapshot, linkBase)}\n`,
    )
  } catch (error) {
    process.stdout.write(
      `Dispatch authored-ask summary unavailable: ${messageFor(error)}\n`,
    )
  }
}

if (import.meta.main) {
  const [mode] = process.argv.slice(2)
  try {
    if (mode === "session-start") await sessionStart(JSON.parse(await Bun.stdin.text()))
    else {
      throw new Error(
        `unknown mode ${JSON.stringify(mode)}; codex-dispatch hooks use session-start`,
      )
    }
  } catch (error) {
    process.stderr.write(`dispatch: codex-dispatch-hook: ${messageFor(error)}\n`)
  }
  process.exit(0)
}
