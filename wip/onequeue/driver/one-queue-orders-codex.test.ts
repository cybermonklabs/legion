import { expect, test } from "bun:test"
import { appendFileSync } from "node:fs"
import { legacyAgentSubject } from "@legion/contracts"
import { FollowListener } from "@legion/envoy-client/test/follow-answers-conformance"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { codexConversations } from "./codex-record-fixture"

const openConversation = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const NEXT = "01a2b5d3-56bd-7681-b489-339810d0ce50"
const X = "notifications.dispatch.issue.INFRA-90"
const W = `${X}.>`
const T = "notifications.dispatch.issue.INFRA.INFRA-90"
const TEAM = "notifications.team.orders"
const REQUESTS = ["f:X", "f:W", "f:T", "f:X+team", "u:X", "u:W", "u:T", "u:all", "p:X", "p:W", "old:W"]
const ENDS = ["runs", "fails", "moves", "stops", "dies"]
const NAMED: Record<string, readonly string[]> = { X: [X], W: [W], T: [T], "X+team": [X, TEAM] }
const ALICE = { kind: "user", id: "alice" }
const short = (text: string): string => text.replaceAll(T, "T").replaceAll(X, "X").replaceAll(TEAM, "team")
const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms))

class HeldListener extends FollowListener {
  armed = false
  fails = false
  isOpen = false
  readonly gate = Promise.withResolvers<void>()
  override failure(subscribed: readonly string[] = []): Response | undefined {
    if (!this.armed || this.isOpen) return super.failure(subscribed)
    this.isOpen = true
    return this.gate.promise.then(() =>
      this.fails ? Response.json({ error: "held" }, { status: 400 }) : super.failure(subscribed),
    ) as unknown as Response
  }
}

const answerOf = ({ result, error }: { result?: { content: readonly { text?: string }[] } | null; error?: { message?: string } | null }): unknown => {
  if (result == null) return `error: ${error?.message}`
  const text = result.content[0]?.text ?? ""
  try {
    const { added, already, refused, removed, kept, registration_error, warnings } = JSON.parse(text)
    return { added, already, refused, removed, kept, error: registration_error, warnings: warnings?.length }
  } catch {
    return text
  }
}

async function play(run: number, order: readonly string[], end: string, begin: string) {
  const listener = new HeldListener()
  const codex = openConversation(THREAD, { listener })
  const journal = codex.rollout({ made: 1 })
  try {
    await codex.start(journal)
    await codex.callTool("envoy_whoami", {})
    if (begin === "W") await codex.callTool("envoy_subscribe", { topics: [W] })
    const beganAt = Date.now()
    await pause(2_100)
    listener.armed = true
    const answers: unknown[] = order.map(() => "open")
    const calls: Promise<unknown>[] = []
    for (const [index, request] of order.entries()) {
      const [verb = "", which = ""] = request.split(":")
      if (verb === "p" || verb === "old") {
        answers[index] = "asked"
        const at = verb === "old" ? beganAt : Date.now()
        const id = `orders-${run}-${index}`
        codex.send({
          subject: legacyAgentSubject(THREAD),
          payload: JSON.stringify({
            event_id: id, source: "dispatch", source_event_id: id, topic: legacyAgentSubject(THREAD), dedupe_key: id,
            issued_at: at, payload_summary: "subscription removed", trace_id: `trace-${id}`,
            payload: JSON.stringify({
              issue_key: "INFRA-90", type: "subscription.removed", created_at: new Date(at).toISOString(), actor: ALICE,
              payload: { session_id: THREAD, by: ALICE, topics: NAMED[which] },
            }),
          }),
        })
      } else {
        const topics = NAMED[which]
        calls.push(
          codex.askServer(verb === "f" ? "envoy_subscribe" : "envoy_unsubscribe", topics === undefined ? {} : { topics }).then(
            (answer) => void (answers[index] = answerOf(answer as never)),
            (error: unknown) => void (answers[index] = `none: ${String(error).slice(0, 80)}`),
          ),
        )
      }
      await pause(250)
    }
    const wasOpen = listener.isOpen
    if (!wasOpen) listener.armed = false
    if (end === "fails") listener.fails = true
    if (end === "runs" || end === "fails") {
      listener.gate.resolve()
      await Promise.all(calls)
    }
    if (end === "moves") {
      const moving = codex.record(codex.rollout({ thread: NEXT, made: 2 }))
      await pause(300)
      listener.gate.resolve()
      await moving
      await codex.until("the next session to register", () => codex.subscribed(NEXT) && !codex.subscribed(THREAD))
      await codex.prompt(journal, "user")
      await codex.until("the first session to register", () => codex.subscribed(THREAD) && !codex.subscribed(NEXT))
    }
    if (end === "stops") {
      const ending = codex.end()
      await pause(100)
      listener.gate.resolve()
      await ending
    }
    if (end === "dies") {
      await codex.kill()
      listener.gate.resolve()
    }
    if (end === "stops" || end === "dies") {
      await codex.start(journal)
      await codex.callTool("envoy_whoami", {})
    }
    const topicsNow = async () => {
      const { content } = await codex.callTool("envoy_list", {})
      const { topics, interests } = JSON.parse(content[0]?.text ?? "{}")
      const list: readonly (string | { topic: string; source?: string })[] = topics ?? interests ?? []
      return list.flatMap((each) => (typeof each === "string" ? [each] : each.source === "registry" ? [] : [each.topic]))
        .filter((topic) => !topic.includes("notifications.agent.")).map(short).sort()
    }
    let followed = await topicsNow()
    for (let same = 0; same < 3; ) {
      await pause(150)
      const now = await topicsNow()
      same = Bun.deepEquals(now, followed) ? same + 1 : 0
      followed = now
    }
    return { order, end, begin, wasOpen, answers: JSON.parse(short(JSON.stringify(answers))), followed, saved: followed, row: [...codex.listed()].filter((topic) => !topic.includes("notifications.agent.")).map(short).sort() }
  } catch (error) {
    return { order, end, begin, failed: short(String(error)).slice(0, 600) }
  } finally {
    listener.gate.resolve()
    await codex.kill().catch(() => undefined)
  }
}

test("each order of the requests ends", async () => {
  useRowGuard(3_400_000)
  const [shard = 0, of = 1] = (process.env["ORDERS_SHARD"] ?? "0/1").split("/").map(Number)
  const length = Number(process.env["ORDERS_LENGTH"] ?? "2")
  const most = Number(process.env["ORDERS_MOST"] ?? "0")
  const out = process.env["ORDERS_OUT"] ?? "/dev/stdout"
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
