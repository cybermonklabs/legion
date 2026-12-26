package pgmigrate

import (
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

type localLockRule struct {
	name string
	node *pg_query.RuleStmt
	mode string
}

func (w *relationWalk) relationRules(name string) ([]localLockRule, error) {
	if rules, ok := w.rules[name]; ok {
		return rules, nil
	}
	if w.q == nil || w.created[name] {
		w.rules[name] = nil
		return nil, nil
	}
	rows, err := w.q.Query(w.ctx, `select rulename::pg_catalog.text,pg_catalog.pg_get_ruledef(oid,true),ev_enabled::pg_catalog.text from pg_catalog.pg_rewrite
		where ev_class OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and rulename OPERATOR(pg_catalog.<>) '_RETURN' order by oid`, name)
	if err != nil {
		return nil, fmt.Errorf("read rewrite rules of %s: %w", name, err)
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (localLockRule, error) {
		var rule localLockRule
		var definition string
		if err := row.Scan(&rule.name, &definition, &rule.mode); err != nil {
			return rule, err
		}
		statements, ok := parseStatements(definition)
		if !ok || len(statements) != 1 || statements[0].tree.GetRuleStmt() == nil {
			return rule, fmt.Errorf("unreadable rewrite rule of %s", name)
		}
		rule.node = statements[0].tree.GetRuleStmt()
		return rule, nil
	})
	if err != nil {
		return nil, err
	}
	for _, rule := range rules {
		if err := w.bindRelations(rule.node.ProtoReflect(), true); err != nil {
			return nil, err
		}
	}
	w.rules[name] = rules
	return rules, nil
}

func (w *relationWalk) rememberRules(s statement) error {
	if node := s.tree.GetRuleStmt(); node != nil {
		name := w.relationRef(node.GetRelation())
		rules, err := w.relationRules(name)
		if err != nil {
			return err
		}
		if err := w.bindRelations(node.ProtoReflect(), false); err != nil {
			return err
		}
		rules = slices.DeleteFunc(rules, func(rule localLockRule) bool { return rule.name == node.GetRulename() })
		w.rules[name] = append(rules, localLockRule{name: node.GetRulename(), node: node, mode: "O"})
	}
	if drop := s.tree.GetDropStmt(); drop != nil && drop.GetRemoveType() == pg_query.ObjectType_OBJECT_RULE {
		for _, object := range drop.GetObjects() {
			parts := object.GetList().GetItems()
			if len(parts) < 2 {
				continue
			}
			name, resolveErr := w.resolveRelation(identifierName(names(parts[:len(parts)-1])))
			if resolveErr != nil {
				return resolveErr
			}
			rules, err := w.relationRules(name)
			if err != nil {
				return err
			}
			ruleName := parts[len(parts)-1].GetString_().GetSval()
			w.rules[name] = slices.DeleteFunc(rules, func(rule localLockRule) bool { return rule.name == ruleName })
		}
	}
	if alter := s.tree.GetAlterTableStmt(); alter != nil {
		name := w.relationRef(alter.GetRelation())
		for _, item := range alter.GetCmds() {
			command := item.GetAlterTableCmd()
			mode := ""
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_DisableRule:
				mode = "D"
			case pg_query.AlterTableType_AT_EnableRule:
				mode = "O"
			case pg_query.AlterTableType_AT_EnableAlwaysRule:
				mode = "A"
			case pg_query.AlterTableType_AT_EnableReplicaRule:
				mode = "R"
			}
			if mode == "" {
				continue
			}
			rules, err := w.relationRules(name)
			if err != nil {
				return err
			}
			for i := range rules {
				if rules[i].name == command.GetName() {
					rules[i].mode = mode
				}
			}
			w.rules[name] = rules
		}
	}
	return nil
}

func (w *relationWalk) rewriteRules(name string, request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout) (rowOps, error) {
	if request.write&(insertsRows|updatesRows|deletesRows) == 0 {
		return 0, nil
	}
	rules, err := w.relationRules(name)
	if err != nil {
		return 0, err
	}
	var suppressed rowOps
	for _, rule := range rules {
		if !w.triggerEnabled(rule.mode) {
			continue
		}
		node := rule.node
		var event rowOps
		switch node.GetEvent() {
		case pg_query.CmdType_CMD_INSERT:
			event = insertsRows
		case pg_query.CmdType_CMD_UPDATE:
			event = updatesRows
		case pg_query.CmdType_CMD_DELETE:
			event = deletesRows
		}
		if event&request.write == 0 {
			continue
		}
		if node.GetInstead() && node.GetWhereClause() == nil {
			suppressed |= event
		}
		if err := w.expression(node.GetWhereClause(), entry, bound, "rewrite condition of "+name); err != nil {
			return 0, err
		}
		for _, action := range node.GetActions() {
			if action.GetSelectStmt() != nil || action.GetInsertStmt() != nil || action.GetUpdateStmt() != nil || action.GetDeleteStmt() != nil {
				if err := w.typedBody(action, entry, bound, "rewrite action of "+name); err != nil {
					return 0, err
				}
			} else if action.GetNode() != nil {
				return 0, w.fallback(entry, bound, "unresolved rewrite action of "+name)
			}
		}
	}
	return suppressed, nil
}

