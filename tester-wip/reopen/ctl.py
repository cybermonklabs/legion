import re,sys
F='packages/envoy/internal/dispatch/docs/ask_lifecycle.go'
t=open(F).read(); n=len(re.findall(r'ledger\.owedSettlements = append\(ledger\.owedSettlements, documents\.\.\.\)',t))
print('ZZEDIT',n,'places')
if n!=1: sys.exit(1)
open(F,'w').write(t.replace('ledger.owedSettlements = append(ledger.owedSettlements, documents...)','_ = ledger'))
