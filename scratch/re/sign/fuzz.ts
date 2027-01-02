export {};
const P = `${process.env.TMPDIR}/re/w/packages`;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
let seed = +(process.argv[2] ?? 7); const n = +(process.argv[3] ?? 1500);
const random = (k: number) => { seed = (Math.imul(seed, 1103515245) + 12345) & 0x7fffffff; return (seed >>> 8) % k; };
const parts = ["a", "b", "1", " ", " ", " ", "*", "*", "**", "_", "_", "__", "~", "~~", "(", ")", ".", ",", "é", "“", "”", "<b", ">", "[", "]", "![", "`c`", "**d**", "*e*", "~~f~~", "|", "#", "&", "amp;", "🐀", "\\*", "\\_", "\\<", "\\~", "x@y.z", "http://u.v", "[l](u)", "[^1]", "+", "-", "\u00a0", "\\\n"];
const esc = (s: string) => s;
let bad = 0, refused = 0, done = 0;
const t0 = performance.now();
for (let i = 0; i < n; i++) {
  let words = ""; for (let k = 2 + random(12); k > 0; k--) words += parts[random(parts.length)];
  const form = random(6);
  const markdown = form === 0 ? `# ${words.replace(/\\\n/g, " ")}\n` : form === 1 ? `- ${words}\n` : form === 2 ? `| ${words.replace(/\\\n/g, " ").replaceAll("|", "\\|")} |\n| - |\n` : `${words}\n`;
  let r; try { [r] = text.readPieces([{ markdown, place: "whole", source: "sent", writeBack: true }]); } catch (e) { console.log("THROWS", JSON.stringify(markdown), String(e).slice(0, 120)); continue; }
  if (r.kind !== "answered" || !r.written) { refused++; continue; }
  done++;
  if (r.written.refused || !r.written.same) { if (bad++ < 12) console.log(JSON.stringify(markdown), "->", JSON.stringify(r.written.markdown), JSON.stringify(r.written.refused ?? r.written.misread ?? "").slice(0, 160)); }
}
console.log({ done, refused, bad, ms: Math.round(performance.now() - t0) });
