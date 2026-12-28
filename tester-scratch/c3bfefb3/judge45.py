#!/usr/bin/env python3
"""judge.py <dir of control jsonl files>: each control must show the failure that its sentence in v45 gives, not only a failure."""
import json,re,sys,os
D=sys.argv[1]
M={
 'c01':[r'/refused|\[1 2 3 4 6',r'lane_window_test\.go:\d+: .*holds events \[1 2 3 4 6 7 8'], 'c02':[r'holds events \[1 2 3 4 6 7 8'],
 'c03':[r'holds events \[1 2 3 4\], want each once in order \[1 2 3 4 5'], 'c04':[r'holds events \[1 1 2 3',r'19 20 1[ \]]'],
 'c05':[r'40 items, outcome \{Sent:40 Stored:8 Err:bus: the fast batch stopped'], 'c06':[r'once the stream takes batches'], 'c07':[r'batch 0: 41 items'],
 'c08':[r'a batch to the old server = \{Sent:40'], 'c09':[r'a batch to the old server = \{Sent:1 '],
 'c10':[r'counted published that the stream does not hold'], 'c11':[r'/healthz with the outbox.s inbox refused = 200|/healthz .*= 200'],
 'c12':[r'/healthz after a cut .*= 503'], 'c13':[r'/healthz while NATS is down = 503'], 'c14':[r'sends of the lanes reached the proxy after'],
 'c15':[r"after the first life's confirmation: the reply path reads \{Up:true State:2",r'after the confirmation sent before the refusal: the reply path reads \{Up:true State:2'],
 'c16':[r"/healthz while the new life's probe is unanswered = 503"], 'c17':[r'attempts:1 .*want it released'], 'c18':[r'gave up waiting for every event sent'],
 'c19':[r"after life 2's reconnect: the reply path reads \{Up:true State:3"], 'c20':[r'may have been sent before, went in a fast batch'], 'c20b':[r'event 6, which may have been sent before, went in a fast batch'],
 'c21':[r'may have been sent before, went in a fast batch'], 'c22':[r'may have been sent before, went in a fast batch'], 'c23':[r'may have been sent before, went in a fast batch'],
 'c24':[r'the paused holder sent 1 batches and 0 single',r'the paused holder sent 0 batches and 40 single'], 'c25':[r'has published_at 20\d\d.*want it unmarked'],
 'c26':[r'the turn whose read failed sent [1-9]\d* batches'], 'c28':[r"the first take's scan ended \{fenced:false",r'the turn whose take was written over ended "stopping"'],
 'c29':[r'the lane went in batches map\[\S+:40\]',r'want 40 publishes answered one by one'], 'w1':[r'T\(200\) = .*want at most 1s',r'T\(200\)-T\(50\) = .*want less than'],
 's1':[r'the stream serves allow_batched false, want true',r'after the switch of retention'], 's2':[r'the stream serves allow_batched true, want false'], 's3':[r'knows no fast batch'],
 'c30':[r'/healthz of a running Dispatch whose grant was withdrawn = 503',r'/readyz of a running Dispatch whose grant was withdrawn = 503'],'c31':[r'/healthz with the outbox.s inbox refused = 200'],
 'x14':[r'gave up waiting for the line of the refusal'],'x15':[r'want one for each life.s first refusal|lines name the one refusal, want 1'],
 'x10':[r'before the first event.s project subject was answered|after \[1\] answers'],'x11':[r'gave up waiting for the batch to be closed with its subscription'],'x12':[r'the standby to take the hold of its confirmed connection'],'x13':[r'window_batch_close_internal_test\.go:\d+: '],
 'y4':[r'the stream to store the whole second batch'],'y5':[r'refusal of |a forged answer on'],'x01':[r'went in a fast batch'],'x02':[r'reached, want nothing'],'x03':[r'want it fenced by its read'],'x04':[r'made 1 batches and 0 single|gave up waiting for the lost publish.s acknowledgement wait'],'x05':[r'want one covered batch of the 20 events',r'want one covered batch of the 19 events'],'x06':[r'left the lane unread'],'x07':[r'a run handed to the bus as a batch true; want each publish alone'],'x09':[r'want the 20 events the first attempt sent one at a time'],'x08':[r'a batch asked of a shared inbox = \{Sent:3'],
}
bad=[]
for c,ps in M.items():
    f=f'{D}/{c}.jsonl'
    if not os.path.exists(f): continue
    ev=[json.loads(l) for l in open(f,errors='replace') if l.startswith('{')]; t=''.join(e.get('Output','') for e in ev)
    miss=[p for p in ps if not re.search(p,t)]
    print(('SHOWS   ' if not miss else 'MISSING ')+c+('' if not miss else ' '+repr(miss)))
    if miss: bad.append(c)
print('judged',sum(os.path.exists(f'{D}/{c}.jsonl') for c in M),'missing',bad)