func (w *relationWalk) storedWriteExpressions(name string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if w.q == nil || w.created[name] {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select pg_catalog.pg_get_expr(conbin,conrelid) from pg_catalog.pg_constraint where conrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and contype OPERATOR(pg_catalog.=) 'c'
		union all select pg_catalog.pg_get_expr(indexprs,indrelid) from pg_catalog.pg_index where indrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and indisready and indexprs is not null
		union all select pg_catalog.pg_get_expr(indpred,indrelid) from pg_catalog.pg_index where indrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and indisready and indpred is not null`, name)
	if err != nil {
		return fmt.Errorf("read executable constraints and indexes of %s: %w", name, err)
	}
	expressions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read executable constraints and indexes of %s: %w", name, err)
	}
	for _, expression := range expressions {
		if err := w.catalogExpression(name, expression, "write expression of "+name, entry, bound); err != nil {
			return err
		}
	}
	return nil
}

func (w *relationWalk) policyExpressions(name string, request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if request.bypassPolicies || w.q == nil || w.created[name] {
		return nil
	}
	principal := w.principal
	if w.accessPrincipal != 0 {
		principal = w.accessPrincipal
	}
	rows, err := w.q.Query(w.ctx, `select p.polcmd::pg_catalog.text,coalesce(pg_catalog.pg_get_expr(p.polqual,p.polrelid),''),coalesce(pg_catalog.pg_get_expr(p.polwithcheck,p.polrelid),'')
		from pg_catalog.pg_policy p join pg_catalog.pg_class c on c.oid OPERATOR(pg_catalog.=) p.polrelid
		where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and c.relrowsecurity
		and not exists(select from pg_catalog.pg_roles r where r.oid OPERATOR(pg_catalog.=) $2::pg_catalog.oid and (r.rolsuper or r.rolbypassrls))
		and (c.relforcerowsecurity or not pg_catalog.pg_has_role($2::pg_catalog.oid,c.relowner,'USAGE'))
		and (0::pg_catalog.oid OPERATOR(pg_catalog.=) any(p.polroles) or exists(select from pg_catalog.unnest(p.polroles) role_id where pg_catalog.pg_has_role($2::pg_catalog.oid,role_id,'USAGE')))
		order by p.oid`, name, principal)
	if err != nil {
		return fmt.Errorf("read row policies of %s: %w", name, err)
	}
	type policy struct {
		command, using, check string
	}
	policies, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (policy, error) {
		var p policy
		err := row.Scan(&p.command, &p.using, &p.check)
		return p, err
	})
	if err != nil {
		return fmt.Errorf("read row policies of %s: %w", name, err)
	}
	for _, p := range policies {
		selectRead := request.read || request.selectPolicy
		matches := p.command == "*" || p.command == "r" && selectRead || p.command == "a" && request.write&insertsRows != 0 ||
			p.command == "w" && (request.write&updatesRows != 0 || request.rowLock) || p.command == "d" && request.write&deletesRows != 0
		if !matches {
			continue
		}
		expressions := []string{p.using}
		if request.write&(insertsRows|updatesRows) != 0 && (p.command == "a" || p.command == "w" || p.command == "*") {
			expressions = append(expressions, p.check)
		}
		for _, expression := range expressions {
			if expression != "" {
				if err := w.catalogExpression(name, expression, "row policy of "+name, entry, bound); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (w *relationWalk) catalogExpression(name, expression, source string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	statements, ok := parseStatements("select " + expression)
	if !ok {
		return w.fallback(entry, bound, "cannot parse "+source)
	}
	for _, s := range statements {
		if err := w.bindRelations(s.tree.ProtoReflect(), true); err != nil {
			return err
		}
		if err := w.bindStoredExpression(name, s.tree, true); err != nil {
			return err
		}
		if w.expressionHasDroppedColumn(s.tree) {
			continue
		}
		if _, changes := timeoutChange(s); changes || s.names.setConfig {
			*bound = unknownLockTimeout("lock_timeout can change in " + source)
		}
		s.tree = w.effectiveColumnExpression(s.tree)
		s.expressionRelation = name
		if err := w.statement(s, entry, bound, true); err != nil {
			return err
		}
	}
	return nil
}

func (w *relationWalk) functionOID(id string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if id == "" || id == "0" {
		return nil
	}
	for _, list := range w.functions {
		for _, function := range list {
			if function.id == id {
				return w.function(function, entry, bound)
			}
		}
	}
	rows, err := w.q.Query(w.ctx, `select p.oid::pg_catalog.text,p.oid::pg_catalog.regprocedure::pg_catalog.text,p.prokind::pg_catalog.text,l.lanname,
		case when p.prokind OPERATOR(pg_catalog.=) any(array['f','p']::pg_catalog."char"[]) and l.lanname OPERATOR(pg_catalog.=) any(array['sql','plpgsql']::pg_catalog.name[]) then pg_catalog.pg_get_functiondef(p.oid) else '' end,
		p.prosrc,coalesce(p.proconfig,'{}'::pg_catalog.text[]),n.nspname OPERATOR(pg_catalog.=) 'pg_catalog',p.proowner,p.prosecdef
		from pg_catalog.pg_proc p join pg_catalog.pg_language l on l.oid OPERATOR(pg_catalog.=) p.prolang join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) p.pronamespace where p.oid OPERATOR(pg_catalog.=) $1::pg_catalog.oid`, id)
	if err != nil {
		return fmt.Errorf("read executable function %s: %w", id, err)
	}
	functions, err := pgx.CollectRows(rows, scanLockFunction)
	if err != nil {
		return fmt.Errorf("read executable function %s: %w", id, err)
	}
	if len(functions) == 0 {
		return w.fallback(entry, bound, "unresolved executable function "+id)
	}
	for _, f := range functions {
		if f.builtin && f.language == "internal" {
			continue
		}
		if err := w.function(f, entry, bound); err != nil {
			return err
		}
	}
	return nil
}
