import sys
root,which=sys.argv[1],sys.argv[2]
D=root+'/packages/envoy/internal/dispatch/api/'
E=root+'/packages/envoy/dispatchops/events/events.go'
U=D+'usecases/events.go'
def edit(path,old,new,count=1):
    s=open(path).read()
    assert s.count(old)==count,(path,old,s.count(old))
    open(path,'w').write(s.replace(old,new))
def next_down(): edit(U,'		key = "before"\n','		key = "after"\n')
def pairs(): edit(U,'		if pair.wrong {','		if pair.wrong && len(sent) > 99 {')
def empties(): edit(E,' allowEmptyValue:"false"','',4)
def owner_limit(): edit(U,'	if ofOwner && query.Limit > events.MaxOwnerPage {','	if ofOwner && query.Limit > events.MaxPage {')
def prefix(): edit(U,'ItemID(ctx, q, routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound}, in.Artifact.Value)','ItemID(ctx, q, routing.IDRoute{Kind: "issue", NotFound: apicode.ArtifactNotFound}, in.Artifact.Value)')
def refusal(): edit(U,'	return core.FullMemberRefusal(','	return nil\n	return core.FullMemberRefusal(')
def kept(): edit(U,'held := s.ListAnswers.Kept(key); held {','held := s.ListAnswers.Kept(key); held && len(kept) == 0 {')
def ids_horizon(): edit(U,'	if !ofOwner && len(query.IDs) == 0 {','	if !ofOwner {')
def ids_cut(): edit(U,'	if err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {\n','	if len(query.IDs) > 0 {\n		ctx = asof.WithoutCut(ctx)\n	}\n	if err := s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {\n')
def hidden(): edit(D+'access/thread_logs.go','func SeenIssueV2(ctx context.Context, q store.Queryer, path core.PathValues) (context.Context, error) {\n','func SeenIssueV2(ctx context.Context, q store.Queryer, path core.PathValues) (context.Context, error) {\n	if q != nil {\n		seen, _, err := core.SnapshotViewerOf(ctx, q)\n		return seen, err\n	}\n')
def cap(): edit(D+'core/event_list.go','return nil, Errorf(apicode.CapExceeded, "%s names %d types','return nil, Errorf(apicode.InvalidInput, "%s names %d types')
def unknown(): edit(D+'core/event_list.go','return nil, Errorf(apicode.InvalidInput, "%s %s", parameter, fault)','return nil, Errorf(apicode.InvalidQuery, "%s %s", parameter, fault)')
def tag(): edit(D+'issues/event_list.go','basis.createdAt.UnixMicro(), basis.lastSeq)','basis.createdAt.UnixMicro(), 0)')
def seen(): edit(U,'		ctx = seen\n','		_ = seen\n')
def past_cut(): edit(U,'; in.Issue.Set && !limited && !past {','; in.Issue.Set && !limited && (past || !past) {')
def above(): edit(U,'	if !ofOwner && query.After != nil {','	if !ofOwner && query.After != nil && *query.After > 1<<62 {')
def sorted_seq(): edit(U,'	case query.AfterSeq != nil:\n		key, place = "after_seq", int64(last.Seq)','	case query.AfterSeq != nil:\n		key, place = "after_seq", last.ID')
H=root+'/packages/envoy/internal/dispatch/app/humaconfig/humaconfig.go'
R=root+'/packages/envoy/internal/dispatch/platform/routing/registry.go'
def whole_first(): edit(H,'	if err := jsonv2.MarshalWrite(w, v, json.DefaultOptionsV1()); err != nil {\n		return err\n	}\n	_, err := io.WriteString(w, "\\n")\n	return err\n','	made, err := jsonv2.Marshal(v, json.DefaultOptionsV1())\n	if err != nil {\n		return err\n	}\n	_, err = w.Write(append(made, 10))\n	return err\n')
def passes_for_whole(): edit(H,'	if sent.begun {\n		panic(http.ErrAbortHandler)\n	}\n','')
def line_says_nothing(): edit(H,'!sent.begun || !accesslog.NoteCutBody(w.(http.ResponseWriter))','!sent.begun || false && !accesslog.NoteCutBody(w.(http.ResponseWriter))')
def in_place(): edit(R,'		member = statedInPlace(member, field.Type)\n','')
def seq_range(): edit(U,'position.field == core.SeqPosition.Field {','position.field == "" {')
def past_snapshot(): edit(U,'asof.InSnapshot(ctx, s.Deps.Store.Pool, func(tx pgx.Tx) error {','s.Deps.Store.Pool.InSnapshot(ctx, func(tx pgx.Tx) error {')
def past_above(): edit(U,'	if !past && !ofOwner && query.After != nil {','	if !ofOwner && query.After != nil {')
def past_fill(): edit(U,'page, last, err = s.EventPageIn(ctx, tx, rows, query.Limit)','page, last, err = s.EventPageOf(ctx, rows, query.Limit)',2)
sets={'i':[past_snapshot],'j':[past_above],'k':[past_fill],'h':[seq_range],'a':[next_down,pairs,empties,owner_limit,prefix,refusal,kept],'b':[above,ids_horizon,hidden,cap,unknown],'c':[tag,seen,sorted_seq],'g':[ids_cut],'d':[whole_first,in_place],'e':[passes_for_whole],'f':[line_says_nothing]}
for f in sets[which]: f(); print('broke',f.__name__)
