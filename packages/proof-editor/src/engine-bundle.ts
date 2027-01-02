import "./engine-polyfills.js";
import type { BlockSchema } from "./block-schema.js";
import { clock, EngineHost, type EngineRequest } from "./engine-host.js";
import { speedClock, type StepsRequest, stepsOp, stepsSchema } from "./engine-steps";

type Op = (request: never, began: number) => unknown;

type Ops = Readonly<Record<string, Op>>;

async function engineHostOps(blockSchema: BlockSchema): Promise<Ops> {
  const host = await EngineHost.create(blockSchema);
  const call = (request: EngineRequest, began: number) => host.call(request, began);
  return { read: call, write: call, upload: call, "edit blocks": call, "upload blocks": call };
}

let taken = 0;

async function engineStepsOps(blockSchema: BlockSchema): Promise<Ops> {
  const run = stepsOp(await stepsSchema(blockSchema));
  return { steps: (request: StepsRequest) => run(request, taken) };
}

const MODULES: readonly ((blockSchema: BlockSchema) => Promise<Ops>)[] = [
  engineHostOps,
  engineStepsOps,
];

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
        taken = speedClock();
        const request = JSON.parse(requestJSON) as never;
        const { op } = request as { readonly op: string };
        const run = ops.get(op);
        if (run === undefined) throw new Error(`the engine has no op ${op}`);
        const answer = JSON.stringify(run(request, began));
        speedClock();
        return answer;
      } catch (error) {
        return problem(error);
      }
    },
  },
});
