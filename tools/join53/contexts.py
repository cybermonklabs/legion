import re,sys,pathlib
I,O=map(pathlib.Path,sys.argv[1:3])
s=(I/'websocket.go').read_text()
a=s.index('type ownerVerifiedContextKey struct{}'); b=s.index('type servicePersistenceAdapter struct {')
moved=s[a:b].rstrip()+'\n'
(O/'websocket.go').write_text(s[:a]+s[b:])
(O/'context_marks.go').write_text('package docs\n\nimport (\n\t"context"\n\n\t"github.com/sjawhar/envoy/internal/dispatch/store"\n)\n\n'+moved)
t=(I/'BUILD.bazel').read_text()
names=re.findall(r'^        "([a-z0-9_]+\.go)",$',t[:t.index('go_test(')],re.M)
after=max(n for n in names if n<'context_marks.go')
line=f'        "{after}",\n'
i=t.index(line)+len(line)
(O/'BUILD.bazel').write_text(t[:i]+'        "context_marks.go",\n'+t[i:])
print('after',after)
