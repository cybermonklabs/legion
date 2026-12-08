package pgmigrate

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The built-in input functions of the types Postgres makes for a pending definition, by their
// oids in Postgres's fmgroids.h, which no release changes: what reads a literal of an array, a
// composite type, a shell type, a domain, an enum, a range and a multirange.
const (
	arrayInOID      = 750
	recordInOID     = 2290
	shellInOID      = 2398
	domainInOID     = 2597
	enumInOID       = 3506
	rangeInOID      = 3834
	multirangeInOID = 4231
)

// The argument types, as typeOf keys them, that Postgres looks the input function of a base type
// up by (findTypeInputFunction): cstring alone, or cstring, oid and integer; and its type modifier
// input function (findTypeTypmodinFunction): cstring[].
var (
	inputArguments       = []string{"#2275"}
	inputTypmodArguments = []string{"#2275", "#26", "#23"}
	typmodInArguments    = []string{"#1263"}
)

// The kinds of a codeTypeDef.
const (
	typeShell      = 'p'
	typeBase       = 'b'
	typeComposite  = 'c'
	typeEnum       = 'e'
	typeRange      = 'r'
	typeMultirange = 'm'
	typeCatalog    = 'o'
)

// codeTypeDef is a type a pending statement creates, renames or moves, but a domain, which
// codeDomain holds: a shell (a create type with no definition), a base type with its input
// function, a composite type with its attributes, an enum, a range with its subtype, canonical
// function and its subtype's comparison functions, the multirange type Postgres creates beside a
// range, or a type of the catalog that a pending rename or set schema gives this name (oid).
// extension is the extension of a catalog composite type copied for a pending alter type
// (compositeDef).
type codeTypeDef struct {
	schema, name string
	kind         byte
	oid          uint32
	extension    string
	// input is a base type's input function, nil where the census cannot resolve it, and typmodin
	// its type modifier input function, nil for none.
	input, typmodin *codeFunction
	// attributes are a composite type's; subtype is a range's, bound under path.
	attributes []*codeColumn
	subtype    *pg_query.TypeName
	path       []string
	// canonical is a range's canonical function, nil for none or, where canonicalMissing, for one
	// the census cannot resolve; comparisons are the B-tree comparison functions of its subtype's
	// operator class, none where the census cannot resolve them.
	canonical        *codeFunction
	canonicalMissing bool
	comparisons      []*codeFunction
	// multirange is the multirange type of a range, and ranged the range of a multirange type.
	multirange, ranged *codeTypeDef
	dropped            bool
}

func (d *codeTypeDef) label() string { return RelationName(d.schema, d.name) }

// codeInputType is what reading a literal of one type runs, as Postgres's input functions run it:
// the type's input function (input, a catalog function's oid, or function, a pending
// definition's; neither where the census cannot resolve it), and, through it, each type it reads
// (parts: a domain's base type, an array's element type, a composite type's attributes, a range's
// subtype and a multirange's range type) and each function it calls (calls: a range's canonical
// function and its subtype's comparison function). A domain holds itself (domainOID for the
// catalog's, domain for a pending one), whose checks an explicit coercion runs, and baseTypmod
// says it sets its base type's modifier, whose length coercion cast a value of it runs. typmodin
// (a catalog function's oid) or typmodFunction (a pending definition's) is the type modifier input
// function Postgres runs where it reads the type's name with modifiers. composite says the type is
// a composite type, whose attributes record_in reads, pseudo that it is a pseudo-type of the
// catalog (pg_type.typtype p), such as anyarray, which stands for a type a call resolves, and
// extension names the extension a type of the catalog is a member of. key identifies the type
// within one route (codeFollower.typeInput), and castKey keys the type's casts.
type codeInputType struct {
	key            any
	display        string
	input          uint32
	function       *codeFunction
	typmodin       uint32
	typmodFunction *codeFunction
	domainOID      uint32
	domain         *codeDomain
	baseTypmod     bool
	composite      bool
	pseudo         bool
	extension      string
	parts          []codeInputPart
	calls          []codeInputCall
}

// castKey is the key typeOf gives t, by which loadCasts and casts keep the casts to it: a catalog
// type's oidKey or a pending type definition's name; "" for any other type.
func (t *codeInputType) castKey() string {
	switch key := t.key.(type) {
	case uint32:
		return oidKey(key)
	case *codeTypeDef:
		return key.label()
	}
	return ""
}

// codeInputPart is a type that reading a literal of another type, or an aggregate's initial
// condition, reads, with the words that name it in a route: a catalog type (oid), a pending
// definition's type name, bound under path, a pending type (def), or one the census has resolved
// (t). attribute is the attribute of a composite type the part is the type of.
type codeInputPart struct {
	words     string
	attribute string
	oid       uint32
	typeName  *pg_query.TypeName
	path      []string
	def       *codeTypeDef
	t         *codeInputType
}

// codeInputCall is a function that reading a literal of a type, or running an aggregate, calls
// beside the input function or the aggregate's own row, with the words that name it: a catalog
// function (oid) or a pending definition's (function); neither where the census cannot resolve it.
type codeInputCall struct {
	words    string
	oid      uint32
	function *codeFunction
}

// codeLiteralInput is a function an untyped literal can run: the input function, the canonical
// function or the subtype's comparison function (words) of types, a type of the catalog or the
// pending type def.
type codeLiteralInput struct {
	types, words string
	function     *codeFunction
	def          *codeTypeDef
}

// catalogInputQuery reads the catalog's type $1 and each type that reading a literal of it reads,
// through domains, arrays (whose input function is array_in, oid 750), composite types, ranges and
// multiranges: each with its name, kind, input function, base type, element type, attributes,
// range subtype, canonical function and subtype comparison function (support function 1 of the
// subtype's B-tree operator class, as Postgres's load_rangetype_info looks it up), and, for a
// multirange, its range type; its type modifier input function; whether a domain sets its base
// type's modifier (typtypmod); and the extension it is a member of (pg_depend deptype e).
const catalogInputQuery = `with recursive t(oid) as (
		select $1::oid
		union
		select n.oid from t join pg_type y on y.oid = t.oid
		cross join lateral (
			select y.typbasetype where y.typtype = 'd'
			union all select y.typelem where y.typinput::oid = 750
			union all select a.atttypid from pg_attribute a where y.typtype = 'c' and a.attrelid = y.typrelid and a.attnum > 0 and not a.attisdropped
			union all select r.rngsubtype from pg_range r where r.rngtypid = y.oid
			union all select r.rngtypid from pg_range r where r.rngmultitypid = y.oid) n(oid)
		where n.oid <> 0)
	select y.oid, format_type(y.oid, null), y.typtype::text, y.typinput::oid,
		case when y.typtype = 'd' then y.typbasetype else 0 end,
		case when y.typinput::oid = 750 then y.typelem else 0 end,
		array(select a.attname::text from pg_attribute a where y.typtype = 'c' and a.attrelid = y.typrelid and a.attnum > 0 and not a.attisdropped order by a.attnum),
		array(select a.atttypid from pg_attribute a where y.typtype = 'c' and a.attrelid = y.typrelid and a.attnum > 0 and not a.attisdropped order by a.attnum),
		coalesce(r.rngsubtype, 0), coalesce(r.rngcanonical::oid, 0),
		coalesce((select p.amproc::oid from pg_opclass o join pg_amproc p on p.amprocfamily = o.opcfamily and p.amproclefttype = o.opcintype and p.amprocrighttype = o.opcintype and p.amprocnum = 1 where o.oid = r.rngsubopc), 0),
		coalesce((select m.rngtypid from pg_range m where m.rngmultitypid = y.oid), 0),
		y.typmodin::oid, y.typtype = 'd' and y.typtypmod >= 0,
		coalesce((select e.extname::text from pg_depend d join pg_extension e on e.oid = d.refobjid
			where d.classid = 'pg_type'::regclass and d.objid = y.oid and d.refclassid = 'pg_extension'::regclass and d.deptype = 'e'), '')
	from t join pg_type y on y.oid = t.oid left join pg_range r on r.rngtypid = y.oid`

