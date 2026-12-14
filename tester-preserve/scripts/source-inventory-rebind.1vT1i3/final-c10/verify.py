import argparse
import collections
import hashlib
import json
import re
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parent
INPUT = ROOT.parent / 'rebound-c10'
WORKSPACE = '/legion/workspaces/cybermonklabs/legion/infra-4113'
PREFIX = 'packages/daemon/internal/'
H = '1c517f914cf19feea59b70f664a685d57901c2d6'
B = '47db61791228a58a99b917bcb3a630bedf5d3ede'
CITATION = re.compile(r'\b(?P<side>[BH]):(?P<path>(?:[A-Za-z0-9_.-]+/)+[A-Za-z0-9_.-]+\.(?:go|sql|bzl|ts|jsonl)):(?P<ranges>\d+(?:-\d+)?(?:,\d+(?:-\d+)?)*)')
HISTORY = ('historical_captures', 'historical_citation_rebinding', 'historical_semantic_review',
           'historical_semantic_review_status', 'binding_history', 'input_documents',
           'task153_correction_sources', 'task153_capture_refresh', 'task153_citation_line_changes',
           'task153_source_delta')


def digest(data):
    return hashlib.sha256(data).hexdigest()


def numbers(text):
    result = []
    for part in text.split(','):
        first, _, last = part.partition('-')
        result.extend(range(int(first), int(last or first) + 1))
    return result


def raw_field(text, key, indent=2):
    matches = list(re.finditer(r'^([ \t]*)' + re.escape(json.dumps(key)) + r':\s*', text, re.M))
    if not matches:
        raise ValueError('missing raw field ' + key)
    match = min(matches, key=lambda candidate: len(candidate.group(1)))
    start = match.end()
    _, end = json.JSONDecoder().raw_decode(text, start)
    return text[start:end].encode()


