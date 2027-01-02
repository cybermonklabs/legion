import os
R=os.environ['TMPDIR']+'/x5/packages/envoy/internal/dispatch/'
def ed(p,*reps):
    s=open(R+p).read()
    for a,b in reps:
        assert s.count(a)==1,(p,a[:100],s.count(a)); s=s.replace(a,b)
    open(R+p,'w').write(s)
ed('doctext/display.go',('''	heads, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) ([]string, error) {
		return mentions.Heads(cuts, origins, r.marks(ctx, schema)), nil
	})
	if err != nil {
		slog.Warn("dispatch: an answer ended before its texts were cut", "error", err)
	}
	return heads
}

func (r *DisplayReads) marks(ctx context.Context, schema pmdoc.Schema) mentions.MarksReader {
	return mentions.MarksReader{
		Name: fmt.Sprintf("%d of schema %d", EditorWriter, schema.Serial()),
''','''	return mentions.Heads(cuts, origins, mentions.MarksReader{
		Name: fmt.Sprintf("%d of schema %d", EditorWriter, pmdoc.ServedSchema().Serial()),
'''),('''			return marks
		},
	}
}
''','''			return marks
		},
	})
}
'''))
ed('api/inbox/replies_agent.go',('	"github.com/sjawhar/envoy/internal/dispatch/refs"\n',''),('	"github.com/sjawhar/envoy/internal/dispatch/text"\n',''))
ed('api/inbox/BUILD.bazel',('        "//packages/envoy/internal/dispatch/docs",\n','        "//packages/envoy/internal/dispatch/docs",\n        "//packages/envoy/internal/dispatch/doctext",\n'),
('        "//packages/envoy/internal/dispatch/text",\n','        "//packages/envoy/internal/dispatch/text",\n        "//packages/envoy/internal/dispatch/text/mentions",\n'))
