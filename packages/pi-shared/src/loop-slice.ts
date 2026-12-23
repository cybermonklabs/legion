/** How long a long walk on the event loop holds it before it lets the loop run: a Stop or a Send
 *  waits no longer, and while a streaming turn keeps the loop busy each turn of it advances the
 *  walk by one slice, so a shorter slice holds back what waits for the walk's end, such as a
 *  viewer's first frame or a model request. */
export const LOOP_SLICE_MS = 50;

/** One slice of a long walk on the event loop, `LOOP_SLICE_MS` long. */
export class LoopSlice {
  #start = performance.now();

  /** Whether the slice has held the loop for its length. */
  get spent(): boolean {
    return performance.now() - this.#start >= LOOP_SLICE_MS;
  }

  /** Lets the event loop run, then starts the next slice. */
  async next(): Promise<void> {
    await new Promise<void>((resolve) => setImmediate(resolve));
    this.#start = performance.now();
  }
}
