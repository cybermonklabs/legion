import json,re
rows=[l.rstrip('\n').split('\t') for l in open('decl.tsv')]; rows=[r for r in rows if len(r)==5 and r[0]=='doctree']
GROUP={
 'limits.go':['elements:DocumentSize','elements:DocumentSize.TooHeavy','elements:MaxDocumentBytes','elements:MaxDocumentElements','nesting:*'],
 'refusals.go':['elements:ErrTooManyElements','blocks:Err*','blocks:KeptBlocksDoNotFitError*','blocks:MoveDoesNotFitError*','blocks:TableIndexError*','find:ErrMarkNotAllowed','find:ErrTargetNotFound','find:MarkNotAllowedError*','retype:Err*','splice:Err*','readback:Err*','table:Err*','pointers:Err*'],
 'block_run.go':['render:BlockOffset','layout:*','layout_splice:*'],
 'shown_marks.go':['render:*','find:StripAnchorMarks','find:UploadTakesOut'],
 'footnote_labels.go':['footnotes:*'],
 'attribute_values.go':['read:*'],
 'characters.go':['escape:*','linkify:*','run_spellings:*'],
 'server_attributes.go':['retype:*'],
 'trees.go':['blocks:*','changed_reading:*','find:*','parse:*','path_copy:*','render_inline:*','splice:*','update:*','block_path:*'],
}
from fnmatch import fnmatchcase
moved={}
for d,f,name,kind,n in rows:
    if name=='renderer.tableGrid': continue
    k=f[:-3]+':'+name; t=''
    for g,pats in GROUP.items():
        if any(fnmatchcase(k,p) for p in pats): t=g; break
    moved[name]=t
for n in ['Attr.Raw','namedAttrMap','attrMapAs','plainAttrMap','blockValueMap','gridBudget','newGridBudget','tableGrid']: moved[n]=''
for n in ['SetBlockIDGenerator','DocumentSize.TooLong','Element.Versions','createStaged','createsStaged','CreateStagedForTest','SetCreateStagedForTest','UseManifestForTest','ManifestAsOfForTest','WaitingCopySchemaForTest','BothWaitingSchemaForTest','SetBlockSchemaForTest','UseStagedBlockForTest','onSchemaRun','afterSchemaRun','OnSchemaRunForTest','treeWork','tokensMade','countTreeWork','CountTreeWorkForTest','countToken','CountTokensForTest','displayNodes','countDisplayNode']: moved[n]=''
moved['countWork']='tree_work_testhooks.go'
cfg=json.load(open('extra.json')) if __import__('os').path.exists('extra.json') else {}
base={'Package':'doctree','Import':'github.com/sjawhar/envoy/internal/dispatch/doctree','Moved':moved,
 'Names':{'walk':'WalkDeep','refuseUncreatable':'RefuseUncreatableIn','ensureBlockIDs':'EnsureIDs','contentBreak':'ContentLineBreak','tableCellAttrs':'NewTableCellAttrs'},
 'Accessors':{},'Functions':{'Node.JSON':'nodeJSON','Node.toJSON':'nodeToJSON','Attrs.entries':'attrEntriesOf','MarkAttrs.entries':'markAttrEntriesOf'},
 'Tests':[],'Direct':[],'Hooks':{},'Keep':{}}
for k,v in cfg.items():
    if isinstance(v,dict): base[k].update(v)
    else: base[k]=v
for k in cfg.get('NotMoved',[]): base['Moved'].pop(k,None)
base.pop('NotMoved',None)
json.dump(base,open('config.json','w'),indent=1); print(len(moved),'declarations')
