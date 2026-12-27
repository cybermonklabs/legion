package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type applyLayoutObject map[string]any

type applyLayoutCatalog struct {
	tables           map[string]string
	types            map[uint32]applyLayoutObject
	routines         map[uint32]applyLayoutObject
	operators        map[uint32]applyLayoutObject
	relations        map[uint32]applyLayoutObject
	attributes       map[uint32][]applyLayoutObject
	aggregates       map[uint32]applyLayoutObject
	casts            []applyLayoutObject
	triggers         []applyLayoutObject
	trees            []applyLayoutObject
	dependencies     []applyLayoutObject
	support          []applyLayoutObject
	settings         applyLayoutObject
	typeNames        map[uint32]string
	signatures       map[uint32]string
	routineNames     map[string][]uint32
	relationIDs      map[string]uint32
	metadataHashes   map[uint32]string
	executionHashes  map[uint32]string
	layoutTypes      map[uint32]string
	triggerUses      map[uint32][]applyLayoutObject
	extensionObjects map[string]map[uint32]bool
	scalarFamilies   map[[3]uint32]bool
	relationNames    map[string][]string
}

type applyLayoutUse struct {
	owner       string
	table       string
	reason      string
	unsupported bool
}

func applyOrderLayoutDifference(ctx context.Context, deployed, fresh pgmigrate.Querier) (string, error) {
	one, err := applyLayoutTables(ctx, deployed)
	if err != nil {
		return "", err
	}
	other, err := applyLayoutTables(ctx, fresh)
	if err != nil {
		return "", err
	}
	changed := map[string]bool{}
	for name, descriptor := range one {
		if counterpart, ok := other[name]; ok && descriptor != counterpart {
			changed[name] = true
		}
	}
	if len(changed) == 0 {
		return "", nil
	}
	var uses []applyLayoutUse
	for _, side := range []struct {
		name   string
		q      pgmigrate.Querier
		tables map[string]string
	}{
		{"deployed", deployed, one}, {"fresh", fresh, other},
	} {
		catalog, err := applyLayoutRead(ctx, side.q, side.tables)
		if err != nil {
			return "", fmt.Errorf("read %s table-rowtype uses: %w", side.name, err)
		}
		found, err := catalog.assess(changed)
		if err != nil {
			return "", fmt.Errorf("assess %s table-rowtype uses: %w", side.name, err)
		}
		uses = append(uses, found...)
	}
	slices.SortFunc(uses, func(a, b applyLayoutUse) int {
		if a.unsupported != b.unsupported {
			if a.unsupported {
				return 1
			}
			return -1
		}
		return strings.Compare(a.owner+"\x00"+a.table+"\x00"+a.reason, b.owner+"\x00"+b.table+"\x00"+b.reason)
	})
	var ordered, unsupported []string
	for _, use := range slices.Compact(uses) {
		if !changed[use.table] && use.table != "*" {
			continue
		}
		if use.unsupported {
			unsupported = append(unsupported, use.owner+": "+use.reason)
			continue
		}
		names := []string{use.table}
		if use.table == "*" {
			names = names[:0]
			for name := range changed {
				names = append(names, name)
			}
			slices.Sort(names)
		}
		var before, after []string
		for _, name := range names {
			before = append(before, one[name])
			after = append(after, other[name])
		}
		ordered = append(ordered, "ordered table-rowtype interfaces used by "+use.owner+" ("+use.reason+"):\n"+
			schemaDiff(strings.Join(before, "\n"), strings.Join(after, "\n")))
	}
	var result []string
	if len(ordered) != 0 {
		result = append(result, "the schemas differ in their "+strings.Join(ordered, "\n"))
	}
	if len(unsupported) != 0 {
		result = append(result, "unsupported ordered table-rowtype comparison:\n"+strings.Join(unsupported, "\n")+
			"\nThe comparison's team can repair the reviewed summary and bindings with independent review, or give an unmerged, unshipped migration a newer version to remove its reordered pair; do not renumber a merged migration.")
	}
	return strings.Join(result, "\n"), nil
}

func applyLayoutTables(ctx context.Context, q pgmigrate.Querier) (map[string]string, error) {
	read, err := q.Query(ctx, `select n.nspname, c.relname,
		jsonb_build_array(n.nspname,c.relname,coalesce(jsonb_agg(jsonb_build_array(a.attname,tn.nspname,t.typname,a.atttypmod) order by a.attnum)
		filter (where a.attnum > 0 and not a.attisdropped),'[]'::jsonb))::text
		from pg_class c join pg_namespace n on n.oid=c.relnamespace
		left join pg_attribute a on a.attrelid=c.oid and a.attnum>0 and not a.attisdropped
		left join pg_type t on t.oid=a.atttypid left join pg_namespace tn on tn.oid=t.typnamespace
		where `+comparedRelations+` group by n.nspname,c.relname order by n.nspname collate "C",c.relname collate "C"`)
	if err != nil {
		return nil, err
	}
	defer read.Close()
	tables := map[string]string{}
	for read.Next() {
		var schema, name, descriptor string
		if err := read.Scan(&schema, &name, &descriptor); err != nil {
			return nil, err
		}
		tables[applyLayoutName(schema, name)] = descriptor
	}
	return tables, read.Err()
}

const applyLayoutCatalogQuery = `
select 'type',t.oid::bigint,to_jsonb(t)||jsonb_build_object('schema',n.nspname,
	'typinput',t.typinput::oid,'typoutput',t.typoutput::oid,'typreceive',t.typreceive::oid,'typsend',t.typsend::oid,
	'typmodin',t.typmodin::oid,'typmodout',t.typmodout::oid,'typanalyze',t.typanalyze::oid,'typsubscript',t.typsubscript::oid,
	'range_subtype',coalesce(r.rngsubtype,0),'extensions',coalesce((select jsonb_agg(jsonb_build_object('name',e.extname,'version',e.extversion) order by e.extname)
	from pg_depend d join pg_extension e on e.oid=d.refobjid where d.classid='pg_type'::regclass and d.objid=t.oid
	and d.refclassid='pg_extension'::regclass and d.deptype='e'),'[]'::jsonb))
	from pg_type t join pg_namespace n on n.oid=t.typnamespace left join pg_range r on r.rngtypid=t.oid or r.rngmultitypid=t.oid
union all select 'routine',p.oid::bigint,to_jsonb(p)||jsonb_build_object('schema',n.nspname,'language',l.lanname,
	'proargtypes',p.proargtypes::oid[],'prosupport',p.prosupport::oid,'owner',pg_get_userbyid(p.proowner),
	'sqlbody',case when p.prosqlbody is not null then pg_get_function_sqlbody(p.oid) end,
	'extensions',coalesce((select jsonb_agg(jsonb_build_object('name',e.extname,'version',e.extversion) order by e.extname)
		from pg_depend d join pg_extension e on e.oid=d.refobjid where d.classid='pg_proc'::regclass and d.objid=p.oid
		and d.refclassid='pg_extension'::regclass and d.deptype='e'),'[]'::jsonb))
	from pg_proc p join pg_namespace n on n.oid=p.pronamespace join pg_language l on l.oid=p.prolang
union all select 'operator',o.oid::bigint,to_jsonb(o)||jsonb_build_object('schema',n.nspname,'oprcode',o.oprcode::oid,'oprrest',o.oprrest::oid,'oprjoin',o.oprjoin::oid)
	from pg_operator o join pg_namespace n on n.oid=o.oprnamespace
union all select 'relation',c.oid::bigint,to_jsonb(c)||jsonb_build_object('schema',n.nspname)
	from pg_class c join pg_namespace n on n.oid=c.relnamespace
union all select 'attribute',a.attrelid::bigint,jsonb_build_object('attname',a.attname,'attnum',a.attnum,
	'atttypid',a.atttypid,'atttypmod',a.atttypmod,'attndims',a.attndims,'attcollation',a.attcollation,
	'collation',case when a.attcollation<>0 then (select cn.nspname||'.'||co.collname from pg_collation co join pg_namespace cn on cn.oid=co.collnamespace where co.oid=a.attcollation) end)
	from pg_attribute a where a.attnum>0 and not a.attisdropped
union all select 'aggregate',a.aggfnoid::oid::bigint,to_jsonb(a)||jsonb_build_object('aggtransfn',a.aggtransfn::oid,'aggfinalfn',a.aggfinalfn::oid,
	'aggcombinefn',a.aggcombinefn::oid,'aggserialfn',a.aggserialfn::oid,'aggdeserialfn',a.aggdeserialfn::oid,
	'aggmtransfn',a.aggmtransfn::oid,'aggminvtransfn',a.aggminvtransfn::oid,'aggmfinalfn',a.aggmfinalfn::oid) from pg_aggregate a
union all select 'cast',c.oid::bigint,to_jsonb(c)||jsonb_build_object('castfunc',c.castfunc::oid) from pg_cast c
union all select 'trigger',t.oid::bigint,to_jsonb(t) from pg_trigger t
union all select 'dependency',d.objid::bigint,to_jsonb(d)||jsonb_build_object('class',d.classid::regclass::text,'refclass',d.refclassid::regclass::text) from pg_depend d
union all select 'tree',a.oid::bigint,jsonb_build_object('owner',format('default %I.%I.%I',n.nspname,c.relname,col.attname),'tree',a.adbin::text)
	from pg_attrdef a join pg_class c on c.oid=a.adrelid join pg_namespace n on n.oid=c.relnamespace join pg_attribute col on col.attrelid=c.oid and col.attnum=a.adnum
	where a.oid>=16384
union all select 'tree',c.oid::bigint,jsonb_build_object('owner',format('constraint %I.%I',n.nspname,c.conname),'tree',c.conbin::text)
	from pg_constraint c join pg_namespace n on n.oid=c.connamespace where c.conbin is not null and c.oid>=16384
union all select 'tree',c.oid::bigint,jsonb_build_object('owner',format('index %I.%I',n.nspname,c.relname),'tree',concat_ws(' ',i.indexprs,i.indpred))
	from pg_index i join pg_class c on c.oid=i.indexrelid join pg_namespace n on n.oid=c.relnamespace where (i.indexprs is not null or i.indpred is not null) and c.oid>=16384
union all select 'tree',c.oid::bigint,jsonb_build_object('owner',format('partition %I.%I',n.nspname,c.relname),'tree',p.partexprs::text)
	from pg_partitioned_table p join pg_class c on c.oid=p.partrelid join pg_namespace n on n.oid=c.relnamespace where p.partexprs is not null
union all select 'tree',c.oid::bigint,jsonb_build_object('owner',format('partition bound %I.%I',n.nspname,c.relname),'tree',c.relpartbound::text)
	from pg_class c join pg_namespace n on n.oid=c.relnamespace where c.relpartbound is not null
union all select 'tree',p.oid::bigint,jsonb_build_object('owner',format('policy %I.%I.%I',n.nspname,c.relname,p.polname),'tree',concat_ws(' ',p.polqual,p.polwithcheck))
	from pg_policy p join pg_class c on c.oid=p.polrelid join pg_namespace n on n.oid=c.relnamespace
union all select 'tree',p.oid::bigint,jsonb_build_object('owner',format('publication filter %I.%I',n.nspname,c.relname),'tree',p.prqual::text)
	from pg_publication_rel p join pg_class c on c.oid=p.prrelid join pg_namespace n on n.oid=c.relnamespace where p.prqual is not null
union all select 'tree',r.oid::bigint,jsonb_build_object('owner',format('rule %I.%I.%I',n.nspname,c.relname,r.rulename),'tree',concat_ws(' ',r.ev_qual,r.ev_action))
	from pg_rewrite r join pg_class c on c.oid=r.ev_class join pg_namespace n on n.oid=c.relnamespace where r.oid>=16384
union all select 'tree',s.oid::bigint,jsonb_build_object('owner',format('statistics %I.%I',n.nspname,s.stxname),'tree',s.stxexprs::text)
	from pg_statistic_ext s join pg_namespace n on n.oid=s.stxnamespace where s.stxexprs is not null
union all select 'tree',t.oid::bigint,jsonb_build_object('owner',format('trigger condition %I.%I.%I',n.nspname,c.relname,t.tgname),'tree',t.tgqual::text)
	from pg_trigger t join pg_class c on c.oid=t.tgrelid join pg_namespace n on n.oid=c.relnamespace where t.tgqual is not null
union all select 'tree',t.oid::bigint,jsonb_build_object('owner',format('domain default %I.%I',n.nspname,t.typname),'tree',t.typdefaultbin::text)
	from pg_type t join pg_namespace n on n.oid=t.typnamespace where t.typdefaultbin is not null and t.oid>=16384
union all select 'support',i.indexrelid::bigint,jsonb_build_object('catalog','index','owner',format('index %I.%I',n.nspname,c.relname),
	'relation',i.indrelid,'classes',i.indclass::oid[],'keys',i.indkey::smallint[],'key_count',i.indnkeyatts)
	from pg_index i join pg_class c on c.oid=i.indexrelid join pg_namespace n on n.oid=c.relnamespace where c.oid>=16384 and n.nspname not like 'pg_toast%'
union all select 'support',p.partrelid::bigint,jsonb_build_object('catalog','partition','owner',format('partition %I.%I',n.nspname,c.relname),
	'relation',p.partrelid,'classes',p.partclass::oid[],'keys',p.partattrs::smallint[],'key_count',p.partnatts)
	from pg_partitioned_table p join pg_class c on c.oid=p.partrelid join pg_namespace n on n.oid=c.relnamespace
union all select 'support',o.oid::bigint,to_jsonb(o)||jsonb_build_object('catalog','opclass','schema',n.nspname) from pg_opclass o join pg_namespace n on n.oid=o.opcnamespace
union all select 'support',p.oid::bigint,to_jsonb(p)||jsonb_build_object('catalog','amproc','amproc',p.amproc::oid) from pg_amproc p
union all select 'support',o.oid::bigint,to_jsonb(o)||jsonb_build_object('catalog','amop') from pg_amop o
union all select 'support',e.oid::bigint,to_jsonb(e)||jsonb_build_object('catalog','event trigger','evtfoid',e.evtfoid::oid) from pg_event_trigger e
union all select 'support',a.oid::bigint,to_jsonb(a)||jsonb_build_object('catalog','access method','amhandler',a.amhandler::oid) from pg_am a
union all select 'support',f.oid::bigint,to_jsonb(f)||jsonb_build_object('catalog','family','schema',n.nspname) from pg_opfamily f join pg_namespace n on n.oid=f.opfnamespace
union all select 'support',e.oid::bigint,to_jsonb(e)||jsonb_build_object('catalog','extension') from pg_extension e
union all select 'support',c.oid::bigint,jsonb_build_object('catalog','exclusion','owner',format('exclusion %I.%I',n.nspname,c.conname),'operators',c.conexclop)
	from pg_constraint c join pg_namespace n on n.oid=c.connamespace where c.conexclop is not null
union all select 'support',p.oid::bigint,to_jsonb(p)||jsonb_build_object('catalog','text search parser') from pg_ts_parser p where p.oid>=16384
union all select 'support',t.oid::bigint,to_jsonb(t)||jsonb_build_object('catalog','text search template') from pg_ts_template t where t.oid>=16384
union all select 'support',c.oid::bigint,to_jsonb(c)||jsonb_build_object('catalog','conversion') from pg_conversion c where c.oid>=16384`

