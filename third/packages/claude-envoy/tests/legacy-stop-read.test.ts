import { expect, jest, test } from "bun:test"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import type { ModCallArguments, ModCallName, ModCallResults } from "../hooks/mod-protocol"
import { claudeTurnStopParts } from "../src/envoy-channel-server"
import { modSession } from "../src/mod-session"

test("without records, a silent terminal's unread-message read keeps the bound that its caller gives", async () => {
  jest.useFakeTimers()
  try {
    const bounds: (number | undefined)[] = []
    const terminal = modSession({
      link: {
        connected: () => true,
        request<N extends ModCallName>(
          call: N,
          _args: ModCallArguments[N],
          options?: { readonly timeoutMs?: number },
        ): Promise<ModCallResults[N]> {
          if (call !== "session.state") throw new Error(`unexpected mod call: ${call}`)
          bounds.push(options?.timeoutMs)
          const { promise, reject } = Promise.withResolvers<ModCallResults[N]>()
          setTimeout(() => reject(new Error("the mod did not answer")), options?.timeoutMs)
          return promise
        },
      },
      warn: () => undefined,
    })
    const input = claudeTurnStopParts.stopInput({
      options: {
        claudeStop: {
          inboxSocket: undefined,
          stopSocket: undefined,
          tmux: {
            mod: terminal,
            pane: { verify: async () => undefined, key: async () => false },
          },
        },
      },
      terminalMod: terminal,
    })
    expect(input.bridgeQueue).toBe(false)
    const read = input.unreadPersonMessages
    if (read === undefined) throw new Error("the terminal has no unread-message reader")
    let refusal: unknown
    const waiting = read(2_000).catch((error: unknown) => {
      refusal = error
    })
    await turnsUntil("the terminal state request", () => bounds.length > 0)
    expect(bounds).toEqual([2_000])
    jest.advanceTimersByTime(1_999)
    await turn()
    expect(refusal).toBeUndefined()
    jest.advanceTimersByTime(1)
    await waiting
    expect(refusal).toEqual(new Error("the mod did not answer"))
  } finally {
    jest.useRealTimers()
  }
})
