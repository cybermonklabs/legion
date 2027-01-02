"""move.py <packed sources.json> <head> [report]: takes the server's tests off /api/v1, in the form of the addresses that main serves.

It changes a function only where it asks an old address and never the new one beside it. It writes srv/edit.<head>.json
({path: new text}) and prints each place that it leaves, with the reason."""
import json, re, sys, collections

D = 'packages/envoy/internal/dispatch/'
T = D + 'api/tests/'
HEADS = {
    'H1': [D + 'api/apitest/'] + [T + x + '/' for x in ('conversations', 'asks', 'going', 'workflow', 'closes', 'checks', 'writes')],
    'H2': [T + x + '/' for x in ('requests', 'documents', 'artifacts', 'issues', 'issuestate', 'issuelists', 'graph', 'legion', 'rest', 'plain')],
    'H3': [T + 'search/'],  # and the search helpers and lines under the directories of H1
    'H4': [T + x + '/' for x in ('access', 'sight', 'routes', 'projects')],
    'H5': ['packages/envoy/cmd/dispatch/', 'packages/envoy/cmd/dispatch-side-by-side/'] + [D + x + '/' for x in ('accesslog', 'routes', 'httpanswer', 'outbox', 'textversions', 'sidebyside')],
}
OWNER = r'"/api/v1/(?:issues|artifacts)/"\s*\+\s*[^"`\n]+?\+\s*"/events(?=["?])|/api/v1/(?:issues|artifacts)/%s/events(?=["?])'
LOG = r'/api/v1/events/log\b'
SEARCH = r'/api/v1/search(?:/results)?(?![\w/-])'
OLD = {'events': OWNER, 'log': LOG, 'search': SEARCH}
NEW = {'events': r'/api/v2/(?:issues|artifacts)/[^`\n]{0,60}?/events|/api/v2/events', 'log': r'/api/v2/events', 'search': r'/api/v2/search-results|/api/v2/search\?'}
AT_A_CUT = r'WithAsOf|as_of|AsOfParameter|asOf[A-Z]|AsOf[A-Z]'


def close(s, i):
    """The index after the bracket that closes the one at i, past strings, runes and comments."""
    pair = {'(': ')', '[': ']', '{': '}'}
    stack = []
    while i < len(s):
        c = s[i]
        if c == '"':
            i += 1
            while s[i] != '"':
                i += 2 if s[i] == '\\' else 1
        elif c == '`':
            i = s.index('`', i + 1)
        elif c == "'":
            i += 1
            while s[i] != "'":
                i += 2 if s[i] == '\\' else 1
        elif s.startswith('//', i):
            i = s.index('\n', i)
        elif c in pair:
            stack.append(pair[c])
        elif stack and c == stack[-1]:
            stack.pop()
            if not stack:
                return i + 1
        i += 1
    raise ValueError('unbalanced')


def decls(text):
    at = [m.start() for m in re.finditer(r'(?m)^(?:func|var|const|type)\b', text)] + [len(text)]
    return [(at[k], at[k + 1]) for k in range(len(at) - 1)]


def name_of(body):
    m = re.match(r'(?:func (?:\([^)]*\) )?|var |const |type )(\w+|\()', body)
    return m[1] if m else '?'


def addresses(b, fam):
    if fam == 'events':
        b = re.sub(OWNER, lambda m: m[0].replace('/api/v1/', '/api/v2/', 1), b)

        def query(m):
            q = m[2].replace('order=desc', 'sort=-seq')
            return m[1] + re.sub(r'&order=asc|order=asc&?', '', q)
        return re.sub(r'(/api/v2/(?:issues|artifacts)/(?:"[^"`\n]+?"|%s)/events\?)([^"`\n]*)', query, b)
    if fam == 'log':
        return re.sub(LOG, '/api/v2/events', b)
    b = re.sub(SEARCH, '/api/v2/search-results', b)
    return re.sub(r'(/api/v2/search-results\?[^"`\n]*)updated_since=', r'\1from=', b)