func applyLayoutRead(ctx context.Context, q pgmigrate.Querier, tables map[string]string) (catalog *applyLayoutCatalog, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			catalog = nil
			err = fmt.Errorf("unsupported catalog input: %v", recovered)
		}
	}()
	beginner, ok := q.(interface {
		BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
	})
	if !ok {
		return nil, fmt.Errorf("catalog reader cannot open its read-only transaction")
	}
	tx, err := beginner.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() {
		if rollbackErr := tx.Rollback(ctx); err == nil && rollbackErr != nil {
			err = rollbackErr
		}
	}()
	var originalSettings []byte
	if err := tx.QueryRow(ctx, `select jsonb_build_object('search_path',current_setting('search_path'),'schemas',current_schemas(true),'server',current_setting('server_version_num'))`).Scan(&originalSettings); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, "set local search_path = ''"); err != nil {
		return nil, err
	}
	c := &applyLayoutCatalog{
		tables: tables, types: map[uint32]applyLayoutObject{}, routines: map[uint32]applyLayoutObject{},
		operators: map[uint32]applyLayoutObject{}, relations: map[uint32]applyLayoutObject{},
		attributes: map[uint32][]applyLayoutObject{}, aggregates: map[uint32]applyLayoutObject{},
	}
	read, err := tx.Query(ctx, applyLayoutCatalogQuery)
	if err != nil {
		return nil, err
	}
	defer read.Close()
	for read.Next() {
		var kind string
		var id int64
		var data []byte
		if err := read.Scan(&kind, &id, &data); err != nil {
			return nil, err
		}
		var object applyLayoutObject
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if err := decoder.Decode(&object); err != nil {
			return nil, err
		}
		object["oid"] = json.Number(strconv.FormatInt(id, 10))
		switch kind {
		case "type":
			c.types[uint32(id)] = object
		case "routine":
			c.routines[uint32(id)] = object
		case "operator":
			c.operators[uint32(id)] = object
		case "relation":
			c.relations[uint32(id)] = object
		case "attribute":
			c.attributes[uint32(id)] = append(c.attributes[uint32(id)], object)
		case "aggregate":
			c.aggregates[uint32(id)] = object
		case "cast":
			c.casts = append(c.casts, object)
		case "trigger":
			c.triggers = append(c.triggers, object)
		case "tree":
			c.trees = append(c.trees, object)
		case "dependency":
			c.dependencies = append(c.dependencies, object)
		case "support":
			c.support = append(c.support, object)
		case "settings":
			c.settings = object
		default:
			return nil, fmt.Errorf("unknown layout catalog section %q", kind)
		}
	}
	if err := json.Unmarshal(originalSettings, &c.settings); err != nil {
		return nil, err
	}
	return c, read.Err()
}

func applyLayoutName(schema, name string) string {
	return applyLayoutIdentifier(schema) + "." + applyLayoutIdentifier(name)
}

func applyLayoutIdentifier(name string) string {
	for i, ch := range name {
		if ch >= 'a' && ch <= 'z' || ch == '_' || i > 0 && (ch >= '0' && ch <= '9' || ch == '$') {
			continue
		}
		return pgx.Identifier{name}.Sanitize()
	}
	if name == "" {
		return `""`
	}
	return name
}

func applyLayoutString(o applyLayoutObject, key string) string {
	switch value := o[key].(type) {
	case string:
		return value
	case json.Number:
		return string(value)
	case nil:
		return ""
	default:
		return fmt.Sprint(value)
	}
}

func applyLayoutOID(o applyLayoutObject, key string) uint32 {
	value, exists := o[key]
	if !exists || value == nil {
		panic("missing catalog identity " + key)
	}
	n, err := strconv.ParseUint(applyLayoutString(o, key), 10, 32)
	if err != nil {
		panic("unresolved catalog identity " + key + ": " + fmt.Sprint(value))
	}
	return uint32(n)
}

func applyLayoutBool(o applyLayoutObject, key string) bool { value, _ := o[key].(bool); return value }

func applyLayoutIDs(value any) []uint32 {
	if value == nil {
		return nil
	}
	values, ok := value.([]any)
	if !ok {
		panic("unread catalog identity array: " + fmt.Sprint(value))
	}
	result := make([]uint32, 0, len(values))
	for _, entry := range values {
		id, err := strconv.ParseUint(fmt.Sprint(entry), 10, 32)
		if err != nil {
			panic("unresolved catalog array identity: " + fmt.Sprint(entry))
		}
		result = append(result, uint32(id))
	}
	return result
}

func applyLayoutHash(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }

type applyLayoutNode struct {
	family      string
	fields      map[string]string
	children    map[string]*applyLayoutNode
	lists       map[string][]*applyLayoutNode
	childStarts map[string][]int
	parent      *applyLayoutNode
}

type applyLayoutToken struct {
	text  string
	start int
	end   int
}

