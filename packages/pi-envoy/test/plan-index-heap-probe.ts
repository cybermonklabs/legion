import { heapStats } from "bun:jsc";
import { Buffer } from "node:buffer";
import { setImmediate } from "node:timers/promises";
import { ROW_FIXED_BYTES } from "@legion/pi-shared/agent-stream";
import { planOfPhases } from "../src/agent-stream-work";
import { ompResultView } from "../src/omp-tool-kinds";

export interface PlanIndexHeap {
  readonly normal: number;
  readonly legacy: number;
  readonly allowance: number;
}

const count = 200;

function heapBytes(): number {
  for (let pass = 0; pass < 3; pass += 1) Bun.gc(true);
  return heapStats().heapSize;
}

function todoResult(toolCallId: string, tasks: readonly { content: string; status: string }[]) {
  return {
    message: {
      details: { op: "init", phases: [{ name: "Ship", tasks }] },
      role: "toolResult",
      toolCallId,
      toolName: "todo",
    },
    type: "message",
  };
}

interface PlanChange {
  readonly content?: string;
  readonly from?: string;
}

async function measure(chars: number, retainSnapshots = false): Promise<number> {
  const branch = Array.from({ length: count }, (_, index) =>
    todoResult(`plan-${index}`, [
      {
        get content() {
          const bytes = Buffer.alloc(chars, 0x70);
          bytes.write(`${index}:`, "ascii");
          return bytes.toString("latin1");
        },
        status: "completed",
      },
    ])
  );
  const render = () => {
    const view = ompResultView(
      {
        content: [],
        details: { phases: [] },
        isError: false,
        timestamp: 60,
        toolCallId: "plan-1",
        toolName: "todo",
      },
      () => branch
    );
    const changes = (view as { readonly changes?: readonly PlanChange[] } | undefined)?.changes;
    const change = view?.kind === "plan" ? changes?.[0] : undefined;
    if (change?.from !== "completed" || change.content?.startsWith("0") !== true) {
      throw new Error("the plan view did not show the earlier plan's change");
    }
  };
  const legacySnapshots = new WeakMap<object, ReturnType<typeof planOfPhases>>();
  const before = heapBytes();
  render();
  if (retainSnapshots) {
    for (const entry of branch) {
      legacySnapshots.set(entry, planOfPhases(entry.message.details.phases));
    }
  }
  await setImmediate();
  const after = heapBytes();
  render();
  const kept = branch.filter((entry) => legacySnapshots.has(entry)).length;
  if (kept !== (retainSnapshots ? count : 0)) {
    throw new Error(`the legacy weak keys kept ${kept} entries after collection`);
  }
  return after - before;
}

await measure(1);
const small = await measure(1);
const large = await measure(200_000);
const controlSmall = await measure(1, true);
const controlLarge = await measure(200_000, true);
const sample: PlanIndexHeap = {
  normal: large - small,
  legacy: controlLarge - controlSmall,
  allowance: ROW_FIXED_BYTES * count,
};
console.log(JSON.stringify(sample));
