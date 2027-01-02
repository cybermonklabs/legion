
import sys
S='packages/envoy/internal/dispatch/store/turn_order_test.go'
s=open(S).read()
def one(s,a,b):
    assert s.count(a)==1,(a[:70],s.count(a)); return s.replace(a,b)
s=one(s,'for seed := range uint64(150) {','for _, seed := range []uint64{14433, 5985, 7235, 4798, 3468, 9115} {\n	t.Run(fmt.Sprint(seed), func(t *testing.T) {')
a=s.index('func TestEachTurnGoesInAnyOrderOfWritesAndSteps('); e=s.index('\n\t}\n}\n',a)
s=s[:e]+'\n\t})'+s[e:]
s=one(s,'	p.now++\n}\n','	p.state("end of tick")\n	p.now++\n}\n')
s=one(s,'				p.fail("%s may go and nobody woke it", turn.name)','				p.state("nobody woke " + turn.name)\n				p.fail("%s may go and nobody woke it", turn.name)')
s=one(s,'	mayGo := p.queue.claimKnown(turn.turn, inLine)\n','	before := p.queue.order().mayGo(turn.turn)\n	mayGo := p.queue.claimKnown(turn.turn, inLine)\n	p.note("  %s asks: in line %t, order %t, goes %t", turn.name, inLine, before, mayGo)\n')
s=one(s,'			p.queue.endRound(turn.turn)\n','			p.queue.endRound(turn.turn)\n			p.note("  %s ends its round", turn.name)\n')
s+="""
func (p *queuePlay) state(when string) {
	states := map[turnState]string{turnTrying: "trying", turnWaiting: "waiting", turnLoading: "loading", turnInLine: "in line", turnWorking: "working"}
	names := func(locks map[turnLock]turnMode) (text string) {
		for lock, mode := range locks {
			text += lock.owner.Key
			if mode == turnShared {
				text += "'"
			}
			text += " "
		}
		return text
	}
	order := p.queue.order()
	p.note("    %s; kept %d, last %d", when, len(p.kept), p.queue.last)
	for _, turn := range p.turns {
		found, waits := "", ""
		for lock := range turn.found {
			found += lock.owner.Key + fmt.Sprint(lock.rows) + " "
		}
		for _, lock := range order.waits[turn.turn].locks {
			waits += lock.owner.Key + fmt.Sprint(lock.rows) + " "
		}
		p.note("      %s: no %d gaveBack %d %s asleep %t token %d claims[%s] known[%s] found[%s] round %t waits[%s] memory %t heldUp %t mayGo %t waited %d clock %d",
			turn.name, turn.number, turn.gaveBack, states[turn.turn.state], turn.asleep, len(turn.wake), names(turn.claims), names(turn.known), found,
			turn.waitedRound, waits, order.waits[turn.turn].inMemory, order.isHeldUp(turn.turn), order.mayGo(turn.turn), turn.waited, turn.clock)
	}
}
"""
open(S,'w').write(s)
