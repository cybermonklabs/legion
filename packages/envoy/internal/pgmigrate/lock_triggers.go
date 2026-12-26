package pgmigrate

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func (w *relationWalk) replicationSetting(s statement, entry *StatementLock, bound *EffectiveLockTimeout) (bool, error) {
	setting := s.tree.GetVariableSetStmt()
	if setting == nil || !strings.EqualFold(setting.GetName(), "session_replication_role") {
		return false, nil
	}
	if setting.GetKind() == pg_query.VariableSetKind_VAR_SET_VALUE && len(setting.GetArgs()) == 1 {
		role := strings.ToLower(setting.GetArgs()[0].GetAConst().GetSval().GetSval())
		if role == "origin" || role == "local" || role == "replica" {
			w.replicationRole = role
			return true, nil
		}
	}
	w.resolutionUnknown = "unresolved session_replication_role: " + firstLine(s.text)
	return true, w.fallback(entry, bound, w.resolutionUnknown)
}

func (w *relationWalk) triggerEnabled(mode string) bool {
	if mode == "D" {
		return false
	}
	if mode == "A" {
		return true
	}
	if w.replicationRole == "replica" {
		return mode == "R"
	}
	return mode != "R"
}

func (w *relationWalk) rememberTriggerModes(s statement) {
	alter := s.tree.GetAlterTableStmt()
	if alter == nil {
		return
	}
	name := w.relationRef(alter.GetRelation())
	for _, node := range alter.GetCmds() {
		cmd := node.GetAlterTableCmd()
		mode, trigger := "", cmd.GetName()
		all := false
		switch cmd.GetSubtype() {
		case pg_query.AlterTableType_AT_DisableTrig:
			mode = "D"
		case pg_query.AlterTableType_AT_EnableTrig:
			mode = "O"
		case pg_query.AlterTableType_AT_EnableAlwaysTrig:
			mode = "A"
		case pg_query.AlterTableType_AT_EnableReplicaTrig:
			mode = "R"
		case pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_DisableTrigUser:
			mode, trigger, all = "D", "*", cmd.GetSubtype() == pg_query.AlterTableType_AT_DisableTrigAll
		case pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser:
			mode, trigger, all = "O", "*", cmd.GetSubtype() == pg_query.AlterTableType_AT_EnableTrigAll
		}
		if mode == "" {
			continue
		}
		w.triggerSequence++
		w.triggerModeChanges = append(w.triggerModeChanges, triggerModeChange{relation: name, trigger: trigger, mode: mode, sequence: w.triggerSequence, all: all})
	}
}

func (w *relationWalk) rememberDroppedTriggers(s statement) error {
	drop := s.tree.GetDropStmt()
	if drop == nil || drop.GetRemoveType() != pg_query.ObjectType_OBJECT_TRIGGER {
		return nil
	}
	for _, object := range drop.GetObjects() {
		parts := object.GetList().GetItems()
		if len(parts) < 2 {
			continue
		}
		name, err := w.resolveRelation(identifierName(names(parts[:len(parts)-1])))
		if err != nil {
			return err
		}
		trigger := parts[len(parts)-1].GetString_().GetSval()
		if w.droppedTriggers[name] == nil {
			w.droppedTriggers[name] = map[string]bool{}
		}
		w.droppedTriggers[name][trigger] = true
		w.triggers[name] = slices.DeleteFunc(w.triggers[name], func(local localLockTrigger) bool { return local.name == trigger })
	}
	return nil
}

func (w *relationWalk) effectiveTriggerMode(name, trigger, mode string, sequence int, internal bool) string {
	for _, change := range w.triggerModeChanges {
		if change.relation != name || change.sequence < sequence {
			continue
		}
		if change.trigger == trigger || change.trigger == "*" && (!internal || change.all) {
			mode = change.mode
		}
	}
	return mode
}

func (w *relationWalk) triggerMode(name, trigger, mode string, sequence int) string {
	return w.effectiveTriggerMode(name, trigger, mode, sequence, false)
}

func (w *relationWalk) triggerColumnsMatch(columns []columnIdentity, updated []string, events rowOps) bool {
	return events != updatesRows || len(columns) == 0 || len(updated) == 0 ||
		slices.ContainsFunc(columns, func(column columnIdentity) bool { return slices.Contains(updated, w.columnName(column)) })
}

func (w *relationWalk) withGeneratedColumns(name string, updated []string) ([]string, error) {
	columns, err := w.relationColumns(name)
	if err != nil {
		return nil, err
	}
	result := slices.Clone(updated)
	for _, column := range columns {
		if column.generated && column.defaultUnknown {
			return nil, nil
		}
		if !column.generated || column.defaultExpr == nil {
			continue
		}
		depends := false
		walk(column.defaultExpr.ProtoReflect(), func(message protoreflect.Message) {
			ref, ok := message.Interface().(*pg_query.ColumnRef)
			if !ok {
				return
			}
			if slices.Contains(updated, w.columnName(w.columnReferences[ref])) {
				depends = true
			}
		})
		if depends && !slices.Contains(result, column.name) {
			result = append(result, column.name)
		}
	}
	return result, nil
}

