import { afterEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import {
  type Cleanup,
  ompNatsGuard,
  ownMessages,
  type Reply,
  type Request,
  runLegionPane,
  serveStandin,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";

const { skip, setup } = ompNatsGuard();
const BANK = "fixture-bank";
const BANK_ROUTE = `/v1/default/banks/${BANK}`;
const REFLECT_ROUTE = `${BANK_ROUTE}/reflect`;
const cleanup: Cleanup = [];

afterEach(async () => {
  useRowGuard(60_000);
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length > 0) throw new AggregateError(failures, "Cleaning up the reflection pane");
});

function userText(request: Request): string[] {
  return ownMessages(request.body).flatMap((message) => {
    if (typeof message !== "object" || message === null) return [];
    if (!("role" in message) || message.role !== "user" || !("content" in message)) return [];
    const { content } = message;
    if (typeof content === "string") return [content];
    if (!Array.isArray(content)) return [];
    return content.flatMap((block: unknown) => {
      if (typeof block !== "object" || block === null) return [];
      if (!("type" in block) || block.type !== "text") return [];
      return "text" in block && typeof block.text === "string" ? [block.text] : [];
    });
  });
}

type Event =
  | { kind: "ready" | "model" }
  | { kind: "reflect"; query: unknown }
  | { kind: "unexpected memory request"; method: string; path: string };

for (const { arm, status, name } of [
  {
    arm: "memory",
    status: "ok",
    name: "a memory role reflects on its first task before the model runs",
  },
  {
    arm: "none",
    status: undefined,
    name: "a no-memory role starts and resumes without reflecting",
  },
  {
    arm: "memory",
    status: "empty",
    name: "an empty reflection is recorded and stays off the model request",
  },
  { arm: "memory", status: "error", name: "a failed reflection is recorded and the role starts" },
]) {
  test.skipIf(skip)(name, async () => {
    useRowGuard(60_000);
    const { binary, nats } = setup();
    const issue = "MEMORY-1";
    const taskId = randomUUID();
    const followUpId = randomUUID();
    const resumedTaskId = randomUUID();
    const memoryResult = randomUUID();
    const task = `Inspect the fixture project for ${taskId}.`;
    const trace: Event[] = [];
    const hindsight = serveStandin(cleanup, (url, body, request) => {
      const { pathname } = url;
      const { method } = request;
      if (method === "PUT" && pathname === BANK_ROUTE) {
        return Response.json({ bank_id: BANK });
      }
      if (method === "POST" && pathname === REFLECT_ROUTE) {
        trace.push({ kind: "reflect", query: body.query });
        if (status === "error") {
          return Response.json({ detail: memoryResult }, { status: 500 });
        }
        return Response.json({ text: status === "empty" ? "" : memoryResult, based_on: {} });
      }
      trace.push({ kind: "unexpected memory request", method, path: pathname });
      return Response.json({ detail: "Unexpected Hindsight request" }, { status: 404 });
    });
    const reply: Reply = () => {
      trace.push({ kind: "model" });
      return [{ type: "text", text: "Done." }];
    };
    const pane = await runLegionPane(
      binary,
      [reply, reply],
      {
        name: `reflect-${arm}`,
        nats,
        role: "implementer",
        tree: issue,
        issue,
        providers: [{ provider: "anthropic", models: ["claude-opus-5-6"] }],
        prompt: [task, `Summarize the fixture for ${followUpId}.`],
        env: {
          OTEL_RESOURCE_ATTRIBUTES: `legion.issue=${issue},legion.role=implementer,legion.arms=memory%3A${arm}`,
        },
        config: [
          "memory:",
          "  backend: hindsight",
          "hindsight:",
          `  apiUrl: ${hindsight.base}`,
          `  bankId: ${BANK}`,
          "  autoRecall: false",
          "  autoRetain: false",
          "  mentalModelsEnabled: false",
        ],
        answer: (url) => {
          if (url.pathname === "/legion/v1/claims/ready") trace.push({ kind: "ready" });
          return undefined;
        },
      },
      cleanup
    );
    await pane.resume([reply], `Resume the fixture task for ${resumedTaskId}.`);

    const turns = pane.turns();
    expect(turns).toHaveLength(3);
    const [first, second, resumed] = turns;
    if (!first || !second || !resumed) throw new Error("Two prompts and a resume must run");
    expect(userText(first).join("\n")).toContain(taskId);
    expect(userText(second).join("\n")).toContain(followUpId);
    expect(userText(resumed).join("\n")).toContain(resumedTaskId);
    expect(trace[0]).toEqual({ kind: "ready" });
    expect(trace.filter(({ kind }) => kind !== "ready")).toEqual([
      ...(arm === "memory" ? [{ kind: "reflect", query: task }] : []),
      { kind: "model" },
      { kind: "model" },
      { kind: "model" },
    ]);
    const reflections = (await pane.transcript()).filter(
      (entry) =>
        typeof entry === "object" &&
        entry !== null &&
        "customType" in entry &&
        entry.customType === "legion-first-reflection"
    );
    if (status === undefined) {
      expect(reflections).toEqual([]);
    } else {
      expect(reflections).toHaveLength(1);
      expect(reflections[0]).toMatchObject({ details: { status } });
    }
    for (const turn of [first, second, resumed]) {
      expect(userText(turn).some((text) => text.includes(memoryResult))).toBe(status === "ok");
      if (status !== "ok")
        expect(JSON.stringify(ownMessages(turn.body))).not.toContain("memoryReflection");
      expect(JSON.stringify(turn.body.system ?? null)).not.toContain(memoryResult);
      const elevated = ownMessages(turn.body).filter(
        (message) =>
          typeof message === "object" &&
          message !== null &&
          "role" in message &&
          message.role !== "user"
      );
      expect(JSON.stringify(elevated)).not.toContain(memoryResult);
    }
  });
}
