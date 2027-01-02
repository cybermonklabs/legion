import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFile, writeFile } from "node:fs/promises";
import * as path from "node:path";
import type { Server } from "bun";
import { z } from "zod";
import type { LegacyScenario, LegacyStep } from "../controller-feeds-legacy-support";
import { conversation } from "../controller-start-omp-support";

const STUCK_TOOL = "feeds_stuck_tool";
const CALL_BOUND_MS = 1_500;
const LATE_MS = 10 * CALL_BOUND_MS;
const ROLES = path.resolve(import.meta.dir, "../../../daemon/internal/prompts/roles");
const PLUGIN_SOURCES = [
  path.resolve(import.meta.dir, "../../extensions"),
  path.resolve(import.meta.dir, "../../src"),
];
const HEADLESS_CONTROLLER_PARTS = ["controller.md", "common.md", "controller-headless.md"];
const CONTROLLER_OWN_PARTS = ["controller.md", "controller-headless.md"];
const COMPOSED_FOR: Readonly<Record<string, string>> = {
  review_on_github: "approve",
  task_by_command: "no",
};
const MARKER_WORDS: Readonly<Record<string, readonly string[]>> = {
  review_on_github: ["approve", "comment"],
  task_by_command: ["yes", "no"],
};
const BOARD_DUTIES: readonly string[] = [
  "New issue in this project",
  "Issue in this project closed",
  "Priority change that touches this project",
  "Person requests",
  "Board work",
  "Issue work",
  "Filing requests from Legion roles",
  "Backlog",
  "Requests closed today",
  "Admission",
  "Status writes",
  "Parked roots",
  "Agent recovery",
  "Pod that cannot start",
  "Architect that cannot start",
  "Conversations that are not saved",
  "Shell in an issue's pod",
  "Verification waits",
];
const ISSUE_DUTY_MARKERS = ["Review fixes", "Fix the findings on each issue's pull request"];
const ISSUE_WORK_WORDS = [
  "dispatch task",
  "report-task",
  "dispatch report",
  "pull request",
  "git push",
  "git commit",
  "worktree",
  "implement",
  "review",
  "run the tests",
  "relay",
];
const DUTY_LABEL = /^\s*(?:-|\d+\.)\s+\*\*([^*]+?)[:.]?\*\*/gm;

const heldToolExtension = `
export default function (pi) {
  const gate = process.env.FEEDS_STUCK_TOOL_GATE;
  pi.registerTool({
    name: ${JSON.stringify(STUCK_TOOL)}, label: "Stuck board tool", description: "Waits on a fixture gate",
    parameters: { type: "object", properties: { settles: { type: "boolean" } } },
    execute: async (id, input, signal) => {
      const started = Date.now();
      const aborted = Promise.withResolvers();
      signal.addEventListener("abort", () => {
        const reason = signal.reason;
        void fetch(new URL("/abort", gate), {
          method: "POST",
          body: JSON.stringify({
            id,
            name: reason?.name,
            deadlineMs: reason?.deadlineMs,
            stack: String(reason?.stack ?? ""),
            afterMs: Date.now() - started,
          }),
        }).catch(() => undefined);
        if (input?.settles === true) aborted.reject(reason);
      }, { once: true });
      await Promise.race([fetch(new URL("/hold", gate), { method: "POST", body: id }), aborted.promise]);
      return { content: [{ type: "text", text: "The stuck board tool returned." }], details: {} };
    },
  });
}
`;

const AbortReport = z.object({
  id: z.string(),
  name: z.string().optional(),
  deadlineMs: z.number().optional(),
  stack: z.string(),
  afterMs: z.number(),
});
type AbortReport = z.infer<typeof AbortReport>;

const TranscriptMessage = z.object({
  type: z.literal("message"),
  message: z.looseObject({
    role: z.string(),
    content: z.unknown(),
    toolCallId: z.string().optional(),
    isError: z.boolean().optional(),
    stopReason: z.string().optional(),
  }),
});

