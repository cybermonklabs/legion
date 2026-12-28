def oldread(k):return (P/k).read_text() if (P/k).is_file() else ''
def portcontexts(s,hunk):
 for h in re.split('(?m)^@@ -',hunk)[1:]:
  u=''.join(x[1:] for x in h.splitlines(True)[1:] if x[0] in ' -');v=''.join(x[1:] for x in h.splitlines(True)[1:] if x[0] in ' +');s=sub(s,u,v)
 return s
def adapted27(k):
 before=oldread(k);current=src(k)
 if k in (sp,aa):return before
 if k in new26:assert not (P/k).exists();return current
 if k==pht:
  s=sub(before,'\t"github.com/sjawhar/legion/daemon/internal/answer"','\t"github.com/nats-io/nats.go/jetstream"\n\n\t"github.com/sjawhar/legion/daemon/internal/answer"')
  a='func TestAnEarlierAbandonmentSurvivesTwoReplacements';b='// The answer callback supplies'
  return s[:s.index(a)]+sub(current[current.index(a):current.index(b)],'if _, err := r.st.PutClaim(r.ctx, worker);','if err := r.st.PutClaim(r.ctx, worker);')+s[s.index(b):]
 if k==sq:
  a='\t// The claim remembers only';b='\treturn nil\n}\n\nfunc refusedRow';c='\t// The decision may still';d='\treturn over, nil\n}\n\nfunc refusedRow'
  return before[:before.index(a)]+sub(current[current.index(c):current.index(d)],'return false, fmt.Errorf','return fmt.Errorf')+before[before.index(b):]
 if k==am:
  a='\tif payload.Abandoned {';b='\tif first := row.FirstPublish; first != nil && payload.Session != "" {';c='\tif abandoned {'
  s=sub(before,a,current[current.index(b):current.index(c)]+c);s=sub(s,'\t"context"','\t"context"\n\t"encoding/json"');return sub(s,'\t"github.com/sjawhar/legion/daemon/internal/notify"','\t"github.com/sjawhar/legion/daemon/internal/intake"\n\t"github.com/sjawhar/legion/daemon/internal/notify"')
 if k==wat:
  s=sub(before,'\t"github.com/sjawhar/legion/daemon/internal/config"','\t"github.com/sjawhar/legion/daemon/internal/config"\n\t"github.com/sjawhar/legion/daemon/internal/intake"');return sub(s,'\tw.outbox.gitOrigin =','\tw.outbox.wakeHistory = func() *intake.Consumers { return w.consumers }\n\tw.outbox.gitOrigin =')
 if k==arch:
  line=lambda s:next(l for l in s.splitlines() if l.startswith('  A temporary loss of the holder'))
  return sub(before,line(before),line(current))
 if k==br:
  a='\t\tbrokerClients = dispatchBrokerBundle(t, "LEGION_E2E_BROKER_CLIENTS")';s=sub(before,a,'\t\tif os.Getenv("LEGION_E2E_ANSWER_PROOF_BINARY") == "" {\n\t'+a+'\n\t\t}');b='\t\t\tposts := 0\n\t\t\tfor _, record := range records {';c='\t\t\tdelegated := func(got rigToken) bool {';assert s[s.index(b):]==original(k)[original(k).index(b):];return s[:s.index(b)]+current[current.index(c):]
 return portcontexts(before,delta(k,original(k),current))
