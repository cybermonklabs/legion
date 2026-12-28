export interface LineFeedText {
  readonly text: string;
  at(offset: number): number;
}

const identity = (offset: number): number => offset;

function countBelow(offsets: readonly number[], offset: number): number {
  let low = 0;
  let high = offsets.length;
  while (low < high) {
    const middle = (low + high) >>> 1;
    if (offsets[middle] < offset) low = middle + 1;
    else high = middle;
  }
  return low;
}

export function lineFeedText(source: string): LineFeedText {
  if (!source.includes("\r")) return { text: source, at: identity };
  const dropped: number[] = [];
  for (let cr = source.indexOf("\r\n"); cr !== -1; cr = source.indexOf("\r\n", cr + 2)) {
    dropped.push(cr + 1);
  }
  return {
    text: source.replace(/\r\n?/g, "\n"),
    at: dropped.length === 0 ? identity : (offset) => offset - countBelow(dropped, offset),
  };
}

export function lineNumber(text: string, offset: number): number {
  let line = 1;
  for (let index = 0; index < offset; index++) {
    if (text[index] === "\n") line++;
  }
  return line;
}
