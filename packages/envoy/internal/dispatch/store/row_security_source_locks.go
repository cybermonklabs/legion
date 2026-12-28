package store

import (
	"fmt"
	"slices"
)

type sourceLock struct {
	orders   bool
	requires bool
}

func (s sourceLock) held() bool { return s.orders || s.requires }

func (l RowSecurityList) sourceLock(source stampSource, guardParent bool) sourceLock {
	posts := source.Table == "going_request_posts"
	return sourceLock{orders: l[source.Table].FixedKeys == "" && !posts, requires: guardParent && source.Required != ""}
}

// copyRequires says that a stamp of name also refuses a missing required source when it copies its sources again.
func (l RowSecurityList) copyRequires(name string, source stampSource) bool {
	return l[name].Surface == "live" || name == "events" && source.Table == "events"
}

func (l RowSecurityList) lockCondition(name string, source stampSource, lock sourceLock) (string, error) {
	followed := source.live || source.reversed
	if followed && l[source.Table].FixedKeys == "" && !l.stampsAgain(name, source) {
		return "", fmt.Errorf("row security: a stamp of %s reads %s without a lock, and no change of %[2]s stamps %[1]s again", name, source.Table)
	}
	if !lock.held() {
		return "", nil
	}
	if !lock.orders {
		if l.copyRequires(name, source) {
			return "tg_op = 'INSERT' or replacing or copy_replacing", nil
		}
		return "tg_op = 'INSERT' or replacing", nil
	}
	named, err := columnsRead(source.On, "t")
	if err != nil {
		return "", err
	}
	when := "tg_op = 'INSERT' or replacing or copy_replacing"
	if len(named) != 0 {
		when += " or " + changedColumns(named)
	}
	if source.copied {
		if pending := l.everyProjectCopyPending(name, "new"); pending != "" {
			when += " or (" + pending + ")"
		}
	}
	if followed {
		return when, nil
	}
	when += " or was_unfilled"
	if l[name].HasTargets() {
		when += " or new.copied_project_keys is null or new.copied_owner_required is null"
	}
	return when, nil
}

func (l RowSecurityList) stampsAgain(name string, source stampSource) bool {
	if source.live && slices.ContainsFunc(l.liveEdges(source.Table, name), func(edge RowSecurityParent) bool { return edge.On == source.On }) {
		return true
	}
	return source.reversed && l[source.Table].passesKeys() && l[name].installed() &&
		slices.ContainsFunc(l[source.Table].Changes, func(changed RowSecurityParent) bool { return changed.Table == name })
}

func (t RowSecurityTable) passesKeys() bool {
	return t.Keyed() && (!t.Unkeyed || t.TargetOnly) && !t.View && t.PartitionOf == "" && len(t.CustomKeyColumns) == 0
}

func (l RowSecurityList) liveEdges(parent, child string) []RowSecurityParent {
	above, below := l[parent], l[child]
	if !above.passesKeys() || !below.Keyed() || below.View || below.PartitionOf != "" || len(below.CustomKeyColumns) != 0 {
		return nil
	}
	var edges []RowSecurityParent
	for _, edge := range below.edges() {
		if edge.Table != parent || edge.Copy || above.FixedKeys != "" && !edge.Late || above.TargetOnly && !edge.Second ||
			slices.ContainsFunc(edges, func(held RowSecurityParent) bool { return held.On == edge.On }) {
			continue
		}
		edges = append(edges, edge)
	}
	return edges
}

func (l RowSecurityList) rowOrder(name string) ([]string, error) {
	order := l[name].KeyOrder
	if len(order) == 0 {
		return nil, fmt.Errorf("row security: %s has no KeyOrder", name)
	}
	return slices.Clone(order), nil
}