// catalogInput is what reading a literal of the catalog's type oid runs (codeInputType), read with
// every type that reading reads in one query the first time the census meets one of them; nil
// where the catalog holds no type of that oid.
func (c *codeReader) catalogInput(oid uint32) (*codeInputType, error) {
	if t, read := c.inputTypes[oid]; read {
		return t, nil
	}
	rows, err := c.q.Query(c.ctx, catalogInputQuery, oid)
	if err != nil {
		return nil, fmt.Errorf("read the input of the type %d: %w", oid, err)
	}
	defer rows.Close()
	for rows.Next() {
		var typeOID, input, base, element, subtype, canonical, comparison, ranged, typmodin uint32
		var display, kind, extension string
		var attributes []string
		var attributeTypes []uint32
		var baseTypmod bool
		if err := rows.Scan(&typeOID, &display, &kind, &input, &base, &element, &attributes, &attributeTypes, &subtype, &canonical, &comparison, &ranged,
			&typmodin, &baseTypmod, &extension); err != nil {
			return nil, err
		}
		if _, read := c.inputTypes[typeOID]; read {
			continue
		}
		t := &codeInputType{key: typeOID, display: display, input: input, typmodin: typmodin, baseTypmod: baseTypmod, composite: kind == "c", pseudo: kind == "p", extension: extension}
		if kind == "d" {
			t.domainOID = typeOID
			t.parts = append(t.parts, codeInputPart{words: "the base type", oid: base})
		}
		if element != 0 {
			t.parts = append(t.parts, codeInputPart{words: "the element type", oid: element})
		}
		for i, attribute := range attributes {
			t.parts = append(t.parts, codeInputPart{words: "the attribute " + namePart(attribute) + " of type", attribute: attribute, oid: attributeTypes[i]})
		}
		if kind == "r" {
			t.parts = append(t.parts, codeInputPart{words: "the subtype", oid: subtype})
			if canonical != 0 {
				t.calls = append(t.calls, codeInputCall{words: "the canonical function", oid: canonical})
			}
			t.calls = append(t.calls, codeInputCall{words: "the subtype's comparison function", oid: comparison})
		}
		if ranged != 0 {
			t.parts = append(t.parts, codeInputPart{words: "the range type", oid: ranged})
		}
		c.inputTypes[typeOID] = t
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if _, read := c.inputTypes[oid]; !read {
		c.inputTypes[oid] = nil
	}
	return c.inputTypes[oid], nil
}

// inputTypeNamed is what reading a literal of the type n names under path runs (codeInputType),
// the type found as Postgres resolves its name, schema by schema (inputTypeIn), and the array of
// it where n has array bounds; nil where the census finds no type of that name.
func (c *codeReader) inputTypeNamed(n *pg_query.TypeName, path []string) (*codeInputType, error) {
	schema, name := nameParts(n.GetNames())
	if name == "" {
		return nil, nil
	}
	if err := c.loadTypes(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		t, err := c.inputTypeIn(schema, name)
		if err != nil {
			return nil, err
		}
		if t == nil {
			continue
		}
		if len(n.GetArrayBounds()) > 0 {
			t = arrayInput(t)
		}
		return t, nil
	}
	return nil, nil
}

// inputTypeIn is the type of schema named name: one the model holds (modelInput), the array type
// _name of one it holds, which Postgres creates beside it, or the catalog's; nil for none.
func (c *codeReader) inputTypeIn(schema, name string) (*codeInputType, error) {
	if t, err := c.modelInput(schema, name); err != nil || t != nil {
		return t, err
	}
	if element, ok := strings.CutPrefix(name, "_"); ok {
		t, err := c.modelInput(schema, element)
		if err != nil || t != nil {
			if t != nil {
				t = arrayInput(t)
			}
			return t, err
		}
	}
	for _, t := range c.types[name] {
		if t.schema == schema {
			return c.catalogInput(t.oid)
		}
	}
	return nil, nil
}

// modelInput is the type schema.name names where the census's model holds it as a pending
// statement leaves it: a domain (the catalog's read by its oid), a type a pending statement
// creates, renames or moves (defInput), or the row type of a relation, a pending one's made of its
// columns as the model holds them; nil where the model holds none.
func (c *codeReader) modelInput(schema, name string) (*codeInputType, error) {
	key := codeName(schema, name)
	if d := c.domainNames[key]; d != nil && !d.dropped {
		if d.oid != 0 {
			return c.catalogInput(d.oid)
		}
		return &codeInputType{key: d, display: d.label(), input: domainInOID, domain: d, baseTypmod: d.baseName != nil && len(d.baseName.GetTypmods()) > 0,
			parts: []codeInputPart{{words: "the base type", typeName: d.baseName, path: d.basePath, oid: d.baseOID}}}, nil
	}
	if d := c.typeDefs[key]; d != nil && !d.dropped {
		return c.defInput(d)
	}
	if r := c.relations[key]; r != nil && r.exists() {
		if r.oid == 0 {
			return &codeInputType{key: r, display: c.relationName(r), input: recordInOID, parts: columnParts(r.columns)}, nil
		}
		if r.rowType != 0 {
			return c.catalogInput(r.rowType)
		}
	}
	return nil, nil
}

// defInput is what reading a literal of d runs: the input function Postgres gives a type of its
// kind, or a base type's own, with what that function reads and calls.
func (c *codeReader) defInput(d *codeTypeDef) (*codeInputType, error) {
	t := &codeInputType{key: d, display: d.label(), extension: d.extension}
	switch d.kind {
	case typeCatalog:
		return c.catalogInput(d.oid)
	case typeShell:
		t.input = shellInOID
	case typeBase:
		t.function, t.typmodFunction = d.input, d.typmodin
	case typeComposite:
		t.composite = true
		t.input = recordInOID
		t.parts = columnParts(d.attributes)
	case typeEnum:
		t.input = enumInOID
	case typeRange:
		t.input = rangeInOID
		t.parts = []codeInputPart{{words: "the subtype", typeName: d.subtype, path: d.path}}
		if d.canonical != nil || d.canonicalMissing {
			t.calls = append(t.calls, codeInputCall{words: "the canonical function", function: d.canonical})
		}
		if len(d.comparisons) == 0 {
			t.calls = append(t.calls, codeInputCall{words: "the subtype's comparison function"})
		}
		for _, fn := range d.comparisons {
			t.calls = append(t.calls, codeInputCall{words: "the subtype's comparison function", function: fn})
		}
	case typeMultirange:
		t.input = multirangeInOID
		t.parts = []codeInputPart{{words: "the range type", def: d.ranged}}
	}
	return t, nil
}

// arrayInput is what reading a literal of the array type of element runs: array_in, which reads
// each element as element. The array type's type modifier input function is its element type's,
// as Postgres gives an array type.
func arrayInput(element *codeInputType) *codeInputType {
	return &codeInputType{key: [2]any{arrayInOID, element.key}, display: element.display + "[]", input: arrayInOID,
		typmodin: element.typmodin, typmodFunction: element.typmodFunction, parts: []codeInputPart{{words: "the element type", t: element}}}
}

// typePart names column's type for inputPart: the catalog's (oid) or a pending definition's type
// name, bound under its path.
func (column *codeColumn) typePart() codeInputPart {
	return codeInputPart{typeName: column.typeName, path: column.typePath, oid: column.typeOID}
}

// columnParts are the attributes of a composite type or a row type, made of columns.
func columnParts(columns []*codeColumn) []codeInputPart {
	parts := make([]codeInputPart, 0, len(columns))
	for _, column := range columns {
		parts = append(parts, codeInputPart{words: "the attribute " + namePart(column.name) + " of type", attribute: column.name, typeName: column.typeName, path: column.typePath, oid: column.typeOID})
	}
	return parts
}

// inputPart is the type p names, nil where the census finds none.
func (c *codeReader) inputPart(p codeInputPart) (*codeInputType, error) {
	switch {
	case p.t != nil:
		return p.t, nil
	case p.def != nil:
		return c.defInput(p.def)
	case p.typeName != nil:
		return c.inputTypeNamed(p.typeName, p.path)
	case p.oid != 0:
		return c.catalogInput(p.oid)
	}
	return nil, nil
}

// addTypeDef records d, a type a pending statement creates or moves, in place of a type of its
// name the model held (a shell among them), and the functions an untyped literal can run through
// it (literalInputs).
func (c *codeReader) addTypeDef(d *codeTypeDef) {
	c.typeDefs[codeName(d.schema, d.name)] = d
	add := func(words string, fn *codeFunction) {
		if fn != nil {
			c.literals = append(c.literals, &codeLiteralInput{types: d.label(), words: words, function: fn, def: d})
		}
	}
	add("input function", d.input)
	add("canonical function", d.canonical)
	for _, fn := range d.comparisons {
		add("subtype's comparison function", fn)
	}
}

// defineType reads a pending create type of a base type: a shell where it holds no definition,
// and otherwise a base type whose input function is the function its input names under path that
// takes cstring alone, or cstring, oid and integer, as Postgres's findTypeInputFunction looks it
// up, nil where none is found, which Postgres refuses; and whose type modifier input function is
// the function its typmod_in names that takes cstring[] (findTypeTypmodinFunction).
func (c *codeReader) defineType(n *pg_query.DefineStmt, path []string) error {
	schema, name := nameParts(n.GetDefnames())
	if schema == "" {
		schema = creationSchema(path)
	}
	d := &codeTypeDef{schema: schema, name: name, kind: typeShell}
	if len(n.GetDefinition()) > 0 {
		d.kind = typeBase
	}
	for _, element := range n.GetDefinition() {
		e := element.GetDefElem()
		var err error
		switch e.GetDefname() {
		case "input":
			for _, arguments := range [][]string{inputArguments, inputTypmodArguments} {
				if d.input, err = c.lookupFunction(defNames(e.GetArg()), arguments, path); err != nil || d.input != nil {
					break
				}
			}
		case "typmod_in":
			d.typmodin, err = c.lookupFunction(defNames(e.GetArg()), typmodInArguments, path)
		}
		if err != nil {
			return err
		}
	}
	c.addTypeDef(d)
	return nil
}

// createComposite reads a pending create type … as: a composite type of its attributes, whose
// types bind under path.
func (c *codeReader) createComposite(n *pg_query.CompositeTypeStmt, path []string) {
	schema := n.GetTypevar().GetSchemaname()
	if schema == "" {
		schema = creationSchema(path)
	}
	d := &codeTypeDef{schema: schema, name: n.GetTypevar().GetRelname(), kind: typeComposite}
	bound := slices.Clone(path)
	for _, element := range n.GetColdeflist() {
		if def := element.GetColumnDef(); def != nil {
			d.attributes = append(d.attributes, pendingColumn(def, bound))
		}
	}
	c.addTypeDef(d)
}

// createEnum reads a pending create type … as enum.
func (c *codeReader) createEnum(n *pg_query.CreateEnumStmt, path []string) {
	schema, name := nameParts(n.GetTypeName())
	if schema == "" {
		schema = creationSchema(path)
	}
	c.addTypeDef(&codeTypeDef{schema: schema, name: name, kind: typeEnum})
}

// createRange reads a pending create type … as range: its subtype; its canonical function, the
// function its canonical names under path that takes the range type, as Postgres's
// findRangeCanonicalFunction looks it up; the comparison functions of its subtype's operator
// class (rangeComparisons); and the multirange type Postgres creates beside it, of the name its
// multirange_type_name gives, or that Postgres's makeMultirangeTypeName gives (multirangeName).
func (c *codeReader) createRange(n *pg_query.CreateRangeStmt, path []string) error {
	schema, name := nameParts(n.GetTypeName())
	if schema == "" {
		schema = creationSchema(path)
	}
	d := &codeTypeDef{schema: schema, name: name, kind: typeRange, path: slices.Clone(path)}
	var canonical, opclass, multirange []*pg_query.Node
	for _, param := range n.GetParams() {
		e := param.GetDefElem()
		switch e.GetDefname() {
		case "subtype":
			d.subtype = e.GetArg().GetTypeName()
		case "canonical":
			canonical = defNames(e.GetArg())
		case "subtype_opclass":
			opclass = defNames(e.GetArg())
		case "multirange_type_name":
			multirange = defNames(e.GetArg())
		}
	}
	if canonical != nil {
		// typeOf keys the range as it keys a parameter of the range type that a pending create
		// function names, before or after this definition.
		key, _, err := c.typeOf(&pg_query.TypeName{Names: n.GetTypeName()}, path)
		if err != nil {
			return err
		}
		if d.canonical, err = c.lookupFunction(canonical, []string{key}, path); err != nil {
			return err
		}
		d.canonicalMissing = d.canonical == nil
	}
	if d.subtype != nil {
		subtype, _, err := c.typeOf(d.subtype, path)
		if err != nil {
			return err
		}
		if d.comparisons, err = c.rangeComparisons(subtype, opclass); err != nil {
			return err
		}
	}
	d.multirange = &codeTypeDef{schema: schema, name: multirangeName(name), kind: typeMultirange, ranged: d}
	if multirange != nil {
		mschema, mname := nameParts(multirange)
		if mschema == "" {
			mschema = creationSchema(path)
		}
		d.multirange.schema, d.multirange.name = mschema, mname
	}
	c.addTypeDef(d)
	c.addTypeDef(d.multirange)
	return nil
}

// rangeComparisonsQuery reads the comparison functions (B-tree support function 1, for the
// class's input type) of the operator class of a range's subtype $1: the B-tree class named $2,
// in the schema $3 or else one the search path makes visible, or, for no name, every default
// B-tree class for the subtype's type (its base type, for a domain) or for a type it is binary
// coercible to, of which Postgres's GetDefaultOpClass chooses one.
const rangeComparisonsQuery = `with base as (select coalesce(nullif(t.typbasetype, 0), t.oid) as oid from pg_type t where t.oid = $1)
	select coalesce(array_agg(distinct p.amproc::oid), '{}')
	from base, pg_opclass o
		join pg_am m on m.oid = o.opcmethod and m.amname = 'btree'
		join pg_amproc p on p.amprocfamily = o.opcfamily and p.amproclefttype = o.opcintype and p.amprocrighttype = o.opcintype and p.amprocnum = 1
	where case when $2::text = '' then o.opcdefault and (o.opcintype = base.oid or exists (select from pg_cast k where k.castsource = base.oid and k.casttarget = o.opcintype and k.castmethod = 'b'))
		else o.opcname = $2::text and case when $3::text = '' then pg_opclass_is_visible(o.oid) else o.opcnamespace = (select n.oid from pg_namespace n where n.nspname = $3::text) end end`

// rangeComparisons are the comparison functions of the operator class of a pending range's
// subtype, whose typeOf key is subtype, that the opclass names or, with none, its default
// (rangeComparisonsQuery); none where the subtype is not a catalog type.
func (c *codeReader) rangeComparisons(subtype string, opclass []*pg_query.Node) ([]*codeFunction, error) {
	digits, ok := strings.CutPrefix(subtype, "#")
	if !ok {
		return nil, nil
	}
	oid, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return nil, err
	}
	schema, name := nameParts(opclass)
	var oids []uint32
	if err := c.q.QueryRow(c.ctx, rangeComparisonsQuery, uint32(oid), name, schema).Scan(&oids); err != nil {
		return nil, fmt.Errorf("read the comparison functions of the subtype %s: %w", subtype, err)
	}
	var functions []*codeFunction
	for _, oid := range oids {
		fn, err := c.functionOID(oid)
		if err != nil {
			return nil, err
		}
		functions = append(functions, fn)
	}
	return functions, nil
}

