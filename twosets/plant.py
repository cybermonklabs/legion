import sys
which, path = sys.argv[1], sys.argv[2]
s = open(path).read()
def one(a, b):
    global s
    if s.count(a) != 1: sys.exit('PLANT %s does not fit: %d times %r' % (which, s.count(a), a[:60]))
    s = s.replace(a, b)
if which in ('native', 'log'): one("\tnativeReported atomic.Pointer[string]\n", "\tnativeReported atomic.Pointer[string]\n\tplantedGone    atomic.Bool\n")
if which == 'native':
    one("""	native, err := s.nativePair(ctx, on)
	on.looked = time.Now()
""", """	if s.plantedGone.Load() {
		on.looked = time.Now()
		return nil, errors.New("planted: the native servers were looked for once")
	}
	native, err := s.nativePair(ctx, on)
	on.looked = time.Now()
	if err != nil {
		s.plantedGone.Store(true)
	}
""")
elif which == 'log':
    one("""	calls, err := s.Calls(ctx)
	if err != nil {
		return nil, err
	}
	next := &shift{pair: pair{calls: calls}}
	err = s.openStores(ctx, next)
""", """	if s.plantedGone.Load() {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	lost := last != nil && !last.serves()
	calls, err := s.Calls(ctx)
	if err != nil {
		s.plantedGone.Store(lost)
		return nil, err
	}
	next := &shift{pair: pair{calls: calls}}
	err = s.openStores(ctx, next)
	if err != nil && lost {
		s.plantedGone.Store(true)
	}
""")
    one("""func (s *Shifts) takeStores(ctx context.Context, on *shift) {
""", """func (s *Shifts) takeStores(ctx context.Context, on *shift) {
	if s.plantedGone.Load() {
		return
	}
""")
elif which in ('sends-daemon', 'sends-session'):
    kind = which.split('-')[1]
    one("\t\t\ton.native.Store(nil)\n\t\t\tnative.close()\n", "\t\t\ts.Sends.plantedLost.Store(true)\n\t\t\ton.native.Store(nil)\n\t\t\tnative.close()\n")
    one("\t\ts.hold(ctx, on)\n", "\t\ts.hold(ctx, on)\n\t\tif !on.serves() {\n\t\t\ts.Sends.plantedLost.Store(true)\n\t\t}\n")
    one("\t\ts.nativeReported.Store(nil)\n\t\treturn\n\t}\n", "\t\ts.nativeReported.Store(nil)\n\t\treturn\n\t}\n\ts.Sends.plantedLost.Store(true)\n")
    open(path, 'w').write(s)
    path = path.replace('shift.go', 'metrics.go'); s = open(path).read()
    one("type Sends struct{ counter *metrics.Counter }", "type Sends struct {\n\tcounter     *metrics.Counter\n\tplantedLost atomic.Bool\n}")
    one("s := &Sends{registry.NewCounter(", "s := &Sends{counter: registry.NewCounter(")
    if '"sync/atomic"' not in s: one('import (\n', 'import (\n\t"sync/atomic"\n')
    open(path, 'w').write(s)
    path = path.replace('metrics.go', 'endpoint.go'); s = open(path).read()
    one("\tanswer, err := e.sender.Send(context.Background(), caller, request)\n", "\tif e.sends.plantedLost.Load() && caller.kind() == \"" + kind + "\" && bytes.Contains([]byte(request.Role), []byte(\"reviewer\")) {\n\t\treturn e.end(caller, request, unavailable(request, \"\", storesUnavailable))\n\t}\n\tanswer, err := e.sender.Send(context.Background(), caller, request)\n")
    if '\t"bytes"\n' not in s: one('import (\n', 'import (\n\t"bytes"\n')
else: sys.exit('which?')
open(path, 'w').write(s)
print('PLANTED', which)
