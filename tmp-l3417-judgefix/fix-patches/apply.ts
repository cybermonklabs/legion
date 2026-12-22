// bun apply.ts <file> <patch>...: applies each patch to the file in turn. A patch is a header of
// "#" lines, then pairs of blocks: the lines after "@@ needle", which stand in the file exactly
// once, and the lines after "@@ with", which replace them.
const [path, ...patches] = process.argv.slice(2);
let text = await Bun.file(path).text();
for (const patch of patches) {
  const pairs: { needle: string[]; with: string[] }[] = [];
  let mode: "needle" | "with" | undefined;
  const lines = (await Bun.file(patch).text()).split("\n");
  while (lines.at(-1) === "") lines.pop();
  for (const line of lines) {
    if (line === "@@ needle") {
      pairs.push({ needle: [], with: [] });
      mode = "needle";
    } else if (line === "@@ with") mode = "with";
    else if (mode !== undefined) pairs[pairs.length - 1][mode].push(line);
  }
  if (pairs.length === 0) throw new Error(`${patch} holds no needle`);
  for (const pair of pairs) {
    const needle = pair.needle.join("\n");
    const count = text.split(needle).length - 1;
    if (count !== 1) throw new Error(`${patch}: a needle stands ${count} times: ${needle}`);
    text = text.replace(needle, () => pair.with.join("\n"));
  }
}
await Bun.write(path, text);
