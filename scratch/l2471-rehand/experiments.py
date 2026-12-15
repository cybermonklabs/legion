# LINUX-2471 E6 driver: real `legion claude-bridge` at the product head, the scratch candidate fence
# (tap.py) as the bridge's argv[0], real Claude Code under it, and a stand-in Messages provider on
# 127.0.0.1 that records every request. Deliveries enter through the bridge's real inbox socket.
import os,sys,json,time,pathlib,uuid,threading,subprocess,socket,http.server,hashlib,traceback,tempfile,shutil
ROOT=pathlib.Path(os.environ['E6_ROOT']);ROOT.mkdir(parents=True,exist_ok=True)
TOOLS=pathlib.Path(os.environ['E6_TOOLS']);NOW=time.monotonic;MU=threading.RLock()
HEAD='fa459724a0a2e36c2a04b56a2ce91ea1ba2c5e4f'
# legion: the product head's build; legion-e6hold: the same head with the scratch e6-bridge-hold patch.
BRIDGE=os.environ.get('E6_BRIDGE','legion');VARIANT='product' if BRIDGE=='legion' else 'hold'
def dump(p,x):p.write_text(json.dumps(x,indent=2)+'\n')
def append(p,x):
 with MU:
  with p.open('a') as f:f.write(json.dumps(dict(mono=NOW(),wall=time.time(),**x))+'\n')
def rows(p):
 out=[]
 try:
  for x in p.read_text().splitlines():
   try:out.append(json.loads(x))
   except ValueError:pass
 except FileNotFoundError:pass
 return out
class Provider(http.server.BaseHTTPRequestHandler):
 protocol_version='HTTP/1.1'
 def log_message(self,*args):pass
 def do_GET(self):
  body=b'{"data":[]}';self.send_response(200);self.send_header('Content-Length',str(len(body)));self.end_headers();self.wfile.write(body)
 def do_POST(self):
  b=json.loads(self.rfile.read(int(self.headers.get('content-length',0))) or '{}');c=self.server.case
  append(c.d/'requests.jsonl',{'path':self.path,'body':b})
  if 'count_tokens' in self.path:
   body=b'{"input_tokens":100}';self.send_response(200);self.send_header('Content-Length',str(len(body)));self.end_headers();self.wfile.write(body);return
  msgs=b.get('messages',[]);last=json.dumps(msgs[-1].get('content','')) if msgs else '';alltext=json.dumps(msgs)
  content=[{'type':'text','text':'E6_ACK'}];reason='end_turn'
  child='E6_CHILD_WORK' in json.dumps(msgs[:1]) and 'E6_START_AGENT' not in alltext
  if child:
   c.child_started.set();append(c.d/'events.jsonl',{'event':'child_request','seconds':c.seconds});time.sleep(c.seconds);content=[{'type':'text','text':'E6_AGENT_COMPLETED'}]
  elif 'E6_START_BG' in last and 'tool_result' not in last:
   content=[{'type':'tool_use','id':'toolu_'+uuid.uuid4().hex,'name':'Bash','input':{'command':f'sleep {c.seconds}; printf E6_BG_COMPLETED','description':'E6 background completion witness','run_in_background':True}}];reason='tool_use'
  elif 'E6_START_AGENT' in last and 'tool_result' not in last:
   names=[t.get('name') for t in b.get('tools',[])];name='Agent' if 'Agent' in names else 'Task' if 'Task' in names else None
   dump(c.d/'tool-names.json',names)
   if name:content=[{'type':'tool_use','id':'toolu_'+uuid.uuid4().hex,'name':name,'input':{'description':'E6 completion witness','prompt':'E6_CHILD_WORK. Reply with the completion marker.','subagent_type':'general-purpose','run_in_background':True}}];reason='tool_use'
   else:content=[{'type':'text','text':'E6_AGENT_TOOL_UNAVAILABLE'}]
  elif 'E6_SLOW' in last and 'tool_result' not in last:time.sleep(c.slow)
  else:time.sleep(.02)
  mid='msg_'+uuid.uuid4().hex;model=b.get('model','claude-sonnet-4-5')
  try:
   if not b.get('stream'):
    body=json.dumps({'id':mid,'type':'message','role':'assistant','model':model,'content':content,'stop_reason':reason,'stop_sequence':None,'usage':{'input_tokens':100,'output_tokens':10}}).encode()
    self.send_response(200);self.send_header('Content-Type','application/json');self.send_header('Content-Length',str(len(body)));self.end_headers();self.wfile.write(body);return
   events=[('message_start',{'type':'message_start','message':{'id':mid,'type':'message','role':'assistant','model':model,'content':[],'stop_reason':None,'stop_sequence':None,'usage':{'input_tokens':100,'output_tokens':0}}})]
   for i,block in enumerate(content):
    start={'type':'text','text':''} if block['type']=='text' else dict(block,input={})
    delta={'type':'text_delta','text':block['text']} if block['type']=='text' else {'type':'input_json_delta','partial_json':json.dumps(block['input'])}
    events.extend([('content_block_start',{'type':'content_block_start','index':i,'content_block':start}),('content_block_delta',{'type':'content_block_delta','index':i,'delta':delta}),('content_block_stop',{'type':'content_block_stop','index':i})])
   events.extend([('message_delta',{'type':'message_delta','delta':{'stop_reason':reason,'stop_sequence':None},'usage':{'output_tokens':10}}),('message_stop',{'type':'message_stop'})])
   body=b''.join(('event: '+e+'\ndata: '+json.dumps(d)+'\n\n').encode() for e,d in events)
   self.send_response(200);self.send_header('Content-Type','text/event-stream');self.send_header('Content-Length',str(len(body)));self.end_headers();self.wfile.write(body);self.wfile.flush()
  except (BrokenPipeError,ConnectionResetError):pass