func applyLayoutNodes(text string) ([]*applyLayoutNode, error) {
	var tokens []applyLayoutToken
	for at := 0; at < len(text); {
		if strings.ContainsRune(" \n\t", rune(text[at])) {
			at++
			continue
		}
		start := at
		if strings.ContainsRune("{}()", rune(text[at])) {
			at++
		} else {
			for at < len(text) && !strings.ContainsRune(" \n\t{}()", rune(text[at])) {
				if text[at] == '\\' && at+1 < len(text) {
					at += 2
				} else {
					at++
				}
			}
		}
		tokens = append(tokens, applyLayoutToken{text[start:at], start, at})
	}
	matching := map[int]int{}
	var stack []int
	for i, token := range tokens {
		switch token.text {
		case "{", "(":
			stack = append(stack, i)
		case "}", ")":
			if len(stack) == 0 {
				return nil, fmt.Errorf("unmatched stored-node delimiter at %d", token.start)
			}
			open := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if (tokens[open].text == "{") != (token.text == "}") {
				return nil, fmt.Errorf("mismatched stored-node delimiter at %d", token.start)
			}
			matching[open] = i
		}
	}
	if len(stack) != 0 {
		return nil, fmt.Errorf("unclosed stored-node delimiter")
	}
	var nodes []*applyLayoutNode
	byStart := map[int]*applyLayoutNode{}
	var ancestors []*applyLayoutNode
	var ancestorEnds []int
	for i, token := range tokens {
		if token.text != "{" {
			continue
		}
		end := matching[i]
		if i+1 >= end {
			return nil, fmt.Errorf("empty stored node")
		}
		node := &applyLayoutNode{family: tokens[i+1].text, fields: map[string]string{}, children: map[string]*applyLayoutNode{}, lists: map[string][]*applyLayoutNode{}, childStarts: map[string][]int{}}
		for len(ancestorEnds) != 0 && i > ancestorEnds[len(ancestorEnds)-1] {
			ancestors = ancestors[:len(ancestors)-1]
			ancestorEnds = ancestorEnds[:len(ancestorEnds)-1]
		}
		if len(ancestors) != 0 {
			node.parent = ancestors[len(ancestors)-1]
		}
		ancestors = append(ancestors, node)
		ancestorEnds = append(ancestorEnds, end)
		for at := i + 2; at < end; {
			field := tokens[at].text
			if !strings.HasPrefix(field, ":") || at+1 >= end {
				return nil, fmt.Errorf("unread %s field %q", node.family, field)
			}
			value := at + 1
			last := value
			if close, ok := matching[value]; ok {
				last = close
			}
			if field == ":constvalue" && value+1 < end && tokens[value+1].text == "[" {
				last = value + 1
				for last < end && tokens[last].text != "]" {
					last++
				}
				if last == end {
					return nil, fmt.Errorf("unclosed constant datum")
				}
			}
			node.fields[field[1:]] = text[tokens[value].start:tokens[last].end]
			if tokens[value].text == "{" {
				node.childStarts[field[1:]] = []int{tokens[value].start}
			} else if tokens[value].text == "(" {
				for child := value + 1; child < last; {
					if tokens[child].text == "{" {
						node.childStarts[field[1:]] = append(node.childStarts[field[1:]], tokens[child].start)
					}
					if close, ok := matching[child]; ok {
						child = close + 1
					} else {
						child++
					}
				}
			}
			at = last + 1
		}
		nodes = append(nodes, node)
		byStart[token.start] = node
	}
	for _, node := range nodes {
		for key, starts := range node.childStarts {
			for _, start := range starts {
				node.lists[key] = append(node.lists[key], byStart[start])
			}
			if len(starts) == 1 {
				node.children[key] = byStart[starts[0]]
			}
		}
		node.childStarts = nil
	}
	return nodes, nil
}

func applyLayoutNodeIDs(value string) ([]uint32, error) {
	if value == "<>" {
		return nil, nil
	}
	if strings.HasPrefix(value, "(o") {
		value = strings.TrimSuffix(strings.TrimPrefix(value, "(o"), ")")
	}
	var ids []uint32
	for _, part := range strings.Fields(value) {
		id, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("unread catalog reference %q", value)
		}
		ids = append(ids, uint32(id))
	}
	return ids, nil
}

func (c *applyLayoutCatalog) typeName(id uint32) string {
	if name, ok := c.typeNames[id]; ok {
		return name
	}
	t, ok := c.types[id]
	if !ok {
		return ""
	}
	name := applyLayoutName(applyLayoutString(t, "schema"), applyLayoutString(t, "typname"))
	if c.typeNames == nil {
		c.typeNames = map[uint32]string{}
	}
	c.typeNames[id] = name
	return name
}

func (c *applyLayoutCatalog) signature(id uint32) string {
	if signature, ok := c.signatures[id]; ok {
		return signature
	}
	p, ok := c.routines[id]
	if !ok {
		return ""
	}
	var args []string
	for _, id := range applyLayoutIDs(p["proargtypes"]) {
		args = append(args, c.typeName(id))
	}
	signature := applyLayoutName(applyLayoutString(p, "schema"), applyLayoutString(p, "proname")) + "(" + strings.Join(args, ",") + ")"
	if c.signatures == nil {
		c.signatures = map[uint32]string{}
	}
	c.signatures[id] = signature
	return signature
}

func (c *applyLayoutCatalog) routineMetadataObject(p applyLayoutObject) applyLayoutObject {
	typeNames := func(value any) any {
		if value == nil {
			return nil
		}
		result := []string{}
		for _, id := range applyLayoutIDs(value) {
			name := c.typeName(id)
			if name == "" {
				panic(fmt.Sprintf("unresolved routine argument type %d", id))
			}
			result = append(result, name)
		}
		return result
	}
	var support, variadic any
	if id := applyLayoutOID(p, "prosupport"); id != 0 {
		support = c.signature(id)
		if support == "" {
			panic(fmt.Sprintf("unresolved routine support %d", id))
		}
	}
	if id := applyLayoutOID(p, "provariadic"); id != 0 {
		variadic = c.typeName(id)
		if variadic == "" {
			panic(fmt.Sprintf("unresolved variadic type %d", id))
		}
	}
	result := c.typeName(applyLayoutOID(p, "prorettype"))
	if result == "" {
		panic("unresolved routine result type")
	}
	metadata := applyLayoutObject{
		"acl": p["proacl"], "all_argument_types": typeNames(p["proallargtypes"]), "argument_modes": p["proargmodes"],
		"argument_names": p["proargnames"], "argument_types": typeNames(p["proargtypes"]), "config": p["proconfig"],
		"default_count": p["pronargdefaults"], "defaults_captured_pg_node_tree": p["proargdefaults"],
		"extension_memberships": p["extensions"], "kind": p["prokind"], "language": p["language"], "leakproof": p["proleakproof"],
		"library": p["probin"], "owner": nil, "parallel": p["proparallel"], "result": result,
		"returns_set": p["proretset"], "security_definer": p["prosecdef"], "strict": p["proisstrict"],
		"support": support, "symbol": nil, "transforms": typeNames(p["protrftypes"]), "variadic": variadic, "volatility": p["provolatile"],
	}
	if applyLayoutBool(p, "prosecdef") {
		metadata["owner"] = p["owner"]
	}
	if applyLayoutString(p, "language") == "c" {
		metadata["symbol"] = p["prosrc"]
	}
	return metadata
}

func applyLayoutJSON(value any) string {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		panic(err)
	}
	return strings.TrimSuffix(encoded.String(), "\n")
}

func (c *applyLayoutCatalog) routineMetadata(p applyLayoutObject) string {
	id := applyLayoutOID(p, "oid")
	if hash, ok := c.metadataHashes[id]; ok {
		return hash
	}
	hash := applyLayoutHash(applyLayoutJSON(c.routineMetadataObject(p)))
	if c.metadataHashes == nil {
		c.metadataHashes = map[uint32]string{}
	}
	c.metadataHashes[id] = hash
	return hash
}

func (c *applyLayoutCatalog) executionIdentity(p applyLayoutObject) string {
	id := applyLayoutOID(p, "oid")
	if hash, ok := c.executionHashes[id]; ok {
		return hash
	}
	metadata := c.routineMetadataObject(p)
	delete(metadata, "symbol")
	delete(metadata, "transforms")
	metadata["extensions"] = metadata["extension_memberships"]
	delete(metadata, "extension_memberships")
	metadata["parsed_definition"] = nil
	hash := applyLayoutHash(applyLayoutJSON(metadata))
	if c.executionHashes == nil {
		c.executionHashes = map[uint32]string{}
	}
	c.executionHashes[id] = hash
	return hash
}

func (c *applyLayoutCatalog) changedTypes(changed map[string]bool) map[uint32]string {
	result := map[uint32]string{}
	for _, relation := range c.relations {
		name := applyLayoutName(applyLayoutString(relation, "schema"), applyLayoutString(relation, "relname"))
		if changed[name] {
			result[applyLayoutOID(relation, "reltype")] = name
		}
	}
	for again := true; again; {
		again = false
		for id, t := range c.types {
			if result[id] != "" {
				continue
			}
			for _, key := range []string{"typbasetype", "typelem", "range_subtype"} {
				if name := result[applyLayoutOID(t, key)]; name != "" {
					result[id] = name
					again = true
					break
				}
			}
		}
	}
	return result
}

