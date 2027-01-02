import { expect, test } from "bun:test"
import { appendFileSync } from "node:fs"
import { mockScheduledFileSystem, mockScheduledFileWatch, mockScheduledTimers } from "@legion/envoy-client/test/harness-scheduler"
import { createListenerModel } from "@legion/envoy-client/test/listener-model"
import type { ChannelSession } from "../src/envoy-channel-server"
import { useScratchState } from "./channel-session-harness"
import { isolatePaneEnvironment } from "./pane-environment"
import { act, type ClaudeProduct, dispatchRemoval, started, stopped, takeDueTimers, choicesOf, useScheduledClaude } from "./scheduled-claude"

mockScheduledFileSystem()
mockScheduledFileWatch()
mockScheduledTimers()
const { startChannelSession } = await import("../src/envoy-channel-server")
const { SessionIdentity } = await import("../src/session-identity")
const product: ClaudeProduct = { startChannelSession, identity: (sessionID) => new SessionIdentity(sessionID, "/tmp") }
isolatePaneEnvironment()
const scratchState = useScratchState()
const scheduledClaude = useScheduledClaude()

const X = "notifications.dispatch.issue.INFRA-90"
const W = `${X}.>`
const T = "notifications.dispatch.issue.INFRA.INFRA-90"
const TEAM = "notifications.team.orders"
const REQUESTS = ["f:X", "f:W", "f:T", "f:X+team", "u:X", "u:W", "u:T", "u:all", "p:X", "p:W", "old:W"]
const ENDS = ["runs", "fails", "moves", "stops", "dies"]
const NAMED: Record<string, readonly string[]> = { X: [X], W: [W], T: [T], "X+team": [X, TEAM] }
const short = (text: string): string =>
  text.replaceAll(T, "T").replaceAll(X, "X").replaceAll(TEAM, "team")
const told = (details: Record<string, unknown>): unknown => {
  const { added, already, refused, removed, kept, registration_error, warnings } = details
  return { added, already, refused, removed, kept, error: registration_error, warnings: Array.isArray(warnings) ? warnings.length : undefined }
}

