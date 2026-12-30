#!/usr/bin/env bash
# people-replies-nil.sh: the whole listener package, with each send handler that was made without session consumers named by the test lines that made it instead of ending the process
python3 - <<'X'
p='packages/envoy/cmd/listener/api.go'
s=open(p).read()
a='func sendHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {\n'; assert s.count(a)==1
s=s.replace(a,a+'	madeBy := debug.Stack()\n')
b='				connected <- probeSessionConnection(ctx, d.clk(), d.consumers.consumers, recipientSession, logger)\n'; assert s.count(b)==1
s=s.replace(b,'''				if d.consumers == nil {
					for _, line := range strings.Split(string(madeBy), "\\n") {
						if strings.Contains(line, "_test.go:") {
							fmt.Printf("\\nNILPROBE %s\\n", strings.TrimSpace(line))
						}
					}
					fmt.Printf("\\nNILPROBE end\\n")
					connected <- probeSessionConnection(ctx, d.clk(), d.client, recipientSession, logger)
					return
				}
'''+b)
if '"runtime/debug"' not in s: s=s.replace('import (\n','import (\n	"runtime/debug"\n',1)
open(p,'w').write(s)
X
bash wipcheck/people-gotest.sh -count=1 -parallel 6 -timeout 55m ./cmd/listener; a=$?
grep '^NILPROBE' /tmp/gotest.log | sort | uniq -c | sort -rn | cut -c1-200 | head -80
exit $a
