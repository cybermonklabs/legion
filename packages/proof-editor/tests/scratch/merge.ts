export {};
const all = new Map<string, { n: number; texts: string[] }>();
for (const f of process.argv.slice(2)) for (const [cause, { n, texts }] of await Bun.file(f).json()) { const c = all.get(cause) ?? { n: 0, texts: [] }; c.n += n; c.texts.push(...texts); all.set(cause, c); }
for (const [cause, { n, texts }] of [...all].sort((a, b) => b[1].n - a[1].n)) console.log(`${String(n).padStart(5)} ${cause}\n${texts.sort().slice(0, 6).join("\n").slice(0, 3500)}`);
