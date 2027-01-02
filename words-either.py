"""words-either.py: run by words2.py (then=words-either.py), after its set-up. Made past-time searches with OR over documents, today's form and the form of the load test (load=F), rows, ranks and order compared; each line of the raw file is one search.
most=<minutes, 40>: it asks no further search after that and says how many it asked. documents=<8>: twelve searches are made from each."""
import random
NEW = opt.get('load', 'F'); LAST_ = time.time() + float(opt.get('most', 40)) * 60
if True:
    last_ = psql("select to_char(max(created_at) at time zone 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"') from z_places.documents").strip(); most_ = psql("select project_key from z_places.documents group by 1 order by count(*) desc limit 1").strip()
    some_ = [l.split('\t') for l in psql("""select (array_agg(a.w order by md5(a.w)))[1], (array_agg(a.w order by md5(a.w)))[2], (array_agg(a.w order by md5(a.w)))[3], (select x.lexeme || ' ' || y.lexeme from unnest(d.search) x, unnest(x.positions) p, unnest(d.search) y where p + 1 = any(y.positions) and x.lexeme ~ '^[a-z]{3,}$' and y.lexeme ~ '^[a-z]{3,}$' order by md5(x.lexeme || y.lexeme) limit 1)
 from (select artifact_id, search from z_places.documents where length(search) > 50 order by md5(artifact_id::text || 'either') limit """ + str(int(opt.get('documents', 8))) + """) d cross join lateral (select lexeme as w from unnest(d.search) where lexeme ~ '^[a-z]{3,}$') a group by d.artifact_id, d.search""").splitlines() if l.count('\t') == 3]
    tally = collections.Counter(); wrong_ = 0; took = {'A': [], NEW: []}; planned_ = len(some_) * 12
    for i, (x, y, z, pair) in enumerate(some_):
        other = some_[(i + 1) % len(some_)]
        for text in (f'{x} OR {other[0]}', f'"{pair}" OR {other[1]}', f'{y} OR "{other[3]}"', f'{x} {y} OR {other[2]} -{z}', f'{other[0]} OR {y} OR {z}', f'{x} OR -{z}' if i < 2 else f'{x} or {other[0]}'):
            for project in ('', most_):
                if time.time() > LAST_: tally['not asked'] += 1; continue
                r = dict(query=text, target='/x?q=x' + ('&project=' + U.quote(project) if project else ''), as_of=last_); r['T'] = psql(BEGIN + f"prepare z_d{TYPES} as {opener.replace('@CUT@', r['as_of'])}\nselect querytree(q.tsq) = 'T' from q;\nexecute z_d({args(r)[1]});\nrollback;\n").strip() == 't'
                t_ = time.time(); a = listed('A', r); t1_ = time.time(); b = listed(NEW, r); t2_ = time.time(); sort_ = 'with OR' if ' OR ' in text else 'with a small or'
                out.write(json.dumps(dict(kind='either', document=i, sort=sort_, project=bool(project), old_way=r['T'], today_s=round(t1_ - t_, 3), new_s=round(t2_ - t1_, 3), cut=a is None or b is None, same=a == b if a is not None and b is not None else None, rows=len([l for l in a.splitlines() if l]) if a else 0)) + '\n'); out.flush()
                if a is None or b is None: tally['cut'] += 1; continue
                if not r['T']: took['A'].append(t1_ - t_); took[NEW].append(t2_ - t1_)
                tally[sort_] += 1; tally[sort_ + ', with a row'] += bool(a.strip()); wrong_ += a != b
        print(f"MADE WITH OR, {i + 1} of {len(some_)} documents: {tally['with OR'] + tally['with a small or'] - wrong_} of {tally['with OR'] + tally['with a small or']} the same, cut {tally['cut']}, {(time.time() - LAST_) / 60 + float(opt.get('most', 40)):.0f} minutes", flush=True)
    print('MADE SEARCHES WITH OR, rows, ranks and order as today in', tally['with OR'] + tally['with a small or'] - wrong_, 'of', tally['with OR'] + tally['with a small or'], '|', dict(tally), flush=True); bad += wrong_
    if took['A']: print(f"TIMES, asked one after the other, today's form first: middle {S.median(took['A']):.2f} s today, {S.median(took[NEW]):.2f} s the new form, largest {max(took['A']):.1f} and {max(took[NEW]):.1f} | of {planned_} planned {tally['not asked']} not asked", flush=True)
    if tally['with OR, with a row'] < 20: print('THE SEARCHES WITH OR PROVE LITTLE: too few with a row')