def plugin():
 root=TOOLS/'e6-plugin';(root/'.claude-plugin').mkdir(parents=True,exist_ok=True);(root/'hooks').mkdir(exist_ok=True)
 dump(root/'.claude-plugin'/'plugin.json',{'name':'e6-hooks','version':'0.0.0','description':'E6 hook-output witness'})
 cmd={'type':'command','command':'python3 '+str(TOOLS/'hook.py')}
 dump(root/'hooks'/'hooks.json',{'hooks':{'SessionStart':[{'hooks':[cmd]}],'UserPromptSubmit':[{'hooks':[cmd]}]}})
 return root
class Case:
 def __init__(self,name,version,seconds=6,slow=2.2,mode='bypassPermissions'):
  self.name=name;self.version=version;self.seconds=seconds;self.slow=slow;self.d=ROOT/name;self.d.mkdir();self.sid=str(uuid.uuid4());self.child_started=threading.Event();self.deliveries=[];self.answers=[];self.errors=[];self.attempts={}
  for n in ['config','home','cwd']:(self.d/n).mkdir()
  # The inbox socket goes under TMPDIR, and Linux bounds a socket path at 107 bytes.
  self.tmp=pathlib.Path(tempfile.mkdtemp(prefix='e6-',dir=os.environ.get('TMPDIR','/work/tmp')))
  self.server=http.server.ThreadingHTTPServer(('127.0.0.1',0),Provider);self.server.daemon_threads=True;self.server.case=self;threading.Thread(target=self.server.serve_forever,daemon=True).start()
  dump(self.d/'mcp.json',{'mcpServers':{}})
  (self.d/'prompt.txt').write_text('E6_APPEND_SYSTEM_CONTEXT. Local process experiment. Follow the stand-in provider.\n')
  binary=TOOLS/('claude-'+version)
  self.env={'PATH':os.environ['PATH'],'SHELL':'/bin/bash','TERM':'dumb','HOME':str(self.d/'home'),'TMPDIR':str(self.tmp),'CLAUDE_CONFIG_DIR':str(self.d/'config'),'CLAUDE_CODE_DISABLE_CRON':'1','CLAUDE_CODE_RESUME_INTERRUPTED_TURN':'0','E6_DIR':str(self.d),'LEGION_ROLE':'implementer','LEGION_ISSUE':'LINUX-2471','ANTHROPIC_API_KEY':'DUMMY_LOCAL_ONLY','ANTHROPIC_BASE_URL':f'http://127.0.0.1:{self.server.server_address[1]}','CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC':'1'}
  args=[str(TOOLS/BRIDGE),'claude-bridge','--',str(TOOLS/'tap.py'),str(binary),'-p','--input-format','stream-json','--output-format','stream-json','--verbose','--replay-user-messages','--thinking-display','summarized','--permission-mode',mode,'--strict-mcp-config','--mcp-config',str(self.d/'mcp.json'),'--plugin-dir',str(plugin()),'--model','claude-sonnet-4-5','--session-id',self.sid,'--append-system-prompt-file',str(self.d/'prompt.txt')]
  dump(self.d/'launch.json',{'argv':args,'env':self.env,'session':self.sid,'head':HEAD,'bridge':BRIDGE,'variant':VARIANT,'native_sha256':hashlib.sha256(binary.read_bytes()).hexdigest(),'legion_sha256':hashlib.sha256((TOOLS/BRIDGE).read_bytes()).hexdigest(),'tap_sha256':hashlib.sha256((TOOLS/'tap.py').read_bytes()).hexdigest(),'hook_sha256':hashlib.sha256((TOOLS/'hook.py').read_bytes()).hexdigest(),'driver_sha256':hashlib.sha256(pathlib.Path(__file__).read_bytes()).hexdigest()})
  self.out=(self.d/'bridge.stdout.jsonl').open('wb');self.err=(self.d/'bridge.stderr.log').open('wb')
  self.p=subprocess.Popen(args,stdin=subprocess.PIPE,stdout=self.out,stderr=self.err,cwd=self.d/'cwd',env=self.env,start_new_session=True)
  self.event('bridge_spawned',pid=self.p.pid)
  self.until(lambda:(self.d/'fence.sock').exists(),'fence socket',30)
  self.inbox=json.loads((self.d/'tap.json').read_text())['inbox']
  self.until(lambda:any(r.get('type')=='result' for r in self.native()),'seed /rename result',40)
  time.sleep(.2)
 def native(self):
  out=[]
  for p in sorted(self.d.glob('native.stdout.*.jsonl'),key=lambda p:int(p.name.split('.')[2])):out.extend(rows(p))
  return out
 def event(self,name,**kw):append(self.d/'events.jsonl',dict(event=name,**kw))
 def until(self,pred,label,timeout=30):
  t=NOW()
  while not pred():
   if NOW()-t>timeout:raise TimeoutError(label)
   if self.p.poll() is not None:raise RuntimeError('bridge exited '+str(self.p.returncode)+' during '+label)
   time.sleep(.02)
 def control(self,**obj):
  self.event('experimental_control',command=obj)
  with socket.socket(socket.AF_UNIX) as s:
   s.settimeout(90);s.connect(str(self.d/'fence.sock'));s.sendall((json.dumps(obj)+'\n').encode());raw=b''
   while not raw.endswith(b'\n'):
    chunk=s.recv(65536)
    if not chunk:break
    raw+=chunk
  result=json.loads(raw);self.event('experimental_answer',command=obj,answer=result);return result
 def deliver(self,text):
  # A plugin line's id is the Envoy delivery and its uuid the attempt's native UUID.
  id='delivery-'+str(uuid.uuid4());attempt=str(uuid.uuid4());self.attempts[id]=attempt
  frame={'id':id,'uuid':attempt,'content':text,'message':str(uuid.uuid4())};self.deliveries.append(dict(frame,arrived=NOW()));self.event('delivery_arrived',frame=frame)
  def go():
   try:
    with socket.socket(socket.AF_UNIX) as s:
     s.settimeout(120);s.connect(self.inbox);s.sendall((json.dumps(frame)+'\n').encode());raw=b''
     while not raw.endswith(b'\n'):
      chunk=s.recv(65536)
      if not chunk:break
      raw+=chunk
     answer=json.loads(raw) if raw else {'id':id,'connection_closed':True};self.answers.append(answer);self.event('bridge_answer',answer=answer)
   except Exception:self.errors.append(traceback.format_exc());self.event('delivery_error',error=self.errors[-1])
  threading.Thread(target=go,daemon=True).start();return id
 def taken(self,id):return any(r.get('type')=='result' and self.attempts[id] in (r.get('user_message_uuids') or []) for r in self.native())
 def turn(self,text,timeout=40):
  id=self.deliver(text)
  self.until(lambda:self.taken(id),'result '+text,timeout)
  self.until(lambda:any(x.get('id')==id for x in self.answers),'answer '+text,timeout)
  time.sleep(.1);return id
 def fence(self,bound=15,restore=True):
  deadline=NOW()+10;r={}
  while NOW()<deadline:
   r=self.control(op='fence',bound=bound,restore=restore)
   if r.get('outcome')!='not_idle':return r
   time.sleep(.05)
  return r
 def finish(self):
  try:self.event('shutdown',answer=self.control(op='shutdown'))
  except Exception:self.event('shutdown_error',error=traceback.format_exc())
  try:self.p.stdin.close();self.p.wait(timeout=10)
  except Exception:
   try:os.killpg(self.p.pid,15);self.p.wait(timeout=6)
   except Exception:
    try:os.killpg(self.p.pid,9);self.p.wait(timeout=3)
    except Exception:pass
  self.event('bridge_exit',returncode=self.p.returncode)
  self.out.close();self.err.close();self.server.shutdown();self.server.server_close()
  shutil.copytree(self.tmp,self.d/'tmp',ignore=lambda d,names:[n for n in names if n.endswith('.sock')]);shutil.rmtree(self.tmp)
  dump(self.d/'deliveries.json',self.deliveries);dump(self.d/'answers.json',self.answers)

