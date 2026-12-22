// Prints one line per test case of a bun junit report that ran: PASS or FAIL, seconds, and the
// describe path and title.
const xml = await Bun.file(process.argv[2]).text();
const unescape = (text: string) =>
  text
    .replaceAll("&apos;", "'")
    .replaceAll("&quot;", '"')
    .replaceAll("&lt;", "<")
    .replaceAll("&gt;", ">")
    .replaceAll("&amp;", "&");
const counts = { FAIL: 0, PASS: 0 };
for (const match of xml.matchAll(/<testcase ([^>]*?)(\/>|>([\s\S]*?)<\/testcase>)/g)) {
  const attributes = match[1];
  const body = match[3] ?? "";
  if (body.includes("<skipped")) continue;
  const name = unescape(/name="([^"]*)"/.exec(attributes)?.[1] ?? "");
  const describe = unescape(/classname="([^"]*)"/.exec(attributes)?.[1] ?? "");
  const time = /time="([^"]*)"/.exec(attributes)?.[1] ?? "";
  const status = body.includes("<failure") ? "FAIL" : "PASS";
  counts[status] += 1;
  console.log(`${status} ${time}s ${describe === "" ? "" : `${describe} > `}${name}`);
}
console.log(`ran: ${counts.PASS} passed, ${counts.FAIL} failed`);
