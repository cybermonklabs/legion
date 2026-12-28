import { asyncResultChildren } from "./omp-jobs";
import { fields, text } from "./omp-tool-kinds";
import { entryTime, replyEnd, SESSION_EXIT, terminalYield, turnInput } from "./omp-turn-rules";

export interface OmpTurn {
  readonly at: number;
  readonly reported: readonly string[];
}

export class OmpTurns {
  #runEnded = true;
  #newest:
    | { readonly at: number; readonly input: Record<string, unknown>; reported?: string[] }
    | undefined;

  get newest(): OmpTurn | undefined {
    const newest = this.#newest;
    if (newest === undefined) return undefined;
    const { input } = newest;
    newest.reported ??= input.type === "custom_message" ? asyncResultChildren(input) : [];
    return { at: newest.at, reported: newest.reported };
  }

  note(raw: unknown, cold = false): boolean {
    const entry = fields(raw);
    if (entry === undefined) return false;
    if (turnInput(raw)) {
      const at = this.#runEnded ? entryTime(raw) : undefined;
      this.#runEnded = false;
      if (at === undefined) return false;
      this.#newest = { at, input: entry };
      return true;
    }
    if (entry.type === "custom" && entry.customType === SESSION_EXIT) this.#runEnded = true;
    const message = entry.type === "message" ? fields(entry.message) : undefined;
    if (message?.role === "assistant") {
      const stop = text(message.stopReason);
      this.#runEnded = cold
        ? stop !== undefined && stop !== "toolUse"
        : replyEnd(message) !== undefined;
    } else if (message?.role === "toolResult" && message.toolName === "yield") {
      if (terminalYield(message)) this.#runEnded = true;
    }
    return false;
  }

  clear(): void {
    this.#runEnded = true;
    this.#newest = undefined;
  }
}
