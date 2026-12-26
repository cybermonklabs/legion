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
	name := relationName(alter.GetRelation())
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

func (w *relationWalk) rememberDroppedTriggers(s statement) {
	drop := s.tree.GetDropStmt()
	if drop == nil || drop.GetRemoveType() != pg_query.ObjectType_OBJECT_TRIGGER {
		return
	}
	for _, object := range drop.GetObjects() {
		parts := object.GetList().GetItems()
		if len(parts) < 2 {
			continue
		}
		name := identifierName(names(parts[:len(parts)-1]))
		trigger := parts[len(parts)-1].GetString_().GetSval()
		if w.droppedTriggers[name] == nil {
			w.droppedTriggers[name] = map[string]bool{}
		}
		w.droppedTriggers[name][trigger] = true
		w.triggers[name] = slices.DeleteFunc(w.triggers[name], func(local localLockTrigger) bool { return local.name == trigger })
	}
}

func (w *relationWalk) triggerMode(name, trigger, mode string, sequence int) string {
	for _, change := range w.triggerModeChanges {
		if change.relation != name || change.sequence < sequence {
			continue
		}
		if change.trigger == trigger || change.trigger == "*" {
			mode = change.mode
		}
	}
	return mode
}

func triggerColumnsMatch(columns, updated []string, events rowOps) bool {
	return events&updatesRows == 0 || len(columns) == 0 || len(updated) == 0 ||
		slices.ContainsFunc(columns, func(column string) bool { return slices.Contains(updated, column) })
}

func (w *relationWalk) withGeneratedColumns(name string, updated []string) ([]string, error) {
	result := slices.Clone(updated)
	for _, column := range w.defaults[name] {
		if !column.generated || column.expression == nil {
			continue
		}
		depends := false
		walk(column.expression.ProtoReflect(), func(message protoreflect.Message) {
			ref, ok := message.Interface().(*pg_query.ColumnRef)
			if !ok {
				return
			}
			fields := ref.GetFields()
			if len(fields) > 0 && slices.Contains(updated, fields[len(fields)-1].GetString_().GetSval()) {
				depends = true
			}
		})
		if depends && !slices.Contains(result, column.column) {
			result = append(result, column.column)
		}
	}
	if w.q == nil || w.created[name] {
		return result, nil
	}
	rows, err := w.q.Query(w.ctx, `select a.attname::text,pg_get_expr(d.adbin,d.adrelid) from pg_attrdef d
		join pg_attribute a on a.attrelid=d.adrelid and a.attnum=d.adnum
		where d.adrelid=to_regclass($1) and a.attgenerated<>'' order by a.attnum`, name)
	if err != nil {
		return nil, fmt.Errorf("read generated columns of %s: %w", name, err)
	}
	type generated struct {
		name, expression string
	}
	columns, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (generated, error) {
		var column generated
		err := row.Scan(&column.name, &column.expression)
		return column, err
	})
	if err != nil {
		return nil, fmt.Errorf("read generated columns of %s: %w", name, err)
	}
	for _, column := range columns {
		statements, ok := parseStatements("select " + column.expression)
		if !ok || len(statements) != 1 {
			return nil, nil
		}
		depends := false
		walk(statements[0].tree.ProtoReflect(), func(message protoreflect.Message) {
			ref, ok := message.Interface().(*pg_query.ColumnRef)
			if !ok {
				return
			}
			fields := ref.GetFields()
			if len(fields) > 0 && slices.Contains(updated, fields[len(fields)-1].GetString_().GetSval()) {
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
			return trigger.before && trigger.events&updatesRows != 0 && w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, trigger.sequence))
		})
		if w.q != nil && !w.created[name] {
			rows, err := w.q.Query(w.ctx, `select t.tgname::text,t.tgenabled::text from pg_trigger t
				where t.tgrelid=to_regclass($1) and not t.tgisinternal and (t.tgtype::int & 18)=18`, name)
			if err != nil {
				return err
			}
			type beforeTrigger struct {
				name, mode string
			}
			triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (beforeTrigger, error) {
				var trigger beforeTrigger
				err := row.Scan(&trigger.name, &trigger.mode)
				return trigger, err
			})
			if err != nil {
				return err
			}
			for _, trigger := range triggers {
				if !w.droppedTriggers[name][trigger.name] && w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, 0)) {
					before = true
				}
			}
		}
		if before {
			updated = nil
		}
	}
	for _, trigger := range w.triggers[name] {
		if trigger.events&events == 0 || !w.triggerEnabled(w.triggerMode(name, trigger.name, trigger.mode, trigger.sequence)) || !triggerColumnsMatch(trigger.columns, updated, trigger.events&events) {
			continue
		}
		if err := w.expression(trigger.when, entry, bound, "trigger condition of "+name); err != nil {
			return err
		}
		if err := w.call(trigger.call, entry, bound); err != nil {
			return err
		}
	}
	if w.q == nil || w.created[name] {
		return nil
	}
	rows, err := w.q.Query(w.ctx, `select t.tgname::text, t.tgenabled::text, pg_get_triggerdef(t.oid,true), t.tgfoid::text
		from pg_trigger t where t.tgrelid=to_regclass($1) and not t.tgisinternal and (t.tgtype::int & $2::int) <> 0 order by t.oid`, name, triggerMask(events))
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
	}
	type storedTrigger struct {
		name, mode, definition, function string
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedTrigger, error) {
		var trigger storedTrigger
		err := row.Scan(&trigger.name, &trigger.mode, &trigger.definition, &trigger.function)
		return trigger, err
	})
	if err != nil {
		return fmt.Errorf("read triggers of %s: %w", name, err)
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
		node := statements[0].tree.GetCreateTrigStmt()
		if !triggerColumnsMatch(stringNodes(node.GetColumns()), updated, triggerEvents(int(node.GetEvents()))&events) {
			continue
		}
		if err := w.expression(node.GetWhenClause(), entry, bound, "trigger condition of "+name); err != nil {
			return err
		}
		if err := w.functionOID(trigger.function, entry, bound); err != nil {
			return err
		}
	}
	return nil
}
