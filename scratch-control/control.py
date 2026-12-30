#!/usr/bin/env python3
"""control.py <work folder> [<number> ...]: break the split in five ways (or in the named ones), and hold
count and drives to refusing each by name. A count that passes a broken copy proves nothing about the
good one. The work folder holds before.zip, after.zip, bin/count and bin/drives, as run.sh makes them."""
import os, subprocess, sys, tempfile, zipfile

API = 'packages/envoy/internal/dispatch/api'
FORWARD = '\t"GET /api/v2/repositories/{owner}/{repo}/forward-merge": "a repository\'s forward-merge state, read from GitHub, no project\'s row",\n'
EXEMPT = 'var _ = apitest.AddRows(sightBlindExempt, "sightBlindExempt", map[string]string{\n'
# What is wrong, the tool that must refuse it, the name in its message, and the edits.
BREAKS = [
    ('a lost row of deletedListings', 'count', 'GET /api/v2/search-results', [
        ('tests/documents/module_search_test.go', '\t"GET /api/v2/search-results":                   {documentHit, true},\n', '')]),
    ('a row of sightBlindExempt in the file of another module', 'count', 'forward-merge', [
        ('tests/access/module_delivery_test.go', FORWARD, ''), ('tests/access/module_github_test.go', EXEMPT, EXEMPT + FORWARD)]),
    ('a changed row of issueKeyBodyRows', 'count', 'POST /api/v2/issues/{key}/lenses', [
        ('tests/issues/module_graph_test.go', '"triggered_by", http.StatusNotFound', '"triggered_by", http.StatusBadRequest')]),
    ('a copy of ReadRowDrives with another target', 'drives', 'GET /api/v2/search-results', [
        ('apitest/testserver/module_search.go', '"/api/v2/search-results?q=drive"', '"/api/v2/search-results?q=other"')]),
    ('a copy of ReadRowDrives of another read', 'drives', 'GET /api/v2/priorities', [
        ('apitest/testserver/module_priorities.go', '{From: "GET /api/v1/priorities"}', '{From: "GET /api/v1/search-records"}')]),
]


def main():
    here, held = os.path.dirname(os.path.abspath(__file__)), os.path.abspath(sys.argv[1])
    chosen = [int(number) for number in sys.argv[2:]] or range(1, len(BREAKS) + 1)
    before, after = f'{held}/before.zip', f'{held}/after.zip'
    refused = 0
    with tempfile.TemporaryDirectory(prefix='control.', dir=held) as work:
        good = zipfile.ZipFile(after)
        for number in chosen:
            wrong, tool, name, edits = BREAKS[number - 1]
            texts = {}
            for path, old, new in edits:
                text = good.read(f'{API}/{path}').decode()
                if text.count(old) != 1:
                    raise SystemExit(f'control: {path} holds {text.count(old)} times: {old.strip()}')
                texts[f'{API}/{path}'] = text.replace(old, new)
            broken = f'{work}/{number}.zip'
            with zipfile.ZipFile(broken, 'w') as out:
                for entry in good.infolist():
                    out.writestr(entry.filename, texts.get(entry.filename) or good.read(entry))
            args = [f'{held}/bin/{tool}', before, broken, f'{work}/{number}']
            if tool == 'count':
                args = [f'{held}/bin/{tool}', os.path.dirname(edits[0][0]), before, broken, f'{here}/lifted.tsv', f'{here}/owners.tsv', f'{work}/order.tsv']
            said = subprocess.run(args, capture_output=True, text=True)
            os.remove(broken)
            lines = [line.strip() for line in (said.stdout + said.stderr).splitlines() if name in line]
            good_refusal = said.returncode == 1 and bool(lines)
            refused += good_refusal
            print(f'{"refused" if good_refusal else "NOT REFUSED"} ({tool}, exit {said.returncode}): {wrong}: {lines[0][:260] if lines else said.stderr[-400:]}', flush=True)
    raise SystemExit(0 if refused == len(chosen) else 1)


if __name__ == '__main__':
    main()
