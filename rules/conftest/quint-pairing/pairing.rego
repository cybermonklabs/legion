package ci_tools.pairing

import rego.v1

# Native pairing uses the exact root-relative manifest identity. Conftest callers run from the
# checkout root with native --combine YAML input; the gate loads this namespace independently.
# available is a separate contract: iterating an undefined deny set would silently judge nothing.
available := true
manifest_path := ".github/ci-tools.yaml"
space := "\t\n\u000b\u000c\r\u001c\u001d\u001e\u001f \u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000"
records := [e | is_array(input); some e in input; is_object(e); object.get(e, "path", null) == manifest_path]
manifest := records[0].contents if {
	count(records) == 1
	is_object(records[0].contents)
}
rows := manifest.tools if is_array(manifest.tools) else := []
name(row) := trim(row.name, space) if { is_object(row); is_string(row.name) } else := ""
indices := {i | some i, row in rows; name(row) != ""}
names := {name(rows[i]) | some i in indices}
first(n) := min({i | some i in indices; name(rows[i]) == n})
row(n) := rows[first(n)] if n in names
location(n, field) := sprintf("/tools/%d/%s", [first(n), field]) if n in names else := "/tools"
problem(n, field, message) := {"at":["pairing", n, field, message], "msg":sprintf("%s %s: %s", [manifest_path, location(n, field), message])}
release(v) if { is_string(v); regex.match(`^[0-9]+\.[0-9]+\.[0-9]+$`, v) }
# Single-line diagnostics retain the familiar quoted release values without a TSV transport.
shown(v) := sprintf("'%s'", [strings.replace_n({"\\":"\\\\", "'":"\\'", "\n":"\\n", "\r":"\\r", "\t":"\\t"}, v)]) if is_string(v) else := sprintf("%v", [v])

deny contains problem("manifest", "", "expected exactly one native object manifest in combined input") if {
	count(records) != 1
}
deny contains problem("manifest", "", "expected exactly one native object manifest in combined input") if {
	count(records) == 1
	not is_object(records[0].contents)
}
deny contains problem("manifest", "", "tools must be a nonempty native array") if {
	manifest
	not is_array(object.get(manifest, "tools", null))
}
deny contains problem("manifest", "", "tools must be a nonempty native array") if {
	manifest
	is_array(manifest.tools)
	count(manifest.tools) == 0
}
deny contains {"at":["pairing","shape",i],"msg":sprintf("%s /tools/%d/name: expected an object row with a nonblank string name",[manifest_path,i])} if {
	some i, r in rows
	name(r) == ""
}
deny contains {"at":["pairing","duplicate",i],"msg":sprintf("%s /tools/%d/name: %s is also the name of row /tools/%d; keep one row of that name",[manifest_path,i,name(rows[i]),first(name(rows[i]))])} if {
	some i in indices
	first(name(rows[i])) != i
}

quints := {"quint":"quint-evaluator", "quint-aarch64":"quint-evaluator-aarch64"}
deny contains problem(q, "version", sprintf("the %s row is missing from the Quint release pairing",[q])) if {
	some q, _ in quints
	not q in names
}
deny contains problem(q, field, sprintf("the %s row's %s must be a release version, got %s",[q,field,shown(value)])) if {
	some q, _ in quints
	r := row(q)
	some field in {"version","pairing_read_from","evaluator_version","apalache_version"}
	value := object.get(r,field,null)
	not release(value)
}
deny contains problem(q, "version", sprintf("the %s row's version is %s, but its pairing_read_from pins %s; read the evaluator and Apalache versions from the new Quint release",[q,shown(r.version),r.pairing_read_from])) if {
	some q, _ in quints
	r := row(q)
	release(r.version)
	release(r.pairing_read_from)
	r.version != r.pairing_read_from
}
requirements contains [q, field, target, expected] if {
	some q, evaluator in quints
	r := row(q)
	some field, target in {"evaluator_version":evaluator,"apalache_version":"apalache"}
	expected := object.get(r,field,null)
	release(expected)
}
deny contains problem(target, "version", sprintf("the %s row is missing, but the %s row's %s requires version %s",[target,q,field,expected])) if {
	some [q,field,target,expected] in requirements
	not target in names
}
deny contains problem(target, "version", sprintf("the %s row's version is %s, but the %s row's %s pins %s",[target,shown(actual),q,field,expected])) if {
	some [q,field,target,expected] in requirements
	actual := object.get(row(target),"version",null)
	actual != expected
}
# Architecture checks use the first row of each name, never a duplicate-key comprehension.
deny contains problem(arm, "version", sprintf("the %s row's version is %s, but the %s row pins %s",[arm,shown(actual),base,version])) if {
	row("quint-aarch64")
	some base, arm in {"quint":"quint-aarch64","quint-evaluator":"quint-evaluator-aarch64"}
	version := object.get(row(base),"version",null)
	release(version)
	actual := object.get(row(arm),"version",null)
	actual != version
}
deny contains problem(arm, "version", sprintf("the %s row is missing, but the %s row requires version %s",[arm,base,version])) if {
	row("quint-aarch64")
	some base, arm in {"quint":"quint-aarch64","quint-evaluator":"quint-evaluator-aarch64"}
	version := object.get(row(base),"version",null)
	release(version)
	not arm in names
}
