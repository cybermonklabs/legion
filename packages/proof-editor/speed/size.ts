import { deflateRawSync, gzipSync } from "node:zlib";
import { nearest } from "../src/engine-window";
import { casesOf } from "./cases";

const median = (all: number[]) => [...all].sort((a, b) => a - b)[all.length >> 1] as number;
console.log("| blocks | edit | as sent | deflate | nearest 20 | nearest 20, deflate | largest as sent | largest nearest 20 |");
console.log("|---|---|---|---|---|---|---|---|");
for (const rows of [20, 200, 2000, 10000]) {
  const { cases, rows: real } = casesOf(rows, 60, [0], 515);
  for (const edit of ["letter", "paste", "move"]) {
    const all = cases
      .filter((one) => one.edit === edit)
      .map(({ batch }) => [batch, { ...batch, waiting: nearest(batch.waiting, 20) }].map((one) => JSON.stringify(one)) as [string, string]);
    const plain = (i: 0 | 1) => all.map((pair) => Buffer.byteLength(pair[i]));
    const packed = (i: 0 | 1) => all.map((pair) => deflateRawSync(pair[i]).length);
    console.log(
      `| ${real} | ${edit} | ${median(plain(0))} | ${median(packed(0))} | ${median(plain(1))} | ${median(packed(1))} | ${Math.max(...plain(0))} | ${Math.max(...plain(1))} |`
    );
  }
}
const { cases } = casesOf(200, 3, [0], 515);
const text = JSON.stringify((cases[0] as (typeof cases)[number]).batch);
console.log(`gzip of one letter's batch at 200 blocks: ${gzipSync(text).length} bytes of ${text.length}`);
