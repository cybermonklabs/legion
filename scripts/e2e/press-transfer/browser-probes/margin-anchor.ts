// Standalone probe: when content is inserted above a held, absolutely placed card in
// a scrolled box, does the hold's offset (origin = parent scrollTop sum + region top,
// read in the same task as the insertion, like a layout effect) keep the card still?
const [chromePath, dir, flavour] = process.argv.slice(2);
const port = 9800 + Math.floor(Math.random() * 150);
const proc = Bun.spawn(
  [
    chromePath,
    `--remote-debugging-port=${port}`,
    `--user-data-dir=${dir}/margin-profile-${flavour}`,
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
<aside id=sc style="height:500px;overflow-y:auto;position:relative">
<div style="height:40px">tabs</div>
<section id=asks></section>
<div id=list>
<section id=region style="position:relative;min-height:700px">
<div id=card style="position:absolute;left:0;right:0;top:300px;height:60px"><button>toggle</button></div>
<div style="position:absolute;left:0;right:0;top:500px;height:60px">other</div>
</section>
<section id=discussion><div style="height:80px">discussion 1</div><div style="height:80px">discussion 2</div></section>
<div style="height:900px">rest</div>
</div></aside>
<script>
function origin(region){let s=0;for(let n=region.parentElement;n&&n!==document.documentElement;n=n.parentElement)s+=n.scrollTop;return region.getBoundingClientRect().top+s}
const frames=()=>new Promise(r=>requestAnimationFrame(()=>requestAnimationFrame(r)));
window.trial=async(scroll,mode)=>{
  const sc=document.getElementById('sc'),asks=document.getElementById('asks'),region=document.getElementById('region'),card=document.getElementById('card');
  asks.innerHTML='';card.style.top='300px';sc.scrollTop=scroll;await frames();
  const o0=origin(region),before=card.getBoundingClientRect().top,st0=sc.scrollTop;
  const markTop=300+o0; // base: want = mark - origin, mark fixed outside the box
  asks.innerHTML='<h2 style="height:40px;margin:0">Needs you</h2><div style="height:80px">ask</div>';
  let stAtEffect=null;
  if(mode==='hold'){stAtEffect=sc.scrollTop;const o1=origin(region);card.style.top=(300+o0-o1)+'px';}
  if(mode==='base'){stAtEffect=sc.scrollTop;const o1=origin(region);card.style.top=(markTop-o1)+'px';}
  await frames();
  return {scroll,mode,st0,stAtEffect,stAfter:sc.scrollTop,regionMoved:null,cardMoved:+(card.getBoundingClientRect().top-before).toFixed(2)};
};
</script>`;
await send("Runtime.enable");
await send("Page.navigate", { url: `data:text/html,${encodeURIComponent(html)}` });
await Bun.sleep(800);
const rows: unknown[] = [];
for (const scroll of [0, 200, 420]) {
  for (const mode of ["static", "base", "hold"]) {
    const answer = (await send("Runtime.evaluate", {
      awaitPromise: true,
      expression: `trial(${scroll},${JSON.stringify(mode)})`,
      returnByValue: true,
    })) as { result?: { result?: { value?: unknown } } };
    rows.push(answer.result?.result?.value);
  }
}
console.log(JSON.stringify({ flavour, rows }, null, 1));
ws.close();
proc.kill();
await proc.exited;
