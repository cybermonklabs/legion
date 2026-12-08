package pgmigrate

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// codeExpr is one stored expression the census follows where a write runs it: the text
// pg_get_expr (or pg_get_viewdef, pg_get_ruledef) gives of the catalog's, with the functions
// outside pg_catalog that pg_depend records it calls (calls), or the parse node of a pending
// definition (node). path is the search path its names bind under: the census's for the catalog's
// text, which Postgres prints under it, and the definition's for a pending one, since Postgres
// binds an expression's names when it stores it.
type codeExpr struct {
	text  string
	node  *pg_query.Node
	why   string
	path  []string
	calls []uint32
}

// tree is the expression's parse node: a pending one's own, or the catalog's text parsed once as
// the one target of a select; why says why the text does not parse.
func (e *codeExpr) tree() (*pg_query.Node, string) {
	if e.node == nil && e.why == "" {
		node, err := oneStatement("select " + e.text)
		if err != nil {
			e.why = fmt.Sprintf("its expression does not parse (%v)", err)
		} else {
			e.node = node
		}
	}
	return e.node, e.why
}

// codeColumn is one column of a relation: its default and generation expression, and its type,
// the catalog's (typeOID) or a pending definition's (typeName under typePath), whose domains
// check each value the column is given. typmod says the catalog's column type has a modifier set
// (atttypmod); a pending column's comes from typeName's modifiers. typeWraps says the catalog's
// column type is a domain or an array, whose base or element type can have a length coercion cast
// of its own (columnLength).
type codeColumn struct {
	name      string
	def       *codeExpr
	generated *codeExpr
	typeOID   uint32
	typmod    bool
	typeWraps bool
	typeName  *pg_query.TypeName
	typePath  []string
}

// pendingColumn is the column or attribute def defines, its type bound under path.
func pendingColumn(def *pg_query.ColumnDef, path []string) *codeColumn {
	return &codeColumn{name: def.GetColname(), typeName: def.GetTypeName(), typePath: path}
}

// codeCheck is one check constraint of a relation or a domain.
type codeCheck struct {
	name string
	expr *codeExpr
}

// codePolicy is one row-level security policy: its command (pg_policy.polcmd: r select, a insert,
// w update, d delete, * all) and its using and with check expressions.
type codePolicy struct {
	name, command string
	using, check  *codeExpr
}

// codeRule is one rule of a relation: its event, whether it is do instead, its enabled state
// (pg_rewrite.ev_enabled: O and A fire, R and D do not), its condition and its actions, whose names
// bind under path, or why the census cannot read them.
type codeRule struct {
	name, enabled string
	event         pg_query.CmdType
	instead       bool
	where         *pg_query.Node
	actions       []*pg_query.Node
	path          []string
	calls         []uint32
	why           string
}

// codeView is the query of a view or a materialized view, whose names bind under path, or why the
// census cannot read it.
type codeView struct {
	query *pg_query.Node
	path  []string
	calls []uint32
	why   string
}

// codeDomain is a domain: the catalog's (oid), or one a pending create domain makes, with its base
// type, its default and its checks as each pending change leaves them.
type codeDomain struct {
	oid          uint32
	schema, name string
	baseOID      uint32
	baseName     *pg_query.TypeName
	basePath     []string
	def          *codeExpr
	checks       []*codeCheck
	dropped      bool
}

func (d *codeDomain) label() string { return RelationName(d.schema, d.name) }

// codeObject names one catalog object whose dependencies dependedCalls reads: its catalog (class)
// and its oid.
type codeObject struct {
	class string
	oid   uint32
}

// dependedFunctionJoin joins to a pg_depend row d the function p, of the schema n, that d records
// its object depends on, where n is not pg_catalog: pg_depend records no dependency on a pinned
// function of pg_catalog (dependedCalls, checkedDomainsQuery).
const dependedFunctionJoin = ` join pg_proc p on d.refclassid = 'pg_proc'::regclass and p.oid = d.refobjid join pg_namespace n on n.oid = p.pronamespace and n.nspname <> 'pg_catalog'`

// dependedCalls reads the functions outside pg_catalog that pg_depend records each of objects
// depends on (dependedFunctionJoin): a call pg_get_expr does not print, such as an implicit
// cast's function, is among them. Those of pg_catalog come from the text alone. It keeps each
// function it reads for functionOID.
func (c *codeReader) dependedCalls(objects []codeObject) (map[codeObject][]uint32, error) {
	if len(objects) == 0 {
		return nil, nil
	}
	classes, oids := make([]string, len(objects)), make([]uint32, len(objects))
	for i, o := range objects {
		classes[i], oids[i] = o.class, o.oid
	}
	rows, err := c.q.Query(c.ctx, "select "+codeFunctionColumns+`, o.class, o.objid
		from unnest($1::text[], $2::oid[]) o(class, objid)
			join pg_depend d on d.classid = o.class::regclass and d.objid = o.objid`+dependedFunctionJoin+` join pg_language l on l.oid = p.prolang
		order by o.class, o.objid, d.refobjid`, classes, oids)
	if err != nil {
		return nil, fmt.Errorf("read the functions stored expressions call: %w", err)
	}
	defer rows.Close()
	calls := map[codeObject][]uint32{}
	for rows.Next() {
		var o codeObject
		function, err := scanCodeFunction(rows, &o.class, &o.oid)
		if err != nil {
			return nil, err
		}
		c.keep(function)
		calls[o] = append(calls[o], function.oid)
	}
	return calls, rows.Err()
}