func (c *applyLayoutCatalog) assess(changed map[string]bool) (uses []applyLayoutUse, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			uses = append(uses, applyLayoutUse{"catalog", "*", fmt.Sprint(recovered), true})
		}
	}()
	c.typeNames = nil
	c.signatures = nil
	c.metadataHashes = nil
	c.executionHashes = nil
	c.routineNames = map[string][]uint32{}
	for id, p := range c.routines {
		name := applyLayoutString(p, "proname")
		c.routineNames[name] = append(c.routineNames[name], id)
	}
	c.relationIDs = map[string]uint32{}
	for id, relation := range c.relations {
		c.relationIDs[applyLayoutName(applyLayoutString(relation, "schema"), applyLayoutString(relation, "relname"))] = id
	}
	c.triggerUses = map[uint32][]applyLayoutObject{}
	for _, trigger := range c.triggers {
		id := applyLayoutOID(trigger, "tgfoid")
		c.triggerUses[id] = append(c.triggerUses[id], trigger)
	}
	c.extensionObjects = map[string]map[uint32]bool{}
	for _, dependency := range c.dependencies {
		if applyLayoutString(dependency, "deptype") != "e" {
			continue
		}
		class := strings.TrimPrefix(applyLayoutString(dependency, "class"), "pg_catalog.")
		if c.extensionObjects[class] == nil {
			c.extensionObjects[class] = map[uint32]bool{}
		}
		c.extensionObjects[class][applyLayoutOID(dependency, "objid")] = true
	}
	c.scalarFamilies = map[[3]uint32]bool{}
	c.relationNames = map[string][]string{}
	for name, id := range c.relationIDs {
		short := applyLayoutString(c.relations[id], "relname")
		c.relationNames[short] = append(c.relationNames[short], name)
	}
	changedTypes := c.changedTypes(changed)
	c.layoutTypes = changedTypes
	version, versionErr := strconv.Atoi(applyLayoutString(c.settings, "server"))
	if versionErr != nil || version/10000 != 18 || fmt.Sprint(c.settings["schemas"]) != "[pg_catalog public]" {
		uses = append(uses, applyLayoutUse{"catalog settings", "*", "reviewed PostgreSQL major version or effective search path changed", true})
	}
	for id, t := range c.types {
		if id < 16384 {
			continue
		}
		for _, key := range []string{"typbasetype", "range_subtype"} {
			if base := applyLayoutOID(t, key); base != 0 {
				if table := changedTypes[base]; table != "" {
					uses = append(uses, applyLayoutUse{c.typeName(id), table, "declared composite domain/range base", false})
				}
			}
		}
	}
	for id, attributes := range c.attributes {
		r := c.relations[id]
		if r == nil || id < 16384 {
			continue
		}
		owner := "column of " + c.relationName(id)
		for _, a := range attributes {
			if table := changedTypes[applyLayoutOID(a, "atttypid")]; table != "" {
				uses = append(uses, applyLayoutUse{owner + "." + applyLayoutString(a, "attname"), table, "declared composite column", false})
			}
		}
	}
	for _, object := range c.trees {
		found, treeErr := c.treeUses(applyLayoutString(object, "owner"), applyLayoutString(object, "tree"), changedTypes)
		if treeErr != nil {
			return nil, treeErr
		}
		uses = append(uses, found...)
	}
	for id, p := range c.routines {
		if id < 16384 {
			continue
		}
		owner := c.signature(id)
		review, reviewed := applyLayoutReviews[owner]
		declared := append([]uint32{applyLayoutOID(p, "prorettype")}, applyLayoutIDs(p["proallargtypes"])...)
		for position, typeID := range applyLayoutIDs(p["proargtypes"]) {
			if !c.namedRowInput(id, review, position) {
				declared = append(declared, typeID)
			}
		}
		if aggregate := c.aggregates[id]; aggregate != nil {
			declared = append(declared, applyLayoutOID(aggregate, "aggtranstype"), applyLayoutOID(aggregate, "aggmtranstype"))
		}
		for _, typeID := range declared {
			if table := changedTypes[typeID]; table != "" {
				uses = append(uses, applyLayoutUse{owner, table, "declared ordered routine interface", false})
			}
		}
		for _, key := range []string{"proargdefaults", "prosqlbody"} {
			found, treeErr := c.treeUses(owner, applyLayoutString(p, key), changedTypes)
			if treeErr != nil {
				return nil, treeErr
			}
			uses = append(uses, found...)
		}
		language := applyLayoutString(p, "language")
		if len(p["extensions"].([]any)) != 0 && (language == "c" || language == "internal") {
			continue
		}
		if aggregate := c.aggregates[id]; aggregate != nil {
			uses = append(uses, c.aggregateUses(owner, aggregate)...)
			continue
		}
		if !reviewed {
			if applyLayoutString(p, "prosqlbody") != "" || c.harmless(p) {
				continue
			}
			uses = append(uses, applyLayoutUse{owner, "*", "necessary body has no reviewed effect", true})
			continue
		}
		uses = append(uses, c.reviewUses(id, review)...)
	}
	for id, op := range c.operators {
		if id < 16384 {
			continue
		}
		owner := "operator " + applyLayoutName(applyLayoutString(op, "schema"), applyLayoutString(op, "oprname"))
		for _, key := range []string{"oprleft", "oprright", "oprresult"} {
			if table := changedTypes[applyLayoutOID(op, key)]; table != "" {
				uses = append(uses, applyLayoutUse{owner, table, "declared operator interface", false})
			}
		}
		if c.extensionObject("pg_operator", id) {
			continue
		}
		uses = append(uses, c.routineUses(owner, applyLayoutOID(op, "oprcode"))...)
	}
	for _, cast := range c.casts {
		if applyLayoutOID(cast, "oid") < 16384 {
			continue
		}
		owner := "cast " + c.typeName(applyLayoutOID(cast, "castsource")) + " to " + c.typeName(applyLayoutOID(cast, "casttarget"))
		for _, key := range []string{"castsource", "casttarget"} {
			if table := changedTypes[applyLayoutOID(cast, key)]; table != "" {
				uses = append(uses, applyLayoutUse{owner, table, "declared cast interface", false})
			}
		}
		if c.extensionObject("pg_cast", applyLayoutOID(cast, "oid")) {
			continue
		}
		if id := applyLayoutOID(cast, "castfunc"); id != 0 {
			uses = append(uses, c.routineUses(owner, id)...)
		}
	}
	for _, t := range c.triggers {
		if applyLayoutBool(t, "tgisinternal") {
			continue
		}
		uses = append(uses, c.routineUses("trigger "+applyLayoutString(t, "tgname"), applyLayoutOID(t, "tgfoid"))...)
	}
	uses = append(uses, c.supportUses()...)
	return uses, nil
}

func (c *applyLayoutCatalog) relationName(id uint32) string {
	r := c.relations[id]
	if r == nil {
		return ""
	}
	return applyLayoutName(applyLayoutString(r, "schema"), applyLayoutString(r, "relname"))
}

func (c *applyLayoutCatalog) harmless(p applyLayoutObject) bool {
	source := strings.TrimSpace(applyLayoutString(p, "prosrc"))
	if applyLayoutString(p, "language") == "sql" && source == "select 1" &&
		(c.typeName(applyLayoutOID(p, "prorettype")) == "pg_catalog.int4" || applyLayoutString(p, "prokind") == "p") {
		return true
	}
	if applyLayoutString(p, "language") == "plpgsql" && c.typeName(applyLayoutOID(p, "prorettype")) == "pg_catalog.trigger" {
		body := strings.ToLower(strings.Join(strings.Fields(source), " "))
		return body == "begin return new; end" || body == "begin return new; end;"
	}
	return false
}

func (c *applyLayoutCatalog) reviewUses(id uint32, review applyLayoutReview) []applyLayoutUse {
	p, owner := c.routines[id], c.signature(id)
	if applyLayoutHash(applyLayoutString(p, "prosrc")) != review.source || c.routineMetadata(p) != review.metadata ||
		(review.parsed != "" && applyLayoutHash(applyLayoutString(p, "sqlbody")) != review.parsed) {
		return []applyLayoutUse{{owner, "*", "reviewed definition or execution metadata is stale", true}}
	}
	var uses []applyLayoutUse
	for _, reason := range c.reviewBindings(review.columns) {
		uses = append(uses, applyLayoutUse{owner, "*", "binding " + reason, true})
	}
	uses = append(uses, c.reviewOperations(owner, review)...)
	for _, reason := range c.reviewCalls(review.calls) {
		uses = append(uses, applyLayoutUse{owner, "*", "binding " + reason, true})
	}
	for _, name := range strings.Fields(review.calls) {
		uses = append(uses, c.callbackUses(owner, name)...)
	}
	for _, reason := range c.reviewTriggers(id, owner) {
		uses = append(uses, applyLayoutUse{owner, "*", "binding " + reason, true})
	}
	for _, table := range strings.Fields(review.ordered) {
		schema, name, _ := strings.Cut(table, ".")
		uses = append(uses, applyLayoutUse{owner, applyLayoutName(schema, name), review.review, false})
	}
	return uses
}

func (c *applyLayoutCatalog) namedRowInput(id uint32, review applyLayoutReview, position int) bool {
	table := review.namedRows[position]
	p := c.routines[id]
	if table == "" || applyLayoutString(p, "prokind") != "f" {
		return false
	}
	for _, key := range []string{"proargmodes", "proallargtypes"} {
		if value, known := p[key]; !known || value != nil {
			return false
		}
	}
	inputs := applyLayoutIDs(p["proargtypes"])
	return position < len(inputs) && c.tableRowType(inputs[position]) &&
		c.relationName(applyLayoutOID(c.types[inputs[position]], "typrelid")) == table &&
		c.reviewApplies(id, review, map[uint32]bool{})
}

func (c *applyLayoutCatalog) reviewApplies(id uint32, review applyLayoutReview, seen map[uint32]bool) bool {
	if seen[id] {
		return true
	}
	seen[id] = true
	if len(c.reviewUses(id, review)) != 0 {
		return false
	}
	for _, name := range strings.Fields(review.calls) {
		for _, callee := range c.routineNames[name] {
			if required, reviewed := applyLayoutReviews[c.signature(callee)]; reviewed && !c.reviewApplies(callee, required, seen) {
				return false
			}
		}
	}
	return true
}

func (c *applyLayoutCatalog) reviewBindings(bindings string) []string {
	var reasons []string
	for _, binding := range strings.Split(bindings, ";") {
		if binding == "" {
			continue
		}
		relation, columns, ok := strings.Cut(binding, ":")
		if !ok {
			panic("unread reviewed relation " + binding)
		}
		found := c.relationIDs[relation]
		if found == 0 {
			reasons = append(reasons, relation+" is missing")
			continue
		}
		for _, name := range c.relationNames[applyLayoutString(c.relations[found], "relname")] {
			if name != relation {
				reasons = append(reasons, "relation candidate "+name+" shadows "+relation)
			}
		}
		r := c.relations[found]
		kind := applyLayoutString(r, "relkind")
		if kind != "r" && kind != "p" && kind != "v" {
			reasons = append(reasons, relation+" has unsupported relation kind "+kind)
		}
		for _, column := range strings.Split(columns, ",") {
			if column == "" {
				continue
			}
			want, exists := applyLayoutColumns[relation+"."+column]
			if !exists {
				panic("missing reviewed column identity " + relation + "." + column)
			}
			matched := false
			for _, a := range c.attributes[found] {
				if applyLayoutString(a, "attname") != column {
					continue
				}
				got := c.typeName(applyLayoutOID(a, "atttypid")) + "/" + applyLayoutString(a, "atttypmod") + "\t" + applyLayoutString(a, "collation")
				if got != want {
					reasons = append(reasons, relation+"."+column+" changed its type, modifier or collation")
				}
				matched = true
				break
			}
			if !matched {
				reasons = append(reasons, relation+"."+column+" is missing")
			}
		}
	}
	return reasons
}

func (c *applyLayoutCatalog) reviewCalls(names string) []string {
	var reasons []string
	for _, name := range strings.Fields(names) {
		want, ok := applyLayoutCallCandidates[name]
		if !ok {
			panic("missing reviewed call candidates " + name)
		}
		found := false
		for _, id := range c.routineNames[name] {
			p := c.routines[id]
			found = true
			signature := c.signature(id)
			identity, exists := want[signature]
			if reviewed, ok := applyLayoutReviews[signature]; ok {
				if reviewed.source != applyLayoutHash(applyLayoutString(p, "prosrc")) || reviewed.metadata != c.routineMetadata(p) ||
					(reviewed.parsed != "" && reviewed.parsed != applyLayoutHash(applyLayoutString(p, "sqlbody"))) {
					reasons = append(reasons, "routine candidate "+signature+" changed")
				}
			} else if !exists || identity != applyLayoutHash(applyLayoutString(p, "prosrc"))+"/"+c.executionIdentity(p) {
				reasons = append(reasons, "routine candidate "+signature+" changed")
			}
		}
		if !found {
			reasons = append(reasons, "routine "+name+" is missing")
		}
	}
	return reasons
}