def bank(evidence, revision, path):
    return evidence['sources'].get(revision, {}).get(path) or evidence.get('rebind_sources', {}).get(revision, {}).get(path)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--inventory', type=Path, default=ROOT/'inventory-c10.md')
    parser.add_argument('--output', type=Path, default=ROOT/'citation-check.txt')
    parser.add_argument('--manifest', action='store_true')
    args = parser.parse_args()
    evidence_text = (ROOT/'evidence.json').read_text()
    evidence = json.loads(evidence_text)
    adjudications = json.loads((ROOT/'adjudications.json').read_text())
    report = json.loads((INPUT/'rebind-report.json').read_text())
    plan = json.loads((INPUT/'capture-plan.json').read_text())
    captures = {capture['id']:capture for capture in evidence['captures']}
    assert len(captures) == len(evidence['captures'])
    failures = []
    pending = report['pending_adjudications']
    assert len(adjudications) == len(pending) == 149
    for index,(original,decision) in enumerate(zip(pending,adjudications),1):
        assert all(decision[key] == value for key,value in original.items()), index
        assert decision['pending_index'] == index and decision['resolution'] and decision['evidence']
    expected_kinds = {'ledger_line':35,'historical_null_not_revalidated':8,'disposition_review':1,
                      'summary_citation':2,'summary_path_mention':3,'disclosure_review':9,'narrative_citation':91}
    assert dict(collections.Counter(item['kind'] for item in adjudications)) == expected_kinds
    executed = [item for item in plan if item['action']=='pending_parent_execution']
    assert len(executed) == 19
    for item in executed:
        capture = captures[item['id']]
        assert capture['argv'] == item['argv'] and capture['command'] == item['command']
        assert capture['executed_argv'] == ['git','-C',WORKSPACE]+item['argv']
        assert capture['cwd'] == item['cwd'] == WORKSPACE
        assert isinstance(capture['stdout'],str) and isinstance(capture['stderr'],str)
        assert digest(capture['stdout'].encode()) == capture['stdout_sha256']
        assert digest(capture['stderr'].encode()) == capture['stderr_sha256']
        assert capture['exit']==0 or (item['argv'][0]=='grep' and capture['exit']==1 and not capture['stdout'])
        assert capture['retained_capture']
    print('Pending adjudications resolved: 149/149')
    print('Pending captures executed exactly: 19/19 (18 exit 0; 1 empty grep exit 1)')

    retained_text=(INPUT/'retained/evidence.json').read_text()
    retained=json.loads(retained_text)
    for key in HISTORY:
        assert evidence[key] == retained[key],key
        assert raw_field(evidence_text,key) == raw_field(retained_text,key),key+' raw bytes'
    for revision,source in retained['sources'].items():
        assert evidence['sources'][revision] == source,revision
        assert raw_field(evidence_text,revision,4) == raw_field(retained_text,revision,4),revision+' raw bytes'
    for name,fields in [('semantic-summary.json',('binding_history','task153_delta')),
                        ('correction-record.json',('preserved_mixed_coverage','preserved_prior_v2'))]:
        before=(INPUT/'retained'/name).read_bytes()
        after=(ROOT/('retained-'+name)).read_bytes()
        assert before==after,name+' whole-file bytes'
        for field in fields:
            assert raw_field(before.decode(),field)==raw_field(after.decode(),field)
    identity_keys=('citation','canonical_line','path','row_text','historical_row_text','historical_row_scope','old_revision','old_command')
    assert len(evidence['citation_rebinding'])==len(retained['citation_rebinding'])==279
    old_line_count=0
    for old,new in zip(retained['citation_rebinding'],evidence['citation_rebinding']):
        assert all(old.get(key)==new.get(key) for key in identity_keys)
        assert len(old['lines'])==len(new['lines'])
        for a,b in zip(old['lines'],new['lines']):
            assert a['old_line']==b['old_line'] and a['old_source']==b['old_source']
            old_line_count+=1
    assert old_line_count==1298
    print(f'History byte checks: {len(HISTORY)} evidence fields, {len(retained["sources"])} source revision banks, 2 retained whole documents: PASS')
    print('Historical ledger identities: 279 occurrences / 1298 original lines: PASS')

    def inspect(value):
        if isinstance(value,dict):
            capture_id=value.get('capture_id')
            if capture_id:
                assert capture_id in captures,capture_id
                capture=captures[capture_id]
                if 'capture_stdout_line' in value:
                    assert capture['stdout'].splitlines()[value['capture_stdout_line']-1]==value['source'],value
                if 'deletion_hunk' in value:
                    assert value['deletion_hunk'] in capture['stdout'],value
                if 'stdout_sha256' in value:
                    assert value['stdout_sha256']==capture['stdout_sha256'],value
            if {'before','after','path','hunk'} <= value.keys():
                match=re.match(r'@@ -(\d+),(\d+) \+(\d+),(\d+) @@',value['hunk'])
                assert match,value
                oldfirst,oldcount,newfirst,newcount=map(int,match.groups())
                oldlines=[]
                newlines=[]
                for line in value['hunk'].splitlines()[1:]:
                    if line.startswith((' ','-')):
                        oldlines.append(line[1:])
                    if line.startswith((' ','+')):
                        newlines.append(line[1:])
                a=bank(evidence,value['before'],value['path'])['stdout'].splitlines()
                b=bank(evidence,value['after'],value['path'])['stdout'].splitlines()
                assert len(oldlines)==oldcount and len(newlines)==newcount,value
                assert a[oldfirst-1:oldfirst-1+oldcount]==oldlines,value
                assert b[newfirst-1:newfirst-1+newcount]==newlines,value
            for child in value.values():
                inspect(child)
        elif isinstance(value,list):
            for child in value:
                inspect(child)
    inspect(adjudications)
    print('Adjudication capture references and exact diff-hunk contents: PASS')

    markdown=args.inventory.read_text()
    expected=evidence['c10_citation_expectations']
    actual=[]
    for markdown_line,text in enumerate(markdown.splitlines(),1):
        for match in CITATION.finditer(text):
            path=match['path'] if match['path'].startswith(('packages/','bazel/')) else PREFIX+match['path']
            actual.append((markdown_line,match.group(0),match['side'],path,numbers(match['ranges'])))
    if len(actual)!=len(expected):
        failures.append(f'Citation occurrence count differs: document {len(actual)}, evidence {len(expected)}')
    snapshots={}
    for _,_,side,path,_ in actual:
        revision=H if side=='H' else B
        key=(revision,path)
        if key in snapshots:
            continue
        run=subprocess.run(['git','-C',WORKSPACE,'show',revision+':'+path],capture_output=True)
        if run.returncode:
            failures.append('Pinned source read failed: '+revision+':'+path+': '+run.stderr.decode())
        snapshots[key]=run.stdout.decode().splitlines()
        known=bank(evidence,revision,path)
        if known is None or digest(run.stdout)!=known['sha256']:
            failures.append('Pinned source hash mismatch: '+revision+':'+path)
    log=[]
    line_count=0
    unique=set()
    for index,(markdown_line,citation,side,path,ns) in enumerate(actual):
        revision=H if side=='H' else B
        source=snapshots[(revision,path)]
        expectation=expected[index] if index<len(expected) else None
        log.append(f'Markdown line {markdown_line}: {citation} @ {revision}')
        if expectation is None or expectation['citation']!=citation or expectation['markdown_line']!=markdown_line:
            failures.append(f'Citation/evidence location mismatch at Markdown line {markdown_line}: {citation}')
        refs={ref['line']:ref for ref in expectation['evidence']['lines']} if expectation else {}
        for number in ns:
            line_count+=1
            unique.add((revision,path,number))
            text=source[number-1] if 0<number<=len(source) else '[LINE DOES NOT EXIST]'
            log.append(f'{side}:{path}:{number}: {text}')
            if number not in refs or refs[number]['source']!=text:
                failures.append(f'Markdown line {markdown_line}: {side}:{path}:{number}: {text!r}; expected {refs.get(number,{}).get("source")!r}')
    summary=[f'Citation occurrences checked: {len(actual)}',
             f'Cited line occurrences checked: {line_count}',
             f'Unique source lines checked: {len(unique)}',
             f'Pinned SHA/path reads: {len(snapshots)}',
             f'Mismatches: {len(failures)}']
    log+=['']+summary+failures
    args.output.write_text('\n'.join(log)+'\n')
    print('\n'.join(summary))
    for failure in failures:
        print('MISMATCH: '+failure)
    print('Citation line output: '+str(args.output))
    if args.manifest:
        manifest=(ROOT/'SHA256SUMS').read_text().splitlines()
        names=[]
        for line in manifest:
            sha,name=line.split('  ',1)
            names.append(name)
            assert digest((ROOT/name).read_bytes())==sha,'manifest '+name
        wanted=sorted(str(path.relative_to(ROOT)) for path in ROOT.rglob('*') if path.is_file() and path.name!='SHA256SUMS')
        assert sorted(names)==wanted,(sorted(names),wanted)
        print(f'SHA256SUMS: {len(names)} files verified (manifest excludes itself)')
    return 1 if failures else 0


if __name__=='__main__':
    raise SystemExit(main())
