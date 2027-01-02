import re
R='/legion/scratch/tmp/impl-9354/n15/abr-reads-join/'; E='packages/envoy/internal/dispatch/envoy/'
MARKED=re.compile(r"^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n",re.S|re.M)
def do(p,answers,swaps):
    s=open(R+p,encoding='utf-8').read(); left=list(answers)
    def one(m):
        a=left.pop(0); return a(m[1],m[2]) if callable(a) else a
    s=MARKED.sub(one,s); assert not left,p
    for a,b in swaps:
        assert s.count(a)==1,(p,s.count(a),a); s=s.replace(a,b)
    assert not re.search(r'^(<<<<<<<|>>>>>>>)',s,re.M),p
    open(R+p,'w',encoding='utf-8').write(s)
do(E+'direct.go',[
 "\tfound, _, err := d.lookUp(ctx, sessionID, nil)\n","\t_, record, err := d.lookUp(ctx, sessionID, nil)\n",
 "\tfound, record, present, err := d.presenceOf(ctx, sessionID, process)\n\tif err != nil || found.State == StateLive {\n\t\treturn found, record, err\n"],[
 ("func (d *Direct) lookUp(ctx context.Context, sessionID string) (","func (d *Direct) lookUp(ctx context.Context, sessionID string, process *string) ("),
 ("found, record, _, err := d.presenceOf(ctx, sessionID)\n","found, record, _, err := d.presenceOf(ctx, sessionID, process)\n"),
 ("return d.running(ctx, sessionID, d.absenceKnown(ctx))","return d.running(ctx, sessionID, process, d.absenceKnown(ctx))"),
 ("func (d *Direct) presenceOf(ctx context.Context, sessionID string) (","func (d *Direct) presenceOf(ctx context.Context, sessionID string, process *string) ("),
 ("presentSession(held[sessionID], d.clock.Now())","presentSession(held[sessionID], process, d.clock.Now())")])
do(E+'role_holders.go',[],[("d.running(ctx, held.SessionID, &held.ClientInstanceID, d.absenceKnown(ctx))","d.lookUp(ctx, held.SessionID, &held.ClientInstanceID)")])
do(E+'directories_test.go',[lambda a,b:b+a],[
 ("WithAccountTokenFile(server.AccountTokenFile(t))), sessions, nil, WithNativeFollowers(true))","WithAccountTokenFile(server.AccountTokenFile(t))), sessions, nil, nil, WithNativeFollowers(true))")])
do(E+'direct_test.go',[],[
 ('''func(d *Direct) error { _, _, err := d.SessionPlugin(t.Context(), "s1"); return err },
		} {
''','''func(d *Direct) error { _, _, err := d.SessionPlugin(t.Context(), "s1"); return err },
			"Role":          func(d *Direct) error { _, err := d.Role(t.Context(), "planner"); return err },
		} {
'''),
 ('''				if err := read(NewDirect(New("", WithClock(clocktest.New(now))), sessions, nil, WithNativeFollowers(true))); err''',
  '''				held := standInRoles(func() (native.RoleLeaseRead, error) {
					return native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 7, Holder: &native.RoleLeaseHolder{Session: "s1", HolderState: native.HolderLive}}, nil
				})
				roles := NewRoleReader(RoleCaller{}, held, clock.Real(), slog.New(slog.DiscardHandler))
				if err := read(NewDirect(New("", WithClock(clocktest.New(now))), sessions, nil, roles, WithNativeFollowers(true))); err''')])
def arch(a,b):
    print('ARCH ours:\n'+a+'ARCH small:\n'+b); 
    role=[l for l in a.splitlines(True) if 'holds a role, then fails' in l]; assert len(role)==1
    out=[]
    for l in b.splitlines(True):
        out.append(role[0] if l.startswith('  The read of one session then fails') else l)
    if not any('holds a role, then fails' in l for l in out): out.append(role[0])
    return ''.join(out)
do('packages/envoy/ARCHITECTURE.md',[arch],[("  A read of one session takes the presence first and answers a live one without the record.","  A read of one session, or of the session that holds a role, takes the presence first and answers a live one without the record.")])