// multirangeName is the name Postgres gives the multirange type of the range type name
// (makeMultirangeTypeName): the first range in name becomes multirange, and a name without one
// takes _multirange after its first 52 bytes; either is cut to Postgres's 63 bytes.
func multirangeName(name string) string {
	if i := strings.Index(name, "range"); i >= 0 {
		name = name[:i] + "multi" + name[i:]
	} else {
		name = clipName(name, 52) + "_multirange"
	}
	return clipName(name, 63)
}

// clipName is name cut to at most n bytes, at a character's end.
func clipName(name string, n int) string {
	for len(name) > n {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	return name
}

// lookupFunction is the function parts names under path whose argument types are exactly
// arguments (typeOf keys), as Postgres's LookupFuncName finds it; nil where there is none.
func (c *codeReader) lookupFunction(parts []*pg_query.Node, arguments, path []string) (*codeFunction, error) {
	schema, name := nameParts(parts)
	if name == "" {
		return nil, nil
	}
	if err := c.loadFunctions(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		for _, f := range c.functions[codeName(schema, name)] {
			if !f.dropped && slices.Equal(f.args, arguments) {
				return f, nil
			}
		}
	}
	return nil, nil
}

// defNames are the name parts of a definition's argument: a function or type name, or a word.
func defNames(arg *pg_query.Node) []*pg_query.Node {
	switch {
	case arg.GetTypeName() != nil:
		return arg.GetTypeName().GetNames()
	case arg.GetList() != nil:
		return arg.GetList().GetItems()
	case arg.GetString_() != nil:
		return []*pg_query.Node{arg}
	}
	return nil
}

// dropType reads a pending drop type of the type parts names under path, where a pending
// statement creates or moves it, with the multirange type of a range, which Postgres drops with
// it. The census keeps reading a type of the catalog that a pending statement drops, which reads
// more, never less.
func (c *codeReader) dropType(parts []*pg_query.Node, path []string) {
	schema, name := nameParts(parts)
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		if d := c.typeDefs[codeName(schema, name)]; d != nil && !d.dropped {
			d.dropped = true
			if d.multirange != nil {
				d.multirange.dropped = true
			}
			return
		}
	}
}

