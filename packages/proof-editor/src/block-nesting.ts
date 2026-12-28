import { blockQuote, list } from "micromark-core-commonmark";
import type {
  Code,
  Construct,
  ContainerState,
  Effects,
  ParseContext,
  State,
  Token,
  TokenizeContext,
} from "micromark-util-types";

declare module "micromark-util-types" {
  interface Token {
    _nestDepth?: number | undefined;
  }

  interface ContainerState {
    _nestDepth?: number | undefined;
  }
}

export const maxBlockNesting = 100;

interface ParseRecord {
  line: number;
  blocks: number;
  directives: number;
}

const parses = new WeakMap<ParseContext, ParseRecord>();

function parseRecord(context: TokenizeContext): ParseRecord {
  let record = parses.get(context.parser);
  if (record === undefined) {
    record = { line: 0, blocks: 0, directives: 0 };
    parses.set(context.parser, record);
  }
  return record;
}

function recordToWrite(context: TokenizeContext): ParseRecord {
  const record = parseRecord(context);
  const line = context.now().line;
  if (record.line !== line) {
    record.line = line;
    record.blocks = 0;
    record.directives = 0;
  }
  return record;
}

export function recordContinued(context: TokenizeContext, depth: number): void {
  recordToWrite(context).blocks = depth;
}

export function recordDirectivesAround(context: TokenizeContext, depth: number): void {
  recordToWrite(context).directives = depth;
}

export function blocksAround(context: TokenizeContext): number {
  const opened = openedOnLine(context);
  if (opened !== undefined) return opened._nestDepth ?? 0;
  const record = parses.get(context.parser);
  return record !== undefined && record.line === context.now().line ? record.blocks : 0;
}

export function directivesAround(context: TokenizeContext): number {
  const record = parses.get(context.parser);
  return record !== undefined && record.line === context.now().line ? record.directives : 0;
}

function openedOnLine(context: TokenizeContext): Token | undefined {
  const events = context.events;
  let closed = 0;
  for (let index = events.length - 1; index >= 0; index--) {
    const [kind, token] = events[index];
    if (kind === "exit" && token.type === "chunkFlow") return undefined;
    if (token._container !== true) continue;
    if (kind === "exit") closed++;
    else if (closed > 0) closed--;
    else return token;
  }
  return undefined;
}

export function boundBlockNesting(): void {
  bound(list, 2, (state) => state.type === undefined);
  bound(blockQuote, 1, (state) => state.open !== true);
}

const rewritten = new WeakSet<object>();

function containerStateOf(context: TokenizeContext): ContainerState {
  const state = context.containerState;
  if (state === undefined) {
    throw new Error("micromark ran a container construct with no container state");
  }
  return state;
}

function bound(
  construct: Construct,
  opens: number,
  isFresh: (state: ContainerState) => boolean
): void {
  if (rewritten.has(construct)) return;
  rewritten.add(construct);

  const start = construct.tokenize;
  construct.tokenize = function boundStart(
    this: TokenizeContext,
    effects: Effects,
    ok: State,
    nok: State
  ): State {
    const state = containerStateOf(this);
    let depth = 0;
    const inner = start.call(
      this,
      effects,
      (code: Code) => {
        if (depth > 0) {
          const opened = openedOnLine(this);
          if (opened !== undefined) opened._nestDepth = depth;
        }
        return ok(code);
      },
      nok
    );
    return (code: Code) => {
      depth = 0;
      if (isFresh(state)) {
        depth = blocksAround(this) + opens;
        if (depth > maxBlockNesting) return nok(code);
        state._nestDepth = depth;
      }
      return inner(code);
    };
  };

  const continuation = construct.continuation;
  if (continuation === undefined) return;
  const onLine = continuation.tokenize;
  continuation.tokenize = function boundContinuation(
    this: TokenizeContext,
    effects: Effects,
    ok: State,
    nok: State
  ): State {
    const state = containerStateOf(this);
    return onLine.call(
      this,
      effects,
      (code: Code) => {
        if (state._nestDepth !== undefined) recordContinued(this, state._nestDepth);
        return ok(code);
      },
      nok
    );
  };
}
