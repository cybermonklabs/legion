import {createRequire} from 'node:module';
import {execFileSync} from 'node:child_process';
let judged=0;
const [part,shots,key='ACME',onlySize='',block='']=process.argv.slice(2);
const runs=name=>!block||block===name;
const problems=[];
const require=createRequire(process.env.ASKS_ROOT??'/legion/scratch/tmp/i9504/people/wt/packages/dispatch/package.json');
const {chromium,webkit}=require('@playwright/test');
const engine=process.env.ASKS_ENGINE??'';
const base=process.env.ANY_BASE??'http://127.0.0.1:24230';
const say=(what,value)=>console.log('PAGE|'+part+'|'+what+'|'+(typeof value==='string'?value:JSON.stringify(value)));
const call=async(who,method,path,body)=>{const began=Date.now();const answer=await fetch(base+path,{method,headers:{'X-Dispatch-User':who,'Content-Type':'application/json',Origin:base},body:body&&JSON.stringify(body)});return {status:answer.status,ms:Date.now()-began,text:(await answer.text()).slice(0,260)}};
const olga='olga@example.com',mia='mia@example.com',ada='ada@example.com';
const access=key=>`/api/v2/projects/${key}/access`;
const browser=engine==='webkit'?await webkit.launch({headless:true}):await chromium.launch(process.env.ASKS_REMOTE?{headless:true,args:['--no-sandbox','--disable-dev-shm-usage','--disable-gpu','--disable-features=LocalNetworkAccessChecks,LocalNetworkAccessChecksWebSockets,BlockInsecurePrivateNetworkRequests']}:{executablePath:'/legion/scratch/tmp/i9504/people/pwb/chromium-1248/chrome-linux64/chrome',headless:true,args:['--no-sandbox','--disable-dev-shm-usage','--no-zygote','--single-process','--disable-gpu','--disable-features=LocalNetworkAccessChecks,LocalNetworkAccessChecksWebSockets,BlockInsecurePrivateNetworkRequests'],env:{...process.env,LD_PRELOAD:'/legion/scratch/tmp/t9504-people-UTVpoD/chromium-netlink.so'}});
try{
const want=(what,ok,value)=>{judged++;if(!ok)problems.push(what);console.log('ASKS|'+(ok?'GOOD':'BAD')+'|'+part+'|'+what+'|'+JSON.stringify(value))};
const note=(what,value)=>console.log('ASKS|NOTE|'+part+'|'+what+'|'+JSON.stringify(value));
const server=async()=>JSON.parse((await (await fetch(base+access(key),{headers:{'X-Dispatch-User':ada}})).text())).visibility;
const set=async visibility=>{const a=await call(ada,'PUT',access(key),{visibility});if(a.status!==200&&!(part==='behind'))note('the administrator sets '+visibility,a)};
const sleep=ms=>new Promise(done=>setTimeout(done,ms));
const sizes=[{name:'1440',phone:false,options:{viewport:{width:1440,height:900}}},{name:'390',phone:true,options:{viewport:{width:390,height:844},hasTouch:true,isMobile:true,deviceScaleFactor:2}}];
for(const size of sizes.filter(one=>!onlySize||one.name===onlySize)){
  const context=await browser.newContext({...size.options,extraHTTPHeaders:{'X-Dispatch-User':olga}});
  const page=await context.newPage();
  let sent=[];const began=Date.now();
  page.on('request',r=>{sent.push({at:Date.now()-began,method:r.method(),path:new URL(r.url()).pathname,body:r.method()==='PUT'?r.postData():undefined})});
  page.on('response',r=>{if(r.request().method()==='PUT')sent.push({at:Date.now()-began,answer:r.status(),path:new URL(r.url()).pathname})});
  const writes=()=>sent.filter(one=>one.answer!==undefined||one.method!=='GET');
  const sw=()=>page.getByRole('switch',{name:'Private project',includeHidden:true});
  const dialog=()=>page.locator('[role=dialog],[role=alertdialog],dialog[open]');
  const shot=name=>page.screenshot({path:`${shots}/asks-${part}-${engine?engine+'-':''}${size.name}-${name}.png`});
  const open=async()=>{await page.goto(`${base}/projects/${key}/access`);await sw().waitFor({timeout:30000});await sleep(800);sent=[]};
  const spot=async()=>{await sw().scrollIntoViewIfNeeded();const b=await sw().boundingBox();return{x:b.x+b.width/2,y:b.y+b.height/2,box:b}};
  const press=async at=>size.phone?page.touchscreen.tap(at.x,at.y):page.mouse.click(at.x,at.y);
  const state=async()=>({checked:await sw().getAttribute('aria-checked'),disabled:await sw().isDisabled(),visibility:(await page.getByText(/^Visibility: /).allInnerTexts()).join('|'),dialogs:await dialog().count(),alerts:await page.getByRole('alert').allInnerTexts(),focus:await page.evaluate(()=>{const a=document.activeElement;return a?`${a.tagName.toLowerCase()} ${a.getAttribute('role')??''} ${a.getAttribute('aria-label')??(a.textContent??'').trim().slice(0,40)}`:'none'})});
  const answered=()=>page.waitForResponse(r=>r.request().method()==='PUT'&&r.url().includes('/access'),{timeout:30000});
  const leave=async()=>{if(await dialog().count()){await page.keyboard.press('Escape');await sleep(300)}};
  const n=what=>`${engine?engine+' ':''}${size.name}: ${what}`;
  const D=process.env.ANY_PERSON??'dora@example.com',E='eve@example.com',free=key+'R';
  const link='https://cybermonklabs.github.io/legion/dispatch/private-projects/';
  const question=p=>`This project's Legion daemon signs in for ${p}. Add them to the list and make the project private?`;
  const text=p=>(p??page).evaluate(()=>document.body.innerText.replace(/\s+/g,' '));
  const lines=p=>(p??page).evaluate(()=>document.body.innerText.split('\n').map(l=>l.trim()).filter(Boolean));
  const list=async k=>JSON.parse((await (await fetch(base+access(k??key),{headers:{'X-Dispatch-User':ada}})).text())).people;
  const put=(p,on)=>call(olga,on?'PUT':'DELETE',`${access(key)}/persons/${p}`);
  const fresh=async()=>{await set('public');await put(D,false);await open()};
  const asked=async()=>{for(let i=0;i<50&&!await dialog().count();i++)await sleep(200);await sleep(500);return await dialog().count()===1};
  const words=async()=>(await dialog().allInnerTexts()).join('|').replace(/\s+/g,' ');
  const settled=async()=>{await sleep(600);for(let i=0;i<75&&await sw().isDisabled();i++)await sleep(200);await sleep(700)};
  const button=name=>dialog().getByRole('button',{name,exact:true});
  const hit=async b=>size.phone?b.tap():b.click();
  const now=async()=>({server:await server(),listed:(await list()).filter(p=>p.toLowerCase()===D).length,...await state()});
  const untouched=s=>s.server==='public'&&s.listed===0&&s.checked==='false'&&s.visibility==='Visibility: Public';
  const fits=()=>page.evaluate(()=>({page:document.documentElement.scrollWidth,window:innerWidth}));
  const puts=()=>writes().filter(o=>o.method==='PUT').map(o=>o.body);
  if(part==='any'){
    await put(mia,true);await fresh();
    console.log('ASKS|TEXT|'+part+'|'+n('the owner, before the press')+'|'+JSON.stringify(await lines()));
    const a=page.getByRole('link',{name:'What others can still see'});
    const at=await spot(),box=await a.count()?await a.first().boundingBox():null;
    want(n("one link 'What others can still see' stands under the switch, with the address of the documentation page"),await a.count()===1&&await a.first().getAttribute('href')===link&&!!box&&box.y>=at.box.y,{count:await a.count(),href:await a.count()?await a.first().getAttribute('href'):null,target:await a.count()?await a.first().getAttribute('target'):null,box,switch:at.box});await shot('1-before');
    for(const [who,may] of [[mia,false],[ada,true]]){
      const c2=await browser.newContext({...size.options,extraHTTPHeaders:{'X-Dispatch-User':who}}),p2=await c2.newPage();await p2.goto(`${base}/projects/${key}/access`);await p2.getByText(/^Visibility: /).first().waitFor({timeout:30000}).catch(()=>{});await sleep(1000);
      const s2=p2.getByRole('switch',{name:'Private project'}),count=await p2.getByRole('link',{name:'What others can still see'}).count(),on=await s2.count()?!await s2.isDisabled():false;
      console.log('ASKS|TEXT|'+part+'|'+n(`${who}, before the press`)+'|'+JSON.stringify(await lines(p2)));
      want(n(`${who} ${may?'may press the switch and has':'is on the list, may not press the switch and does not have'} the link`),count===(may?1:0)&&on===may,{link:count,switch:await s2.count(),enabled:on});await c2.close();
    }
    sent=[];await press(at);let open1=await asked(),s=await now(),t=await words();
    want(n('the press opens the question with the address of the missing person'),open1&&t.includes(question(D))&&await button('Add and make private').count()===1&&await button('Cancel').count()===1,{words:t,...s,writes:writes()});
    want(n('while it asks, the project is public, the switch is off and the person is not on the list'),untouched(s),s);await shot('2-question');
    const w=await fits();want(n('the page does not scroll sideways with the question open'),w.page<=w.window,w);
    if(open1){const b=await button('Add and make private').boundingBox(),d=await dialog().boundingBox();note(n('where the button lies'),{switch:at.box,button:b,dialog:d,over:at.x>=b.x&&at.x<=b.x+b.width&&at.y>=b.y&&at.y<=b.y+b.height})}
    const closes=async(what,how)=>{if(!await dialog().count()){await press(await spot());await asked()}const was=await dialog().count()===1;if(was)await how();await sleep(900);const s=await now();want(n(`${what} closes the question, the project stays public and the focus is back on the switch`),was&&s.dialogs===0&&untouched(s)&&s.focus.includes('switch'),{was,...s})};
    await closes('Escape',()=>page.keyboard.press('Escape'));
    await closes("'Cancel'",()=>hit(button('Cancel')));
    for(const gap of [0,60,150,300,600]){await fresh();const at=await spot();await press(at);if(gap)await sleep(gap);await press(at);await sleep(1800);const s=await now();want(n(`two presses ${gap} ms apart leave the question open and the project public`),s.dialogs===1&&untouched(s),{...s,writes:writes()});await leave()}
    for(const gap of [0,30,120,400]){await fresh();const at=await spot();const got=answered().catch(()=>null);await press(at);await got;if(gap)await sleep(gap);await press(at);await sleep(1500);const s=await now();want(n(`a second press ${gap} ms after the answer leaves the question open and the project public`),s.dialogs===1&&untouched(s),{...s,writes:writes()});await leave()}
    if(!size.phone)for(const k of ['Enter',' '])for(const gap of [0,150,600]){await fresh();await sw().focus();await page.keyboard.press(k);if(gap)await sleep(gap);await page.keyboard.press(k);await sleep(1500);const s=await now();want(n(`beyond the check: ${k===' '?'Space':k} twice, ${gap} ms apart, adds nobody and leaves the project public`),untouched(s),{...s,writes:writes()});await leave()}
    if(!size.phone)for(const k of ['Enter',' ']){await fresh();await sw().focus();for(let i=0;i<7;i++){await page.keyboard.down(k);await sleep(i?40:500)}await page.keyboard.up(k);await sleep(1500);const s=await now();want(n(`beyond the check: ${k===' '?'Space':k} held down adds nobody and leaves the project public`),untouched(s),{...s,writes:writes()});await leave()}
    await fresh();await press(await spot());await asked();sent=[];
    if(await button('Add and make private').count()){const got=answered();await hit(button('Add and make private'));await got.catch(()=>{});await settled()}
    s=await now();t=await text();const sends=puts();
    want(n("'Add and make private' ends with the page showing the project private and the person on the list"),s.server==='private'&&s.listed===1&&s.checked==='true'&&s.visibility==='Visibility: Private'&&s.dialogs===0&&t.includes(D),{...s,shown:t.includes(D),sends});await shot('3-private');
    want(n('it sends one change, with the consent for that person'),sends.length===1&&JSON.parse(sends[0]??'{}').add_daemon_person===D&&JSON.parse(sends[0]??'{}').visibility==='private',{sends});
    for(const gap of [60,250]){await fresh();await press(await spot());const ok=await asked();sent=[];if(ok){const b=await button('Add and make private').boundingBox(),m={x:b.x+b.width/2,y:b.y+b.height/2};await press(m);await sleep(gap);await press(m);await settled()}const s=await now();want(n(`beyond the check: 'Add and make private' pressed twice, ${gap} ms apart, ends private with the person on the list once`),ok&&s.server==='private'&&s.listed===1,{...s,writes:writes()});await leave()}
    await set('public');await put(D,true);await open();await press(await spot());await settled();s=await now();want(n('with the person on the list one press makes it private and asks nothing'),s.server==='private'&&s.dialogs===0&&s.checked==='true',s);
    for(const [what,status,code,error] of [['the list is full',409,'ACCESS_LIST_FULL','an access list names at most 500 people and groups'],['the database does not answer',503,'UNAVAILABLE','The database does not answer.']]){
      await fresh();await press(await spot());const ok=await asked();
      const refuse=route=>route.request().method()==='PUT'?route.fulfill({status,contentType:'application/problem+json',body:JSON.stringify({status,detail:error,error,code})}):route.continue();await page.route('**'+access(key),refuse);
      if(ok)await hit(button('Add and make private'));await sleep(status===503?7000:2000);const s=await now();await page.unroute('**'+access(key),refuse);
      const saving=/Saving/.test(await text());
      if(status!==503)want(n(`beyond the check: '${what}' in answer to 'Add and make private': the page stays on Public and says so`),ok&&untouched(s)&&(s.alerts.length>0||s.dialogs>0),{...s,words:await words()});
      else{note(n('7 s after the database stopped answering the page shows'),{saving,...s});let e;for(let i=0;i<60;i++){await sleep(500);e=await now();if(e.alerts.length||(e.server==='private'&&!e.disabled))break}
        want(n(`beyond the check: '${what}' for 7 s in answer to 'Add and make private': nothing changes meanwhile, and the same press then makes it private with the person on the list once`),ok&&untouched(s)&&e.server==='private'&&e.listed===1&&e.checked==='true'&&e.alerts.length===0,{while:s,after:e})}
      await shot('4-'+code);await leave();
    }
    {let lost=0;const drop=async route=>{if(route.request().method()!=='PUT'||lost)return route.continue();lost++;await route.fetch().catch(()=>{});await route.abort('connectionreset')};
      const either=async()=>{for(let i=0;i<120&&!await dialog().count()&&!(await state()).alerts.length;i++)await sleep(500);await sleep(500)};
      await fresh();await page.route('**'+access(key),drop);await press(await spot());await either();const s=await now(),t=await words();
      want(n('beyond the check: the answer that names the person is lost on its way: the page asks the question all the same, with the address'),lost===1&&s.dialogs===1&&t.includes(question(D))&&untouched(s),{lost,words:t,...s,writes:writes()});
      if(s.dialogs){lost=0;sent=[];await hit(button('Add and make private'));let e;for(let i=0;i<80;i++){await sleep(500);e=await now();if(e.alerts.length||e.dialogs||(e.server==='private'&&!e.disabled&&e.checked==='true'))break}
        want(n("beyond the check: the answer to 'Add and make private' is lost on its way: the page shows the project private and the person on the list once"),lost===1&&e.server==='private'&&e.listed===1&&e.checked==='true'&&e.alerts.length===0&&e.dialogs===0,{lost,...e,writes:writes()})}
      await page.unroute('**'+access(key),drop);await leave()}
    await fresh();await press(await spot());const ok=await asked();
    execFileSync(process.execPath,[process.env.DAEMON_TOOL,'signin',process.env.DAEMON_KEY,base,key,E]);sent=[];
    if(ok)await hit(button('Add and make private'));await sleep(2500);s=await now();t=await words();
    want(n('beyond the check: the daemon signs in for another person while the page asks: nothing changes, and the page names the other one'),ok&&s.server==='public'&&s.listed===0&&!(await list()).includes(E)&&((t+' '+s.alerts.join(' ')).includes(E)),{...s,words:t,writes:writes()});await shot('5-other-person');await leave();
    execFileSync(process.execPath,[process.env.DAEMON_TOOL,'signin',process.env.DAEMON_KEY,base,key,D]);
    await call(ada,'PUT',access(free),{visibility:'public'});await page.goto(`${base}/projects/${free}/access`);await sw().waitFor({timeout:30000});await sleep(800);sent=[];await press(await spot());let question1=0;for(let i=0;i<12;i++){question1=Math.max(question1,await dialog().count());await sleep(200)}
    await settled();question1=Math.max(question1,await dialog().count());
    const r={visibility:JSON.parse((await (await fetch(base+access(free),{headers:{'X-Dispatch-User':ada}})).text())).visibility,...await state()};want(n('a project that never had a daemon: one press makes it private and no question opens'),r.visibility&&r.checked==='true'&&question1===0&&/"visibility":"private"/.test(JSON.stringify(puts().map(b=>JSON.parse(b))))&&JSON.parse((await (await fetch(base+access(free),{headers:{'X-Dispatch-User':ada}})).text())).visibility==='private',{question:question1,...r,writes:writes()});
    await call(ada,'PUT',access(free),{visibility:'public'});await set('public');await put(D,false);
  }
  if(part==='silent'||part==='both'){
    const store='Its session database has not confirmed yet that it is closed to others.',envoy="Envoy has not confirmed yet that it holds the project's messages back.",whole='The project is private in Dispatch. '+store+' It keeps trying.';
    await set('public');await put(D,part==='both');await open();sent=[];const began=Date.now();await press(await spot());
    if(part==='silent'){const ok=await asked();want(n('the press opens the question first'),ok,{words:await words()});if(ok)await hit(button('Add and make private'))}
    await sleep(3000);note(n('3 seconds into the wait'),{saving:(await text()).match(/Saving[^.]{0,40}/)?.[0]??null,...await now()});
    for(let i=0;i<60&&!(await state()).alerts.length;i++)await sleep(500);const took=Date.now()-began;await sleep(700);
    const s=await now(),t=(await state()).alerts.join(' ').replace(/\s+/g,' ');
    want(n(part==='silent'?'(e) the page shows the sentence about the session database and not the one about Envoy':"(e) the page shows both sentences"),part==='silent'?t.includes(whole)&&!t.includes(envoy):t.includes(store)&&t.includes(envoy),{took,...s,writes:writes()});
    want(n('(e) the page shows the project as private, with the person on the list'),s.server==='private'&&s.listed===1&&s.checked==='true'&&s.visibility==='Visibility: Private'&&!s.disabled,s);
    const w=await fits();want(n('the page does not scroll sideways with that message'),w.page<=w.window,w);await shot('7-'+part);
    await open();const after=await text();want(n('a new load of the page shows the message no more'),!after.includes('has not confirmed yet'),{found:after.match(/.{0,40}has not confirmed yet.{0,40}/)?.[0]??null});
    await set('public');await put(D,false);
  }
  if(part==='store'){
    const confirm=()=>{try{return execFileSync(process.execPath,[process.env.DAEMON_TOOL,'confirm',process.env.DAEMON_KEY,base,key]).toString().trim()}catch(error){return 'FAILED '+String(error.stdout??error)}};
    const unsure=async()=>(await state()).alerts.join(' ').replace(/\s+/g,' ');
    const done=async limit=>{const from=Date.now();while(Date.now()-from<limit){const a=await state();if(a.alerts.length||(a.checked==='true'&&!a.disabled&&!/Saving/.test(await text())))return Date.now()-from;await sleep(150)}return -1};
    for(const after of [6000,16500]){
      await fresh();await press(await spot());const ok=await asked();sent=[];const began=Date.now();if(ok)await hit(button('Add and make private'));
      await sleep(after-(Date.now()-began));const before=await now(),saving=/Saving/.test(await text());
      want(n(`(d) ${after/1000} s into the wait, with no confirmation yet, the page shows no message and no end of the wait`),ok&&before.alerts.length===0&&before.dialogs===0&&(before.disabled||saving||before.checked==='false'),{saving,...before,writes:writes()});
      const said=confirm(),took=await done(12000);await sleep(500);const s=await now();
      want(n(`(d) the session database confirms ${after/1000} s after the press: the page shows the project as private, the person on the list, and no message`),said.includes('|200 ')&&took>=0&&s.server==='private'&&s.listed===1&&s.checked==='true'&&s.visibility==='Visibility: Private'&&s.alerts.length===0&&s.dialogs===0,{said,took,...s,writes:writes()});
    }
    await set('public');await put(D,true);await open();sent=[];const began=Date.now();await press(await spot());
    for(let i=0;i<80&&!(await state()).alerts.length;i++)await sleep(400);const came=Date.now()-began,first=await unsure();
    want(n('(d) no confirmation within 20 s: the page shows the sentence about the session database'),first.includes('The project is private in Dispatch. Its session database has not confirmed yet that it is closed to others. It keeps trying.')&&!first.includes('Envoy'),{came,first,...await now(),writes:writes()});
    const said=confirm();await sleep(4000);note(n('(d) 4 s after a late confirmation the page shows'),{said,alerts:await unsure()});
    await open();const s=await now();want(n('(d) after the late confirmation a new load shows the project as private and no message'),said.includes('|200 ')&&s.server==='private'&&s.checked==='true'&&s.alerts.length===0,{said,...s});
    await call(ada,'PUT',access(free),{visibility:'public'});await page.goto(`${base}/projects/${free}/access`);await sw().waitFor({timeout:30000});await sleep(800);sent=[];const from=Date.now();await press(await spot());let q=0;for(let i=0;i<10;i++){q=Math.max(q,await dialog().count());await sleep(150)}
    await done(25000);const spent=Date.now()-from,f=await state();want(n('(d) a project that never had a daemon waits for no session database: private within 12 s, no question, no message'),spent<12000&&q===0&&f.checked==='true'&&f.visibility==='Visibility: Private'&&f.alerts.length===0,{spent,...f,writes:writes()});
    await call(ada,'PUT',access(free),{visibility:'public'});await set('public');await put(D,false);
  }
  if(part==='stays'){
    const issue=key+'-1',see=async(who,path)=>{const c2=await browser.newContext({...size.options,extraHTTPHeaders:{'X-Dispatch-User':who}}),p2=await c2.newPage();await p2.goto(base+path);await sleep(3500);const all=await lines(p2);await c2.close();return all.join(' | ')};
    await open();const s=await now();want(n('the project that was private before the new build is still private, and its owner sees the switch on'),s.server==='private'&&s.checked==='true'&&s.visibility==='Visibility: Private'&&s.alerts.length===0,s);await shot('8-stays'+(process.env.ANY_MODE??''));
    for(const [who,sees] of [[olga,true],[mia,true],['noa@example.com',false]]){
      const shown=await see(who,`/issues/${issue}`),api=await call(who,'GET',`/api/v1/issues/${issue}`),title=`Kept closed in ${key}`;
      want(n(`${who} ${sees?'goes on reading':'still cannot read'} the issue ${issue}`),api.status===(sees?200:404)&&shown.includes(title)===sees,{api:api.status,text:sees?'':api.text,shown:shown.slice(0,500)});
    }
    sent=[];await press(await spot());const ok=await asked(),w=await words();want(n('a press on it asks whether to make it public'),ok&&/public/i.test(w),{w,writes:writes()});await leave();
  }
  if(part==='static'){
    const today='This project cannot be made private yet. It is still public.';
    await open();await press(await spot());let opened=0;for(let i=0;i<15;i++){opened=Math.max(opened,await dialog().count());await sleep(200)}
    const s=await now();want(n(({set:'an empty setting',unnamed:'a setting that names other projects'}[process.env.ANY_MODE]??'(c) a static user')+": the press opens no question and ends with today's words"),opened===0&&s.alerts.join(' ').includes(today),{opened,...s,writes:writes()});
    want(n(({set:'an empty setting',unnamed:'a setting that names other projects'}[process.env.ANY_MODE]??'(c) a static user')+': the switch is off, the project public and the person not on the list'),untouched(s),s);await shot('6-static');
  }
  await context.close();
}

}catch(error){console.log('ASKS|BROKEN|'+part+'|'+String(error.stack??error).slice(0,900));problems.push('broken')}
finally{await browser.close()}
process.exitCode=problems.includes('broken')?75:0;
if(!judged){console.log('ASKS|BROKEN|'+part+'|no row was judged in block '+block);process.exitCode=75}
console.log('ASKS|END|'+part+'|'+problems.length+' bad: '+problems.join(' ; '));