async function play(run: number, order: readonly string[], end: string, begin: string) {
  const sessionID = `ses_order_${run}`
  const directory = scratchState()
  const listener = createListenerModel()
  const { scheduler, start, kill, saved } = scheduledClaude(listener, { seed: 7, product })
  try {
    const first = start("p1", { offset: 1_000 })
    let claude = first
    let session: ChannelSession = await started(scheduler, claude, directory, sessionID, { handoffPid: claude.pid })
    const log = (at: string) => process.env.PROBE && console.log(at, scheduler.choices().map(({ id, what }) => `${id} ${what}`).join("; "))
    log("started")
    const drive = async (what: string, pending: Promise<unknown>) =>
      await scheduler.drive(what, pending, (choice) => choice.kind !== "kill" && choice.kind !== "event")
    if (begin === "W") await drive("the begin", (await act(scheduler, claude, "begin", () => session.follow([W]))).pending)
    await scheduler.advance(5_000)
    log("after 5 s")
    const beganAt = claude.process.now()
    await scheduler.advance(5_000)
    let isArmed = true
    const held = listener.holdNext(({ op }) => isArmed && (op === "subscribe" || op === "unsubscribe"), "before-apply")
    let isOpen = false
    void held.reached.then(() => (isOpen = true), () => undefined)
    const answers: unknown[] = order.map(() => "open")
    const calls: Promise<unknown>[] = []
    const takeFrames = async () => {
      for (let frame = scheduler.choices().find(choicesOf(claude.process.name, "frame")); frame !== undefined; frame = scheduler.choices().find(choicesOf(claude.process.name, "frame"))) await scheduler.take(frame.id)
    }
    for (const [index, request] of order.entries()) {
      const [verb = "", which = ""] = request.split(":")
      if (verb === "p" || verb === "old") {
        answers[index] = "asked"
        const at = verb === "old" ? beganAt : claude.process.now()
        await scheduler.inject(`p1:person-${index}`, () => dispatchRemoval(claude, sessionID, `orders-${run}-${index}`, at, NAMED[which] ?? [], 10 + index))
        await takeFrames()
      } else {
        const { pending } = await act<unknown>(scheduler, claude, `call-${index}`, () =>
          verb === "f" ? session.follow([...(NAMED[which] ?? [])]) : session.unfollow(NAMED[which] === undefined ? undefined : [...NAMED[which]]),
        )
        calls.push(pending.then(
          (result) => void (answers[index] = told(result as Record<string, unknown>)),
          (error: unknown) => void (answers[index] = `thrown: ${String(error)}`),
        ))
      }
      await scheduler.settle()
      await scheduler.advance(3_000)
    }
    log("after the calls")
    const wasOpen = isOpen
    isArmed = isOpen
    const release = () => (isOpen ? held.release() : undefined)
    if (end === "runs" || end === "fails") {
      if (end === "fails" && isOpen) held.fail(400)
      else release()
      await drive("the calls", Promise.allSettled(calls))
    }
    if (end === "moves") {
      const go = async (next: string) => {
        const { pending } = await act(scheduler, claude, `to-${next}`, async () => {
          await claude.handOff(directory, next)
          await claude.adopts(next)
        })
        const isPoll = (choice: { kind: string; process: string | undefined; what: string }) =>
          choice.kind === "timer" && choice.process === claude.process.name && choice.what.startsWith("watchFile ")
        for (let polls = 0; polls < 1; polls += 1) {
          for (let wait = 0; wait < 40 && !scheduler.choices().some(isPoll); wait += 1) {
            log(`wait ${wait} for ${next}`)
            await scheduler.settle()
            const due = scheduler.choices().find((choice) => ["timer", "write", "call", "frame"].includes(choice.kind))
            if (due === undefined) await scheduler.advance(250)
            else await scheduler.take(due.id)
          }
          const poll = scheduler.choices().find(isPoll)
          if (poll === undefined) throw new Error(`no poll: ${scheduler.choices().map(({ id, what }) => `${id} ${what}`).join("; ")}`)
          await scheduler.take(poll.id)
          await scheduler.settle()
        }
        return { pending }
      }
      const left = await go(`${sessionID}_other`)
      release()
      await drive("the move", Promise.allSettled([left.pending, ...calls]))
      const back = await go(sessionID)
      await drive("the return", back.pending)
    }
    if (end === "stops") {
      const { pending } = await act(scheduler, claude, "stop", () => session.shutdown())
      release()
      await drive("the stop", Promise.allSettled([pending, ...calls]))
    }
    if (end === "dies") kill(first)
    if (end === "stops" || end === "dies") {
      claude = start("p2", { offset: 2_000 })
      session = await started(scheduler, claude, directory, sessionID)
    }
    for (let beat = 0; beat < 2; beat += 1) {
      await scheduler.settle()
      await scheduler.advance(60_000)
      await takeDueTimers(scheduler, claude.process.name)
    }
    await takeFrames()
    await scheduler.settle()
    const topics = (list: Iterable<string>) => [...list].filter((topic) => !topic.includes("notifications.agent.")).map(short).sort()
    const result = {
      order, end, begin, wasOpen,
      answers: JSON.parse(short(JSON.stringify(answers))),
      followed: topics(session.topics()),
      saved: topics(saved(sessionID).state?.topics ?? []),
      row: topics(listener.row(sessionID)?.topics ?? []),
    }
    return result
  } catch (error) {
    return { order, end, begin, failed: short(String(error)).slice(0, 600) }
  } finally {
    scheduler.uninstall()
  }
}

test("each order of the requests ends", async () => {
  const [shard = 0, of = 1] = (process.env.ORDERS_SHARD ?? "0/1").split("/").map(Number)
  const length = Number(process.env.ORDERS_LENGTH ?? "2")
  const most = Number(process.env.ORDERS_MOST ?? "0")
  const out = process.env.ORDERS_OUT ?? "/dev/stdout"
  let orders: string[][] = [[]]
  for (let at = 0; at < length; at += 1) orders = orders.flatMap((order) => REQUESTS.map((request) => [...order, request]))
  const plays = orders.flatMap((order) => (length === 3 ? ["W"] : ["W", "none"]).flatMap((begin) => ENDS.map((end) => ({ order, end, begin }))))
  let played = 0
  for (const [run, { order, end, begin }] of plays.entries()) {
    if (run % of !== shard) continue
    if (most > 0 && played >= most) break
    appendFileSync(out, `${JSON.stringify(await play(run, order, end, begin))}\n`)
    played += 1
  }
  expect(played).toBeGreaterThan(0)
}, 3_500_000)
