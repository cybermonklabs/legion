package graphmigrationtest

import (
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// The graph arrival protocol's named objects beside the protocol tables and the graph_tx_*
// functions (migration 20261221013129_graph_transaction_arrivals, and the foundation's commit
// position sequence): the arrival functions and triggers, the protocol column each arriving table
// advertises, and the sequence that allocates commit positions.
var (
	graphArrivalFunctions = []string{"graph_legacy_build_arrival", "graph_legacy_process_arrival"}
	graphArrivalTriggers  = []string{"dashboard_builds_z_graph_legacy_arrival", "server_processes_z_graph_legacy_arrival"}
	graphArrivalTables    = []string{"dashboard_builds", "server_processes"}
)

const (
	graphArrivalColumn    = "graph_transaction_protocol"
	graphPositionSequence = "graph_commit_position_seq"
)

// graphArrivalObjectChange names the graph arrival object m replaces, alters, renames, disables or
// removes, "" where it changes none: CREATE OR REPLACE, ALTER, DROP, RENAME, SET SCHEMA or OWNER TO
// of an arrival function; CREATE OR REPLACE, DROP, RENAME or DISABLE of an arrival trigger, or
// ENABLE or DISABLE of all or every user trigger of an arriving table; ALTER, DROP or RENAME of the
// protocol column; and ALTER, DROP, RENAME of the position sequence, or setval or nextval of it
// outside an approved protocol body (protocolBody). A plain CREATE of an object that exists, which
// only the migration that creates it can run, changes nothing.
func graphArrivalObjectChange(m protoreflect.Message, protocolBody bool) string {
	last := func(parts []string) string {
		if len(parts) == 0 {
			return ""
		}
		return parts[len(parts)-1]
	}
	function := func(parts []*pg_query.Node) string {
		if name := last(names(parts)); slices.Contains(graphArrivalFunctions, name) {
			return name
		}
		return ""
	}
	switch n := m.Interface().(type) {
	case *pg_query.CreateFunctionStmt:
		if n.GetReplace() {
			return function(n.GetFuncname())
		}
	case *pg_query.AlterFunctionStmt:
		return function(n.GetFunc().GetObjname())
	case *pg_query.AlterObjectSchemaStmt:
		if name := function(n.GetObject().GetObjectWithArgs().GetObjname()); name != "" {
			return name
		}
		if n.GetRelation().GetRelname() == graphPositionSequence {
			return graphPositionSequence
		}
	case *pg_query.AlterOwnerStmt:
		if name := function(n.GetObject().GetObjectWithArgs().GetObjname()); name != "" {
			return name
		}
		if n.GetRelation().GetRelname() == graphPositionSequence {
			return graphPositionSequence
		}
	case *pg_query.CreateTrigStmt:
		if n.GetReplace() && slices.Contains(graphArrivalTriggers, n.GetTrigname()) {
			return n.GetTrigname()
		}
	case *pg_query.DropStmt:
		for _, object := range n.GetObjects() {
			switch n.GetRemoveType() {
			case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
				if name := function(object.GetObjectWithArgs().GetObjname()); name != "" {
					return name
				}
			case pg_query.ObjectType_OBJECT_TRIGGER:
				if name := last(names(object.GetList().GetItems())); slices.Contains(graphArrivalTriggers, name) {
					return name
				}
			case pg_query.ObjectType_OBJECT_SEQUENCE:
				if last(names(object.GetList().GetItems())) == graphPositionSequence {
					return graphPositionSequence
				}
			}
		}
	case *pg_query.RenameStmt:
		switch n.GetRenameType() {
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
			return function(n.GetObject().GetObjectWithArgs().GetObjname())
		case pg_query.ObjectType_OBJECT_TRIGGER:
			if slices.Contains(graphArrivalTriggers, n.GetSubname()) {
				return n.GetSubname()
			}
		case pg_query.ObjectType_OBJECT_COLUMN:
			if table := n.GetRelation().GetRelname(); slices.Contains(graphArrivalTables, table) && n.GetSubname() == graphArrivalColumn {
				return table + "." + graphArrivalColumn
			}
		case pg_query.ObjectType_OBJECT_SEQUENCE:
			if n.GetRelation().GetRelname() == graphPositionSequence {
				return graphPositionSequence
			}
		}
	case *pg_query.AlterSeqStmt:
		if n.GetSequence().GetRelname() == graphPositionSequence {
			return graphPositionSequence
		}
	case *pg_query.AlterTableStmt:
		table := n.GetRelation().GetRelname()
		if table == graphPositionSequence {
			return graphPositionSequence
		}
		if !slices.Contains(graphArrivalTables, table) {
			return ""
		}
		for _, raw := range n.GetCmds() {
			command := raw.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig, pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_DisableTrig:
				if slices.Contains(graphArrivalTriggers, command.GetName()) {
					return command.GetName()
				}
			case pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser:
				return "the triggers of " + table
			case pg_query.AlterTableType_AT_AddColumn:
			default:
				if command.GetName() == graphArrivalColumn {
					return table + "." + graphArrivalColumn
				}
			}
		}
	case *pg_query.FuncCall:
		called := strings.ToLower(last(names(n.GetFuncname())))
		if !protocolBody && (called == "setval" || called == "nextval") {
			for _, argument := range n.GetArgs() {
				if _, msg, ok := nodeOf(argument); ok && graphMentionsSequence(msg) {
					return graphPositionSequence
				}
			}
		}
	}
	return ""
}

// graphMentionsSequence says whether a string anywhere in m names the position sequence, as a
// setval or nextval argument does, bare or schema-qualified, cast to regclass or not.
func graphMentionsSequence(m protoreflect.Message) bool {
	found := false
	walk(m, func(message protoreflect.Message) {
		message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
			if field.Kind() == protoreflect.StringKind && !field.IsList() && strings.Contains(strings.ToLower(value.String()), graphPositionSequence) {
				found = true
			}
			return true
		})
	})
	return found
}

// usageGrant says whether a GRANT on a schema grants USAGE alone: it adds access, and takes none
// from the migration file helper, and it lets no other role create an object under the helper's
// names, as CREATE would. A REVOKE, a grant of ALL (no privilege named) and a grant that names
// CREATE are no usage grant.
func usageGrant(n *pg_query.GrantStmt) bool {
	if !n.GetIsGrant() || len(n.GetPrivileges()) == 0 {
		return false
	}
	for _, raw := range n.GetPrivileges() {
		if strings.ToLower(raw.GetAccessPriv().GetPrivName()) != "usage" {
			return false
		}
	}
	return true
}
