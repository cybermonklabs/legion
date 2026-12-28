// Standalone probe: when content is inserted above a held, absolutely placed card in
// a scrolled box, does the hold's offset (origin = parent scrollTop sum + region top,
// read in the same task as the insertion, like a layout effect) keep the card still?
const [chromePath, dir, flavour] = process.argv.slice(2);
const port = 9800 + Math.floor(Math.random() * 150);
const proc = Bun.spawn(
  [
    chromePath,
    `--remote-debugging-port=${port}`,
    `--user-data-dir=${dir}/anchorctl-profile-${flavour}`,
    "--no-first-run",
    "--no-sandbox",
    ...(flavour === "new" ? ["--headless=new"] : []),
    "about:blank",
  ],
  { stderr: "ignore", stdout: "ignore" }
);
let targets: { type: string; webSocketDebuggerUrl: string }[] = [];
for (let i = 0; i < 100; i++) {
  try {
    targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
    if (targets.some((t) => t.type === "page")) break;
  } catch {}
  await Bun.sleep(100);
}
const target = targets.find((t) => t.type === "page");
if (target === undefined) throw new Error("no page target");
const ws = new WebSocket(target.webSocketDebuggerUrl);
const opened = Promise.withResolvers<void>();
ws.addEventListener("open", () => opened.resolve(), { once: true });
await opened.promise;
let id = 0;
const pending = new Map<number, (value: unknown) => void>();
ws.addEventListener("message", (event) => {
  const message = JSON.parse(String(event.data)) as { id?: number };
  if (message.id !== undefined) pending.get(message.id)?.(message);
});
function send(method: string, params: object = {}): Promise<unknown> {
  const answer = Promise.withResolvers<unknown>();
  const n = ++id;
  pending.set(n, answer.resolve);
  ws.send(JSON.stringify({ id: n, method, params }));
  return answer.promise;
}
const html = `<!doctype html><style>body{margin:0}</style>
<div id=sc style="height:400px;overflow-y:auto;position:relative">
<div id=head style="height:40px">tabs</div><div id=above></div>
<section id=region style="position:relative;min-height:3000px"><div id=flowpad style="height:550px"></div><div id=flowcard style="height:60px">in-flow</div>
<div id=card style="position:absolute;left:0;right:0;top:600px;height:60px">card</div>
<div id=card2 style="position:absolute;left:0;right:0;top:900px;height:60px">card2</div>
</section></div>
<script>
function origin(region){let s=0;for(let n=region.parentElement;n&&n!==document.documentElement;n=n.parentElement)s+=n.scrollTop;return region.getBoundingClientRect().top+s}
const frames=()=>new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
window.trial=async(scroll,hold,anchor)=>{
  const sc=document.getElementById('sc'),above=document.getElementById('above'),region=document.getElementById('region'),card=document.getElementById('card'),card2=document.getElementById('card2');
  sc.style.overflowAnchor=anchor;above.style.height='0px';card.style.top='600px';card2.style.top='900px';sc.scrollTop=scroll;await frames();
  const o0=origin(region),before=card.getBoundingClientRect().top,st0=sc.scrollTop,flowBefore=document.getElementById('flowcard').getBoundingClientRect().top;
  above.style.height='120px';
  let o1=null,stAtEffect=null;
  if(hold){stAtEffect=sc.scrollTop;o1=origin(region);const off=o0-o1;card.style.top=(600+off)+'px';card2.style.top=(900+off)+'px';}
  await frames();
  return {scroll,hold,anchor,st0,stAtEffect,o0,o1,stAfter:sc.scrollTop,cardMoved:+(card.getBoundingClientRect().top-before).toFixed(2),flowMoved:+(document.getElementById('flowcard').getBoundingClientRect().top-flowBefore).toFixed(2)};
};
</script>`;
await send("Runtime.enable");
await send("Page.navigate", { url: `data:text/html,${encodeURIComponent(html)}` });
await Bun.sleep(800);
const rows: unknown[] = [];
for (const anchor of ["auto", "none"]) {
  for (const scroll of [0, 500]) {
    for (const hold of [false, true]) {
      const answer = (await send("Runtime.evaluate", {
        awaitPromise: true,
        expression: `trial(${scroll},${hold},${JSON.stringify(anchor)})`,
        returnByValue: true,
      })) as { result?: { result?: { value?: unknown } } };
      rows.push(answer.result?.result?.value);
    }
  }
}
console.log(JSON.stringify({ flavour, rows }, null, 1));
ws.close();
proc.kill();
await proc.exited;
