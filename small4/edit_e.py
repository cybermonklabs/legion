import sys
root = sys.argv[1]
def sub(name, pairs):
    path = f"{root}/packages/envoy/cmd/cipherd/{name}"
    text = open(path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (name, old, text.count(old))
        text = text.replace(old, new)
    open(path, "w").write(text)
sub("session_paths_held_live_test.go", [
    ("""type heldRead struct {
	statement []string
""", """type heldRead struct {
	asks    []string
"""),
    ("""func (d *databaseReads) hold(statement ...string) *heldRead {
	held := &heldRead{statement: statement, """, """func (d *databaseReads) hold(asks ...string) *heldRead {
	held := &heldRead{asks: asks, """),
    ("func (d *databaseReads) take(statement string) *heldRead {", "func (d *databaseReads) take(question string) *heldRead {"),
    ("""	for _, word := range d.next.statement {
		if !strings.Contains(statement, word) {
""", """	for _, word := range d.next.asks {
		if !strings.Contains(question, word) {
"""),
    ("""			name, _, _ := bytes.Cut(rest, []byte{0})
			if read := d.take(statements[string(name)]); read != nil {""", """			name, values, _ := bytes.Cut(rest, []byte{0})
			if read := d.take(statements[string(name)] + string(values)); read != nil {"""),
])
sub("sign_ins_together_live_test.go", [
    ("""		cuts, readsTheStop bool
		table              string
	}{
		"of-an-end":   {true, false, "nats_ended"},
		"of-the-stop": {false, true, "nats_hold"},
""", """		cuts, readsTheStop bool
		asks               func(pod string) []string
	}{
		"of-an-end":   {true, false, func(pod string) []string { return []string{"nats_ended", pod} }},
		"of-the-stop": {false, true, func(string) []string { return []string{"nats_hold"} }},
"""),
    ("""				held := reads.hold(row.table)
				hangs := make(chan error, 1)
				token := s.podToken(t, uuid.NewString())
""", """				pod := uuid.NewString()
				held := reads.hold(row.asks(pod)...)
				hangs := make(chan error, 1)
				token := s.podToken(t, pod)
"""),
])
