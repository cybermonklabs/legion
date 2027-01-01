import { afterEach, expect, test } from "bun:test";
import { mkdir, writeFile } from "node:fs/promises";
import * as path from "node:path";
import {
  type Cleanup,
  type LegionPaneOptions,
  ompNatsGuard,
  runLegionPane,
} from "@legion/pi-shared/test/omp-harness";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { systemPromptArmsVariable } from "../src/arm-prompt-exposure";
import { vendorBaseTrialVariable } from "../src/vendor-base-trial";
import { PANE_ROW_GUARD_MS } from "../test/phase-stall-pane";
import { roleCards } from "../test/role-card";

const { skip, setup } = ompNatsGuard();
const ISSUE = "TRIAL-2";
const PASSAGE = "Trial passage: name the check before you run it.";
const VENDOR_BASE = "Vendor base: answer in one sentence.";
const ASSIGNEE = "person@example.com";
const cleanup: Cleanup = [];

afterEach(async () => {
  const failures: unknown[] = [];
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step();
    } catch (error) {
      failures.push(error);
    }
  }
  if (failures.length > 0) throw new AggregateError(failures, "Cleaning up the trial pane");
});

function trialLaunch(name: string) {
  const env: Record<string, string> = {};
  const role = "implementer" as const;
  const prepare = async ({ state }: { readonly state: string }): Promise<void> => {
    const launch = path.join(state, "g1");
    const prompt = path.join(launch, "system-prompt.md");
    await mkdir(launch, { mode: 0o700 });
    await writeFile(path.join(launch, "LEGION_BOOT_TOKEN"), "boot-token", { mode: 0o600 });
    await writeFile(prompt, "Role instructions.");
    await writeFile(
      `${prompt}.arms.json`,
      JSON.stringify({
        claim: `legion-${name}-${ISSUE.toLowerCase()}-${role}`,
        generation: 1,
        issue: ISSUE,
        arms: [{ experiment: "checks", arm: "named", text: PASSAGE }],
      })
    );
    env.LEGION_BOOT_TOKEN_FILE = path.join(launch, "LEGION_BOOT_TOKEN");
    env[systemPromptArmsVariable] = `${prompt}.arms.json`;
  };
  return { name, role, tree: "TRIAL-1", issue: ISSUE, env, prepare };
}

function vendorLaunch(name: string) {
  const env: Record<string, string> = {};
  const prepare = async ({ state }: { readonly state: string }): Promise<void> => {
    const trial = path.join(state, "vendor-trial.json");
    await writeFile(
      path.join(state, "vendor-base.ts"),
      `export const vendorBase = (blocks) => [${JSON.stringify(VENDOR_BASE)}, ...blocks.slice(1)];\n` +
        "export const vendorBasePayload = () => undefined;\n"
    );
    await writeFile(
      trial,
      JSON.stringify({
        experiment: "vendor-base",
        startsAt: "2026-01-01T00:00:00Z",
        endsAt: "2099-01-01T00:00:00Z",
        arms: [
          { name: "vendor", weight: 9999 },
          { name: "current", weight: 1 },
        ],
        vendorArm: "vendor",
        assignee: ASSIGNEE,
        module: "vendor-base.ts",
      })
    );
    env[vendorBaseTrialVariable] = trial;
  };
  const role = "implementer" as const;
  return { name, role, tree: "TRIAL-1", issue: ISSUE, env, prepare, dispatch: true };
}

async function requestsWithTrialText(
  launch: ReturnType<typeof trialLaunch>,
  variable: string,
  text: string
): Promise<boolean[]> {
  const { binary, nats } = setup();
  const bodies: Record<string, unknown>[] = [];
  const run = await runLegionPane(
    binary,
    [],
    {
      ...launch,
      nats,
      providers: [{ provider: "openai", models: ["gpt-6.2-sol"], api: "openai-responses" }],
      prompt: `Work ${ISSUE}.`,
      answer: (url, body) => {
        if (url.pathname === `/api/v1/issues/${ISSUE}`) {
          return Response.json({ key: ISSUE, assignee: ASSIGNEE });
        }
        if (url.pathname !== "/openai/responses") return undefined;
        bodies.push(body);
        return responsesText(bodies.length, "Done.");
      },
    } satisfies LegionPaneOptions,
    cleanup
  );
  delete launch.env[variable];
  await run.resume([], "Continue.");
  return bodies.map(({ instructions, input }) =>
    JSON.stringify([instructions, input]).includes(text)
  );
}

test.skipIf(skip)(
  "a resumed session whose first turn a card starts runs on the trial's passage",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    const { binary, nats } = setup();
    const launch = trialLaunch("trial-card");
    const run = await runLegionPane(
      binary,
      [[{ type: "text", text: "Understood." }]],
      { ...launch, nats, prompt: `Work ${ISSUE}.` } satisfies LegionPaneOptions,
      cleanup
    );
    const news = "The tester has read the change.";
    const card = roleCards(
      cleanup,
      nats,
      `legion-${launch.name}-${ISSUE.toLowerCase()}-${launch.role}`
    );
    await run.resume([[{ type: "text", text: "Noted." }]], [(requests) => card(requests, news)]);

    const turns = run.turns();
    expect(turns.map((turn) => JSON.stringify(turn.body.messages).includes(news))).toEqual([
      false,
      true,
    ]);
    expect(turns.map((turn) => JSON.stringify(turn.body.system).includes(PASSAGE))).toEqual([
      true,
      true,
    ]);
  },
  60_000
);

test.skipIf(skip)(
  "a session of a prefix-bound model that resumes after its trial ended no longer runs on the trial's passage",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    expect(
      await requestsWithTrialText(trialLaunch("trial-end"), systemPromptArmsVariable, PASSAGE)
    ).toEqual([true, false]);
  },
  60_000
);

test.skipIf(skip)(
  "a session of a prefix-bound model that resumes after its vendor base trial ended runs on the host's own base",
  async () => {
    useRowGuard(PANE_ROW_GUARD_MS);
    expect(
      await requestsWithTrialText(vendorLaunch("vendor-end"), vendorBaseTrialVariable, VENDOR_BASE)
    ).toEqual([true, false]);
  },
  60_000
);

function responsesText(turn: number, text: string): Response {
  const message = { type: "message", id: `msg_${turn}`, role: "assistant" };
  const events = [
    {
      type: "response.output_item.added",
      output_index: 0,
      item: { ...message, status: "in_progress", content: [] },
    },
    {
      type: "response.output_text.delta",
      item_id: message.id,
      output_index: 0,
      content_index: 0,
      delta: text,
    },
    {
      type: "response.output_item.done",
      output_index: 0,
      item: { ...message, status: "completed", content: [{ type: "output_text", text }] },
    },
    {
      type: "response.completed",
      response: {
        id: `resp_${turn}`,
        status: "completed",
        usage: { input_tokens: 110, output_tokens: 3, total_tokens: 113 },
      },
    },
  ];
  return new Response(
    events.map((event) => `event: ${event.type}\ndata: ${JSON.stringify(event)}\n\n`).join(""),
    { headers: { "content-type": "text/event-stream" } }
  );
}
