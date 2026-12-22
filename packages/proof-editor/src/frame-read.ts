/** Coalesces reads into the next frame so editor updates do not force a layout per transaction. */
export function createFrameRead(read: () => void) {
  let frame: number | undefined;
  const run = () => {
    frame = undefined;
    read();
  };

  return {
    schedule(): void {
      if (frame === undefined) frame = window.requestAnimationFrame(run);
    },
    cancel(): void {
      if (frame === undefined) return;
      window.cancelAnimationFrame(frame);
      frame = undefined;
    },
  };
}
