import "./engine-polyfills.js";
import type { BlockSchema } from "./block-schema.js";
import { clock, EngineHost, type EngineRequest } from "./engine-host.js";
import { readings } from "./trial-reading.js";

type Op = (request: never, began: number) => unknown;

type Ops = Readonly<Record<string, Op>>;

async function engineHostOps(blockSchema: BlockSchema): Promise<Ops> {
  const host = await EngineHost.create(blockSchema);
  const call = (request: EngineRequest, began: number) => {
    Object.assign(readings, { count: 0, ms: 0 });
    const answer = host.call(request, began) as { steps: Record<string, number> };
    answer.steps["the writer's readings"] = readings.ms;
    answer.steps["the number of the writer's readings"] = readings.count;
    return answer;
  };
  return { read: call, write: call, upload: call, "edit blocks": call };
}

const MODULES: readonly ((blockSchema: BlockSchema) => Promise<Ops>)[] = [engineHostOps];

let ops: ReadonlyMap<string, Op> | undefined;
let failure: unknown;

function problem(error: unknown): string {
  const { message, stack } = error instanceof Error ? error : new Error(String(error));
  return JSON.stringify({ error: { message, stack } });
}

Object.assign(globalThis, {
  dispatchEngine: {
    install(schemaJSON: string): void {
      ops = undefined;
      failure = undefined;
      const blockSchema = JSON.parse(schemaJSON) as BlockSchema;
      Promise.all(MODULES.map((open) => open(blockSchema))).then(
        (opened) => {
          ops = new Map(opened.flatMap((own) => Object.entries(own)));
        },
        (error: unknown) => {
          failure = error;
        }
      );
    },
    ready(): boolean {
      if (failure !== undefined) throw failure;
      return ops !== undefined;
    },
    call(requestJSON: string): string {
      try {
        if (ops === undefined) throw new Error("no block schema is installed");
        const began = clock();
        const request = JSON.parse(requestJSON) as never;
        const { op } = request as { readonly op: string };
        const run = ops.get(op);
        if (run === undefined) throw new Error(`the engine has no op ${op}`);
        return JSON.stringify(run(request, began));
      } catch (error) {
        return problem(error);
      }
    },
  },
});