def holders(b, fam):
    """For each name that holds an answer of the family, the spans in which it does: [(name, from, to)]."""
    new = NEW[fam]
    paths, out = set(), []
    for m in re.finditer(r'(?m)^[ \t]*(?:const )?(\w+)(?:, \w+)* :?= ((?:fmt\.Sprintf\()?"[^\n]*)$', b):
        if re.search(new, m[2]) and not re.search(r'Request|Serve|Send|AsPerson', m[2]):
            paths.add(m[1])
    for m in re.finditer(r'(?m)(?:^|[{;] ?)[ \t]*(?:if |for )?(?:\w+, )?(\w+) :?= ', b):
        j = m.end()
        end = b.find('\n', j)
        line = b[j:end]
        for k in re.finditer(r'[({\[]', line):
            try:
                e = close(b, j + k.start())
            except ValueError:
                break
            if e > end:
                end = b.find('\n', e)
            break
        statement = b[j:end if end > 0 else len(b)]
        holds = re.search(new, statement) or any(re.search(r'\b' + p + r'\b', statement) for p in paths)
        out.append((m[1], m.start(), bool(holds)))
    return paths, out


def holds(hs, name, at):
    last = None
    for n, pos, yes in hs:
        if n == name and pos < at:
            last = yes
    return last


def decode(b, fam, pkg, left, whole=False):
    _, hs = holders(b, fam)
    paths, _ = holders(b, fam)
    new = NEW[fam]

    def ours(arg, at):
        arg = arg.strip()
        if whole:
            return True
        if re.fullmatch(r'\w+', arg):
            return holds(hs, arg, at)
        return bool(re.search(new, arg)) or any(re.search(r'\b' + p + r'\b', arg) for p in paths)

    edits = []
    if fam in ('events', 'log'):
        for m in re.finditer(r'\b(?:apitest\.)?DecodeBody\[\[\]', b):
            e = close(b, b.index('[', m.start()))
            typ = b[m.end():e - 1]
            if b[e] != '(':
                continue
            z = close(b, e)
            args = b[e + 1:z - 1]
            if ours(args.split(',', 1)[1], m.start()):
                edits.append((m.start(), m.end(), pkg + 'DecodeItems['))
        for m in re.finditer(r'\b((?:apitest\.)?OutsideRead|readAs)\[\[\]', b):
            e = close(b, b.index('[', m.start()))
            z = close(b, e)
            if ours(b[e:z], m.start()):
                edits += [(m.start(), m.end(), m[1] + '[core.PageForTest['), (e - 1, e, ']]'), (z, z, '.Items')]
        for m in re.finditer(r'(?m)^([ \t]*)if err := json\.(?:NewDecoder\((\w+)\.Body\)\.Decode\(&(\w+)\)|Unmarshal\((\w+)\.Body\.Bytes\(\), &(\w+)\)); err != nil \{\n', b):
            v, x = m[2] or m[4], m[3] or m[5]
            if not holds(hs, v, m.start()):
                continue
            stop = close(b, m.end() - 2)
            var = None
            for q in re.finditer(r'(?m)^[ \t]*var ' + x + r' \[\]', b[:m.start()]):
                var = q
            if not var:
                left.append('no var of ' + x)
                continue
            t0 = var.end()
            k = b.find('\n', t0)
            brace = b.find('{', t0)
            t1 = close(b, brace) if 0 <= brace < k else k
            after = b[t1:m.start()]
            edits.append((var.start(), t1 + 1 if not after.strip() else t1 + 1, ''))
            edits.append((m.start() if after.strip() else t1 + 1, stop, f'{m[1]}{x} := {pkg}DecodeItems[{b[t0:t1]}](t, {v})'))
    if fam == 'search':
        for m in re.finditer(r'\b(?:apitest\.)?DecodeBody\[displaymodel\.SearchResponse\]\(', b):
            z = close(b, m.end() - 1)
            if ours(b[m.end():z - 1].split(',', 1)[1], m.start()) is not False:
                edits.append((m.start(), m.end(), pkg + 'DecodeSearch('))
    for s, e, text in sorted(edits, reverse=True):
        b = b[:s] + text + b[e:]
    return b


def reads(b, fam):
    """What of the function still reads an answer in the old form."""
    out = []
    if fam in ('events', 'log'):
        out += re.findall(r'(?:DecodeBody|readAs|OutsideRead|DecodeAnswer|ReadDecoded)\[\[\][^\n]{0,60}', b)
        out += [x for x in re.findall(r'json\.(?:Unmarshal|NewDecoder)\([^\n]{0,70}', b) if not re.search(r'[pP]ayload|r\.Body|\bframe\b|request\.Body', x)]
    else:
        out += [x for x in re.findall(r'json\.(?:Unmarshal|NewDecoder)\([^\n]{0,70}', b) if not re.search(r'[pP]ayload|r\.Body|\(raw,|request\.Body', x)]
        out += re.findall(r'[^\n]*(?:json:|")\\?"results[^\n]{0,60}|[^\n]*(?:updated_since|UpdatedSince|\.Filters\b)[^\n]{0,60}', b)
    return out


