import { writeFileSync } from "node:fs";
import { rng, Writer } from "./texts";

const [, , out, bytes] = process.argv;
const writer = new Writer(rng(7));
const parts: string[] = [];
let size = 0;
for (let i = 0; size < Number(bytes); i++) {
  const line = (n: number) => `${writer.words(n)}.`;
  const row = () => `| ${writer.words(14)} | ${writer.words(14)} | ${writer.words(14)} |`;
  const unit = [
    `${i % 2 ? "###" : "##"} ${writer.words(24)}`,
    line(160),
    `${writer.words(120)} **${writer.words(8)}** ${line(120)}`,
    [60, 70, 50, 80].map((n) => `- ${line(n)}`).join("\n"),
    line(200),
    line(120),
    i % 2
      ? [row(), "| --- | --- | --- |", row(), row()].join("\n")
      : "```go\nif err != nil {\n\treturn err\n}\nfmt.Println(answer)\n```",
    line(220),
  ].join("\n\n");
  parts.push(unit);
  size += unit.length + 2;
}
const ids = Array.from({ length: Math.ceil(size / 20) }, () => writer.id());
writeFileSync(
  out as string,
  JSON.stringify({ op: "upload", parts: [{ markdown: parts.join("\n\n"), opens: false }], ids })
);
console.log(`${out}: an upload of ${size} bytes of Markdown`);