func (w *relationWalk) triggerEffects(name string, events rowOps, updated []string, entry *StatementLock, bound *EffectiveLockTimeout) error {
	if events&updatesRows != 0 && len(updated) != 0 {
		var err error
		updated, err = w.withGeneratedColumns(name, updated)
		if err != nil {
			return err
		}
	}
	if events&updatesRows != 0 && len(updated) != 0 {
		before := slices.ContainsFunc(w.triggers[name], func(trigger localLockTrigger) bool {
			return trigger.before && trigger.row && trigger.events&updatesRows != 0
		})
		if w.q != nil && !w.created[name] {
			rows, err := w.q.Query(w.ctx, `select t.tgname::pg_catalog.text,t.tgenabled::pg_catalog.text,
				array(select d.refobjsubid from pg_catalog.pg_depend d where d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_trigger'::pg_catalog.regclass::pg_catalog.oid
					and d.objid OPERATOR(pg_catalog.=) t.oid and d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass::pg_catalog.oid
					and d.refobjid OPERATOR(pg_catalog.=) t.tgrelid and d.refobjsubid OPERATOR(pg_catalog.>) 0)
				from pg_catalog.pg_trigger t where t.tgrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and not t.tgisinternal and (t.tgtype::pg_catalog.int4 OPERATOR(pg_catalog.&) 19) OPERATOR(pg_catalog.=) 19`, name)
			if err != nil {
				return err
			}
			type beforeTrigger struct {
				name, mode   string
				dependencies []int32
			}
			triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (beforeTrigger, error) {
				var trigger beforeTrigger
				err := row.Scan(&trigger.name, &trigger.mode, &trigger.dependencies)
				return trigger, err
			})
			if err != nil {
				return err
			}
			for _, trigger := range triggers {
				if slices.ContainsFunc(trigger.dependencies, func(number int32) bool { return w.columnName(columnIdentity{relation: name, number: number}) == "" }) {
					continue
				}
				if !w.droppedTriggers[name][trigger.name] && !slices.ContainsFunc(w.triggers[name], func(local localLockTrigger) bool { return local.name == trigger.name }) {
					before = true
				}
			}
		}
		if before {
			columns, err := w.relationColumns(name)
			if err != nil {
				return err
			}
			for _, column := range columns {
				if column.generated && !slices.Contains(updated, column.name) {
					updated = append(updated, column.name)
				}
			}
		}
	}
	for _, trigger := range w.triggers[name] {
		if trigger.events&events == 0 || !w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, trigger.sequence)) || !w.triggerColumnsMatch(trigger.columns, updated, trigger.events&events) {
			continue
		}
		if err := w.expression(w.effectiveColumnExpression(trigger.when), entry, bound, "trigger condition of "+name); err != nil {
			return err
		}
		if err := w.call(trigger.call, entry, bound); err != nil {
			return err
		}
	}
	if w.q == nil || w.created[name] {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select t.tgname::pg_catalog.text,t.tgenabled::pg_catalog.text,pg_catalog.pg_get_triggerdef(t.oid,true),t.tgfoid::pg_catalog.text,t.tgattr::pg_catalog.int2[],
		array(select d.refobjsubid from pg_catalog.pg_depend d where d.classid OPERATOR(pg_catalog.=) 'pg_catalog.pg_trigger'::pg_catalog.regclass::pg_catalog.oid
			and d.objid OPERATOR(pg_catalog.=) t.oid and d.refclassid OPERATOR(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass::pg_catalog.oid
			and d.refobjid OPERATOR(pg_catalog.=) t.tgrelid and d.refobjsubid OPERATOR(pg_catalog.>) 0)
		from pg_catalog.pg_trigger t where t.tgrelid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid and not t.tgisinternal and (t.tgtype::pg_catalog.int4 OPERATOR(pg_catalog.&) $2::pg_catalog.int4) OPERATOR(pg_catalog.<>) 0 order by t.oid`, name, triggerMask(events))
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	type storedTrigger struct {
		name, mode, definition, function string
		attributes                       []int16
		dependencies                     []int32
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedTrigger, error) {
		var trigger storedTrigger
		err := row.Scan(&trigger.name, &trigger.mode, &trigger.definition, &trigger.function, &trigger.attributes, &trigger.dependencies)
		return trigger, err
	})
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	if _, err := w.relationColumns(name); err != nil {
		return err
	}
	for _, trigger := range triggers {
		if w.droppedTriggers[name][trigger.name] || slices.ContainsFunc(w.triggers[name], func(local localLockTrigger) bool { return local.name == trigger.name }) ||
			!w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, 0)) {
			continue
		}
		statements, ok := parseStatements(trigger.definition)
		if !ok || len(statements) != 1 || statements[0].tree.GetCreateTrigStmt() == nil {
			return w.fallback(entry, bound, "unreadable trigger of "+name)
		}
		columns := make([]columnIdentity, len(trigger.attributes))
		dropped := false
		for i, number := range trigger.attributes {
			columns[i] = columnIdentity{relation: name, number: int32(number)}
			if w.columnName(columns[i]) == "" {
				dropped = true
			}
		}
		for _, number := range trigger.dependencies {
			if w.columnName(columnIdentity{relation: name, number: number}) == "" {
				dropped = true
			}
		}
		if dropped {
			continue
		}
		node := statements[0].tree.GetCreateTrigStmt()
		if !w.triggerColumnsMatch(columns, updated, triggerEvents(int(node.GetEvents()))&events) {
			continue
		}
		if err := w.bindColumnExpression(name, node.GetWhenClause(), true); err != nil {
			return err
		}
		if err := w.expression(w.effectiveColumnExpression(node.GetWhenClause()), entry, bound, "trigger condition of "+name); err != nil {
			return err
		}
		if err := w.functionOID(trigger.function, entry, bound); err != nil {
			return err
		}
	}
	return nil
}
