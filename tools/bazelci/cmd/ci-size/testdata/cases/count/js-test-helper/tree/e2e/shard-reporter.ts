import { legRows } from "./leg-rows.ts";

export default class ShardReporter {
  onEnd(): number {
    return legRows;
  }
}