// deparsed runs read, reads of the catalog that deparse a stored tree (pg_get_expr of a
// relation's expression, pg_get_viewdef, pg_get_ruledef, pg_get_functiondef), each of which opens
// the relations the tree names, taking ACCESS SHARE on each for as long as it reads their column
// names. Behind another session's ACCESS EXCLUSIVE such a read waits, until the census's
// lock_timeout (55P03) or statement_timeout (57014) ends it: where c.q is a transaction, the reads
// run in a savepoint, which it rolls back to and releases, so that end leaves the transaction
// usable, the locks the reads took released and no savepoint left behind, and it answers the
// SQLSTATE as locked, for the caller to refuse the code it could not read.
func (c *codeReader) deparsed(read func() error) (locked string, err error) {
	if tx, ok := c.q.(pgx.Tx); ok {
		if _, err := tx.Exec(c.ctx, "savepoint census_deparse"); err != nil {
			return "", fmt.Errorf("savepoint: %w", err)
		}
		defer tx.Exec(c.ctx, "rollback to savepoint census_deparse; release savepoint census_deparse")
	}
	var pgErr *pgconn.PgError
	if err := read(); errors.As(err, &pgErr) && (pgErr.Code == lockNotAvailable || pgErr.Code == queryCanceled) {
		return pgErr.Code, nil
	} else if err != nil {
		return "", err
	}
	return "", nil
}

// lockedWords is why the census cannot read a definition whose read the SQLSTATE locked ended.
func lockedWords(locked string) string {
	return fmt.Sprintf("the census cannot read its definition within the lock and statement timeouts (SQLSTATE %s), since another session holds a lock on a relation it names", locked)
}

