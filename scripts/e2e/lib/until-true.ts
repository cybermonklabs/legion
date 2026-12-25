export async function untilTrue(
  what: string,
  end: number,
  look: () => true | string | Promise<true | string>
): Promise<void> {
  const began = performance.now();
  for (;;) {
    const seen = await look();
    if (seen === true) return;
    const now = performance.now();
    if (now >= end) {
      const waited = ((now - began) / 1000).toFixed(1);
      throw new Error(`waited ${waited} s, to the end of the row's waits, for ${what}: ${seen}`);
    }
    await Bun.sleep(Math.min(50, end - now));
  }
}
