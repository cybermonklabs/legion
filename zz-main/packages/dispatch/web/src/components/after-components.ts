export const FRAME_WAIT_MS = 100;

export function afterComponents(then: () => void): () => void {
  const { port1: queued, port2: queue } = new MessageChannel();
  let task: number | undefined;
  let cancelled = false;
  queued.onmessage = () => {
    queued.close();
    if (!cancelled) then();
  };
  const go = () => {
    if (task !== undefined || cancelled) return;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    task = window.setTimeout(() => queue.postMessage(null), 0);
  };
  const frame = window.requestAnimationFrame(go);
  const late = window.setTimeout(go, FRAME_WAIT_MS);
  return () => {
    cancelled = true;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    window.clearTimeout(task);
    queued.close();
  };
}
