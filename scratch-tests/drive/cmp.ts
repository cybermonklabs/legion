import { editionsDiff, linksDiff } from "./compare";
const links = await linksDiff(false);
console.log("links", links.rows, links.differ.length, JSON.stringify(links.differ.slice(0, 3)));
const editions = await editionsDiff(false);
const by = new Map<string, number>();
for (const { what } of editions.differ) by.set(what, (by.get(what) ?? 0) + 1);
console.log("editions", editions.rows, JSON.stringify([...by]), JSON.stringify(editions.differ.slice(0, 5), null, 1).slice(0, 3000));
process.exit(0);
