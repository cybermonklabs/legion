for (const name of ["pi-utils", "pi-tui"]) await import(`@oh-my-pi/${name}`);
const start = performance.now();
const plugin = await import(process.argv[2] as string);
const took = performance.now() - start;
if (typeof plugin.default !== "function") throw new Error(`${process.argv[2]} has no plugin`);
console.log(took.toFixed(2));
process.exit(0);