// expressions reads, once, the catalog's stored expressions of r: each column's type, whether
// that type has a modifier set and whether it is a domain or an array (array_in, oid 750), and its
// default or generation expression, its check constraints, whether row-level security is on and
// its policies, and its primary key's columns. Where reading the expressions waits out a lock
// another session holds on r (deparsed), exprsLocked says so and r has none of them.
func (c *codeReader) expressions(r *codeRelation) error {
	if r.exprsRead {
		return nil
	}
	r.exprsRead = true
	if r.oid == 0 {
		return nil
	}
	path, err := c.searchPath()
	if err != nil {
		return err
	}
	rows, err := c.q.Query(c.ctx, `select a.attname::text, a.atttypid, a.attgenerated::text, coalesce(d.oid, 0), a.atttypmod >= 0, y.typtype = 'd' or y.typinput::oid = 750
		from pg_attribute a join pg_type y on y.oid = a.atttypid left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum
		where a.attrelid = $1 and a.attnum > 0 and not a.attisdropped order by a.attnum`, r.oid)
	if err != nil {
		return fmt.Errorf("read the columns of %s: %w", r.name, err)
	}
	columnOf, generated := map[uint32]*codeColumn{}, map[uint32]bool{}
	for rows.Next() {
		column := &codeColumn{}
		var kind string
		var def uint32
		if err := rows.Scan(&column.name, &column.typeOID, &kind, &def, &column.typmod, &column.typeWraps); err != nil {
			rows.Close()
			return err
		}
		if def != 0 {
			columnOf[def], generated[def] = column, kind != ""
		}
		r.columns = append(r.columns, column)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if err := c.q.QueryRow(c.ctx, `select c.relrowsecurity, coalesce((select array(select a.attname::text from unnest(k.conkey) z join pg_attribute a on a.attrelid = k.conrelid and a.attnum = z)
			from pg_constraint k where k.conrelid = c.oid and k.contype = 'p'), '{}')
		from pg_class c where c.oid = $1`, r.oid).Scan(&r.rowSecurity, &r.primaryKey); err != nil {
		return fmt.Errorf("read the row security and primary key of %s: %w", r.name, err)
	}
	exprs := map[codeObject]*codeExpr{}
	var objects []codeObject
	stored := func(class string, oid uint32, text *string) *codeExpr {
		if text == nil {
			return nil
		}
		e := &codeExpr{text: *text, path: path}
		if o := (codeObject{class: class, oid: oid}); exprs[o] == nil {
			exprs[o] = e
			objects = append(objects, o)
		}
		return e
	}
	defaults := map[uint32]*codeExpr{}
	var checks []*codeCheck
	var policies []*codePolicy
	r.exprsLocked, err = c.deparsed(func() error {
		rows, err := c.q.Query(c.ctx, `select oid, pg_get_expr(adbin, adrelid) from pg_attrdef where adrelid = $1 order by adnum`, r.oid)
		if err != nil {
			return err
		}
		for rows.Next() {
			var oid uint32
			var text *string
			if err := rows.Scan(&oid, &text); err != nil {
				rows.Close()
				return err
			}
			defaults[oid] = stored("pg_attrdef", oid, text)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if rows, err = c.q.Query(c.ctx, `select oid, conname::text, pg_get_expr(conbin, conrelid) from pg_constraint where conrelid = $1 and contype = 'c' order by conname`, r.oid); err != nil {
			return err
		}
		for rows.Next() {
			var oid uint32
			var check codeCheck
			var text *string
			if err := rows.Scan(&oid, &check.name, &text); err != nil {
				rows.Close()
				return err
			}
			if check.expr = stored("pg_constraint", oid, text); check.expr != nil {
				checks = append(checks, &check)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if rows, err = c.q.Query(c.ctx, `select oid, polname::text, polcmd::text, pg_get_expr(polqual, polrelid), pg_get_expr(polwithcheck, polrelid) from pg_policy where polrelid = $1 order by polname`, r.oid); err != nil {
			return err
		}
		for rows.Next() {
			var oid uint32
			var policy codePolicy
			var using, check *string
			if err := rows.Scan(&oid, &policy.name, &policy.command, &using, &check); err != nil {
				rows.Close()
				return err
			}
			policy.using = stored("pg_policy", oid, using)
			policy.check = stored("pg_policy", oid, check)
			policies = append(policies, &policy)
		}
		rows.Close()
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("read the stored expressions of %s: %w", r.name, err)
	}
	if r.exprsLocked != "" {
		return nil
	}
	for oid, e := range defaults {
		if column := columnOf[oid]; column != nil && generated[oid] {
			column.generated = e
		} else if column != nil {
			column.def = e
		}
	}
	r.checks, r.policies = checks, policies
	calls, err := c.dependedCalls(objects)
	if err != nil {
		return err
	}
	for o, functions := range calls {
		exprs[o].calls = functions
	}
	return nil
}

// loadRules reads, once, the catalog's rules of r but a view's _RETURN rule, which is its query,
// each from the create rule pg_get_ruledef prints (deparsed): a rule whose definition the census
// cannot read, or cannot read within the timeouts, is one whose actions it cannot read.
func (c *codeReader) loadRules(r *codeRelation) error {
	if r.rulesRead {
		return nil
	}
	r.rulesRead = true
	if r.oid == 0 {
		return nil
	}
	path, err := c.searchPath()
	if err != nil {
		return err
	}
	rows, err := c.q.Query(c.ctx, `select oid, rulename::text, ev_enabled::text, ev_type::text, is_instead from pg_rewrite where ev_class = $1 and rulename <> '_RETURN' order by rulename`, r.oid)
	if err != nil {
		return fmt.Errorf("read the rules of %s: %w", r.name, err)
	}
	var objects []codeObject
	events := map[string]pg_query.CmdType{"1": pg_query.CmdType_CMD_SELECT, "2": pg_query.CmdType_CMD_UPDATE, "3": pg_query.CmdType_CMD_INSERT, "4": pg_query.CmdType_CMD_DELETE}
	for rows.Next() {
		var oid uint32
		var event string
		rule := &codeRule{path: path}
		if err := rows.Scan(&oid, &rule.name, &rule.enabled, &event, &rule.instead); err != nil {
			rows.Close()
			return err
		}
		rule.event = events[event]
		r.rules = append(r.rules, rule)
		objects = append(objects, codeObject{class: "pg_rewrite", oid: oid})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for i, rule := range r.rules {
		var definition string
		locked, err := c.deparsed(func() error {
			return c.q.QueryRow(c.ctx, `select pg_get_ruledef($1::oid)`, objects[i].oid).Scan(&definition)
		})
		if err != nil {
			return fmt.Errorf("read the rule %s of %s: %w", rule.name, r.name, err)
		}
		if locked != "" {
			rule.why = lockedWords(locked)
			continue
		}
		statements, err := statementsOfText(definition)
		var stmt *pg_query.RuleStmt
		if err == nil && len(statements) == 1 {
			stmt = statements[0].tree.GetRuleStmt()
		}
		if stmt == nil {
			rule.why = fmt.Sprintf("its actions do not parse (%v)", err)
			continue
		}
		rule.where, rule.actions = stmt.GetWhereClause(), stmt.GetActions()
	}
	calls, err := c.dependedCalls(objects)
	if err != nil {
		return err
	}
	for i, o := range objects {
		r.rules[i].calls = calls[o]
	}
	return nil
}

// viewDefinition is the query of r, a view or a materialized view: a pending definition's, or the
// catalog's as pg_get_viewdef prints it (deparsed), read once.
func (c *codeReader) viewDefinition(r *codeRelation) (*codeView, error) {
	if r.viewRead || r.oid == 0 {
		if r.view == nil {
			return &codeView{why: "the view " + c.relationName(r) + " has no definition the census can read"}, nil
		}
		return r.view, nil
	}
	r.viewRead = true
	path, err := c.searchPath()
	if err != nil {
		return nil, err
	}
	var definition string
	var rule uint32
	locked, err := c.deparsed(func() error {
		return c.q.QueryRow(c.ctx, `select pg_get_viewdef($1::oid), coalesce((select oid from pg_rewrite where ev_class = $1 and rulename = '_RETURN'), 0)`, r.oid).Scan(&definition, &rule)
	})
	if err != nil {
		return nil, fmt.Errorf("read the definition of the view %s: %w", r.name, err)
	}
	r.view = &codeView{path: path}
	if locked != "" {
		r.view.why = "the view " + c.relationName(r) + " has no definition the census can read: " + lockedWords(locked)
		return r.view, nil
	}
	query, err := oneStatement(definition)
	if err == nil && query.GetSelectStmt() == nil {
		err = errUnreadTree
	}
	if err != nil {
		r.view.why = fmt.Sprintf("the view %s has no definition the census can read (%v)", c.relationName(r), err)
		return r.view, nil
	}
	r.view.query = query
	calls, err := c.dependedCalls([]codeObject{{class: "pg_rewrite", oid: rule}})
	if err != nil {
		return nil, err
	}
	r.view.calls = calls[codeObject{class: "pg_rewrite", oid: rule}]
	return r.view, nil
}

// lookupRelation is the relation schema.name names under path, nil where none exists; unlike
// relation, it makes no relation of a name the census does not know.
func (c *codeReader) lookupRelation(schema, name string, path []string) (*codeRelation, error) {
	if err := c.loadRelations(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		if r := c.relations[codeName(schema, name)]; r != nil && r.exists() {
			return r, nil
		}
	}
	return nil, nil
}

// domainColumns are what domainOID reads of the catalog's domain t, of the schema s
// (domainFrom), and checkedDomainsQuery of each domain it reads: its schema, name, base type and
// default.
const (
	domainColumns = `s.nspname::text, t.typname::text, t.typbasetype, pg_get_expr(t.typdefaultbin, 0)`
	domainFrom    = ` from pg_type t join pg_namespace s on s.oid = t.typnamespace`
)

// domainOID reads the catalog's domain oid, once: its base type, default and checks.
func (c *codeReader) domainOID(oid uint32) (*codeDomain, error) {
	if d := c.domains[oid]; d != nil {
		return d, nil
	}
	path, err := c.searchPath()
	if err != nil {
		return nil, err
	}
	d := &codeDomain{oid: oid}
	var def *string
	if err := c.q.QueryRow(c.ctx, "select "+domainColumns+domainFrom+" where t.oid = $1", oid).Scan(&d.schema, &d.name, &d.baseOID, &def); err != nil {
		return nil, fmt.Errorf("read the domain %d: %w", oid, err)
	}
	objects := []codeObject{{class: "pg_type", oid: oid}}
	if def != nil {
		d.def = &codeExpr{text: *def, path: path}
	}
	rows, err := c.q.Query(c.ctx, `select oid, conname::text, pg_get_expr(conbin, 0) from pg_constraint where contypid = $1 and contype = 'c' order by conname`, oid)
	if err != nil {
		return nil, fmt.Errorf("read the checks of the domain %s: %w", d.name, err)
	}
	for rows.Next() {
		var check codeCheck
		var conoid uint32
		var text *string
		if err := rows.Scan(&conoid, &check.name, &text); err != nil {
			rows.Close()
			return nil, err
		}
		if text != nil {
			check.expr = &codeExpr{text: *text, path: path}
			d.checks = append(d.checks, &check)
			objects = append(objects, codeObject{class: "pg_constraint", oid: conoid})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	calls, err := c.dependedCalls(objects)
	if err != nil {
		return nil, err
	}
	if d.def != nil {
		d.def.calls = calls[objects[0]]
	}
	for i, check := range d.checks {
		check.expr.calls = calls[objects[i+1]]
	}
	return c.adoptDomain(d), nil
}

// adoptDomain keeps the catalog domain's identity and every pending change already applied to
// it, whether the single-domain read or the bulk literal-candidate read finds it first.
func (c *codeReader) adoptDomain(d *codeDomain) *codeDomain {
	if old := c.domains[d.oid]; old != nil {
		return old
	}
	c.domains[d.oid] = d
	if key := codeName(d.schema, d.name); c.domainNames[key] == nil {
		c.domainNames[key] = d
	}
	return d
}

// catalogTypeDomains is every domain whose checks a value of the catalog's type oid meets: the
// type itself where it is one, its base types, and the domains of an array's elements and of a
// composite type's attributes, read once for each type.
func (c *codeReader) catalogTypeDomains(oid uint32) ([]*codeDomain, error) {
	oids, read := c.typeDomains[oid]
	if !read {
		rows, err := c.q.Query(c.ctx, `with recursive t(oid) as (
				select $1::oid
				union
				select n.oid from t join pg_type y on y.oid = t.oid
				cross join lateral (
					select y.typbasetype where y.typtype = 'd'
					union all select y.typelem where y.typtype <> 'd' and y.typcategory = 'A' and y.typelem <> 0
					union all select a.atttypid from pg_attribute a where y.typtype = 'c' and a.attrelid = y.typrelid and a.attnum > 0 and not a.attisdropped) n(oid))
			select t.oid from t join pg_type y on y.oid = t.oid where y.typtype = 'd' order by 1`, oid)
		if err != nil {
			return nil, fmt.Errorf("read the domains of the type %d: %w", oid, err)
		}
		for rows.Next() {
			var domain uint32
			if err := rows.Scan(&domain); err != nil {
				rows.Close()
				return nil, err
			}
			oids = append(oids, domain)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
		c.typeDomains[oid] = oids
	}
	var domains []*codeDomain
	for _, oid := range oids {
		d, err := c.domainOID(oid)
		if err != nil {
			return nil, err
		}
		if !d.dropped {
			domains = append(domains, d)
		}
	}
	return domains, nil
}

// typeNameDomains is every domain whose checks a value of the type t names under path meets, as
// catalogTypeDomains reads them, a pending domain among them with its base type's.
func (c *codeReader) typeNameDomains(t *pg_query.TypeName, path []string) ([]*codeDomain, error) {
	schema, name := nameParts(t.GetNames())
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
		if d := c.domainNames[codeName(schema, name)]; d != nil {
			if d.dropped {
				continue
			}
			return c.domainClosure(d)
		}
		for _, ty := range c.types[name] {
			if ty.schema == schema {
				return c.catalogTypeDomains(ty.oid)
			}
		}
	}
	return nil, nil
}

// domainClosure is d with the domains of its base type.
func (c *codeReader) domainClosure(d *codeDomain) ([]*codeDomain, error) {
	if d.oid != 0 {
		return c.catalogTypeDomains(d.oid)
	}
	var base []*codeDomain
	var err error
	switch {
	case d.baseName != nil:
		base, err = c.typeNameDomains(d.baseName, d.basePath)
	case d.baseOID != 0:
		base, err = c.catalogTypeDomains(d.baseOID)
	}
	return append([]*codeDomain{d}, base...), err
}

// columnDomains is every domain whose checks a value the column is given meets.
func (c *codeReader) columnDomains(column *codeColumn) ([]*codeDomain, error) {
	if column.typeName != nil {
		return c.typeNameDomains(column.typeName, column.typePath)
	}
	if column.typeOID != 0 {
		return c.catalogTypeDomains(column.typeOID)
	}
	return nil, nil
}

// domainNamed is the domain parts names under path, the catalog's read by its oid, nil where
// there is none.
func (c *codeReader) domainNamed(parts []*pg_query.Node, path []string) (*codeDomain, error) {
	schema, name := nameParts(parts)
	if err := c.loadTypes(name); err != nil {
		return nil, err
	}
	if schema != "" {
		path = []string{schema}
	}
	for _, schema := range path {
		if d := c.domainNames[codeName(schema, name)]; d != nil && !d.dropped {
			return d, nil
		}
		for _, ty := range c.types[name] {
			if ty.schema != schema {
				continue
			}
			domains, err := c.catalogTypeDomains(ty.oid)
			if err != nil {
				return nil, err
			}
			for _, d := range domains {
				if d.oid == ty.oid {
					return d, nil
				}
			}
			return nil, nil
		}
	}
	return nil, nil
}

// pendingExpr is the expression node of a pending definition, bound under path; nil for none.
func pendingExpr(node *pg_query.Node, path []string) *codeExpr {
	if node == nil {
		return nil
	}
	return &codeExpr{node: node, path: slices.Clone(path)}
}

// column is r's column of name, nil where it has none.
func (r *codeRelation) column(name string) *codeColumn {
	for _, column := range r.columns {
		if column.name == name {
			return column
		}
	}
	return nil
}

// tableElements reads a create table's elements into r: each column with its default, generation
// expression, checks and primary key, each table check and primary key, and the columns, defaults,
// generation expressions and checks of each table a like clause copies.
func (c *codeReader) tableElements(r *codeRelation, elements []*pg_query.Node, path []string) error {
	for _, element := range elements {
		switch e := element.GetNode().(type) {
		case *pg_query.Node_ColumnDef:
			c.addColumn(r, e.ColumnDef, path)
		case *pg_query.Node_Constraint:
			c.addConstraint(r, e.Constraint, path)
		case *pg_query.Node_TableLikeClause:
			source, err := c.relation(e.TableLikeClause.GetRelation().GetSchemaname(), e.TableLikeClause.GetRelation().GetRelname(), path)
			if err != nil {
				return err
			}
			if err := c.inherit(r, source); err != nil {
				return err
			}
		}
	}
	return nil
}

// inherit copies source's columns, defaults, generation expressions and checks into r, as a
// child table, a partition, or a like clause gets them. A like clause copies defaults,
// generation expressions and checks only with its including options; reading them always reads
// more, never less.
func (c *codeReader) inherit(r, source *codeRelation) error {
	if err := c.expressions(source); err != nil {
		return err
	}
	for _, column := range source.columns {
		copied := *column
		if old := r.column(column.name); old != nil {
			*old = copied
		} else {
			r.columns = append(r.columns, &copied)
		}
	}
	for _, check := range source.checks {
		copied := *check
		r.checks = append(r.checks, &copied)
	}
	return nil
}

// link makes child a child of parent, as an attach partition, an inherit, or a create table …
// partition of or inherits does: after parent's catalog children (loadChildren), and, where
// parent is partitioned, as the partitioned table child is a partition of (partitionParent),
// whose row triggers Postgres clones onto it. Postgres refuses to make a relation its own child,
// which links nothing.
func (c *codeReader) link(parent, child *codeRelation) error {
	if parent == child {
		return nil
	}
	if err := c.loadChildren(parent); err != nil {
		return err
	}
	if !slices.Contains(parent.children, child) {
		parent.children = append(parent.children, child)
	}
	if parent.kind != "p" {
		return nil
	}
	if _, err := c.partitionParent(child); err != nil {
		return err
	}
	child.parent = parent
	return nil
}

// unlink takes child out of parent's children, as a detach partition or a no inherit does, and,
// where it is a partition of parent, makes it a partition of none.
func (c *codeReader) unlink(parent, child *codeRelation) error {
	if err := c.loadChildren(parent); err != nil {
		return err
	}
	parent.children = slices.DeleteFunc(parent.children, func(r *codeRelation) bool { return r == child })
	if parent.defaultPartition == child {
		parent.defaultPartition = nil
	}
	if p, err := c.partitionParent(child); err != nil || p != parent {
		return err
	}
	child.parent = nil
	return nil
}

// forget takes r, which a pending statement drops, out of every link the census holds, so a
// relation a later statement makes under its name (codeRelation.fresh) is neither a child of r's
// parents nor the parent of r's children.
func (c *codeReader) forget(r *codeRelation) {
	for _, other := range c.relations {
		other.children = slices.DeleteFunc(other.children, func(child *codeRelation) bool { return child == r })
		if other.defaultPartition == r {
			other.defaultPartition = nil
		}
		if other.parent == r {
			other.parent = nil
		}
	}
}

// addColumn reads a column definition into r: its type, default, generation expression, checks
// and primary key. A column r has already, which a parent gave it, takes what the definition
// gives.
func (c *codeReader) addColumn(r *codeRelation, def *pg_query.ColumnDef, path []string) {
	column := r.column(def.GetColname())
	if column == nil {
		column = &codeColumn{name: def.GetColname()}
		r.columns = append(r.columns, column)
	}
	if def.GetTypeName() != nil {
		column.typeName, column.typeOID, column.typePath = def.GetTypeName(), 0, slices.Clone(path)
	}
	if e := pendingExpr(def.GetRawDefault(), path); e != nil {
		column.def = e
	}
	for _, node := range def.GetConstraints() {
		k := node.GetConstraint()
		switch k.GetContype() {
		case pg_query.ConstrType_CONSTR_DEFAULT:
			column.def = pendingExpr(k.GetRawExpr(), path)
		case pg_query.ConstrType_CONSTR_GENERATED:
			column.generated = pendingExpr(k.GetRawExpr(), path)
		case pg_query.ConstrType_CONSTR_CHECK:
			name := k.GetConname()
			if name == "" {
				name = r.name + "_" + column.name + "_check"
			}
			r.checks = append(r.checks, &codeCheck{name: name, expr: pendingExpr(k.GetRawExpr(), path)})
		case pg_query.ConstrType_CONSTR_PRIMARY:
			r.primaryKey = []string{column.name}
		}
	}
}

// addConstraint reads a table constraint into r: a check, or a primary key, whose columns are
// unknown where it uses an existing index. A foreign key is addKeys'.
func (c *codeReader) addConstraint(r *codeRelation, k *pg_query.Constraint, path []string) {
	switch k.GetContype() {
	case pg_query.ConstrType_CONSTR_CHECK:
		name := k.GetConname()
		if name == "" {
			name = r.name + "_check"
		}
		r.checks = append(r.checks, &codeCheck{name: name, expr: pendingExpr(k.GetRawExpr(), path)})
	case pg_query.ConstrType_CONSTR_PRIMARY:
		r.primaryKey = names(k.GetKeys())
		if len(r.primaryKey) == 0 {
			r.primaryKey = nil
		}
	}
}

// dropConstraint drops r's constraint name: a check, or a foreign key of r, wherever the census
// holds the keys of the table it references. A name that is neither can be r's primary key,
// whose columns the census then no longer knows.
func (c *codeReader) dropConstraint(r *codeRelation, name string) error {
	if err := c.expressions(r); err != nil {
		return err
	}
	before := len(r.checks)
	r.checks = slices.DeleteFunc(r.checks, func(check *codeCheck) bool { return check.name == name })
	found := len(r.checks) < before
	err := c.eachOutgoingKey(r, func(to *codeRelation, i int) bool {
		if to.keys[i].name == name {
			found = true
			return true
		}
		return false
	})
	if !found {
		r.primaryKey = nil
	}
	return err
}

// eachOutgoingKey calls visit for each foreign key of r, wherever the census holds it: in the
// incoming keys of the table it references, read from the catalog first for each table r's
// catalog keys reference. A key visit answers true for is removed.
func (c *codeReader) eachOutgoingKey(r *codeRelation, visit func(to *codeRelation, i int) bool) error {
	if r.oid != 0 {
		rows, err := c.q.Query(c.ctx, `select distinct n.nspname::text, t.relname::text from pg_constraint k join pg_class t on t.oid = k.confrelid join pg_namespace n on n.oid = t.relnamespace where k.conrelid = $1 and k.contype = 'f' order by 1, 2`, r.oid)
		if err != nil {
			return fmt.Errorf("read the foreign keys of %s: %w", r.name, err)
		}
		var targets [][2]string
		for rows.Next() {
			var target [2]string
			if err := rows.Scan(&target[0], &target[1]); err != nil {
				rows.Close()
				return err
			}
			targets = append(targets, target)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for _, target := range targets {
			to, err := c.relation(target[0], target[1], nil)
			if err != nil {
				return err
			}
			if err := c.incomingKeys(to); err != nil {
				return err
			}
		}
	}
	for _, to := range c.relations {
		kept := to.keys[:0]
		for i := range to.keys {
			if to.keys[i].from == r && visit(to, i) {
				continue
			}
			kept = append(kept, to.keys[i])
		}
		to.keys = kept
	}
	return nil
}

// renameColumn renames r's column old to name wherever the census holds it: its column, its
// triggers' update of lists, the columns of its foreign keys and of the keys that reference it.
func (c *codeReader) renameColumn(r *codeRelation, old, name string) error {
	if err := c.expressions(r); err != nil {
		return err
	}
	if err := c.triggers(r); err != nil {
		return err
	}
	if err := c.incomingKeys(r); err != nil {
		return err
	}
	rename := func(columns []string) {
		for i := range columns {
			if columns[i] == old {
				columns[i] = name
			}
		}
	}
	if column := r.column(old); column != nil {
		column.name = name
	}
	rename(r.primaryKey)
	for _, t := range r.triggers {
		rename(t.columns)
	}
	for i := range r.keys {
		rename(r.keys[i].refColumns)
	}
	return c.eachOutgoingKey(r, func(to *codeRelation, i int) bool {
		rename(to.keys[i].columns)
		rename(to.keys[i].setColumns)
		return false
	})
}

// renameConstraint renames r's check or foreign key old to name.
func (c *codeReader) renameConstraint(r *codeRelation, old, name string) error {
	if err := c.expressions(r); err != nil {
		return err
	}
	for _, check := range r.checks {
		if check.name == old {
			check.name = name
		}
	}
	return c.eachOutgoingKey(r, func(to *codeRelation, i int) bool {
		if to.keys[i].name == old {
			to.keys[i].name = name
		}
		return false
	})
}

// alterColumns reads an alter table's subcommand a into r's columns, checks, row security and
// rules: an added column; a default set or dropped; a check or a primary key added; a constraint
// dropped; a column's type, generation expression or existence changed; row-level security
// enabled or disabled; and a rule enabled or disabled.
func (c *codeReader) alterColumns(r *codeRelation, a *pg_query.AlterTableCmd, path []string) error {
	if err := c.expressions(r); err != nil {
		return err
	}
	switch a.GetSubtype() {
	case pg_query.AlterTableType_AT_AddColumn:
		if def := a.GetDef().GetColumnDef(); def != nil {
			c.addColumn(r, def, path)
		}
	case pg_query.AlterTableType_AT_ColumnDefault:
		if column := r.column(a.GetName()); column != nil {
			column.def = pendingExpr(a.GetDef(), path)
		}
	case pg_query.AlterTableType_AT_AddConstraint:
		if k := a.GetDef().GetConstraint(); k != nil {
			c.addConstraint(r, k, path)
		}
	case pg_query.AlterTableType_AT_DropConstraint:
		return c.dropConstraint(r, a.GetName())
	case pg_query.AlterTableType_AT_AlterColumnType:
		if column := r.column(a.GetName()); column != nil && a.GetDef().GetColumnDef().GetTypeName() != nil {
			column.typeName, column.typeOID, column.typePath = a.GetDef().GetColumnDef().GetTypeName(), 0, slices.Clone(path)
		}
	case pg_query.AlterTableType_AT_SetExpression:
		if column := r.column(a.GetName()); column != nil {
			column.generated = pendingExpr(a.GetDef(), path)
		}
	case pg_query.AlterTableType_AT_DropExpression:
		if column := r.column(a.GetName()); column != nil {
			column.generated = nil
		}
	case pg_query.AlterTableType_AT_DropColumn:
		r.columns = slices.DeleteFunc(r.columns, func(column *codeColumn) bool { return column.name == a.GetName() })
	case pg_query.AlterTableType_AT_EnableRowSecurity:
		r.rowSecurity = true
	case pg_query.AlterTableType_AT_DisableRowSecurity:
		r.rowSecurity = false
	case pg_query.AlterTableType_AT_EnableRule, pg_query.AlterTableType_AT_EnableAlwaysRule, pg_query.AlterTableType_AT_EnableReplicaRule, pg_query.AlterTableType_AT_DisableRule:
		if err := c.loadRules(r); err != nil {
			return err
		}
		enabled := map[pg_query.AlterTableType]string{pg_query.AlterTableType_AT_EnableRule: "O", pg_query.AlterTableType_AT_EnableAlwaysRule: "A",
			pg_query.AlterTableType_AT_EnableReplicaRule: "R", pg_query.AlterTableType_AT_DisableRule: "D"}[a.GetSubtype()]
		for _, rule := range r.rules {
			if rule.name == a.GetName() {
				rule.enabled = enabled
			}
		}
	}
	return nil
}

// createView reads a create view or a create materialized view of the relation rv names, with
// its query, into the model: a new relation of kind, or, for create or replace view of a view
// that exists, the same view with its triggers and rules and a new query.
func (c *codeReader) createView(rv *pg_query.RangeVar, kind string, replace bool, query *pg_query.Node, path []string) error {
	r, err := c.relation(rv.GetSchemaname(), rv.GetRelname(), path)
	if err != nil {
		return err
	}
	if !replace || !r.exists() || r.kind != kind {
		r.fresh(kind)
	}
	r.viewRead, r.view = true, &codeView{query: query, path: slices.Clone(path)}
	return nil
}

// createRule reads a create [or replace] rule into the rules of its relation.
func (c *codeReader) createRule(n *pg_query.RuleStmt, path []string) error {
	r, err := c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), path)
	if err != nil {
		return err
	}
	if err := c.loadRules(r); err != nil {
		return err
	}
	r.rules = slices.DeleteFunc(r.rules, func(rule *codeRule) bool { return rule.name == n.GetRulename() })
	r.rules = append(r.rules, &codeRule{name: n.GetRulename(), enabled: "O", event: n.GetEvent(), instead: n.GetInstead(),
		where: n.GetWhereClause(), actions: n.GetActions(), path: slices.Clone(path)})
	return nil
}

// policyCommands are pg_policy.polcmd's letters for a create policy's for clause.
var policyCommands = map[string]string{"all": "*", "select": "r", "insert": "a", "update": "w", "delete": "d"}

// createPolicy reads a create policy into the policies of its table.
func (c *codeReader) createPolicy(n *pg_query.CreatePolicyStmt, path []string) error {
	r, err := c.relation(n.GetTable().GetSchemaname(), n.GetTable().GetRelname(), path)
	if err != nil {
		return err
	}
	if err := c.expressions(r); err != nil {
		return err
	}
	command := policyCommands[strings.ToLower(n.GetCmdName())]
	if command == "" {
		command = "*"
	}
	r.policies = slices.DeleteFunc(r.policies, func(p *codePolicy) bool { return p.name == n.GetPolicyName() })
	r.policies = append(r.policies, &codePolicy{name: n.GetPolicyName(), command: command, using: pendingExpr(n.GetQual(), path), check: pendingExpr(n.GetWithCheck(), path)})
	return nil
}

// alterPolicy reads an alter policy's expressions into the policy it names.
func (c *codeReader) alterPolicy(n *pg_query.AlterPolicyStmt, path []string) error {
	r, err := c.relation(n.GetTable().GetSchemaname(), n.GetTable().GetRelname(), path)
	if err != nil {
		return err
	}
	if err := c.expressions(r); err != nil {
		return err
	}
	for _, p := range r.policies {
		if p.name != n.GetPolicyName() {
			continue
		}
		if n.GetQual() != nil {
			p.using = pendingExpr(n.GetQual(), path)
		}
		if n.GetWithCheck() != nil {
			p.check = pendingExpr(n.GetWithCheck(), path)
		}
	}
	return nil
}

// createDomain reads a create domain into the model: its base type, default and checks.
func (c *codeReader) createDomain(n *pg_query.CreateDomainStmt, path []string) error {
	schema, name := nameParts(n.GetDomainname())
	if schema == "" {
		schema = creationSchema(path)
	}
	d := &codeDomain{schema: schema, name: name, baseName: n.GetTypeName(), basePath: slices.Clone(path)}
	for _, node := range n.GetConstraints() {
		k := node.GetConstraint()
		switch k.GetContype() {
		case pg_query.ConstrType_CONSTR_DEFAULT:
			d.def = pendingExpr(k.GetRawExpr(), path)
		case pg_query.ConstrType_CONSTR_CHECK:
			checkName := k.GetConname()
			if checkName == "" {
				checkName = name + "_check"
			}
			d.checks = append(d.checks, &codeCheck{name: checkName, expr: pendingExpr(k.GetRawExpr(), path)})
		}
	}
	c.domainNames[codeName(schema, name)] = d
	return nil
}

// relationNamedBy is the relation the parts of a drop's or a rename's object name, all but the
// last part, which names the rule, policy or trigger on it.
func (c *codeReader) relationNamedBy(parts []*pg_query.Node, path []string) (*codeRelation, string, error) {
	if len(parts) < 2 {
		return nil, "", nil
	}
	schema, name := nameParts(parts[:len(parts)-1])
	r, err := c.relation(schema, name, path)
	return r, parts[len(parts)-1].GetString_().GetSval(), err
}
