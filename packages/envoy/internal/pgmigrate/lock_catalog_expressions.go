package pgmigrate

import (
	"fmt"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
)

func (w *relationWalk) rewriteRules(name string, request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout) (rowOps, error) {
	if request.write&(insertsRows|updatesRows|deletesRows) == 0 {
		return 0, nil
	}
	rows, err := w.q.Query(w.ctx, `select pg_get_ruledef(oid,true), ev_enabled::text from pg_rewrite
		where ev_class=to_regclass($1) and rulename <> '_RETURN' order by oid`, name)
	if err != nil {
		return 0, fmt.Errorf("read rewrite rules of %s: %w", name, err)
	}
	type ruleDefinition struct {
		definition, enabled string
	}
	rules, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ruleDefinition, error) {
		var rule ruleDefinition
		err := row.Scan(&rule.definition, &rule.enabled)
		return rule, err
	})
	if err != nil {
		return 0, fmt.Errorf("read rewrite rules of %s: %w", name, err)
	}
	var suppressed rowOps
	for _, rule := range rules {
		if !w.triggerEnabled(rule.enabled) {
			continue
		}
		statements, ok := parseStatements(rule.definition)
		if !ok || len(statements) != 1 || statements[0].tree.GetRuleStmt() == nil {
			return 0, w.fallback(entry, bound, "unreadable rewrite rule of "+name)
		}
		node := statements[0].tree.GetRuleStmt()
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
	rows, err := w.q.Query(w.ctx, `select pg_get_expr(conbin,conrelid) from pg_constraint where conrelid=to_regclass($1) and contype='c'
		union all select pg_get_expr(indexprs,indrelid) from pg_index where indrelid=to_regclass($1) and indisready and indexprs is not null
		union all select pg_get_expr(indpred,indrelid) from pg_index where indrelid=to_regclass($1) and indisready and indpred is not null`, name)
	if err != nil {
		return fmt.Errorf("read executable constraints and indexes of %s: %w", name, err)
	}
	expressions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read executable constraints and indexes of %s: %w", name, err)
	}
	for _, expression := range expressions {
		if err := w.sqlBody("select "+expression, entry, bound, "write expression of "+name); err != nil {
			return err
		}
	}
	return nil
}

func (w *relationWalk) policyExpressions(name string, request rawRelationRequest, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if w.q == nil || w.created[name] {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select p.polcmd::text, coalesce(pg_get_expr(p.polqual,p.polrelid),''),coalesce(pg_get_expr(p.polwithcheck,p.polrelid),'')
		from pg_policy p join pg_class c on c.oid=p.polrelid
		where c.oid=to_regclass($1) and c.relrowsecurity
		and not exists(select from pg_roles r where r.rolname=current_user and (r.rolsuper or r.rolbypassrls))
		and (c.relforcerowsecurity or not pg_has_role(c.relowner,'USAGE'))
		and (0=any(p.polroles) or exists(select from pg_catalog.unnest(p.polroles) role_id where pg_has_role(role_id,'USAGE')))
		order by p.oid`, name)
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
				if err := w.sqlBody("select "+expression, entry, bound, "row policy of "+name); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (w *relationWalk) functionOID(id string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if id == "" || id == "0" {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select p.oid::text,p.oid::regprocedure::text,p.prokind::text,l.lanname,
		case when p.prokind in ('f','p') and l.lanname in ('sql','plpgsql') then pg_get_functiondef(p.oid) else '' end,
		p.prosrc,coalesce(p.proconfig,'{}'::text[]),n.nspname='pg_catalog'
		from pg_proc p join pg_language l on l.oid=p.prolang join pg_namespace n on n.oid=p.pronamespace where p.oid=$1::oid`, id)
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