def imports(text):
    """Drops each import whose name the file no longer uses."""
    m = re.search(r'(?ms)^import \(\n(.*?)^\)', text)
    if not m:
        return text
    rest = text[m.end():]
    keep = []
    for l in m[1].split('\n'):
        q = re.match(r'\t(?:(\w+) )?"([^"]+)"', l)
        if q:
            n = q[1] or re.sub(r'^go-|\.go$', '', [x for x in q[2].split('/') if not re.fullmatch(r'v\d+', x)][-1])
            if q[2] in ('encoding/json', 'bytes', 'strings', 'net/url', 'net/http', 'slices') or q[2].startswith('github.com/sjawhar/envoy/'):
                if n != '_' and n != '.' and not re.search(r'\b' + re.escape(n) + r'\.', rest):
                    continue
        keep.append(l)
    text = text[:m.start(1)] + '\n'.join(keep) + text[m.end(1):]
    if re.search(r'\bcore\.', rest) and '/internal/dispatch/api/core"' not in text:
        text = re.sub(r'(?m)^(?=\t"github\.com/sjawhar/envoy/)', '\t"github.com/sjawhar/envoy/internal/dispatch/api/core"\n', text, count=1)
    return text


exec(open('/tmp/srv-10462/hand.py').read())


def main():
    src, head = json.load(open(sys.argv[1])), sys.argv[2]
    done, kept, out, used = collections.Counter(), [], {}, set()
    for p, text in src.items():
        if not p.endswith('.go') or not any(p.startswith(x) for x in HEADS[head] + (HEADS['H1'] if head == 'H3' else []) + [D + x for x in WITH.get(head, ())]):
            continue
        if not (p.endswith('_test.go') or '/apitest/' in p):
            continue
        if any(p.endswith(x) for h, xs in WITH.items() for x in xs if h != head):
            continue
        pkg = '' if re.search(r'(?m)^package apitest$', text) else 'apitest.'
        parts, last, changed = [], 0, False
        for s, e in decls(text):
            b = text[s:e]
            k = name_of(b)
            parts.append(text[last:s])
            last = e
            short = p.replace(D, '').replace('api/tests/', '')
            for fam in ('events', 'log', 'search'):
                if (fam == 'search') != (head == 'H3') and any(p.startswith(x) for x in HEADS['H1']):
                    continue
                n = len(re.findall(OLD[fam], b))
                if (short, k) in HELPERS and fam == 'events':
                    b, changed = decode(b, fam, pkg, [], True), True
                if not n:
                    continue
                why = None
                if (short, k) in LEAVE:
                    why = LEAVE[short, k]
                elif (short, '*') in LEAVE:
                    why = LEAVE[short, '*']
                elif re.search(NEW[fam], text[s:e]):
                    why = 'asks old and new'
                elif re.search(AT_A_CUT, b):
                    why = 'at a past time'
                elif fam == 'search' and len(set(re.findall(SEARCH, b))) > 1:
                    why = 'asks both old forms of search'
                elif fam == 'events' and re.search(r'/api/v1/(?:issues|artifacts)/\{\w+\}/events', b):
                    why = 'names the route'
                if why:
                    kept.append((why, fam, short, k, n))
                    continue
                left = []
                b = addresses(b, fam)
                b = decode(b, fam, pkg, left, (short, k) in WHOLE)
                for x in HAND.get((short, k), ()):
                    assert b.count(x[0]) >= 1, (short, k, x[0])
                    b = b.replace(x[0], x[1])
                    used.add((short, k))
                done[fam] += n
                changed = True
                rest = reads(b, fam)
                if (left or rest) and (short, k) not in SEEN:
                    print('LOOK', short, k, left, [r[:110] for r in rest][:4])
            parts.append(b)
        if changed:
            out[p] = imports(''.join(parts) + text[last:])
    for p, f in FILES.get(head, {}).items():
        out[p] = f(out.get(p, src.get(p, '')))
    for k in set(HAND) - used:
        if any((D + 'api/tests/' + k[0]).startswith(x) or (D + k[0]).startswith(x) or k[0].startswith(x) for x in HEADS[head]):
            print('UNUSED', k)
    json.dump(out, open(f'/tmp/srv-10462/edit.{head}.json', 'w'))
    json.dump(kept, open(f'/tmp/srv-10462/kept.{head}.json', 'w'))
    print(head, 'moved', dict(done), 'in', len(out), 'files; left', dict(collections.Counter((w, f) for w, f, *_ in kept)))


main()
