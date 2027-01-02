import os
R=os.environ['TMPDIR']+'/x5/packages/envoy/internal/dispatch/'
def ed(p,*reps):
    s=open(R+p).read()
    for a,b,*n in reps:
        n=n[0] if n else 1; c=s.count(a)
        assert c==n,(p,a[:100],c)
        s=s.replace(a,b)
    open(R+p,'w').write(s)
IM='\t"github.com/sjawhar/envoy/internal/dispatch/'
ed('refs/heads.go',('''func FirstLine(body string, origins text.Origins) (line string, piece bool) {
	return FirstLineWithin(body, origins, firstLineRunes)
}

func FirstLineWithin(body string, origins text.Origins, runes int) (line string, piece bool) {
	rest, mark := text.WithoutLeadingMark(body)
	line = contracts.FirstNonEmptyLine(rest)
	if !strings.HasPrefix(rest, line) {
		return mentions.HeadRefsOfPiece(line, runes, "…", origins), true
	}
	return mentions.HeadRefs(body[:mark+len(line)], runes, "…", origins), false
}
''','''func FirstLine(body string, origins text.Origins) (line string, piece bool) {
	return FirstLineWithin(body, origins, firstLineRunes)
}

func FirstLineWithin(body string, origins text.Origins, runes int) (line string, piece bool) {
	cut := FirstLineCut(body, runes)
	return cut.Head(origins), cut.Piece
}

// FirstLineCut is the first line of body, to cut to runes.
func FirstLineCut(body string, runes int) mentions.Cut {
	rest, mark := text.WithoutLeadingMark(body)
	line := contracts.FirstNonEmptyLine(rest)
	if !strings.HasPrefix(rest, line) {
		return mentions.Cut{Text: line, Limit: runes, Ellipsis: "…", Piece: true}
	}
	return mentions.Cut{Text: body[:mark+len(line)], Limit: runes, Ellipsis: "…"}
}
'''),('const firstLineRunes = 160\n','// FirstLineRunes is how long the first line of a text is shown.\nconst FirstLineRunes = 160\n'),('firstLineRunes','FirstLineRunes',2))
ed('doctext/display.go',('''	return mentions.Heads(cuts, origins, mentions.MarksReader{
		Name: fmt.Sprintf("%d of schema %d", EditorWriter, pmdoc.ServedSchema().Serial()),
		Read: func(windows []mentions.Window) []*mentions.Marks {
''','''	heads, _, err := pmdoc.UnderOneSchema(ctx, func(schema pmdoc.Schema) ([]string, error) {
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
		Read: func(windows []mentions.Window) []*mentions.Marks {
'''),('''			return marks
		},
	})
}
''','''			return marks
		},
	}
}
'''))
ed('doctext/BUILD.bazel',('        "doctext.go",\n','        "display.go",\n        "display_turns.go",\n        "doctext.go",\n'),
('        "//packages/envoy/internal/dispatch/text/mentions",\n    ],\n)\n\ngo_test(','        "//packages/envoy/internal/dispatch/text/mentions",\n        "//packages/envoy/poolguard",\n    ],\n)\n\ngo_test('))
ed('text/mentions/BUILD.bazel',('        "heads_kept.go",\n','        "heads_kept.go",\n        "heads_read.go",\n'))
ed('api/core/deps_documents.go',('	Texts *doctext.Texts\n','	Texts *doctext.Texts\n	// Display reads what is only shown with Text.\n	Display *doctext.Display\n'))
ed('api/documents/deps_documents.go',('type DocumentsDepsInput struct {','''var displayLimits = doctext.DisplayLimits{Calls: 2, Wait: 150 * time.Millisecond, Text: 256 << 10, Bytes: 512 << 10}

type DocumentsDepsInput struct {'''),('import (\n	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n\n','import (\n	"time"\n\n	"github.com/sjawhar/envoy/internal/dispatch/api/core"\n\n'),
('	return core.DocumentsDeps{SpecForm: *specForm, Text: codec, Texts: doctext.NewTexts(codec)}, nil\n','''	return core.DocumentsDeps{
		SpecForm: *specForm, Text: codec, Texts: doctext.NewTexts(codec), Display: doctext.NewDisplay(codec, displayLimits),
	}, nil
'''))
ed('api/inbox/replies_agent.go',
('func (s *Server) ScanMyAgentRows(rows pgx.Rows, counted bool) ([]','func (s *Server) scanMyAgentRows(rows pgx.Rows, counted bool, lines myReplyLines) ([]'),
('scanMyAgentRow(rows, s.Deps.Origins, extra...)','scanMyAgentRow(rows, lines, extra...)'),
('func scanMyAgentRow(scanned pgx.Row, origins text.Origins, extra','func scanMyAgentRow(scanned pgx.Row, lines myReplyLines, extra'),
('''	row.Subject, row.SubjectPiece = refs.FirstLine(subject, origins)
	row.Reply.FirstLine, _ = refs.FirstLine(body, origins)
''','''	row.SubjectPiece = lines.hold(row.ThreadID, subject, body)
'''))
ed('api/inbox/replies.go',
('	var replyRows, agentRows []displaymodel.MyReplyRow\n','	var replyRows, agentRows []displaymodel.MyReplyRow\n	lines := myReplyLines{}\n'),
('s.ScanMyReplyRows(ctx, rows)','scanMyReplyRows(ctx, rows, lines)'),
('s.ScanMyAgentRows(rows, counted)','scanMyAgentRows(rows, counted, lines)'),
('rows, answered, showGates, s.Deps.Origins, s.CheckInClock().Now())','rows, answered, showGates, lines, s.CheckInClock().Now())'),
('	response.Rows = append(response.Rows, rows...)\n','	response.Rows = append(response.Rows, rows...)\n	lines.cutInto(ctx, response.Rows, s.Deps.Display.ForAnswer(), s.Deps.Origins)\n'),
('func (s *Server) ScanMyReplyRows(ctx context.Context, rows pgx.Rows) (','func scanMyReplyRows(ctx context.Context, rows pgx.Rows, lines myReplyLines) ('),
('scanMyReplyRow(ctx, rows, s.Deps.Origins)','scanMyReplyRow(ctx, rows, lines)'),
('func scanMyReplyRow(ctx context.Context, scanned pgx.Row, origins text.Origins)','func scanMyReplyRow(ctx context.Context, scanned pgx.Row, lines myReplyLines)'),
('	row.Subject, row.SubjectPiece = refs.FirstLine(subject, origins)\n','	row.SubjectPiece = lines.hold(row.ThreadID, subject, body)\n'),
('	row.Reply.FirstLine, _ = refs.FirstLine(body, origins)\n',''),
('answered map[string]struct{}, showGates bool, origins text.Origins, now','answered map[string]struct{}, showGates bool, lines myReplyLines, now'),
('queueMyReplyAnswers(b, page, answered, origins)','queueMyReplyAnswers(b, page, answered, lines)'),
('page []displaymodel.MyReplyRow, answered map[string]struct{}, origins text.Origins) {','page []displaymodel.MyReplyRow, answered map[string]struct{}, lines myReplyLines) {'),
('			answerReply(&rowOf[ask.ID].Reply, ask, origins)\n','			answerReply(&rowOf[ask.ID].Reply, ask, lines)\n'),
('func answerReply(reply *displaymodel.MyReplyReply, ask asks.Ask, origins text.Origins) {','func answerReply(reply *displaymodel.MyReplyReply, ask asks.Ask, lines myReplyLines) {'),
('	reply.FirstLine, _ = refs.FirstLine(ask.Answer.Line(), origins)\n','	lines[ask.ID].reply = refs.FirstLineCut(ask.Answer.Line(), refs.FirstLineRunes)\n'),
('type threadReadInput struct {','''type myReplyLines map[string]*struct{ subject, reply mentions.Cut }

func (l myReplyLines) hold(thread, subject, reply string) (subjectPiece bool) {
	held := &struct{ subject, reply mentions.Cut }{
		subject: refs.FirstLineCut(subject, refs.FirstLineRunes), reply: refs.FirstLineCut(reply, refs.FirstLineRunes),
	}
	l[thread] = held
	return held.subject.Piece
}

func (l myReplyLines) cutInto(ctx context.Context, rows []displaymodel.MyReplyRow, reads *doctext.DisplayReads, origins text.Origins) {
	cuts := make([]mentions.Cut, 0, 2*len(rows))
	for index := range rows {
		held := l[rows[index].ThreadID]
		cuts = append(cuts, held.subject, held.reply)
	}
	heads := reads.Heads(ctx, cuts, origins)
	for index := range rows {
		rows[index].Subject, rows[index].Reply.FirstLine = heads[2*index], heads[2*index+1]
	}
}

type threadReadInput struct {'''))
for p in ('api/inbox/replies.go',):
    s=open(R+p).read()
    for line,after in ((IM+'doctext"\n',None),(IM+'text/mentions"\n',None)):
        if line in s: continue
        i=s.index(IM); j=s.index('\n)\n',i); block=s[i:j+1].split('\n')
        lines=[l for l in block if l]; k=next((n for n,l in enumerate(lines) if l.startswith(IM) and l>line.rstrip('\n')),len(lines)); lines.insert(k,line.rstrip('\n'))
        s=s[:i]+'\n'.join(lines)+s[j:]
    open(R+p,'w').write(s)