// moveType reads a pending rename or set schema of the type parts names under path, but a
// domain: a type a pending statement creates or moves takes the new schema or name, and a type of
// the catalog is read under the new one too (typeCatalog), as well as under the one the catalog
// gives it, which reads more, never less.
func (c *codeReader) moveType(parts []*pg_query.Node, newSchema, newName string, path []string) error {
	schema, name := nameParts(parts)
	if err := c.loadTypes(name); err != nil {
		return err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		key := codeName(schema, name)
		d := c.typeDefs[key]
		if d != nil && !d.dropped {
			delete(c.typeDefs, key)
		} else {
			d = nil
			for _, t := range c.types[name] {
				if t.schema == schema {
					d = &codeTypeDef{schema: schema, name: name, kind: typeCatalog, oid: t.oid}
				}
			}
		}
		if d == nil {
			continue
		}
		if newSchema != "" {
			d.schema = newSchema
		}
		if newName != "" {
			d.name = newName
		}
		c.typeDefs[codeName(d.schema, d.name)] = d
		return nil
	}
	return nil
}

// compositeDef is the composite type schema.name names under path as the type-input model holds
// it for a pending alter type: one a pending statement creates, or one of the catalog, which it
// copies into a pending definition of its name, attribute by attribute, for the alter to change;
// nil where the name is of no composite type.
func (c *codeReader) compositeDef(schema, name string, path []string) (*codeTypeDef, error) {
	if err := c.loadTypes(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		var oid uint32
		if d := c.typeDefs[codeName(schema, name)]; d != nil && !d.dropped {
			switch d.kind {
			case typeComposite:
				return d, nil
			case typeCatalog:
				oid = d.oid
			default:
				return nil, nil
			}
		}
		if oid == 0 {
			for _, t := range c.types[name] {
				if t.schema == schema {
					oid = t.oid
					break
				}
			}
		}
		if oid == 0 {
			continue
		}
		t, err := c.catalogInput(oid)
		if err != nil || t == nil || !t.composite {
			return nil, err
		}
		d := &codeTypeDef{schema: schema, name: name, kind: typeComposite, oid: oid, extension: t.extension}
		for _, part := range t.parts {
			d.attributes = append(d.attributes, &codeColumn{name: part.attribute, typeOID: part.oid})
		}
		c.addTypeDef(d)
		return d, nil
	}
	return nil, nil
}

