import { brokerRedialDelays } from "../../packages/envoy-client/src/nats-connection";

const HOUR = 3_600_000;
for (const step of [-HOUR, HOUR]) {
  let at = 10 * HOUR;
  const wait = brokerRedialDelays(
    { file: true, admissions: () => ({ count: 0, dialedAt: undefined }), listDiffers: () => undefined },
    () => 1,
    () => at
  );
  const dials: number[] = [];
  let real = 0;
  let lastConnect = 0;
  let stepped = false;
  while (real < 2 * HOUR) {
    const ms = wait();
    if (lastConnect + ms <= at) {
      dials.push(real);
      lastConnect = at;
      at += 30;
      real += 30;
    } else {
      const sleep = Math.min(ms, lastConnect + ms - at);
      at += sleep;
      real += Math.max(1, sleep);
    }
    if (!stepped && real > 120_000) {
      stepped = true;
      at += step;
    }
  }
  const gaps = dials.slice(1).map((d, i) => d - (dials[i] ?? 0));
  console.log(`clock steps ${step / HOUR} h at 120 s: ${dials.length} dials in 2 h, longest gap ${Math.round(Math.max(...gaps) / 1000)} s`);
}

let fired = 0;
const closed = new AbortController();
for (let i = 0; i < 2_000; i += 1) {
  const signal = AbortSignal.any([closed.signal, AbortSignal.timeout(500)]);
  signal.addEventListener("abort", () => {
    fired += 1;
  }, { once: true });
}
for (let i = 0; i < 10; i += 1) {
  Bun.gc(true);
  await Bun.sleep(20);
}
await Bun.sleep(1_500);
console.log(`AbortSignal.any over AbortSignal.timeout, kept by a listener alone, under gc: ${fired} of 2000 fired`);
process.exit(0);