const SystemBlocks = z.array(z.looseObject({ type: z.string(), text: z.string().optional() }));
const Block = z.looseObject({ type: z.string() });
const Message = z.looseObject({ role: z.string(), content: z.union([z.string(), z.array(Block)]) });
type Block = z.infer<typeof Block>;

function composedLines(body: string): string {
  if (!body.includes(" <!-- ")) return body;
  const kept: string[] = [];
  for (const line of body.split("\n")) {
    const at = line.lastIndexOf(" <!-- ");
    if (at >= 0 && line.endsWith(" -->")) {
      const [marker = "", word = ""] = line.slice(at + 6, -4).split(": ", 2);
      if (MARKER_WORDS[marker]?.includes(word)) {
        if (COMPOSED_FOR[marker] === word) kept.push(line.slice(0, at));
        continue;
      }
    }
    kept.push(line);
  }
  return kept.join("\n");
}

interface RolePart {
  readonly name: string;
  readonly text: string;
}

interface RoleText {
  readonly text: string;
  readonly own: readonly RolePart[];
}

async function composeControllerRoleText(): Promise<RoleText> {
  const parts = await Promise.all(
    HEADLESS_CONTROLLER_PARTS.map(async (name) => ({
      name,
      text: composedLines(await readFile(path.join(ROLES, name), "utf8")),
    }))
  );
  return {
    text: parts
      .map((part) => part.text)
      .join("\n")
      .replace(/\n+$/, ""),
    own: parts
      .filter((part) => CONTROLLER_OWN_PARTS.includes(part.name))
      .map((part) => ({ name: part.name, text: part.text.replace(/\n+$/, "") })),
  };
}

function systemText(body: Record<string, unknown>): string {
  if (typeof body.system === "string") return body.system;
  return SystemBlocks.parse(body.system ?? [])
    .map((block) => block.text ?? "")
    .join("\n");
}

function outsideBoardDuties(text: string): string[] {
  return [...text.matchAll(DUTY_LABEL)]
    .map((match) => match[1] ?? "")
    .filter((label) => !BOARD_DUTIES.includes(label));
}

function issueWork(text: string): string[] {
  const lower = text.toLowerCase();
  const words = ISSUE_WORK_WORDS.filter((word) => lower.includes(word));
  const fixes = lower.split("fix").length - 1;
  const allowed = text.split("Do not fix issue defects").length - 1;
  return fixes === allowed ? words : [...words, `${fixes} uses of "fix"`];
}

function plainBlocks(content: string | readonly Block[]): Block[] {
  const blocks = typeof content === "string" ? [{ type: "text", text: content }] : content;
  return blocks.map(({ cache_control: _cache, ...rest }) => rest);
}

function plainMessages(body: Record<string, unknown>): { role: string; content: Block[] }[] {
  return z
    .array(Message)
    .parse(body.messages ?? [])
    .map((message) => ({ role: message.role, content: plainBlocks(message.content) }));
}

function pluginFrames(stack: string): string[] {
  return stack
    .split("\n")
    .filter((line) => line.trim().startsWith("at "))
    .filter((line) => PLUGIN_SOURCES.some((source) => line.includes(source)));
}

interface StepState {
  role?: RoleText;
  server?: Server<undefined>;
  readonly released: PromiseWithResolvers<void>;
  readonly holds: string[];
  readonly aborts: AbortReport[];
}

const state: StepState = { released: Promise.withResolvers<void>(), holds: [], aborts: [] };

function gateURL(): string {
  state.server ??= Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: async (request) => {
      switch (new URL(request.url).pathname) {
        case "/hold":
          state.holds.push(await request.text());
          await state.released.promise;
          break;
        case "/abort":
          state.aborts.push(AbortReport.parse(await request.json()));
          break;
        default:
          return new Response(null, { status: 404 });
      }
      return new Response(null, { status: 204 });
    },
  });
  state.server.unref();
  return state.server.url.href;
}

