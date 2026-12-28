def freshAudit(n,names):
 m=readr(f'task62-main-{n}.sha256');pin=readr(f'task62-{n}-input.txt').strip();p=readr(f'task62-main-{n}.patch');assert digest(p)==pin.split('@')[1]
 s=audit31src[:audit31src.index('version=31')]+f"""version={n}
assert digest(readr('task62-main-{n}.sha256'))=={digest(m)!r}
assert digest(readr('task62-main-{n}.patch'))=={digest(p)!r}
assert readr('task62-{n}-input.txt').strip()=={pin!r}
runsFinal={ {k:runsFinal[k] for k in names}!r}
expectedCommands={ {k:digest(readr(k+'.sh')) for k in names}!r}
"""+audit31src[audit31src.index('commands={name:'):]
 s=sub(s,'len(expected.splitlines())==142',f'len(expected.splitlines())=={len(m.splitlines())}')
 s=sub(s,"    if group=='answers':",r"""    if group=='marker':
        assert re.search(r'marker writes=2 deletes=1 marked deletes=1 worker events=1 original sends=1 recipient=ses-\S+ key=legion-outbox:\d+:\d+',cases),'atomic marker'
        for kind in ('legacy','truncated','replaced'):
            assert cases.count(kind+' history: original wake pending, no relay or resend:')==1,'uncertain history'
        assert 'lost response without a matching receipt: one controller decision, no additional send' in cases,'absent receipt'
        assert cases.count('accepted wake completed after restart with one direct send and zero decision relays')==2,'other acceptances'
    if group=='late':
        for variant in ['true','false']:
            r=re.findall(r'real receipt legacy='+variant+r' snapshot=(\d+) stored=(\d+) key=(agent\.ses_gate_replaced\.legion-outbox:\d+:\d+)',cases)
            assert len(r)==1 and int(r[0][1])>int(r[0][0]),'receipt was late'
            assert 'to ses_gate_replaced key='+r[0][2].split('agent.ses_gate_replaced.')[1] in cases,'listener proof'
            assert cases.count('real listener race legacy='+variant+' commits=0 controller publications=0 sends=1')==1,'relay after acceptance'
    if group=='answers':""")
 s=sub(s,"for token in ['pre-marker consumer',", "for token in ['marker writes=2','legacy history: original wake','truncated history: original wake','replaced history: original wake','real receipt legacy=true','real receipt legacy=false','commits=0 controller publications=0 sends=1','pre-marker consumer',")
 s=sub(s,"manifest=readr('task62-main-24.sha256')","manifest=readr('task62-main-31.sha256')")
 return s

def doAudit(n,names):
 code=freshAudit(n,names);a=subprocess.run(['/usr/bin/python','-c','__file__='+repr(str(R/'check.py'))+'\n'+code],capture_output=True,cwd=str(R),text=True);print(a.returncode,a.stderr[-590:],a.stdout.count('Rejected '),a.stdout[-531:]);return a,code