// alterTypeAttributes reads a pending alter type's attribute changes into the composite type it
// alters (compositeDef): an attribute added, an attribute given another type, both bound under
// path, and an attribute dropped, which record_in reads no more, so the census no longer reads it.
func (c *codeReader) alterTypeAttributes(n *pg_query.AlterTableStmt, path []string) error {
	d, err := c.compositeDef(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), path)
	if err != nil || d == nil {
		return err
	}
	for _, cmd := range n.GetCmds() {
		a := cmd.GetAlterTableCmd()
		switch a.GetSubtype() {
		case pg_query.AlterTableType_AT_AddColumn:
			if def := a.GetDef().GetColumnDef(); def != nil {
				d.attributes = append(d.attributes, pendingColumn(def, slices.Clone(path)))
			}
		case pg_query.AlterTableType_AT_AlterColumnType:
			bound := slices.Clone(path)
			for _, attribute := range d.attributes {
				if attribute.name == a.GetName() {
					attribute.typeName, attribute.typeOID, attribute.typePath = a.GetDef().GetColumnDef().GetTypeName(), 0, bound
				}
			}
		case pg_query.AlterTableType_AT_DropColumn:
			d.attributes = slices.DeleteFunc(d.attributes, func(attribute *codeColumn) bool { return attribute.name == a.GetName() })
		}
	}
	if d.oid != 0 {
		c.inputTypes[d.oid], err = c.defInput(d)
	}
	return err
}

// createExtension reads a pending create extension and says whether it runs an install script
// the census cannot read: it does where the extension is not installed at that point, by the
// catalog or an earlier pending create, or an earlier pending drop extension removed it. A new
// extension also introduces unread types (extensions).
func (c *codeReader) createExtension(n *pg_query.CreateExtensionStmt) (bool, error) {
	name := n.GetExtname()
	held, known := c.installedExtensions[name]
	if !known {
		if err := c.q.QueryRow(c.ctx, `select exists(select from pg_extension where extname = $1)`, name).Scan(&held); err != nil {
			return false, fmt.Errorf("read the extension %s: %w", name, err)
		}
	}
	c.installedExtensions[name] = true
	if held {
		return false, nil
	}
	if !slices.Contains(c.extensions, name) {
		c.extensions = append(c.extensions, name)
	}
	return true, nil
}

// dropExtension reads a pending drop extension of name: a later create of it runs its install
// script again (createExtension). The census keeps the dropped extension's catalog types among an
// untyped literal's candidates, which reads more, never less.
func (c *codeReader) dropExtension(name string) {
	c.installedExtensions[name] = false
}

// updateExtension reads a pending alter extension … update, whose update script can change the
// functions of the extension, the input functions of its types among them: from it on, the census
// reads the types of the extension as a pending create extension of it makes them (extensions,
// codeFollower.typeInput), and refuses every function of the extension (codeFollower.function).
// A pending drop extension leaves the extension's types candidates of an untyped literal
// (dropExtension).
func (c *codeReader) updateExtension(name string) {
	c.updatedExtensions[name] = true
	if !slices.Contains(c.extensions, name) {
		c.extensions = append(c.extensions, name)
	}
}

// literalInputsQuery reads every function an untyped literal can run in the catalog: the input
// function of each type, and the canonical function and the subtype comparison function of each
// range type (catalogInputQuery), each with codeFunctionColumns, what it is of its types, and
// those types' names.
const literalInputsQuery = `with inputs(fn, typ, words) as (
		select t.typinput::oid, t.oid, 'input function' from pg_type t where t.typinput <> 0
		union all
		select r.rngcanonical::oid, r.rngtypid, 'canonical function' from pg_range r where r.rngcanonical <> 0
		union all
		select p.amproc::oid, r.rngtypid, 'subtype''s comparison function' from pg_range r
			join pg_opclass o on o.oid = r.rngsubopc
			join pg_amproc p on p.amprocfamily = o.opcfamily and p.amproclefttype = o.opcintype and p.amprocrighttype = o.opcintype and p.amprocnum = 1),
	named as (select fn, words, string_agg(format_type(typ, null), ', ' order by format_type(typ, null)) as types from inputs group by fn, words)
	select ` + codeFunctionColumns + `, i.words, i.types from named i join pg_proc p on p.oid = i.fn join pg_namespace n on n.oid = p.pronamespace join pg_language l on l.oid = p.prolang order by i.types, i.words`

