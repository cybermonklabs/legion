package store

// stampReader answers the SQL that reads the sources of a row. A statement of the server reads each source in place. A
// generated stamp reads a source once, and names what it has read.
type stampReader interface {
	home(edge RowSecurityParent, project, owner, parties, predicate string) (homeProject, homeOwner, homeParties, rows string)
	projects(edge RowSecurityParent, project string) string
	parties(edge RowSecurityParent, parties, predicate string) string
	answeredPeople(answered RowSecurityParent) string
	present(edge RowSecurityParent) string
	exists(edge RowSecurityParent, predicate string) string
	ruled(edge RowSecurityParent, predicate string) string
	unready(edge RowSecurityParent, unfilled string) string
	ownerValue(owner string) string
	condition(sql string) string
	marker(table RowSecurityTable, marker string) string
	writerKeys(classes RowSecurityList, name string) string
}

// keyReader also answers what a row's keys take from the keys that it stores. The server keeps the keys of copied words
// and the placement by the writer, and reads the sources for what a row lacks. Each stamp keeps what its event needs.
type keyReader interface {
	stampReader
	copiedHomes(classes RowSecurityList, name string, edge RowSecurityParent) ([]rowHome, error)
	writerHomes(classes RowSecurityList, name string) []rowHome
	unfilledCopies(rows func() (string, error)) (string, error)
	outlives(classes RowSecurityList, name string) string
}

type inPlace struct{}

func sourceRows(edge RowSecurityParent, predicate string) string {
	rows := "from public." + edge.Table + " p where " + edge.On
	if predicate != "" {
		rows += " and " + predicate
	}
	return rows
}

func (inPlace) home(edge RowSecurityParent, project, owner, parties, predicate string) (string, string, string, string) {
	return project, owner, parties, sourceRows(edge, predicate)
}

func (inPlace) projects(edge RowSecurityParent, project string) string {
	return "select " + project + " as project " + sourceRows(edge, "")
}

func (inPlace) parties(edge RowSecurityParent, parties, predicate string) string {
	return "select " + parties + " as parties " + sourceRows(edge, predicate)
}

func (inPlace) answeredPeople(answered RowSecurityParent) string {
	return "select unnest(p.parties) as person " + sourceRows(answered, "p.project_key is null")
}

func (inPlace) present(edge RowSecurityParent) string {
	return "exists (select " + sourceRows(edge, "") + ")"
}

func (p inPlace) exists(edge RowSecurityParent, predicate string) string {
	if predicate == "" {
		return p.present(edge)
	}
	return p.ruled(edge, predicate)
}

func (p inPlace) ruled(edge RowSecurityParent, predicate string) string {
	edge.On = "(" + edge.On + ")"
	return "exists (select " + sourceRows(edge, predicate) + ")"
}

func (p inPlace) unready(edge RowSecurityParent, unfilled string) string {
	return p.exists(edge, "("+unfilled+")")
}

func (inPlace) ownerValue(owner string) string { return owner }

func (inPlace) condition(sql string) string { return sql }

func (inPlace) marker(table RowSecurityTable, marker string) string { return table.markerWhen(marker) }

func (inPlace) writerKeys(classes RowSecurityList, name string) string {
	return classes.writerKeys(name)
}

func (p inPlace) copiedHomes(classes RowSecurityList, name string, edge RowSecurityParent) ([]rowHome, error) {
	above, err := classes.sourceHomes(name, edge, p)
	if err != nil {
		return nil, err
	}
	stored := classes.storedHome(name)
	stored.rows = "where " + stored.project + " is not null"
	if classes.HoldsOwner(name) {
		stored.rows += " or " + stored.owner + " is not null"
	}
	return append([]rowHome{stored}, above...), nil
}

// writerHomes answers the placement that a row with keys stores, and places only a row without them by its writer. PostgreSQL
// runs every part of the union, and the function that does so takes longer than all the others.
func (p inPlace) writerHomes(classes RowSecurityList, name string) []rowHome {
	unfilled := classes.unfilledRow(name, "t")
	stored := classes.storedHome(name)
	stored.rows = classes[name].placedByWriter("not (" + unfilled + ")")
	return []rowHome{stored, classes.writtenHome(name, "("+unfilled+") is not false", p)}
}

func (inPlace) unfilledCopies(rows func() (string, error)) (string, error) { return rows() }

func (p inPlace) outlives(classes RowSecurityList, name string) string {
	return classes.outlivesSource(name, p)
}

// unplaced reads as the server does, and places a row by its writer as the writer's session would today.
type unplaced struct{ inPlace }

func (u unplaced) writerHomes(classes RowSecurityList, name string) []rowHome {
	return []rowHome{classes.writtenHome(name, "", u)}
}