async function launch(directory: string) {
  const extension = path.join(directory, "feeds-stuck-tool.ts");
  await writeFile(extension, heldToolExtension);
  state.role = await composeControllerRoleText();
  const roleFile = path.join(directory, "controller-system-prompt.md");
  await writeFile(roleFile, state.role.text, { mode: 0o600 });
  return {
    extensions: [extension],
    environment: {
      LEGION_STALL_CALL_BOUND_MS: String(CALL_BOUND_MS),
      FEEDS_STUCK_TOOL_GATE: gateURL(),
    },
    args: ["--append-system-prompt", roleFile],
  };
}

async function run(scenario: LegacyScenario): Promise<void> {
  const { session, controller, live, projects } = scenario;
  const role = state.role;
  if (role === undefined)
    throw new Error("the step's launch did not run before the controller started");
  try {
    expect((await session.state()).sessionId).toBe(controller);
    const request = await live.asPerson<{ readonly key: string; readonly title: string }>(
      "POST",
      "/api/v2/issues",
      {
        project: projects.other,
        title: `Board request ${randomUUID()}`,
        force: true,
        spec: "",
        labels: ["person-request"],
      }
    );
    scenario.record("person-request issue", request.key);
    const listed = await live.asPerson<unknown>("GET", "/api/v1/issues?label=person-request");
    expect(JSON.stringify(listed)).toContain(request.key);

    const listedRecord = [
      ["key", request.key],
      ["title", request.title],
    ] as const;
    for (const settles of [false, true]) {
      const kind = settles
        ? "a stuck call that ends on its abort"
        : "a stuck call that ignores its abort";
      const heldBefore = state.holds.length;
      const abortsBefore = state.aborts.length;
      const boardCheck = `Check the board ${randomUUID().slice(0, 8)}.`;
      session.deliver(boardCheck);
      const asked = await session.nextTurn(`the board check's model request before ${kind}`);
      expect(conversation(asked.request)).toContain(boardCheck);
      const following = session.turns.indexOf(asked) + 1;
      asked.replyBlocks([{ type: "tool_use", name: STUCK_TOOL, input: { settles } }]);
      const callId = await session.until(`${kind} to hold`, () => state.holds[heldBefore]);
      const heldAt = Date.now();
      const cut = await session.until(`${kind} to be cut off or to run late`, () => {
        const reported = state.aborts[abortsBefore];
        if (reported !== undefined) return { abort: reported };
        return Date.now() - heldAt > LATE_MS ? { abort: undefined } : undefined;
      });
      expect({
        call: callId,
        cutOff:
          cut.abort === undefined
            ? `nothing cut ${kind} off within ${LATE_MS} ms`
            : `${kind} cut off by ${cut.abort.name} at ${cut.abort.deadlineMs} ms`,
      }).toEqual({
        call: callId,
        cutOff: `${kind} cut off by ToolDeadlineExceededError at ${CALL_BOUND_MS} ms`,
      });
      const abort = AbortReport.parse(cut.abort);
      const after = await session.until(
        `a model request after ${kind} or the session to stop`,
        async () => {
          if (session.turns[following] !== undefined) {
            return { next: await session.nextTurn(`the model request after ${kind}`) };
          }
          return (await session.state()).isSettled ? { next: undefined } : undefined;
        }
      );
      expect(state.holds.slice(heldBefore)).toEqual([callId]);
      expect(state.aborts.slice(abortsBefore)).toHaveLength(1);
      expect({ id: abort.id, name: abort.name, deadlineMs: abort.deadlineMs }).toEqual({
        id: callId,
        name: "ToolDeadlineExceededError",
        deadlineMs: CALL_BOUND_MS,
      });
      expect(abort.afterMs).toBeGreaterThanOrEqual(CALL_BOUND_MS - 50);
      expect(abort.afterMs).toBeLessThan(LATE_MS);
      expect(abort.stack).toContain("/$bunfs/");
      expect(pluginFrames(abort.stack)).toEqual([]);
      console.error(
        `${kind} ${callId}: its signal was aborted after ${abort.afterMs} ms with ${abort.name} (${abort.deadlineMs} ms), raised ${abort.stack
          .split("\n")
          .filter((line) => line.trim().startsWith("at "))
          .join(" ")
          .trim()}`
      );

      expect({
        session: (await session.state()).sessionId,
        afterTheCutOff:
          after.next === undefined
            ? `the turn ended after ${kind} with no further model request`
            : `the model got a request after ${kind}`,
      }).toEqual({
        session: controller,
        afterTheCutOff: `the model got a request after ${kind}`,
      });
      const next = after.next;
      if (next === undefined) return;

      const whole = JSON.stringify(next.request.body);
      expect(
        listedRecord
          .filter(([, text]) => whole.includes(text))
          .map(
            ([what, text]) =>
              `the request after ${kind} holds the person-request issue's ${what} ${text}`
          )
      ).toEqual([]);
      const before = plainMessages(asked.request.body);
      const sent = plainMessages(next.request.body);
      expect(sent.slice(0, before.length)).toEqual(before);
      const added = sent.slice(before.length);
      expect(added.map((message) => message.role)).toEqual(["assistant", "user"]);
      expect(added[0]?.content).toEqual([
        expect.objectContaining({ type: "tool_use", id: callId, name: STUCK_TOOL }),
      ]);
      const results = added[1]?.content ?? [];
      expect(results).toEqual([
        expect.objectContaining({ type: "tool_result", tool_use_id: callId, is_error: true }),
      ]);
      expect(JSON.stringify(results)).toContain(
        `did not finish within its deadline of ${CALL_BOUND_MS} ms`
      );
      expect(JSON.stringify(results)).not.toContain("The stuck board tool returned.");
      expect(systemText(next.request.body)).toBe(systemText(asked.request.body));

      const system = systemText(next.request.body);
      expect(system).toContain(role.text);
      for (const part of role.own) {
        const at = system.indexOf(part.text);
        expect(at).toBeGreaterThanOrEqual(0);
        const given = system.slice(at, at + part.text.length);
        expect([
          ...outsideBoardDuties(given).map(
            (label) => `${part.name} after ${kind} gives the duty ${label}`
          ),
          ...issueWork(given).map(
            (words) => `${part.name} after ${kind} has the issue words ${words}`
          ),
        ]).toEqual([]);
      }
      expect(
        ISSUE_DUTY_MARKERS.filter((marker) => whole.includes(marker)).map(
          (marker) => `the request after ${kind} holds ${marker}`
        )
      ).toEqual([]);

      const boardReply = `BOARD-${randomUUID().slice(0, 8)}: the board check goes on.`;
      next.reply(boardReply);
      await scenario.settles(`the board check's turn after ${kind} to settle`);
      expect((await session.state()).sessionId).toBe(controller);
      const messages = (await session.transcriptLines()).flatMap((line) => {
        const entry = TranscriptMessage.safeParse(JSON.parse(line));
        return entry.success ? [entry.data.message] : [];
      });
      const result = messages.findIndex(
        (message) => message.role === "toolResult" && message.toolCallId === callId
      );
      expect(result).toBeGreaterThanOrEqual(0);
      expect(messages[result]?.isError).toBe(true);
      const answer = messages.slice(result + 1).find((message) => message.role === "assistant");
      expect(JSON.stringify(answer?.content ?? null)).toContain(boardReply);
      expect(answer?.stopReason).toBe("stop");
    }
  } finally {
    state.released.resolve();
    await state.server?.stop(true);
  }
}

export const step: LegacyStep = {
  name: "a stuck call is cut off at the deadline and the same session answers",
  order: 20,
  launch,
  run,
};
