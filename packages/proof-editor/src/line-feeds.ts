export interface LineFeedText {
  readonly text: string;
  at(offset: number): number;
  sourceAt(offset: number): number;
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
  if (!source.includes("\r")) return { text: source, at: identity, sourceAt: identity };
  const dropped: number[] = [];
  for (let cr = source.indexOf("\r\n"); cr !== -1; cr = source.indexOf("\r\n", cr + 2)) {
    dropped.push(cr + 1);
  }
  const text = source.replace(/\r\n?/g, "\n");
  if (dropped.length === 0) return { text, at: identity, sourceAt: identity };
  const joined = dropped.map((offset, index) => offset - 1 - index);
  return {
    text,
    at: (offset) => offset - countBelow(dropped, offset),
    sourceAt: (offset) => offset + countBelow(joined, offset),
  };
}

export function lineNumber(text: string, offset: number): number {
  let line = 1;
  for (let index = 0; index < offset; index++) {
    if (text[index] === "\n") line++;
  }
  return line;
}