func (c *applyLayoutCatalog) reviewTriggers(id uint32, owner string) []string {
	var reasons []string
	expected := applyLayoutTriggerBindings[owner]
	for _, t := range c.triggerUses[id] {
		fact := applyLayoutObject{
			"name": t["tgname"], "relation": c.unquotedRelationName(applyLayoutOID(t, "tgrelid")), "type": t["tgtype"],
			"enabled": t["tgenabled"], "nargs": t["tgnargs"], "args_hex": strings.TrimPrefix(applyLayoutString(t, "tgargs"), "\\x"),
			"old_alias": t["tgoldtable"], "new_alias": t["tgnewtable"],
		}
		if !slices.Contains(expected, applyLayoutJSON(fact)) {
			reasons = append(reasons, "trigger "+applyLayoutString(t, "tgname")+" changed its relation, arguments, timing or transition aliases")
		}
	}
	return reasons
}

func (c *applyLayoutCatalog) unquotedRelationName(id uint32) string {
	r := c.relations[id]
	if r == nil {
		panic(fmt.Sprintf("unresolved relation %d", id))
	}
	return applyLayoutName(applyLayoutString(r, "schema"), applyLayoutString(r, "relname"))
}

func (c *applyLayoutCatalog) extensionObject(class string, id uint32) bool {
	return c.extensionObjects[strings.TrimPrefix(class, "pg_catalog.")][id]
}

func (c *applyLayoutCatalog) reviewOperations(owner string, review applyLayoutReview) []applyLayoutUse {
	var uses []applyLayoutUse
	for _, operation := range strings.Fields(review.operations) {
		switch operation {
		case "vector-equality", "halfvec-equality":
			name := "vector"
			if operation == "halfvec-equality" {
				name = "halfvec"
			}
			typeName := "public." + name
			matched := false
			for _, op := range c.operators {
				if applyLayoutString(op, "oprname") != "=" || c.typeName(applyLayoutOID(op, "oprleft")) != typeName ||
					c.typeName(applyLayoutOID(op, "oprright")) != typeName {
					continue
				}
				matched = true
				if applyLayoutString(op, "schema") != "public" || c.signature(applyLayoutOID(op, "oprcode")) != "public."+name+"_eq("+typeName+","+typeName+")" {
					uses = append(uses, applyLayoutUse{owner, "*", "binding " + operation + " operator candidate changed", true})
					continue
				}
				uses = append(uses, c.routineUses(owner, applyLayoutOID(op, "oprcode"))...)
			}
			if !matched {
				uses = append(uses, applyLayoutUse{owner, "*", "binding " + operation + " operator is missing", true})
			}
		case "vector-halfvec-cast", "halfvec-self-cast":
			source, procedure := "public.vector", "public.vector_to_halfvec(public.vector,pg_catalog.int4,pg_catalog.bool)"
			if operation == "halfvec-self-cast" {
				source, procedure = "public.halfvec", "public.halfvec(public.halfvec,pg_catalog.int4,pg_catalog.bool)"
			}
			matched := false
			for _, cast := range c.casts {
				if c.typeName(applyLayoutOID(cast, "castsource")) != source || c.typeName(applyLayoutOID(cast, "casttarget")) != "public.halfvec" {
					continue
				}
				matched = true
				if c.signature(applyLayoutOID(cast, "castfunc")) != procedure || applyLayoutString(cast, "castcontext") != "i" || applyLayoutString(cast, "castmethod") != "f" {
					uses = append(uses, applyLayoutUse{owner, "*", "binding " + operation + " changed", true})
				} else {
					uses = append(uses, c.routineUses(owner, applyLayoutOID(cast, "castfunc"))...)
				}
			}
			if !matched {
				uses = append(uses, applyLayoutUse{owner, "*", "binding " + operation + " is missing", true})
			}
		default:
			uses = append(uses, applyLayoutUse{owner, "*", "unknown reviewed operation " + operation, true})
		}
	}
	for _, name := range strings.Fields(review.types) {
		found := false
		for id := range c.types {
			if c.typeName(id) != name {
				continue
			}
			found = true
			uses = append(uses, c.typeShapeUses(owner, id, map[uint32]bool{})...)
			if id < 16384 {
				uses = append(uses, c.typeIOUses(owner, id, "typinput", map[uint32]bool{})...)
			}
		}
		if !found {
			uses = append(uses, applyLayoutUse{owner, "*", "binding type " + name + " is missing", true})
		}
	}
	return uses
}

func (c *applyLayoutCatalog) aggregateUses(owner string, a applyLayoutObject) []applyLayoutUse {
	var uses []applyLayoutUse
	for _, field := range []string{"aggtransfn", "aggfinalfn", "aggcombinefn", "aggserialfn", "aggdeserialfn", "aggmtransfn", "aggminvtransfn", "aggmfinalfn"} {
		if id := applyLayoutOID(a, field); id != 0 {
			uses = append(uses, c.routineUses(owner, id)...)
		}
	}
	return uses
}

func (c *applyLayoutCatalog) routineUses(owner string, id uint32) []applyLayoutUse {
	p := c.routines[id]
	if p == nil {
		return []applyLayoutUse{{owner, "*", fmt.Sprintf("required routine %d is unresolved", id), true}}
	}
	if a := c.aggregates[id]; a != nil {
		return c.aggregateUses(owner, a)
	}
	if id >= 16384 && len(p["extensions"].([]any)) == 0 {
		return nil
	}
	signature := c.signature(id)
	review, ok := applyLayoutImplementations[signature]
	if !ok || review.source != applyLayoutHash(applyLayoutString(p, "prosrc")) || review.execution != c.executionIdentity(p) {
		return []applyLayoutUse{{owner, "*", "necessary implementation " + signature + " has no applicable reviewed effect", true}}
	}
	switch review.effect {
	case "scalar", "identity", "acquire", "record-equality", "typed-io", "array", "jsonb", "window", "vector", "gin-timestamp":
	default:
		return []applyLayoutUse{{owner, "*", "unknown reviewed effect " + review.effect, true}}
	}
	if uses := c.callbackUses(owner, applyLayoutString(p, "proname")); len(uses) != 0 {
		return uses
	}
	if review.effect == "acquire" {
		return []applyLayoutUse{{owner, "*", "layout acquisition by " + signature, false}}
	}
	return nil
}

func (c *applyLayoutCatalog) callbackUses(owner, name string) []applyLayoutUse {
	textSearch := name == "to_tsvector"
	conversion := name == "convert_from" || name == "convert_to" || name == "convert"
	if !textSearch && !conversion {
		return nil
	}
	for _, row := range c.support {
		kind := applyLayoutString(row, "catalog")
		if conversion && kind == "conversion" ||
			textSearch && (kind == "text search parser" || kind == "text search template") {
			return []applyLayoutUse{{owner, "*", "necessary " + kind + " callback has no reviewed layout effect", true}}
		}
	}
	return nil
}

var applyLayoutNodeFamilySet = func() map[string]bool {
	result := map[string]bool{}
	for _, name := range strings.Fields(applyLayoutNodeFamilies) {
		result[name] = true
	}
	return result
}()

func (c *applyLayoutCatalog) tableRowType(id uint32) bool {
	t := c.types[id]
	if t == nil {
		return false
	}
	relation := applyLayoutOID(t, "typrelid")
	r := c.relations[relation]
	return r != nil && (applyLayoutString(r, "relkind") == "r" || applyLayoutString(r, "relkind") == "p")
}

func applyLayoutRangeEntry(node *applyLayoutNode) *applyLayoutNode {
	query := node.parent
	for query != nil && query.family != "QUERY" {
		query = query.parent
	}
	for levels := applyLayoutNodeID(node.fields["varlevelsup"]); levels > 0 && query != nil; levels-- {
		query = query.parent
		for query != nil && query.family != "QUERY" {
			query = query.parent
		}
	}
	position := applyLayoutNodeID(node.fields["varno"])
	if query == nil || position == 0 || int(position) > len(query.lists["rtable"]) {
		return nil
	}
	return query.lists["rtable"][position-1]
}

func (c *applyLayoutCatalog) joinedRowUses(owner string, node *applyLayoutNode, named bool) []applyLayoutUse {
	entry := applyLayoutRangeEntry(node)
	if entry == nil {
		return []applyLayoutUse{{owner, "*", "whole-record range-table entry is unresolved", true}}
	}
	if entry.fields["rtekind"] != "2" {
		return nil
	}
	seen := map[*applyLayoutNode]bool{}
	tables := map[string]bool{}
	unresolved := false
	var visitEntry, visitExpression func(*applyLayoutNode)
	visitExpression = func(expression *applyLayoutNode) {
		if expression.family == "VAR" {
			target := applyLayoutRangeEntry(expression)
			if target == nil {
				unresolved = true
			} else {
				visitEntry(target)
			}
			return
		}
		for _, children := range expression.lists {
			for _, child := range children {
				visitExpression(child)
			}
		}
	}
	visitEntry = func(current *applyLayoutNode) {
		if seen[current] {
			return
		}
		seen[current] = true
		switch current.fields["rtekind"] {
		case "0":
			r := c.relations[applyLayoutNodeID(current.fields["relid"])]
			if r == nil {
				unresolved = true
				return
			}
			if table := c.layoutTypes[applyLayoutOID(r, "reltype")]; table != "" {
				tables[table] = true
			}
		case "2":
			for _, expression := range current.lists["joinaliasvars"] {
				visitExpression(expression)
			}
		}
	}
	visitEntry(entry)
	if unresolved {
		return []applyLayoutUse{{owner, "*", "whole-record join input is unresolved", true}}
	}
	var uses []applyLayoutUse
	for table := range tables {
		if named {
			uses = append(uses, applyLayoutUse{owner, table, "whole-record join JSONB effect has no reviewed layout independence", true})
		} else {
			uses = append(uses, applyLayoutUse{owner, table, "ordered whole-record join interface", false})
		}
	}
	return uses
}

