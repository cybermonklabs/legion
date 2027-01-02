const STEP = 1024;

function bytesOf(unit: number): number {
  if (unit < 0x80) return 1;
  const halfOfAPair = unit >= 0xd800 && unit <= 0xdfff;
  return unit < 0x800 || halfOfAPair ? 2 : 3;
}

function bytesBetween(text: string, from: number, to: number): number {
  let bytes = 0;
  for (let index = from; index < to; index++) bytes += bytesOf(text.charCodeAt(index));
  return bytes;
}

export function utf8Length(text: string): number {
  return bytesBetween(text, 0, text.length);
}

export function utf8Offsets(text: string): (offset: number) => number {
  const steps = [0];
  for (let at = STEP; at <= text.length; at += STEP) {
    steps.push((steps.at(-1) as number) + bytesBetween(text, at - STEP, at));
  }
  return (offset) => {
    const step = Math.floor(offset / STEP);
    return (steps[step] as number) + bytesBetween(text, step * STEP, offset);
  };
}
