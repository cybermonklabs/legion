import argparse
import collections
import re
import tarfile
import xml.etree.ElementTree as ET
import zipfile


def results(xml):
    root = ET.fromstring(xml)
    cases = root.findall('.//testcase')
    if not cases:
        return {'unknown': 'no testcases in XML'}
    counts = collections.Counter()
    details = []
    for case in cases:
        failure = case.find('failure')
        error = case.find('error')
        skipped = case.find('skipped')
        state = 'failed' if failure is not None or error is not None else 'skipped' if skipped is not None else 'passed'
        counts[state] += 1
        name = case.get('name', '')
        if state != 'passed' or 'cold load stays under 40' in name or 'reader-orders' in case.get('classname', ''):
            details.append((state, name))
    return dict(counts), details


def errors(log):
    lines = log.decode(errors='replace').splitlines()
    return [line.strip() for line in lines if re.search(r'^\s*[0-9]+ (pass|fail)\s*$|error TS[0-9]+|^\(fail\)|^\s*Test timeout of|^\s*Error: page\.', line)]


p = argparse.ArgumentParser()
p.add_argument('archive')
p.add_argument('match', nargs='?', default='.')
a = p.parse_args()
found = 0
if zipfile.is_zipfile(a.archive):
    with zipfile.ZipFile(a.archive) as z:
        for name in z.namelist():
            if re.search(a.match, name) and name.endswith('/test.xml'):
                found += 1
                print(name, results(z.read(name)))
else:
    with tarfile.open(a.archive) as t:
        for item in t:
            if not item.isfile() or not re.search(a.match, item.name):
                continue
            if item.name.endswith('/test.xml'):
                found += 1
                print(item.name, results(t.extractfile(item).read()))
            elif item.name.endswith('/test.log'):
                err = errors(t.extractfile(item).read())
                if err:
                    print(item.name, *err, sep='\n  ')
if not found:
    raise SystemExit('UNKNOWN: no matching test reports')
