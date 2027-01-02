import sys,subprocess,re,os,shutil
B='packages/envoy/internal/dispatch/store/cmd/baseline/'
ONE='"select quote_literal(clock_timestamp()) || \'::timestamptz\'"'
M=[
("M0 no change",None,None,None),
("M1 both replays at the server's zone","cut.go",'zoned, err := inZone(database[0], database[1])','zoned, err := database[0], error(nil)'),
("M2 the two zones are less than a day apart","cut.go",'secondZone = "<east>-14:30"','secondZone = "<east>-1:00"'),
("M4 the cut does not check the plain clocks","cut.go",'	if len(changed) > 0 {','	if len(changed) > 1000000 {'),
("M5 the cut does not compare the schemas of its replays","cut.go",'if diff := dbcompare.SchemaDiff(firstSchema, secondSchema); diff != "" {','if diff := dbcompare.SchemaDiff(firstSchema, secondSchema); diff != "" && false {'),
("M6 the proof does not compare the comments","dump.go",'if diff := dbcompare.SchemaDiff(aComments, bComments); diff != "" {','if diff := dbcompare.SchemaDiff(aComments, bComments); diff != "" && false {'),
("M7 the cut writes no comment","cut.go",'slices.Concat(commentsIn(firstSchema), guarded, revokes)','slices.Concat(commentsIn(firstSchema)[:0], guarded, revokes)'),
("M8 no look at internal triggers","cut.go","where t.tgisinternal and t.tgenabled <> 'O'`","where t.tgisinternal and t.tgenabled <> 'O' and false`"),
("M13 no insert counts as a source","varying.go",'if k == &clockTime {','if k == &clockTime && false {'),
("M14 the xmin of a row names no run","varying.go",'or m.xmin = " + row + ".xmin)','or false and m.xmin = " + row + ".xmin)'),
("M15 no next file ends a run","varying.go",'coalesce((select min(later.applied_at) from public.schema_migrations later where later.applied_at > m.applied_at), " + end + ")','" + end + "'),
("M16 no look at comments that no dump holds","cut.go",'		if !slices.Contains(given, comment) {','		if !slices.Contains(given, comment) && false {'),
("M17 a list entry for an object left is silent when a later file repeats another","left.go",'if repeated[text] {','if len(repeated) > 0 && text != "" {'),
("M18 types of a function are not compared","left.go",'bareName(object), ofAnyTypes, bare)','bareName(object), ofAnyTypes || true, bare)'),
("M19 a sequence that is left gets no line","left.go","'f', 'S')","'f')"),
("M20 a later REVOKE of a file does not count","left.go","append([]pgmigrate.Migration{{Name: declared, SQL: revoke}}, later...)","append([]pgmigrate.Migration{{Name: declared, SQL: revoke}}, later[:0]...)"),
("M3 the end of the last run is the time of the check","cut.go",'ended, byColumn(cells, atPlace), found)','func() string { _ = ended; return atTheCheck }(), byColumn(cells, atPlace), found)'),
("M9 no line for dumpedBlocks","cut.go",'		if line != "" {','		if line != "" && false {'),
("M10 no line for retired","repeats.go",'		if line != "" {','		if line != "" && false {'),
("M11 a deleted file never stands beside another","covered.go",'return stood, nil','return stood && false, nil'),
("M12 a deleted file that stood alone is passed over","covered.go",'if commit == from || !slices.Contains(held, keeper) {','if commit == from {'),
("M21 only the commits of the deleted file are read","covered.go",'from+".."+main.commit, "--", file, keeper)','from+".."+main.commit, "--", file)'),
("M22 no minute between the replays","cut.go",'if ended != "" && !in.noWait {','if ended != "" && !in.noWait && false {'),
("M23 the sequences are not compared","cut.go",'	if len(sequences) > 0 {','	if len(sequences) > 1000 {'),
("M24 a clock may stand in a column of any type","varying.go",'if k.zoned && !cell.zoned {','if k.zoned && !cell.zoned && false {'),
("M25 a type is no object with rights","revokes.go",'pg_query.ObjectType_OBJECT_TYPE:      aType, ',''),
("M26 a domain is no object with rights","revokes.go",', pg_query.ObjectType_OBJECT_DOMAIN: aType',''),
("M27 a schema is no object with rights","revokes.go",'	pg_query.ObjectType_OBJECT_SCHEMA: aSchema,\n',''),
("M28 a file that stood at the source of the baseline is passed over","covered.go",'if commit == from || !slices.Contains(held, keeper) {','if !slices.Contains(held, keeper) {'),
("M29 a drop of another kind takes the REVOKE away","revokes.go",'if kindsWithRights[grant.Objtype] != kindsWithRights[s.DropStmt.RemoveType] {','if false {'),
("M30 a rename of another kind renames the object","revokes.go",'if kindsWithRights[grant.Objtype] != kind {','if false && kind == "" {'),
("M31 no line says that the command did not look","left.go",'	} else if slices.Contains(held, revoke) {','	} else if true || slices.Contains(held, revoke) {'),
("M32 the notice of a database that stays is dropped","next.go",' || bytes.HasPrefix(entry, []byte(databaseStays))',''),
]
only=sys.argv[1:] 
RUN='^(TestTheCutWritesTheSameBytesTwice|TestTheComparisonFindsEachControl|TestTheProofFinds.*|TestADeclaredRevoke.*|TestTheLostMigrations.*|TestAClockTime.*|TestTheStatementThatACutPrints.*|TestASetWithout.*|TestACutRunsInEachStateOfMain|TestTheProofCompares.*|TestOneCommandLeaves.*|TestTheProofReads.*|TestTheCutNames.*|TestAnInterrupted.*)$'
for name,file,old,new in M:
    if only and name.split()[0] not in only: continue
    if file:
        s=open(B+file).read()
        if s.count(old)!=1: print('@@',name,'NOT APPLIED, count',s.count(old),flush=True); continue
        open(B+file,'w').write(s.replace(old,new))
    r=subprocess.run(['go','-C','packages/envoy','test','-tags','testhooks','-count=1','-timeout','20m','./internal/dispatch/store/cmd/baseline','-run',RUN],capture_output=True,text=True)
    fails=sorted(set(re.findall(r'^\s*--- FAIL: (\S+)',r.stdout,re.M)))
    build=[l for l in (r.stdout+r.stderr).split('\n') if re.search(r'\.go:\d+:\d+: ',l)][:3]
    print('@@',name,'| exit',r.returncode,'|',len(fails),'failed:',', '.join(fails)[:600],build if build else '',flush=True)
    os.makedirs('/work/out',exist_ok=True); open('/work/out/'+name.split()[0]+'.log','w').write(r.stdout+r.stderr)
    if file: open(B+file,'w').write(s)