func (c *applyLayoutCatalog) treeUses(owner, text string, changed map[uint32]string) ([]applyLayoutUse, error) {
	if text == "" {
		return nil, nil
	}
	nodes, err := applyLayoutNodes(text)
	if err != nil {
		return []applyLayoutUse{{owner, "*", err.Error(), true}}, nil
	}
	var uses []applyLayoutUse
	namedWholeRows := map[*applyLayoutNode]bool{}
	for _, node := range nodes {
		id := uint32(0)
		switch node.family {
		case "FUNCEXPR":
			id = applyLayoutNodeID(node.fields["funcid"])
		case "OPEXPR", "DISTINCTEXPR", "NULLIFEXPR":
			op := c.operators[applyLayoutNodeID(node.fields["opno"])]
			if op != nil {
				id = applyLayoutOID(op, "oprcode")
			}
		}
		procedure := c.routines[id]
		if procedure == nil {
			continue
		}
		symbol := applyLayoutString(procedure, "prosrc")
		args := node.lists["args"]
		if symbol == "to_jsonb" && len(args) == 1 && args[0].family == "VAR" && args[0].fields["varattno"] == "0" {
			namedWholeRows[args[0]] = true
		}
		if (symbol == "record_eq" || symbol == "record_ne") && len(args) == 2 &&
			args[0].family == "VAR" && args[1].family == "VAR" &&
			args[0].fields["varattno"] == "0" && args[1].fields["varattno"] == "0" &&
			c.nodeType(args[0]) == c.nodeType(args[1]) && c.tableRowType(c.nodeType(args[0])) {
			namedWholeRows[args[0]], namedWholeRows[args[1]] = true, true
		}
	}
	for _, node := range nodes {
		if !applyLayoutNodeFamilySet[node.family] {
			uses = append(uses, applyLayoutUse{owner, "*", "stored-node family " + node.family + " is unsupported", true})
			continue
		}
		if node.family == "RANGETBLENTRY" {
			if value, ok := node.fields["relid"]; ok {
				id := applyLayoutNodeID(value)
				if id != 0 && id < 16384 {
					uses = append(uses, applyLayoutUse{owner, "*", "stored read of system relation " + c.relationName(id) + " has no reviewed layout effect", true})
				}
			}
		}
		if node.family == "VAR" && node.fields["varattno"] == "0" && c.nodeType(node) == 2249 {
			uses = append(uses, c.joinedRowUses(owner, node, namedWholeRows[node])...)
		}
		for key, value := range node.fields {
			if applyLayoutTypeFields[key] && !(node.family == "VAR" && key == "vartype" && namedWholeRows[node]) {
				ids, err := applyLayoutNodeIDs(value)
				if err != nil {
					uses = append(uses, applyLayoutUse{owner, "*", err.Error(), true})
					continue
				}
				for _, id := range ids {
					if table := changed[id]; table != "" {
						uses = append(uses, applyLayoutUse{owner, table, "explicit ordered composite type", false})
					}
				}
			}
			switch key {
			case "funcid", "aggfnoid", "winfnoid", "tsmhandler", "startInRangeFunc", "endInRangeFunc", "hashfuncid", "negfuncid":
				ids, err := applyLayoutNodeIDs(value)
				if err != nil {
					uses = append(uses, applyLayoutUse{owner, "*", err.Error(), true})
					continue
				}
				for _, id := range ids {
					if id == 0 && (key == "startInRangeFunc" || key == "endInRangeFunc" || key == "hashfuncid" || key == "negfuncid") {
						continue
					}
					uses = append(uses, c.routineUses(owner, id)...)
					uses = append(uses, c.operationTypes(owner, id, node)...)
				}
			case "opno", "eqop", "sortop", "opnos", "cycle_mark_neop":
				ids, err := applyLayoutNodeIDs(value)
				if err != nil {
					uses = append(uses, applyLayoutUse{owner, "*", err.Error(), true})
					continue
				}
				for _, id := range ids {
					if id == 0 && (key == "eqop" || key == "sortop") {
						continue
					}
					op := c.operators[id]
					if op == nil {
						uses = append(uses, applyLayoutUse{owner, "*", "required operator is unresolved", true})
						continue
					}
					procedure := applyLayoutOID(op, "oprcode")
					uses = append(uses, c.routineUses(owner, procedure)...)
					uses = append(uses, c.operationTypes(owner, procedure, node)...)
					if key == "eqop" && node.fields["hashable"] == "true" {
						uses = append(uses, c.comparisonUses(owner, applyLayoutOID(op, "oprleft"), "hash")...)
					}
				}
			}
		}
		switch node.family {
		case "COERCEVIAIO":
			source := c.nodeType(node.children["arg"])
			target := applyLayoutNodeID(node.fields["resulttype"])
			uses = append(uses, c.typeIOUses(owner, source, "typoutput", map[uint32]bool{})...)
			uses = append(uses, c.typeIOUses(owner, target, "typinput", map[uint32]bool{})...)
		case "SUBSCRIPTINGREF":
			id := applyLayoutNodeID(node.fields["refcontainertype"])
			t := c.types[id]
			if t == nil {
				uses = append(uses, applyLayoutUse{owner, "*", "subscript container type is unresolved", true})
				continue
			}
			uses = append(uses, c.routineUses(owner, applyLayoutOID(t, "typsubscript"))...)
			if elem := applyLayoutOID(t, "typelem"); elem != 0 {
				uses = append(uses, c.typeShapeUses(owner, elem, map[uint32]bool{})...)
			}
		case "MINMAXEXPR":
			uses = append(uses, c.comparisonUses(owner, applyLayoutNodeID(node.fields["minmaxtype"]), "btree")...)
		case "ROWCOMPAREEXPR":
			ids, err := applyLayoutNodeIDs(node.fields["opfamilies"])
			if err != nil {
				uses = append(uses, applyLayoutUse{owner, "*", err.Error(), true})
				continue
			}
			operators, err := applyLayoutNodeIDs(node.fields["opnos"])
			if err != nil || len(operators) != len(ids) {
				uses = append(uses, applyLayoutUse{owner, "*", "row comparison family/operand association is unresolved", true})
				continue
			}
			for i, id := range ids {
				op := c.operators[operators[i]]
				if op == nil {
					uses = append(uses, applyLayoutUse{owner, "*", "row comparison operator is unresolved", true})
					continue
				}
				uses = append(uses, c.familyProcedureUses(owner, id, applyLayoutOID(op, "oprleft"), applyLayoutOID(op, "oprright"), 1)...)
			}
		}
	}
	return uses, nil
}

var applyLayoutTypeFields = map[string]bool{
	"consttype": true, "vartype": true, "paramtype": true, "funcresulttype": true, "aggtype": true, "wintype": true,
	"opresulttype": true, "resulttype": true, "row_typeid": true, "rowtypeid": true, "refcontainertype": true,
	"refelemtype": true, "refrestype": true, "array_typeid": true, "element_typeid": true, "casetype": true,
	"coalescetype": true, "minmaxtype": true, "firstColType": true, "colTypes": true, "coltypes": true,
	"funccoltypes": true, "ctecoltypes": true, "typeId": true, "type": true, "aggargtypes": true, "aggtranstype": true,
}

func applyLayoutNodeID(value string) uint32 {
	ids, err := applyLayoutNodeIDs(value)
	if err != nil || len(ids) != 1 {
		panic("unresolved stored-node identity " + value)
	}
	return ids[0]
}

func (c *applyLayoutCatalog) nodeType(node *applyLayoutNode) uint32 {
	if node == nil {
		return 0
	}
	for _, key := range []string{"consttype", "vartype", "paramtype", "funcresulttype", "aggtype", "wintype", "opresulttype",
		"resulttype", "row_typeid", "refrestype", "array_typeid", "casetype", "coalescetype", "minmaxtype", "typeId", "type"} {
		if value, ok := node.fields[key]; ok {
			return applyLayoutNodeID(value)
		}
	}
	switch node.family {
	case "BOOLEXPR", "BOOLEANTEST", "NULLTEST", "DISTINCTEXPR", "SCALARARRAYOPEXPR":
		return 16
	case "GROUPINGFUNC":
		return 23
	case "COLLATEEXPR", "NAMEDARGEXPR":
		return c.nodeType(node.children["arg"])
	case "TARGETENTRY":
		return c.nodeType(node.children["expr"])
	case "SUBLINK":
		switch node.fields["subLinkType"] {
		case "0", "1", "2", "3":
			return 16
		case "4", "6":
			query := node.children["subselect"]
			if query == nil || len(query.lists["targetList"]) == 0 {
				return 0
			}
			id := c.nodeType(query.lists["targetList"][0])
			if node.fields["subLinkType"] == "6" && c.types[id] != nil {
				return applyLayoutOID(c.types[id], "typarray")
			}
			return id
		}
	}
	return 0
}

func (c *applyLayoutCatalog) operationTypes(owner string, id uint32, node *applyLayoutNode) []applyLayoutUse {
	p := c.routines[id]
	if p == nil {
		return nil
	}
	if aggregate := c.aggregates[id]; aggregate != nil {
		var uses []applyLayoutUse
		for _, field := range []string{"aggtransfn", "aggfinalfn", "aggcombinefn", "aggserialfn", "aggdeserialfn", "aggmtransfn", "aggminvtransfn", "aggmfinalfn"} {
			if support := applyLayoutOID(aggregate, field); support != 0 {
				uses = append(uses, c.operationTypes(owner, support, node)...)
			}
		}
		return uses
	}
	review, ok := applyLayoutImplementations[c.signature(id)]
	if !ok {
		return nil
	}
	switch review.effect {
	case "array", "typed-io", "jsonb", "window", "record-equality", "vector":
	default:
		return nil
	}
	var uses []applyLayoutUse
	symbol := applyLayoutString(p, "prosrc")
	if symbol == "json_populate_record" || symbol == "jsonb_populate_record" {
		typeID := c.nodeType(node)
		return c.typeIOUses(owner, typeID, "typinput", map[uint32]bool{})
	}
	for _, arg := range node.lists["args"] {
		typeID := c.nodeType(arg)
		if typeID == 0 {
			uses = append(uses, applyLayoutUse{owner, "*", "polymorphic argument type for " + c.signature(id) + " is unresolved", true})
			continue
		}
		uses = append(uses, c.typeShapeUses(owner, typeID, map[uint32]bool{})...)
		switch review.effect {
		case "record-equality":
			uses = append(uses, c.comparisonUses(owner, typeID, "equality")...)
			for _, other := range node.lists["args"] {
				if c.nodeType(other) != typeID {
					if table := c.layoutTypes[typeID]; table != "" {
						uses = append(uses, applyLayoutUse{owner, table, "comparison of distinct composite interfaces", false})
					}
				}
			}
		case "typed-io":
			field := "typoutput"
			if symbol == "record_send" || symbol == "array_send" {
				field = "typsend"
			}
			uses = append(uses, c.typeIOUses(owner, typeID, field, map[uint32]bool{})...)
		case "jsonb":
			uses = append(uses, c.jsonValueUses(owner, typeID, map[uint32]bool{})...)
		case "array":
			if symbol == "array_agg_serialize" || symbol == "array_agg_deserialize" {
				if t := c.types[typeID]; t != nil && !applyLayoutBool(t, "typbyval") {
					field := "typsend"
					if symbol == "array_agg_deserialize" {
						field = "typreceive"
					}
					uses = append(uses, c.typeIOUses(owner, typeID, field, map[uint32]bool{})...)
				}
				continue
			}
			t := c.types[typeID]
			if t == nil || applyLayoutString(t, "typcategory") != "A" {
				continue
			}
			elem := applyLayoutOID(t, "typelem")
			switch symbol {
			case "array_to_text", "array_to_text_null":
				uses = append(uses, c.typeIOUses(owner, elem, "typoutput", map[uint32]bool{})...)
			case "array_eq", "array_ne", "array_position", "array_position_start", "arraycontained", "arraycontains", "arrayoverlap":
				uses = append(uses, c.comparisonUses(owner, elem, "equality")...)
			case "array_lt", "array_le", "array_gt", "array_ge", "btarraycmp", "array_larger", "array_smaller":
				uses = append(uses, c.comparisonUses(owner, elem, "btree")...)
			case "hash_array", "hash_array_extended":
				uses = append(uses, c.comparisonUses(owner, elem, "hash")...)
			}
		}
	}
	return uses
}

