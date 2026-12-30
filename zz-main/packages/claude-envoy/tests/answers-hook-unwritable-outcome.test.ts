import { expect } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  answersHookFixture,
  cleanup,
  currentRow,
  rowGoesOn,
  SESSION,
  scratch,
  sessionHookBundle,
  standinDispatch,
  test,
} from "./answers-hook-fixture"
import { KEPT_ON_SECOND_SEND, keptLogin, loginRefreshedOnSecondSend } from "./device-login-hooks"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

answersHookFixture()

test("a reader whose outcome cannot be written still keeps the refreshed login and lets go of the lock before it exits", async () => {
  const dispatch = standinDispatch()
  const { home, state, config, tmp } = await scratch()
  const login = join(home, "legion", "device-login.json")
  const { broker, refreshToken, env } = await loginRefreshedOnSecondSend(login, 24_000)
  cleanup.push(async () => broker.stop())
  await writeFile(
    join(config, "envoy.json"),
    JSON.stringify({ dispatch: { serverUrl: dispatch.base } }),
  )
  await mkdir(join(state, "sessions", SESSION, "answers-refresh.json", "in-the-way"), {
    recursive: true,
  })
  rowGoesOn()
  const reader = Bun.spawn(
    [process.execPath, sessionHookBundle(), "answers-refresh", SESSION, home, "--host", "claude"],
    {
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        HOME: home,
        DISPATCH_STATE_DIR: state,
        CLAUDE_CONFIG_DIR: config,
        TMPDIR: tmp,
        ...env,
      },
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  const ran = Promise.all([
    reader.exited,
    new Response(reader.stdout).text(),
    new Response(reader.stderr).text(),
  ])
  currentRow().hooks.push({ process: reader, settled: ran.then(() => {}) })
  const [exitCode, , stderr] = await ran
  expect({ exitCode, failed: stderr.startsWith("envoy: answers-refresh: ") }).toEqual({
    exitCode: 0,
    failed: true,
  })
  expect(await keptLogin(login, broker, refreshToken)).toEqual(KEPT_ON_SECOND_SEND)
})