// literalInputs is every function an untyped literal can run (codeLiteralInput): those of the
// types the catalog holds, read in one query the first time the census meets an untyped literal
// (literalInputsQuery), each adopted as the function of its oid, so a pending replacement of it
// is the one judged; and those of each type a pending statement creates, in the order it creates
// them (addTypeDef).
func (c *codeReader) literalInputs() ([]*codeLiteralInput, error) {
	if c.literalsRead {
		return c.literals, nil
	}
	rows, err := c.q.Query(c.ctx, literalInputsQuery)
	if err != nil {
		return nil, fmt.Errorf("read the input functions of the catalog's types: %w", err)
	}
	var catalog []*codeLiteralInput
	for rows.Next() {
		in := &codeLiteralInput{}
		f, err := scanCodeFunction(rows, &in.words, &in.types)
		if err != nil {
			rows.Close()
			return nil, err
		}
		in.function = c.adopt(f)
		catalog = append(catalog, in)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	c.literals = append(catalog, c.literals...)
	c.literalsRead = true
	return c.literals, nil
}

// checkedDomainsQuery reads every domain of the catalog that has a check, each with its oid and
// what domainOID reads of one (domainColumns): its default with the functions pg_depend records it
// calls (dependedFunctionJoin), and its checks in name order, each with its oid, name and
// expression; and, as two lists in one order, each check's oid beside each function pg_depend
// records that check calls.
const checkedDomainsQuery = `select t.oid, ` + domainColumns + `,
		array(select d.refobjid from pg_depend d` + dependedFunctionJoin + ` where d.classid = 'pg_type'::regclass and d.objid = t.oid order by 1),
		checks.oids, checks.names, checks.exprs, calls.objids, calls.refobjids` + domainFrom + `
	cross join lateral (select coalesce(array_agg(k.oid order by k.conname), '{}'), coalesce(array_agg(k.conname::text order by k.conname), '{}'),
			coalesce(array_agg(pg_get_expr(k.conbin, 0) order by k.conname), '{}')
		from pg_constraint k where k.contypid = t.oid and k.contype = 'c' and k.conbin is not null) checks(oids, names, exprs)
	cross join lateral (select coalesce(array_agg(d.objid order by d.objid, d.refobjid), '{}'), coalesce(array_agg(d.refobjid order by d.objid, d.refobjid), '{}')
		from pg_constraint k join pg_depend d on d.classid = 'pg_constraint'::regclass and d.objid = k.oid` + dependedFunctionJoin + `
		where k.contypid = t.oid and k.contype = 'c') calls(objids, refobjids)
	where t.typtype = 'd' and exists (select from pg_constraint k where k.contypid = t.oid and k.contype = 'c')`

// loadCheckedDomains reads, once, each domain of the catalog with a check (checkedDomainsQuery)
// into domains, keeping a domain the census has read already as it holds it (adoptDomain).
func (c *codeReader) loadCheckedDomains() error {
	if c.domainsRead {
		return nil
	}
	path, err := c.searchPath()
	if err != nil {
		return err
	}
	rows, err := c.q.Query(c.ctx, checkedDomainsQuery)
	if err != nil {
		return fmt.Errorf("read the checks of the catalog's domains: %w", err)
	}
	var read []*codeDomain
	for rows.Next() {
		d := &codeDomain{}
		var def *string
		var defCalls, checkOIDs, callChecks, callFunctions []uint32
		var checkNames, checkExprs []string
		if err := rows.Scan(&d.oid, &d.schema, &d.name, &d.baseOID, &def, &defCalls, &checkOIDs, &checkNames, &checkExprs, &callChecks, &callFunctions); err != nil {
			rows.Close()
			return err
		}
		if def != nil {
			d.def = &codeExpr{text: *def, path: path, calls: defCalls}
		}
		for i, name := range checkNames {
			e := &codeExpr{text: checkExprs[i], path: path}
			for j, check := range callChecks {
				if check == checkOIDs[i] {
					e.calls = append(e.calls, callFunctions[j])
				}
			}
			d.checks = append(d.checks, &codeCheck{name: name, expr: e})
		}
		read = append(read, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range read {
		c.adoptDomain(d)
	}
	c.domainsRead = true
	return nil
}

// literalDomains are the domains whose checks an untyped literal can run, since it can take a
// domain type, whose domain_in runs them: each domain of the catalog with a check, read in one
// query the first time the census meets an untyped literal (loadCheckedDomains), each domain the
// census has read since or a pending create domain makes, as the pending statements leave it,
// sorted by name, which it builds once for each; none a pending statement drops, and none with no
// check.
func (c *codeReader) literalDomains() ([]*codeDomain, error) {
	if err := c.loadCheckedDomains(); err != nil {
		return nil, err
	}
	type labeled struct {
		label  string
		domain *codeDomain
	}
	seen := map[*codeDomain]bool{}
	var found []labeled
	add := func(d *codeDomain) {
		if !d.dropped && len(d.checks) > 0 && !seen[d] {
			seen[d] = true
			found = append(found, labeled{label: d.label(), domain: d})
		}
	}
	for _, d := range c.domains {
		add(d)
	}
	for _, d := range c.domainNames {
		add(d)
	}
	slices.SortFunc(found, func(a, b labeled) int {
		return cmp.Or(cmp.Compare(a.label, b.label), cmp.Compare(a.domain.oid, b.domain.oid))
	})
	domains := make([]*codeDomain, len(found))
	for i, l := range found {
		domains[i] = l.domain
	}
	return domains, nil
}

// columnLiteral is an untyped literal that a write puts in a column: the column of its name, or,
// for an insert with no column list, the column at its position.
type columnLiteral struct {
	value  *pg_query.A_Const
	column string
	at     int
}

// insertLiterals are the untyped string literals of an insert's values rows, each with the column
// it writes.
func insertLiterals(n *pg_query.InsertStmt) []columnLiteral {
	query := n.GetSelectStmt().GetSelectStmt()
	if query == nil || query.GetOp() != pg_query.SetOperation_SETOP_NONE {
		return nil
	}
	var columns []string
	for _, column := range n.GetCols() {
		columns = append(columns, column.GetResTarget().GetName())
	}
	var literals []columnLiteral
	for _, row := range query.GetValuesLists() {
		for at, item := range row.GetList().GetItems() {
			value := item.GetAConst()
			if value.GetSval() == nil {
				continue
			}
			l := columnLiteral{value: value, at: at}
			if columns != nil {
				if at >= len(columns) {
					continue
				}
				l.column = columns[at]
			}
			literals = append(literals, l)
		}
	}
	return literals
}

// setLiterals are the untyped string literals an update's set list, or a do update's, writes,
// each with the column it sets, a multiple-column assignment's among them (assignedValue).
func setLiterals(targets []*pg_query.Node) []columnLiteral {
	var literals []columnLiteral
	for _, target := range targets {
		t := target.GetResTarget()
		if a := assignedValue(t).GetAConst(); a.GetSval() != nil {
			literals = append(literals, columnLiteral{value: a, column: t.GetName()})
		}
	}
	return literals
}

// columnLiterals follows what reading each of literals, the untyped literals a write of r gives
// its columns, runs as the type of its column (typeInput), the step route names the write, once
// for each column; and answers the literals whose column's type the census found. A literal whose
// column or type it does not find stays an untyped one (literal), which reads more, never less.
// The checks of a column's domain are storedCode's, which follows them for each column a write
// writes.
func (f *codeFollower) columnLiterals(r *codeRelation, literals []columnLiteral, route string, s codeScope) []*pg_query.A_Const {
	if f.err != nil || len(literals) == 0 || r.dropped || r.kind == "" {
		return nil
	}
	if f.fail(f.c.expressions(r)) {
		return nil
	}
	var typed []*pg_query.A_Const
	read := map[*codeColumn]bool{}
	for _, l := range literals {
		if f.err != nil {
			return nil
		}
		var column *codeColumn
		switch {
		case l.column != "":
			column = r.column(l.column)
		case l.at < len(r.columns):
			column = r.columns[l.at]
		}
		if column == nil {
			continue
		}
		t, err := f.c.inputPart(column.typePart())
		if f.fail(err) {
			return nil
		}
		if t == nil {
			continue
		}
		typed = append(typed, l.value)
		if !read[column] {
			read[column] = true
			f.typeInput(t, route+", which reads a literal for the column "+namePart(column.name)+" of type "+t.display, false, s, map[any]bool{})
		}
	}
	return typed
}

// copiedValues follows what reading the data of a copy … from into r runs, data no parse tree holds:
// for each column it fills, those of listed or, with none, every column but a generated one, the
// input function of the column's type and what that reads and calls (typeInput), the step route
// names the copy, once for each column. A type the census finds no definition of is
// unresolvedType's, and a column it does not find is one Postgres refuses, which reads no value.
// The checks of a column's domain are storedCode's, as for columnLiterals.
func (f *codeFollower) copiedValues(r *codeRelation, listed []string, route string, s codeScope) {
	if f.err != nil || r.dropped || r.kind == "" || f.fail(f.c.expressions(r)) {
		return
	}
	readColumn := func(column *codeColumn) {
		if column == nil || f.err != nil {
			return
		}
		part := column.typePart()
		t, err := f.c.inputPart(part)
		if f.fail(err) {
			return
		}
		step := route + ", which reads a value for the column " + namePart(column.name) + " of type "
		switch {
		case t != nil:
			f.typeInput(t, step+t.display, false, s, map[any]bool{})
		case part.typeName != nil:
			f.unresolvedName(part.typeName, step)
		}
	}
	if listed != nil {
		for _, name := range listed {
			readColumn(r.column(name))
		}
		return
	}
	for _, column := range r.columns {
		if column.generated == nil {
			readColumn(column)
		}
	}
}

// childrenTyped visits m's children (children) with each of typed, a literal whose column's type
// the census read (columnLiterals), not read as an untyped one.
func (f *codeFollower) childrenTyped(m protoreflect.Message, typed []*pg_query.A_Const, s codeScope) {
	for _, value := range typed {
		f.typed[value] = true
	}
	f.children(m, s)
	for _, value := range typed {
		delete(f.typed, value)
	}
}

// coercion follows what an explicit coercion to the type n names under path runs, the step route
// names (typeInput), with the checks of each domain it reads where checks says Postgres runs them
// (a coercion that runs, not one Postgres folds into a constant as it stores a definition). A type
// the census finds no definition of is unresolvedType's.
func (f *codeFollower) coercion(n *pg_query.TypeName, path []string, display, route string, checks bool, s codeScope) {
	if f.err != nil {
		return
	}
	t, err := f.c.inputTypeNamed(n, path)
	if f.fail(err) {
		return
	}
	if t == nil {
		f.unresolvedType(display, route)
		return
	}
	f.typeInput(t, route, checks, s, map[any]bool{})
}

// namedTypmod follows the type modifier input function of the type n names with modifiers outside
// a coercion (a column's or a domain's type), the step "names the type …" (typmod).
func (f *codeFollower) namedTypmod(n *pg_query.TypeName, s codeScope) {
	if len(n.GetTypmods()) == 0 || f.err != nil {
		return
	}
	path := f.path(s)
	_, display, err := f.c.typeOf(n, path)
	if f.fail(err) {
		return
	}
	f.typmod(n, path, display, s.step("names the type "+display), s)
}

// typmod follows the type modifier input function that Postgres runs when it resolves n, the type
// display names, with modifiers, the step route names. Array types use their element type's
// typmodin; a definition can supply typmod_in. A type the census finds no definition of is
// unresolvedType's.
func (f *codeFollower) typmod(n *pg_query.TypeName, path []string, display, route string, s codeScope) {
	if len(n.GetTypmods()) == 0 || f.err != nil {
		return
	}
	t, err := f.c.inputTypeNamed(n, path)
	if f.fail(err) {
		return
	}
	if t == nil {
		f.unresolvedType(display, route)
		return
	}
	if f.updatedType(t, route) {
		return
	}
	fn, err := f.c.functionOf(t.typmodFunction, t.typmodin)
	if f.fail(err) {
		return
	}
	if fn != nil {
		f.function(fn, route+", whose type modifier input function "+fn.label(), s)
	}
}

// columnLength follows the length coercion cast (the cast from the type to itself) Postgres runs
// on a value a write puts in column (lengthCoercion), where the column's type modifier is set:
// the catalog's atttypmod (codeColumn.typmod), or a pending column's typmods. A catalog column
// whose modifier is not set and whose type is neither a domain nor an array runs none.
func (f *codeFollower) columnLength(column *codeColumn, route string, s codeScope) {
	modified := column.typmod
	if column.typeName != nil {
		modified = len(column.typeName.GetTypmods()) > 0
	} else if !modified && !column.typeWraps {
		return
	}
	t, err := f.c.inputPart(column.typePart())
	if f.fail(err) {
		return
	}
	f.lengthCoercion(t, modified, route+", which coerces the column "+namePart(column.name)+" to its type modifier", s, map[any]bool{})
}

// lengthCoercion follows the length coercion cast of t where modified, the step route names:
// through a domain's base type, which a domain that sets its base type's modifier (baseTypmod)
// makes modified, and an array's element type. seen holds the types it has read, so each is read
// once.
func (f *codeFollower) lengthCoercion(t *codeInputType, modified bool, route string, s codeScope, seen map[any]bool) {
	if t == nil || f.err != nil || seen[t.key] {
		return
	}
	seen[t.key] = true
	if t.domain != nil || t.domainOID != 0 || t.input == arrayInOID {
		for _, part := range t.parts {
			if f.err != nil {
				return
			}
			next, err := f.c.inputPart(part)
			if f.fail(err) {
				return
			}
			f.lengthCoercion(next, modified || t.baseTypmod, route, s, seen)
		}
		return
	}
	if !modified || f.updatedType(t, route) {
		return
	}
	target := t.castKey()
	if target == "" {
		return
	}
	if f.fail(f.c.loadCasts(target)) {
		return
	}
	for _, cast := range f.c.casts[target] {
		if f.err != nil {
			return
		}
		if !cast.dropped && cast.source == target {
			f.castFunction(cast, route, s)
		}
	}
}

// extensionUpdated is why the census refuses a type of an extension a pending alter extension
// update changes (updatedType, literal).
const extensionUpdated = "which a pending alter extension update changes, whose input functions the census does not read"

// updatedType refuses a type belonging to an extension whose update script the census has not
// read. Membership is kept with the cached catalog type, so updates also affect earlier reads.
// With no pending update, it refuses nothing: the element type of an array is one the census has
// read already with the array.
func (f *codeFollower) updatedType(t *codeInputType, route string) bool {
	if len(f.c.updatedExtensions) == 0 {
		return false
	}
	if t.input == arrayInOID && len(t.parts) > 0 {
		element, err := f.c.inputPart(t.parts[0])
		if f.fail(err) {
			return true
		}
		if element != nil && f.updatedType(element, route) {
			return true
		}
	}
	if t.extension == "" || !f.c.updatedExtensions[t.extension] {
		return false
	}
	f.refuse(route, "the type "+t.display+" belongs to the extension "+t.extension+", "+extensionUpdated)
	return true
}

// unresolvedType refuses route, a step to the type display that the census finds no definition
// of, where a pending create or update of an extension can introduce it.
// A type nothing creates is one Postgres refuses, which runs nothing.
func (f *codeFollower) unresolvedType(display, route string) {
	if len(f.c.extensions) > 0 {
		f.refuse(route, "the census reads no definition of the type "+display+", which a pending create or update of the extension "+strings.Join(f.c.extensions, " or ")+" can introduce")
	}
}

// unresolvedName refuses a type by its name, after the route prefix step (unresolvedType).
func (f *codeFollower) unresolvedName(n *pg_query.TypeName, step string) {
	display := strings.Join(names(n.GetNames()), ".")
	f.unresolvedType(display, step+display)
}

// typeInput follows what reading a literal of t runs, the step route names: t's input function,
// then each type it reads (codeInputType.parts) and each function it calls beside it, and, where
// checks, the checks of each domain among them. seen holds the types the route has read, so each
// is read once.
func (f *codeFollower) typeInput(t *codeInputType, route string, checks bool, s codeScope, seen map[any]bool) {
	if f.err != nil || seen[t.key] {
		return
	}
	seen[t.key] = true
	if f.updatedType(t, route) {
		return
	}
	fn, err := f.c.functionOf(t.function, t.input)
	if f.fail(err) {
		return
	}
	if fn == nil {
		f.refuse(route+", whose input function", "a call it cannot resolve to one body")
		return
	}
	route += ", whose input function " + fn.label()
	f.function(fn, route, s)
	for _, p := range t.parts {
		if f.err != nil {
			return
		}
		part, err := f.c.inputPart(p)
		if f.fail(err) {
			return
		}
		if part != nil {
			f.typeInput(part, route+", which reads "+p.words+" "+part.display, checks, s, seen)
		} else if p.typeName != nil {
			f.unresolvedName(p.typeName, route+", which reads "+p.words+" ")
		}
	}
	f.followCalls(t.calls, route+", which runs ", s)
	if !checks || f.err != nil {
		return
	}
	d := t.domain
	if d == nil && t.domainOID != 0 {
		var err error
		if d, err = f.c.domainOID(t.domainOID); f.fail(err) {
			return
		}
	}
	if d != nil && !d.dropped {
		for _, check := range d.checks {
			f.storedExpression(check.expr, route+", which checks the constraint "+namePart(check.name)+" of the domain "+d.label(), s)
		}
	}
}

// literal follows what an untyped literal in s runs: a string, or, where null, a null, for which
// Postgres calls an input function only where it is not strict. The census does not resolve the
// type Postgres reads it as, so it takes every function an untyped literal can run
// (literalInputs): each it judges by the native rule is held to the extension-update rule
// (updatedFunction), then to the native rule (nativeReason), and each other is followed as a
// call, which applies the same update rule. It also follows every domain's checks
// (literalDomains), which domain_in runs. One refusal names each type whose function has an
// effect the census does not know, and each extension whose pending create or update can
// introduce unread types, sorted. A follower reads the literals of one generation of the model
// under one path once, and the domains' checks once for a string and a null alike: it keeps a
// walk of the checks once that walk has ended, so a literal a check holds, which the walk
// reaches before it ends, still walks them.
func (f *codeFollower) literal(s codeScope, null bool) {
	path := f.path(s)
	key := strconv.FormatUint(f.c.generation, 10) + "\x00" + strconv.FormatBool(null) + "\x00" + strings.Join(path, "\x00") + "\x01" + strings.Join(s.runtimePath, "\x00")
	if f.err != nil || f.literals[key] {
		return
	}
	f.literals[key] = true
	inputs, err := f.c.literalInputs()
	if f.fail(err) {
		return
	}
	route := s.step("holds an untyped literal, which Postgres can read as any type")
	if null {
		route = s.step("holds an untyped null, which Postgres can read as any type")
	}
	var unknown []string
	for _, in := range inputs {
		if f.err != nil {
			return
		}
		fn := in.function
		if fn.dropped || in.def != nil && in.def.dropped || null && (fn.strict || in.words != "input function") {
			continue
		}
		if !fn.judgedNative() {
			f.function(fn, route+", such as "+in.types+", whose "+in.words+" "+fn.label(), s)
			continue
		}
		why := f.c.updatedFunction(fn)
		if why == "" {
			why = f.c.nativeReason(fn)
		}
		if why != "" {
			unknown = append(unknown, in.types+", whose "+in.words+" "+fn.label()+": "+why)
		}
	}
	if f.err != nil {
		return
	}
	for _, extension := range f.c.extensions {
		why := "which a pending create extension creates, whose input functions the census does not read"
		if f.c.updatedExtensions[extension] {
			why = extensionUpdated
		}
		unknown = append(unknown, "the types of the extension "+extension+", "+why)
	}
	if len(unknown) > 0 {
		slices.Sort(unknown)
		f.refuse(route, strings.Join(unknown, "; "))
	}
	checked := "domains\x00" + strconv.FormatUint(f.c.generation, 10) + "\x00" + strings.Join(path, "\x00") + "\x01" + strings.Join(s.runtimePath, "\x00")
	if f.literals[checked] {
		return
	}
	domains, err := f.c.literalDomains()
	if f.fail(err) {
		return
	}
	for _, d := range domains {
		for _, check := range d.checks {
			f.storedExpression(check.expr, route+", such as the domain "+d.label()+", which checks the constraint "+namePart(check.name), s)
		}
	}
	f.literals[checked] = true
}

// definition visits nodes, expressions of a definition Postgres stores, for the literals it reads
// as it stores them (definitionLiterals).
func (f *codeFollower) definition(s codeScope, nodes ...*pg_query.Node) {
	s.definition = true
	for _, n := range nodes {
		f.node(n, s, "")
	}
}

// definitionLiterals visits m, part of a definition Postgres stores (codeScope.definition). Of
// that, only the type modifier input functions of the types it names with modifiers (typmod) and
// the input functions of its literals run now, which Postgres reads into constants as it stores
// the definition: an explicit coercion of a string or a null runs the input of its type
// (coercion), and each other string or null what an untyped literal runs (literal). A coercion's
// type name is read before its argument, and read again (namedTypmod) only where the argument's
// code changed the model (generation), to follow the model as it then stands. The code the
// definition runs later is followed where it runs.
func (f *codeFollower) definitionLiterals(m protoreflect.Message, s codeScope) {
	switch n := m.Interface().(type) {
	case *pg_query.Node:
		f.node(n, s, "")
		return
	case *pg_query.A_Const:
		if n.GetIsnull() || n.GetSval() != nil {
			f.literal(s, n.GetIsnull())
		}
		return
	case *pg_query.TypeCast:
		value := n.GetArg().GetAConst()
		literal := value != nil && (value.GetIsnull() || value.GetSval() != nil)
		if literal || len(n.GetTypeName().GetTypmods()) > 0 {
			path := f.path(s)
			_, display, err := f.c.typeOf(n.GetTypeName(), path)
			if f.fail(err) {
				return
			}
			route := s.step("casts to " + display)
			f.typmod(n.GetTypeName(), path, display, route, s)
			if literal && f.err == nil {
				f.coercion(n.GetTypeName(), path, display, route, false, s)
			}
		}
		if value == nil {
			generation := f.c.generation
			f.node(n.GetArg(), s, "")
			if f.c.generation != generation {
				f.namedTypmod(n.GetTypeName(), s)
			}
		}
		return
	case *pg_query.TypeName:
		f.namedTypmod(n, s)
		return
	case *pg_query.DefElem:
		return
	}
	f.children(m, s)
}

// functionLiterals are the parts of a create function whose literals Postgres reads as it stores
// the function: its parameters' defaults, an SQL-standard body, and body, each statement of a
// string body in sql, which it parses and analyzes then (check_function_bodies), as
// createFunction parsed it. A PL/pgSQL body is only parsed then; its literals are read where it
// runs. A body that does not parse is one Postgres refuses, so the function it defines runs
// nothing.
func functionLiterals(n *pg_query.CreateFunctionStmt, body []statement) []*pg_query.Node {
	var nodes []*pg_query.Node
	for _, parameter := range n.GetParameters() {
		if def := parameter.GetFunctionParameter().GetDefexpr(); def != nil {
			nodes = append(nodes, def)
		}
	}
	if atomic := n.GetSqlBody(); atomic != nil {
		return append(nodes, atomic)
	}
	for _, statement := range body {
		nodes = append(nodes, statement.tree)
	}
	return nodes
}