func (c *applyLayoutCatalog) jsonValueUses(owner string, id uint32, seen map[uint32]bool) []applyLayoutUse {
	if seen[id] {
		return nil
	}
	seen[id] = true
	t := c.types[id]
	if t == nil {
		return []applyLayoutUse{{owner, "*", "JSON value type is unresolved", true}}
	}
	if base := applyLayoutOID(t, "typbasetype"); base != 0 {
		return c.jsonValueUses(owner, base, seen)
	}
	if applyLayoutString(t, "typcategory") == "A" {
		return c.jsonValueUses(owner, applyLayoutOID(t, "typelem"), seen)
	}
	var uses []applyLayoutUse
	if relation := applyLayoutOID(t, "typrelid"); relation != 0 {
		for _, a := range c.attributes[relation] {
			uses = append(uses, c.jsonValueUses(owner, applyLayoutOID(a, "atttypid"), seen)...)
		}
		return uses
	}
	for _, cast := range c.casts {
		if applyLayoutOID(cast, "castsource") == id && c.typeName(applyLayoutOID(cast, "casttarget")) == "pg_catalog.json" &&
			applyLayoutString(cast, "castmethod") == "f" {
			return c.routineUses(owner, applyLayoutOID(cast, "castfunc"))
		}
	}
	switch c.typeName(id) {
	case "pg_catalog.bool", "pg_catalog.json", "pg_catalog.jsonb", "pg_catalog.date", "pg_catalog.timestamp", "pg_catalog.timestamptz":
		return nil
	}
	return c.typeIOUses(owner, id, "typoutput", map[uint32]bool{})
}

func (c *applyLayoutCatalog) typeShapeUses(owner string, id uint32, seen map[uint32]bool) []applyLayoutUse {
	if seen[id] {
		return nil
	}
	seen[id] = true
	t := c.types[id]
	if t == nil {
		return []applyLayoutUse{{owner, "*", fmt.Sprintf("required type %d is unresolved", id), true}}
	}
	if base := applyLayoutOID(t, "typbasetype"); base != 0 {
		return c.typeShapeUses(owner, base, seen)
	}
	if elem := applyLayoutOID(t, "typelem"); elem != 0 && applyLayoutString(t, "typcategory") == "A" {
		return c.typeShapeUses(owner, elem, seen)
	}
	var uses []applyLayoutUse
	if rel := applyLayoutOID(t, "typrelid"); rel != 0 {
		for _, a := range c.attributes[rel] {
			uses = append(uses, c.typeShapeUses(owner, applyLayoutOID(a, "atttypid"), seen)...)
		}
		return uses
	}
	if id >= 16384 {
		name := c.typeName(id)
		if (name != "public.vector" && name != "public.halfvec") || applyLayoutString(t, "typtype") != "b" ||
			applyLayoutString(t, "typlen") != "-1" || applyLayoutString(t, "typalign") != "i" ||
			applyLayoutString(t, "typstorage") != "e" || applyLayoutBool(t, "typbyval") ||
			applyLayoutOID(t, "typelem") != 0 || applyLayoutOID(t, "typrelid") != 0 ||
			applyLayoutJSON(t["extensions"]) != `[{"name":"vector","version":"0.8.7"}]` {
			return []applyLayoutUse{{owner, "*", "type shape " + name + " has no reviewed effect", true}}
		}
		for _, field := range []string{"typinput", "typoutput", "typreceive", "typsend", "typmodin"} {
			uses = append(uses, c.routineUses(owner, applyLayoutOID(t, field))...)
		}
	}
	return uses
}

func (c *applyLayoutCatalog) typeIOUses(owner string, id uint32, field string, seen map[uint32]bool) []applyLayoutUse {
	if seen[id] {
		return nil
	}
	seen[id] = true
	t := c.types[id]
	if t == nil {
		return []applyLayoutUse{{owner, "*", "I/O type is unresolved", true}}
	}
	var uses []applyLayoutUse
	procedure := applyLayoutOID(t, field)
	if procedure == 0 {
		return []applyLayoutUse{{owner, "*", "required " + field + " for " + c.typeName(id) + " is absent", true}}
	}
	p := c.routines[procedure]
	if p == nil {
		return []applyLayoutUse{{owner, "*", "required I/O implementation is unresolved", true}}
	}
	symbol := applyLayoutString(p, "prosrc")
	base := applyLayoutOID(t, "typbasetype")
	elem := applyLayoutOID(t, "typelem")
	relation := applyLayoutOID(t, "typrelid")
	wrapper := (base != 0 && (symbol == "domain_in" || symbol == "domain_recv")) ||
		(applyLayoutString(t, "typcategory") == "A" && (symbol == "array_in" || symbol == "array_recv" || symbol == "array_out" || symbol == "array_send")) ||
		(relation != 0 && (symbol == "record_in" || symbol == "record_recv" || symbol == "record_out" || symbol == "record_send"))
	if table := c.layoutTypes[id]; table != "" {
		uses = append(uses, applyLayoutUse{owner, table, "composite " + field + " interface", false})
	}
	if wrapper {
		review, ok := applyLayoutImplementations[c.signature(procedure)]
		if !ok || review.source != applyLayoutHash(symbol) || review.execution != c.executionIdentity(p) {
			uses = append(uses, applyLayoutUse{owner, "*", "required I/O wrapper " + c.signature(procedure) + " changed or is unreviewed", true})
		}
	} else {
		uses = append(uses, c.routineUses(owner, procedure)...)
	}
	if base != 0 {
		return append(uses, c.typeIOUses(owner, base, field, seen)...)
	}
	if applyLayoutString(t, "typcategory") == "A" {
		return append(uses, c.typeIOUses(owner, elem, field, seen)...)
	}
	if relation != 0 {
		for _, a := range c.attributes[relation] {
			uses = append(uses, c.typeIOUses(owner, applyLayoutOID(a, "atttypid"), field, seen)...)
		}
	}
	return uses
}

func (c *applyLayoutCatalog) comparisonUses(owner string, id uint32, method string) []applyLayoutUse {
	t := c.types[id]
	if t == nil {
		return []applyLayoutUse{{owner, "*", "comparison type is unresolved", true}}
	}
	if applyLayoutString(t, "typtype") == "c" {
		var uses []applyLayoutUse
		for _, a := range c.attributes[applyLayoutOID(t, "typrelid")] {
			uses = append(uses, c.comparisonUses(owner, applyLayoutOID(a, "atttypid"), method)...)
		}
		return uses
	}
	if base := applyLayoutOID(t, "typbasetype"); base != 0 {
		return c.comparisonUses(owner, base, method)
	}
	var uses []applyLayoutUse
	if elem := applyLayoutOID(t, "typelem"); elem != 0 && applyLayoutString(t, "typcategory") == "A" {
		uses = append(uses, c.comparisonUses(owner, elem, method)...)
		id = 2277
	}
	if c.typeName(id) == "pg_catalog.varchar" {
		id = 25
	}
	classMethod := method
	if classMethod == "equality" {
		classMethod = "btree"
	}
	for _, class := range c.support {
		if applyLayoutString(class, "catalog") != "opclass" || !applyLayoutBool(class, "opcdefault") ||
			applyLayoutOID(class, "opcintype") != id || c.methodName(applyLayoutOID(class, "opcmethod")) != classMethod {
			continue
		}
		family := applyLayoutOID(class, "opcfamily")
		if c.scalarFamily(family, id, id) {
			return uses
		}
		if method != "equality" {
			return append(uses, c.familyProcedureUses(owner, family, id, id, 1)...)
		}
		for _, row := range c.support {
			if applyLayoutString(row, "catalog") == "amop" && applyLayoutOID(row, "amopfamily") == family &&
				applyLayoutOID(row, "amoplefttype") == id && applyLayoutOID(row, "amoprighttype") == id && applyLayoutOID(row, "amopstrategy") == 3 {
				op := c.operators[applyLayoutOID(row, "amopopr")]
				if op != nil {
					return append(uses, c.routineUses(owner, applyLayoutOID(op, "oprcode"))...)
				}
			}
		}
	}
	return append(uses, applyLayoutUse{owner, "*", "default " + method + " support for " + c.typeName(id) + " is unresolved", true})
}

func (c *applyLayoutCatalog) methodName(id uint32) string {
	for _, row := range c.support {
		if applyLayoutString(row, "catalog") == "access method" && applyLayoutOID(row, "oid") == id {
			return applyLayoutString(row, "amname")
		}
	}
	return ""
}

func (c *applyLayoutCatalog) familyProcedureUses(owner string, family, left, right, slot uint32) []applyLayoutUse {
	for _, row := range c.support {
		if applyLayoutString(row, "catalog") == "amproc" && applyLayoutOID(row, "amprocfamily") == family &&
			applyLayoutOID(row, "amproclefttype") == left && applyLayoutOID(row, "amprocrighttype") == right &&
			applyLayoutOID(row, "amprocnum") == slot {
			if c.scalarFamily(family, left, right) {
				return nil
			}
			return c.routineUses(owner, applyLayoutOID(row, "amproc"))
		}
	}
	return []applyLayoutUse{{owner, "*", "required operator-family procedure is unresolved", true}}
}

