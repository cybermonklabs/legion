export {};
const P = process.env.PKGS as string;
const { createServerText } = await import(`${P}/proof-editor/src/server-text.ts`);
const text = await createServerText(await Bun.file(`${P}/envoy/internal/dispatch/pmdoc/schema/blocks.json`).json());
const opened = (marks: number, pieces: number) => Array.from({ length: marks }, (_, n) => `<span data-proof="comment" data-id="c${n}" data-by="u">`).join("") + "a *b* ".repeat(pieces) + "</span>".repeat(marks) + "\n";
const time = (name: string, markdown: string, source: string) => {
  const started = performance.now();
  const [r] = text.readPieces([{ markdown, place: "whole", source }]);
  console.log("OPEN", name, source, markdown.length, r.kind, r.refused?.reason?.slice(0, 90) ?? "", Math.round(performance.now() - started), "ms", JSON.stringify(r.blocks[0]?.toJSON())?.length);
};
time("warm", opened(5, 20), "sent");
for (const source of ["sent", "stored"]) for (const [marks, pieces] of [[10, 1], [100, 1], [300, 1], [1000, 1], [3000, 1], [99, 1000], [99, 5000], [99, 10000], [1, 5000], [0, 5000]]) time(`${marks} marks ${pieces} pieces`, opened(marks, pieces), source);
