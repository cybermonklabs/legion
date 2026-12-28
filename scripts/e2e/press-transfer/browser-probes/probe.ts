// Standalone probe: does a 0 ms timer started at pointerup (then a MessageChannel
// task, as React 19 schedules a DefaultLane render) move the DOM before a touch
// tap's click is hit-tested in Chromium? Not a repository test.
const [chromePath, dir, flavour] = process.argv.slice(2);
const port = 9400 + Math.floor(Math.random() * 400);
const args = [
  `--remote-debugging-port=${port}`,
  `--user-data-dir=${dir}/profile-${flavour}`,
  "--no-first-run",
  "--no-sandbox",
  "--window-size=1280,800",
  ...(flavour === "new" ? ["--headless=new"] : []),
  "about:blank",
];
const proc = Bun.spawn([chromePath, ...args], { stderr: "ignore", stdout: "ignore" });
let targets: { type: string; webSocketDebuggerUrl: string }[] = [];
for (let i = 0; i < 100; i++) {
  try {
    targets = await (await fetch(`http://127.0.0.1:${port}/json/list`)).json();
    if (targets.some((t) => t.type === "page")) break;
  } catch {}
  await Bun.sleep(100);
}
const page = targets.find((t) => t.type === "page");
if (!page) throw new Error("no page target");
const ws = new WebSocket(page.webSocketDebuggerUrl);
await new Promise((r) => ws.addEventListener("open", r, { once: true }));
let id = 0;
const pending = new Map<number, (v: any) => void>();
ws.addEventListener("message", (e) => {
  const msg = JSON.parse(String(e.data));
  if (msg.id !== undefined) pending.get(msg.id)?.(msg);
});
const send = (method: string, params: object = {}) =>
  new Promise<any>((resolve) => {
    const n = ++id;
    pending.set(n, resolve);
    ws.send(JSON.stringify({ id: n, method, params }));
  });
const evaluate = async (expression: string) =>
  (await send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true })).result
    ?.result?.value;

const html = `<!doctype html><meta name=viewport content="width=device-width">
<style>body{margin:0}#box{position:relative;height:700px}#b{position:absolute;left:20px;top:20px;width:200px;height:60px}</style>
<div id=box><button id=b>Toggle</button></div>
<script>
window.log=[];let mode='mc';window.setMode=m=>{mode=m};
window.reset=()=>{log=[];document.getElementById('b').style.top='20px'};
const t=()=>+performance.now().toFixed(3);
const b=document.getElementById('b');
for (const type of ['pointerdown','pointerup','touchend','mousedown','mouseup','click'])
  window.addEventListener(type,e=>log.push([type,e.target.id||e.target.nodeName,t()]),true);
window.addEventListener('pointerup',()=>{
  if(mode==='none')return;
  setTimeout(()=>{
    log.push(['timer','',t()]);
    const move=()=>{if(mode==='mc-busy'){const s=performance.now();while(performance.now()-s<3){}}
      b.style.top='300px';void b.getBoundingClientRect();log.push(['moved','',t()])};
    if(mode==='sync')move();
    else queueMicrotask(()=>{const c=new MessageChannel();c.port1.onmessage=move;c.port2.postMessage(0)});
  },0);
},true);
</script>`;
await send("Page.enable");
await send("Runtime.enable");
await send("Page.navigate", { url: `data:text/html,${encodeURIComponent(html)}` });
await Bun.sleep(800);
await send("Emulation.setTouchEmulationEnabled", { enabled: true, maxTouchPoints: 1 });
const results: Record<string, { clickOnButton: number; clickElsewhere: number; noClick: number; sample?: unknown }> = {};
const runs = Number(process.env.RUNS ?? 20);
for (const input of ["touch", "mouse"]) {
  for (const mode of ["none", "sync", "mc", "mc-busy"]) {
    const key = `${input}/${mode}`;
    results[key] = { clickElsewhere: 0, clickOnButton: 0, noClick: 0 };
    for (let i = 0; i < runs; i++) {
      await evaluate(`setMode(${JSON.stringify(mode)});reset();`);
      await Bun.sleep(50);
      if (input === "touch") {
        await send("Input.dispatchTouchEvent", { touchPoints: [{ id: 1, x: 120, y: 50 }], type: "touchStart" });
        await send("Input.dispatchTouchEvent", { touchPoints: [], type: "touchEnd" });
      } else {
        await send("Input.dispatchMouseEvent", { type: "mouseMoved", x: 120, y: 50 });
        await send("Input.dispatchMouseEvent", { button: "left", clickCount: 1, type: "mousePressed", x: 120, y: 50 });
        await send("Input.dispatchMouseEvent", { button: "left", clickCount: 1, type: "mouseReleased", x: 120, y: 50 });
      }
      await Bun.sleep(300);
      const log = (await evaluate("JSON.stringify(log)")) as string;
      const entries = JSON.parse(log) as [string, string, number][];
      const click = entries.find(([type]) => type === "click");
      if (click === undefined) results[key].noClick++;
      else if (click[1] === "b") results[key].clickOnButton++;
      else results[key].clickElsewhere++;
      if (i === 0) results[key].sample = entries;
    }
  }
}
console.log(JSON.stringify({ flavour, version: (await send("Browser.getVersion")).result, results }, null, 1));
ws.close();
proc.kill();
await proc.exited;
