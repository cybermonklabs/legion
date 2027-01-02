import { ParserState, SerializerState } from "@milkdown/transformer";
import "../src/engine-bundle.js";

type Run = (given: unknown) => unknown;

interface StateClass {
  create(schema: unknown, processor: object): Run;
}

for (const state of [ParserState, SerializerState] as unknown as readonly StateClass[]) {
  const create = state.create.bind(state);
  const kept = new WeakMap<object, Run>();
  state.create = (schema, processor) => {
    const run = kept.get(processor) ?? create(schema, processor);
    kept.set(processor, run);
    return run;
  };
}
