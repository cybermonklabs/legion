const vocabulary = `amber river stones carry quiet lanterns through the early market while a patient gardener counts seven copper bells and writes their names beside the gate so that every traveller who arrives after the rain can find a dry bench a warm cup and an honest answer about the long road north where orchards lean over low walls and children trade paper boats for ripe pears before the evening ferry returns with letters maps and folded sails`.split(" ");
let seed = 10564;
const random = (n: number) => { seed = (Math.imul(seed, 1103515245) + 12345) & 0x7fffffff; return (seed >>> 8) % n; };
const word = () => vocabulary[random(vocabulary.length)];
const words = (n: number) => Array.from({ length: n }, word).join(" ");
const signs = [() => `[${word()}]`, () => `${word()}[0]`, () => `${word()}_${word()}`, () => `_${word()}`, () => "2*3", () => `* ${word()}`, () => `**${words(2)}**`, () => `\`${word()}_${word()}\``];
const given: { name: string; markdown: string }[] = [];
for (const size of [600, 1000, 2000, 4000]) for (let n = 0; n < 40; n++) {
  const all: string[] = [];
  for (let length = 0; length < size - 100; length += all.at(-1)!.length + 1) all.push(word());
  for (let at = 5; at < all.length; at += 10) all[at] = signs[random(signs.length)]();
  given.push({ name: `${size}-${n}`, markdown: `${all.join(" ")}.\n` });
}
const lone = ["[word]", "word[0]", "_word", "word_", "2*3", "* word", "5 * 3", "x ** y", "x *** y", "a _ b", "a __ b", "a ~ b", "a ~~ b", "a ~~b", "~~", "a <b", "a < b", "a ` b", "a `` b", "x*", "x* y*", "*x", "*x *y", "*", "* a *", "a*. b", "(* a)", "(*) a", "(*) (*)", "a (*), *. b", "a\u00a0* b", "a *\u00a0b", "a\u2003*\u2003b", "é * é", "é* é", "é*é", "é_é", "a * b * c * d", "a * b (*) c", "**a * b**", "**a *** b", "*a * b*", "a * **b**", "**b** * a", "**b** *", "* **b**", "a *\nb", "a\n* b", "a\n*\nb", "`c` * `d`", "`c`*`d`", "[l](u) * [m](v)", "a * [l](u)", "a *[l](u)", "![i](u) * b", "a \\ * b", "a \\* b", "a_ _b", "a _ b _ c", "(_ a)", "a ~~ b ~~ c", "a | b", "a # b", "a🐀b", "a𠀀b", "**a🐀b**", "a & b", "a! [b]", "w [a] (b)", "a * b_c * d", "1 * 2 ** 3", "a * b [x] * c", "| * |"];
for (const sign of lone) given.push({ name: sign, markdown: `some words ${sign} and more\n` }, { name: `start ${sign}`, markdown: `${sign} and more\n` }, { name: `end ${sign}`, markdown: `some words ${sign}\n` }, { name: `item ${sign}`, markdown: `- ${sign}\n` }, { name: `heading ${sign}`, markdown: `# ${sign.replaceAll("\n", " ")}\n` }, { name: `cell ${sign}`, markdown: `| ${sign.replaceAll("\n", " ").replaceAll("|", "\\|")} |\n| - |\n` });
await Bun.write(`${import.meta.dir}/given.json`, JSON.stringify(given));
console.log(given.length);