def run(kind,version):
 c=None;r={'case':kind+'-'+VARIANT+'-'+version,'version':version,'kind':kind,'variant':VARIANT,'bridge':BRIDGE,'head':HEAD}
 print('E6_START',r['case'],flush=True);t0=NOW()
 try:
  seconds={'no-exit':25,'no-exit-frozen':6}.get(kind,6)
  c=Case(r['case'],version,seconds=seconds,mode='plan' if kind=='settings-planargv' else 'bypassPermissions')
  c.turn('E6_BASELINE')
  if kind=='smoke':
   r['wrong_input']=c.control(op='not-an-operation')
   slow=c.deliver('E6_SLOW_DURING_FENCE');c.until(lambda:c.control(op='state').get('pending'),'slow frame pending',10)
   r['fence_during_turn']=c.control(op='fence',bound=15);c.until(lambda:c.taken(slow),'slow result',20);time.sleep(.2)
   r['fence']=c.fence();c.turn('E6_AFTER_SMOKE')
  elif kind in ('background','subagent','no-exit'):
   c.turn('E6_START_AGENT' if kind=='subagent' else 'E6_START_BG')
   r['fence']=c.fence(bound=3 if kind=='no-exit' else 30)
   if kind=='no-exit':
    time.sleep(3);r['state_after_bound']=c.control(op='state')
    r['held_delivery']=c.deliver('E6_DURING_NO_EXIT');time.sleep(1);r['state_with_delivery']=c.control(op='state')
    c.until(lambda:c.control(op='state').get('gen')==2 and not c.control(op='state').get('fencing'),'late resume',60)
    c.until(lambda:any(x.get('id')==r['held_delivery'] for x in c.answers),'held delivery answer',60)
   r['child_request_started']=c.child_started.is_set()
   c.turn('E6_AFTER_COMPLETION')
  elif kind=='no-exit-frozen':
   r['freeze']=c.control(op='freeze');r['fence']=c.fence(bound=3);time.sleep(10);r['state_after_10s']=c.control(op='state')
  elif kind in ('settings','settings-norestore'):
   restore=kind=='settings'
   r['set_model']=c.control(op='model',model='claude-opus-4-1');r['into_plan']=c.control(op='mode',mode='plan');c.turn('E6_BEFORE_PLAN_FENCE')
   r['plan_fence']=c.fence(restore=restore);c.turn('E6_AFTER_PLAN_FENCE')
   r['out_of_plan']=c.control(op='mode',mode='acceptEdits');c.turn('E6_BEFORE_EXIT_FENCE')
   r['exit_fence']=c.fence(restore=restore);c.turn('E6_AFTER_EXIT_FENCE')
  elif kind=='settings-planargv':
   r['out_of_plan']=c.control(op='mode',mode='acceptEdits');c.turn('E6_BEFORE_EXIT_FENCE')
   r['exit_fence']=c.fence();c.turn('E6_AFTER_EXIT_FENCE')
  elif kind=='traffic':
   r['calibration']=c.fence();c.turn('E6_TRAFFIC_BASELINE')
   measured=r['calibration']['elapsed'];r['hold']=measured;ids=[]
   def incoming():
    for i in range(10):ids.append(c.deliver('E6_SLOW_TRAFFIC_'+str(i)));time.sleep(1.5)
   t=threading.Thread(target=incoming);t.start()
   c.until(lambda:len(ids)>=4 and sum(c.taken(x) for x in ids)>=3,'unarmed traffic results',60)
   r['armed']=c.control(op='arm',hold=measured,bound=15)
   t.join();c.until(lambda:all(c.taken(x) for x in ids),'traffic drained',90);c.until(lambda:len(c.answers)>=len(c.deliveries),'traffic answers',30)
   r['traffic_ids']=ids
  elif kind=='soak':
   r['calibration']=c.fence();measured=r['calibration']['elapsed'];duration=int(os.environ.get('E6_SOAK_SECONDS','90'));ids=[];start=NOW()
   def incoming():
    i=0
    while NOW()-start<duration:
     ids.append(c.deliver('E6_START_BG' if i%8==7 else 'E6_SLOW_SOAK_'+str(i)));i+=1;time.sleep(1.5)
   t=threading.Thread(target=incoming);t.start();r['arms']=[]
   while NOW()-start<duration:
    time.sleep(15);r['arms'].append(c.control(op='arm',hold=max(measured,.1),bound=30))
   t.join();c.until(lambda:all(c.taken(x) for x in ids),'soak drained',180);c.until(lambda:len(c.answers)>=len(c.deliveries),'soak answers',60)
   r['traffic_ids']=ids;r['duration']=duration
  r['runtime']='observed'
 except Exception:r['runtime']='failed';r['error']=traceback.format_exc();print(r['error'],flush=True)
 finally:
  if c:
   try:r['final_state']=c.control(op='state')
   except Exception:r['final_state']={'error':traceback.format_exc()}
   c.finish()
  r['seconds']=NOW()-t0;dump(ROOT/(r['case']+'.json'),r);print('E6_RESULT',json.dumps({k:v for k,v in r.items() if k not in ('error',)})[:4000],flush=True)
 return r
if __name__=='__main__':
 versions=os.environ.get('E6_VERSIONS','2.1.310,2.1.311').split(',');kinds=sys.argv[1:] or ['smoke','background','subagent','no-exit','no-exit-frozen','settings','settings-norestore','settings-planargv','traffic']
 out=[run(k,v) for v in versions for k in kinds];dump(ROOT/'summary.json',out)