func (c *applyLayoutCatalog) scalarFamily(family, left, right uint32) (safe bool) {
	key := [3]uint32{family, left, right}
	if cached, ok := c.scalarFamilies[key]; ok {
		return cached
	}
	defer func() { c.scalarFamilies[key] = safe }()
	if family >= 16384 || left >= 16384 || right >= 16384 ||
		applyLayoutString(c.types[left], "typtype") != "b" || applyLayoutString(c.types[right], "typtype") != "b" {
		return false
	}
	classFound := false
	for _, row := range c.support {
		switch applyLayoutString(row, "catalog") {
		case "opclass":
			if applyLayoutOID(row, "opcfamily") == family && applyLayoutOID(row, "oid") < 16384 &&
				(applyLayoutOID(row, "opcintype") == left || applyLayoutOID(row, "opcintype") == right) {
				classFound = true
			}
		case "amproc":
			if applyLayoutOID(row, "amprocfamily") != family {
				continue
			}
			procedure := applyLayoutOID(row, "amproc")
			if applyLayoutOID(row, "oid") >= 16384 || procedure >= 16384 || c.routines[procedure] == nil {
				return false
			}
		case "amop":
			if applyLayoutOID(row, "amopfamily") != family {
				continue
			}
			op := c.operators[applyLayoutOID(row, "amopopr")]
			if applyLayoutOID(row, "oid") >= 16384 || op == nil || applyLayoutOID(op, "oid") >= 16384 {
				return false
			}
			procedure := applyLayoutOID(op, "oprcode")
			if procedure >= 16384 || c.routines[procedure] == nil {
				return false
			}
		}
	}
	return classFound
}

func (c *applyLayoutCatalog) classUses(owner string, class applyLayoutObject) []applyLayoutUse {
	family := applyLayoutOID(class, "opcfamily")
	input := applyLayoutOID(class, "opcintype")
	method := c.methodName(applyLayoutOID(class, "opcmethod"))
	if c.scalarFamily(family, input, input) && applyLayoutOID(class, "oid") < 16384 {
		return nil
	}
	extension := applyLayoutOID(class, "oid") >= 16384
	if extension {
		name := applyLayoutString(class, "schema") + "." + applyLayoutString(class, "opcname")
		want, ok := applyLayoutIndexBindings[name]
		if !ok || want != c.indexBinding(class) {
			return []applyLayoutUse{{owner, "*", "extension operator-class binding " + name + " changed or is unsupported", true}}
		}
	}
	if extension {
		for _, methodRow := range c.support {
			if applyLayoutString(methodRow, "catalog") != "access method" ||
				applyLayoutOID(methodRow, "oid") != applyLayoutOID(class, "opcmethod") {
				continue
			}
			id := applyLayoutOID(methodRow, "amhandler")
			procedure := c.routines[id]
			matched := false
			for _, line := range strings.Split(strings.TrimSpace(applyLayoutHandlerIdentities), "\n") {
				fields := strings.Split(line, "\t")
				if fields[0] != c.signature(id) {
					continue
				}
				matched = procedure != nil && fields[1] == applyLayoutHash(applyLayoutString(procedure, "prosrc")) &&
					fields[2] == c.executionIdentity(procedure)
			}
			if !matched {
				return []applyLayoutUse{{owner, "*", "extension access-method handler binding is stale or unsupported", true}}
			}
		}
	}
	var uses []applyLayoutUse
	found := false
	for _, row := range c.support {
		switch applyLayoutString(row, "catalog") {
		case "amproc":
			if applyLayoutOID(row, "amprocfamily") != family {
				continue
			}
			if !extension && (applyLayoutOID(row, "amproclefttype") != input || applyLayoutOID(row, "amprocrighttype") != input ||
				(method == "btree" && applyLayoutOID(row, "amprocnum") == 3)) {
				continue
			}
			found = true
			uses = append(uses, c.routineUses(owner, applyLayoutOID(row, "amproc"))...)
		case "amop":
			if applyLayoutOID(row, "amopfamily") != family {
				continue
			}
			if !extension && (applyLayoutOID(row, "amoplefttype") != input || ((method == "btree" || method == "hash") &&
				applyLayoutOID(row, "amoprighttype") != input)) {
				continue
			}
			found = true
			op := c.operators[applyLayoutOID(row, "amopopr")]
			if op == nil {
				uses = append(uses, applyLayoutUse{owner, "*", "family operator is unresolved", true})
				continue
			}
			uses = append(uses, c.routineUses(owner, applyLayoutOID(op, "oprcode"))...)
		}
	}
	if !found {
		uses = append(uses, applyLayoutUse{owner, "*", "required operator family is unresolved", true})
	}
	return uses
}

func (c *applyLayoutCatalog) supportUses() []applyLayoutUse {
	var uses []applyLayoutUse
	classes := map[uint32]applyLayoutObject{}
	for _, row := range c.support {
		if applyLayoutString(row, "catalog") == "opclass" {
			classes[applyLayoutOID(row, "oid")] = row
		}
	}
	assessed := map[uint32]bool{}
	for _, row := range c.support {
		kind := applyLayoutString(row, "catalog")
		owner := applyLayoutString(row, "owner")
		switch kind {
		case "event trigger":
			if applyLayoutString(row, "evtenabled") != "D" {
				uses = append(uses, c.routineUses("event trigger "+applyLayoutString(row, "evtname"), applyLayoutOID(row, "evtfoid"))...)
			}
			continue
		case "exclusion":
			for _, id := range applyLayoutIDs(row["operators"]) {
				op := c.operators[id]
				if op == nil {
					uses = append(uses, applyLayoutUse{owner, "*", "exclusion operator is unresolved", true})
					continue
				}
				uses = append(uses, c.routineUses(owner, applyLayoutOID(op, "oprcode"))...)
			}
			continue
		case "index", "partition":
		default:
			continue
		}
		for position, id := range applyLayoutIDs(row["classes"]) {
			class := classes[id]
			if class == nil {
				uses = append(uses, applyLayoutUse{owner, "*", "index/partition class is unresolved", true})
				continue
			}
			if !assessed[id] {
				assessed[id] = true
				uses = append(uses, c.classUses(owner, class)...)
			}
			keys := applyLayoutIDs(row["keys"])
			if position >= len(keys) {
				uses = append(uses, applyLayoutUse{owner, "*", "index/partition key association is unresolved", true})
				continue
			}
			for _, a := range c.attributes[applyLayoutOID(row, "relation")] {
				if applyLayoutOID(a, "attnum") != keys[position] {
					continue
				}
				typeID := applyLayoutOID(a, "atttypid")
				uses = append(uses, c.typeShapeUses(owner, typeID, map[uint32]bool{})...)
				if t := c.types[typeID]; t != nil && applyLayoutString(t, "typcategory") == "A" {
					uses = append(uses, c.comparisonUses(owner, applyLayoutOID(t, "typelem"), "btree")...)
				}
				if applyLayoutOID(class, "oid") >= 16384 {
					name := c.unquotedRelationName(applyLayoutOID(row, "relation")) + "." + applyLayoutString(a, "attname")
					want := "pg_catalog.timestamptz/-1"
					if c.methodName(applyLayoutOID(class, "opcmethod")) == "hnsw" {
						want = "public.vector/1536"
					}
					if c.methodName(applyLayoutOID(class, "opcmethod")) == "hnsw" &&
						(applyLayoutOID(row, "key_count") != 1 || position != 0 || keys[position] == 0) {
						uses = append(uses, applyLayoutUse{owner, "*", "HNSW scalar support requires its single named vector key", true})
					}
					if (name != "public.events.created_at" && name != "public.embeddings.embedding") ||
						c.typeName(typeID)+"/"+applyLayoutString(a, "atttypmod") != want || applyLayoutOID(a, "attcollation") != 0 {
						uses = append(uses, applyLayoutUse{owner, "*", "extension key binding " + name + " is unsupported", true})
					}
				}
			}
		}
	}
	return uses
}

func (c *applyLayoutCatalog) familyName(id uint32) any {
	if id == 0 {
		return nil
	}
	for _, row := range c.support {
		if applyLayoutString(row, "catalog") == "family" && applyLayoutOID(row, "oid") == id {
			return applyLayoutString(row, "schema") + "." + applyLayoutString(row, "opfname") + "/" + c.methodName(applyLayoutOID(row, "opfmethod"))
		}
	}
	panic("unresolved operator family")
}

func (c *applyLayoutCatalog) indexBinding(class applyLayoutObject) string {
	family := applyLayoutOID(class, "opcfamily")
	var procedures, operators []applyLayoutObject
	for _, row := range c.support {
		switch applyLayoutString(row, "catalog") {
		case "amproc":
			if applyLayoutOID(row, "amprocfamily") == family {
				procedures = append(procedures, applyLayoutObject{
					"left": c.typeName(applyLayoutOID(row, "amproclefttype")), "right": c.typeName(applyLayoutOID(row, "amprocrighttype")),
					"slot": row["amprocnum"], "procedure": c.signature(applyLayoutOID(row, "amproc")),
				})
			}
		case "amop":
			if applyLayoutOID(row, "amopfamily") == family {
				op := c.operators[applyLayoutOID(row, "amopopr")]
				if op == nil {
					panic("unresolved operator-class operator")
				}
				operators = append(operators, applyLayoutObject{
					"left": c.typeName(applyLayoutOID(row, "amoplefttype")), "right": c.typeName(applyLayoutOID(row, "amoprighttype")),
					"strategy": row["amopstrategy"], "purpose": row["amoppurpose"],
					"operator":  applyLayoutString(op, "schema") + "." + applyLayoutString(op, "oprname"),
					"procedure": c.signature(applyLayoutOID(op, "oprcode")), "sort_family": c.familyName(applyLayoutOID(row, "amopsortfamily")),
				})
			}
		}
	}
	slices.SortFunc(procedures, func(a, b applyLayoutObject) int { return strings.Compare(applyLayoutJSON(a), applyLayoutJSON(b)) })
	slices.SortFunc(operators, func(a, b applyLayoutObject) int { return strings.Compare(applyLayoutJSON(a), applyLayoutJSON(b)) })
	var handler string
	for _, row := range c.support {
		if applyLayoutString(row, "catalog") == "access method" && applyLayoutOID(row, "oid") == applyLayoutOID(class, "opcmethod") {
			handler = c.signature(applyLayoutOID(row, "amhandler"))
		}
	}
	var key any
	if id := applyLayoutOID(class, "opckeytype"); id != 0 {
		key = c.typeName(id)
	}
	return applyLayoutJSON(applyLayoutObject{
		"class": applyLayoutString(class, "schema") + "." + applyLayoutString(class, "opcname"), "family": c.familyName(family),
		"method": c.methodName(applyLayoutOID(class, "opcmethod")), "handler": handler, "input": c.typeName(applyLayoutOID(class, "opcintype")),
		"key": key, "default": class["opcdefault"], "procedures": procedures, "operators": operators,
	})
}
