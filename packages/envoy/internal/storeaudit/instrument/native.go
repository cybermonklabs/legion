package instrument

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strings"
)

const (
	nativePositionRoot = "/storeaudit.native/" + natsGo + "/"
	nativeFile         = "storeaudit_native.go"

	nativeParameter  = "storeauditReceipt *storeauditCell, "
	nativeArgument   = "storeauditReceipt, "
	nativeUnselected = "nil, "
)

// NativeOutput holds the observed NATS root package and its source map, both in path order.
type NativeOutput struct {
	Files []File
	Map   []NativeFileMap
}

// NativeFileMap relates one observed NATS source to its original. The observed source is the
// original with each insertion before its original line and column, and after each insertion a line
// directive that restores that position under /storeaudit.native/github.com/nats-io/nats.go/. No
// insertion holds a newline, so each original line keeps its number. The one file that the package
// gains has no original digest and no insertion.
type NativeFileMap struct {
	Path            string            `json:"path"`
	OriginalSHA256  string            `json:"original_sha256,omitempty"`
	GeneratedSHA256 string            `json:"generated_sha256"`
	Insertions      []NativeInsertion `json:"insertions,omitempty"`
}

// NativeInsertion is the text inserted before an original position. Its column counts bytes from one.
// The insertion before a package clause has no declaration and no text, only its line directive.
type NativeInsertion struct {
	Declaration string `json:"declaration,omitempty"`
	Line        int    `json:"line"`
	Column      int    `json:"column"`
	Text        string `json:"text,omitempty"`
}

type nativeChange struct{ after, text string }

type nativeShape struct {
	file, declaration, sha256 string
	changes                   []nativeChange
}

var nativeShapes = []nativeShape{
	{"nats.go", "Conn", "888c71333bbee08435077ab2b95436d267d71daf75d0034471ca4e5bb612a275", []nativeChange{
		{"filters map[string]msgFilter", "; storeauditObserve storeauditObserver; storeauditSocket *net.Conn"},
	}},
	{"nats.go", "Options.Connect", "3002be2de73f26312920f8d76a2e969064c9c699f678eaabbfbcfd085c6ebcd7", []nativeChange{
		{"nc := &Conn{Opts: o}", "; nc.storeauditObserve = storeauditObserverOf(o.CustomDialer)"},
	}},
	{"nats.go", "(*Conn).createConn", "113d7b77036e83c6022af213c18d34348716db1c4988b2198b8559ee9752841f", []nativeChange{
		{"nc.conn, err = dialer.Dial(\"tcp\", host)\n\t\tif err == nil {", " nc.storeauditDialed();"},
	}},
	{"nats.go", "(*Conn).Publish", "4524166692c19c4f0005c803d5c6370c310a84a12ed643c252fa2c383d68abc9", []nativeChange{
		{"nc.publish(", nativeSelection("subj")},
	}},
	{"nats.go", "(*Conn).PublishMsg", "2670d4bbed3d08551555734f1f124d9d7de3676e25b251f710960612d5f19c1f", []nativeChange{
		{"if m == nil {\n\t\treturn ErrInvalidMsg\n\t}", nativeMessageSelection("m.Subject")},
		{"nc.publish(", nativeArgument},
	}},
	{"nats.go", "(*Conn).PublishRequest", "28b9836720f9dd56b6cb380b100dea6997608afe17e4eaedfd700351044bc883", []nativeChange{
		{"nc.publish(", nativeSelection("subj")},
	}},
	{"nats.go", "(*Conn).RequestMsg", "83bb81892e2b9bb7161497f1619c651e08af930fd86efc9e24d75e009dfa30ba", []nativeChange{
		{"if msg == nil {\n\t\treturn nil, ErrInvalidMsg\n\t}", nativeMessageSelection("msg.Subject")},
		{"nc.request(", nativeArgument},
	}},
	{"nats.go", "(*Conn).Request", "920462e936571a82a53f5df665b97cd58da34d560683c091ef30cdd06ecce257", []nativeChange{
		{"nc.request(", nativeSelection("subj")},
	}},
	{"context.go", "(*Conn).RequestMsgWithContext", "973eb642e8143e4a4e1554453c643e5c11b955f3fac86f7fead1ae98c09c58e8", []nativeChange{
		{"if msg == nil {\n\t\treturn nil, ErrInvalidMsg\n\t}", nativeMessageSelection("msg.Subject")},
		{"nc.requestWithContext(", nativeArgument},
	}},
	{"context.go", "(*Conn).RequestWithContext", "b2659591417160507284622664787634804f0b942d0f64d94311f5093bf74c33", []nativeChange{
		{"nc.requestWithContext(", nativeSelection("subj")},
	}},
	{"nats.go", "(*Conn).request", "bc3486deaffcce347e6c888481d6370e037b2a78bc25936b477ec122380b5631", []nativeChange{
		{") request(", nativeParameter},
		{"nc.oldRequest(", nativeArgument},
		{"nc.newRequest(", nativeArgument},
	}},
	{"nats.go", "(*Conn).newRequest", "dfb13f9b3a6745a456671d7c00ab16f83260f35ac0396b3d8636773224748a23", []nativeChange{
		{") newRequest(", nativeParameter},
		{"nc.createNewRequestAndSend(", nativeArgument},
	}},
	{"nats.go", "(*Conn).oldRequest", "2a84d2ddd6f59f4d87b7078e7c8e3c527044443ddb17bf4ecc60da466eb03676", []nativeChange{
		{") oldRequest(", nativeParameter},
		{"nc.publish(", nativeArgument},
	}},
	{"context.go", "(*Conn).requestWithContext", "041a95d56e1e24d4a38ef4bde33dc1dbffce891ae277a364f01fb61fc8783f29", []nativeChange{
		{") requestWithContext(", nativeParameter},
		{"nc.oldRequestWithContext(", nativeArgument},
		{"nc.createNewRequestAndSend(", nativeArgument},
	}},
	{"context.go", "(*Conn).oldRequestWithContext", "ec6e118690808569317817d340d8b9734a2bb07a30247a629899989bc396197d", []nativeChange{
		{") oldRequestWithContext(", nativeParameter},
		{"nc.publish(", nativeArgument},
	}},
	{"nats.go", "(*Conn).createNewRequestAndSend", "156b2dfd928838cbaf5fff5eae084ca4900b729ea33a8f45e5df920bf12a1583", []nativeChange{
		{") createNewRequestAndSend(", nativeParameter},
		{"nc.publish(", nativeArgument},
	}},
	{"nats.go", "(*Conn).publish", "dd5bb1fd432136c7a667880618842f3ad51ecbeaac339e01231b9764d7fd816e", []nativeChange{
		{") publish(", nativeParameter},
		{"_CRLF_BYTES_); err != nil {\n\t\tnc.mu.Unlock()\n\t\treturn err\n\t}", "; nc.storeauditEnqueued(storeauditReceipt)"},
	}},
	{"enc.go", "(*EncodedConn).Publish", "7c73d422ecbeea12dda154baf94b33d2a42d872cd5281b1c4ffc2953d6d0902e", []nativeChange{
		{"c.Conn.publish(", nativeUnselected},
	}},
	{"enc.go", "(*EncodedConn).PublishRequest", "ceabfb2cd8e8d607fd21f9f86dd70f40d0a55da9af0f22d8347f9398a0b64898", []nativeChange{
		{"c.Conn.publish(", nativeUnselected},
	}},
	{"js.go", "(*js).PublishMsgAsync", "f77f71461c50b3ca680eb1553060d59cf0fc5ab4c9d58ca05ca4829c2c9b0fb9", []nativeChange{
		{"js.nc.publish(", nativeUnselected},
	}},
	{"nats.go", "(*natsWriter).appendString", "34fc54451786d684cdccead9dbc5b88e53387eb0979504e5183b922a24db270e", nil},
	{"nats.go", "(*natsWriter).appendBufs", "897bedacfddb3988ae27d54bfd87876f603fd4bbbffec7afc0b3583989ea5cdc", nil},
	{"nats.go", "(*natsWriter).switchToPending", "be24bad9644ed1ed575f1cb4b709662154e7b71f23e36190b1006116553f4aff", nil},
	{"nats.go", "(*natsWriter).doneWithPending", "3720861c96037e7b8e484653de958a56ca345e57aaacb0f02e7cbe7ee15434e7", nil},
}

const nativeObservation = "/*line " + nativePositionRoot + nativeFile + ":1:1*/" + `package nats

import (
	"net"
	"sync/atomic"
)

type storeauditCell = atomic.Pointer[net.Conn]

type storeauditObserver = func(*Conn, string) *atomic.Pointer[net.Conn]

func storeauditObserverOf(dialer CustomDialer) storeauditObserver {
	if observed, ok := dialer.(interface{ ObservePublications() storeauditObserver }); ok {
		return observed.ObservePublications()
	}
	return nil
}

func (nc *Conn) storeauditSelect(subject string) *storeauditCell {
	if nc == nil || nc.storeauditObserve == nil {
		return nil
	}
	receipt := nc.storeauditObserve(nc, subject)
	if receipt != nil {
		receipt.Store(nc.storeauditSocket)
	}
	return receipt
}

func (nc *Conn) storeauditDialed() {
	socket := nc.conn
	nc.storeauditSocket = &socket
}

func (nc *Conn) storeauditEnqueued(receipt *storeauditCell) {
	if receipt != nil && nc.bw.pending == nil {
		receipt.Store(nc.storeauditSocket)
	}
}
`

func nativeSelection(subject string) string { return "nc.storeauditSelect(" + subject + "), " }

func nativeMessageSelection(subject string) string {
	return "; storeauditReceipt := nc.storeauditSelect(" + subject + ")"
}

// ObserveNative generates the observed NATS root package from the original sources in files. Each of
// the seven public publish and request methods selects one receipt from the connection's dialer at
// its entry, after any check for a nil message and before it encodes a header or calls a context,
// and the append that queues the publication stores the socket that the dialer returned. A
// declaration on that path that differs from the reviewed one is refused, and so is another use of
// its helpers.
func ObserveNative(files []File) (*NativeOutput, error) {
	sources, err := readNative(files)
	if err != nil {
		return nil, err
	}
	reviewed := map[ast.Decl]bool{}
	for _, shape := range nativeShapes {
		declaration, err := shape.apply(sources)
		if err != nil {
			return nil, err
		}
		reviewed[declaration] = true
	}
	added := []byte(nativeObservation)
	out := &NativeOutput{
		Files: []File{{Path: nativeFile, Data: added}},
		Map:   []NativeFileMap{{Path: nativeFile, GeneratedSHA256: digest(added)}},
	}
	for _, source := range sources {
		if err := source.refuseUnreviewed(reviewed); err != nil {
			return nil, err
		}
		row, data := source.observed()
		if err := parses(source.path, data); err != nil {
			return nil, err
		}
		out.Files = append(out.Files, File{Path: source.path, Data: data})
		out.Map = append(out.Map, row)
	}
	slices.SortFunc(out.Files, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(out.Map, func(a, b NativeFileMap) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func readNative(files []File) ([]*sourceFile, error) {
	fset := token.NewFileSet()
	seen := map[string]bool{nativeFile: true}
	var sources []*sourceFile
	for _, file := range files {
		if path.Base(file.Path) != file.Path || !strings.HasSuffix(file.Path, ".go") || strings.HasSuffix(file.Path, "_test.go") || seen[file.Path] {
			return nil, fmt.Errorf("instrument: %q is a repeated source or no original source of the NATS root package", file.Path)
		}
		seen[file.Path] = true
		syntax, err := parser.ParseFile(fset, file.Path, file.Data, parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("instrument: parse the NATS source %s: %w", file.Path, err)
		}
		if syntax.Name.Name != "nats" {
			return nil, fmt.Errorf("instrument: the NATS source %s is of package %s", file.Path, syntax.Name.Name)
		}
		taken := ""
		ast.Inspect(syntax, func(node ast.Node) bool {
			if name, ok := node.(*ast.Ident); ok && strings.HasPrefix(name.Name, "storeaudit") {
				taken = name.Name
			}
			return taken == ""
		})
		if taken != "" {
			return nil, fmt.Errorf("instrument: the NATS source %s already has the name %s", file.Path, taken)
		}
		sources = append(sources, &sourceFile{path: file.Path, data: file.Data, syntax: syntax, token: fset.File(syntax.FileStart)})
	}
	slices.SortFunc(sources, func(a, b *sourceFile) int { return strings.Compare(a.path, b.path) })
	return sources, nil
}

func (shape nativeShape) apply(sources []*sourceFile) (ast.Decl, error) {
	at := slices.IndexFunc(sources, func(source *sourceFile) bool { return source.path == shape.file })
	if at < 0 {
		return nil, fmt.Errorf("instrument: the NATS sources lack %s", shape.file)
	}
	source := sources[at]
	at = slices.IndexFunc(source.syntax.Decls, func(declaration ast.Decl) bool { return nativeName(declaration) == shape.declaration })
	if at < 0 {
		return nil, fmt.Errorf("instrument: the NATS source %s lacks %s", shape.file, shape.declaration)
	}
	declaration := source.syntax.Decls[at]
	text := source.text(declaration.Pos(), declaration.End())
	if held := digest([]byte(text)); held != shape.sha256 {
		return nil, fmt.Errorf("instrument: %s of the NATS source %s has the digest %s, and the reviewed declaration has %s", shape.declaration, shape.file, held, shape.sha256)
	}
	for _, change := range shape.changes {
		if strings.Count(text, change.after) != 1 {
			return nil, fmt.Errorf("instrument: %s of the NATS source %s does not hold %q once", shape.declaration, shape.file, change.after)
		}
		pos := declaration.Pos() + token.Pos(strings.Index(text, change.after)+len(change.after))
		source.replace(pos, pos, change.text)
	}
	return declaration, nil
}

func (f *sourceFile) refuseUnreviewed(reviewed map[ast.Decl]bool) error {
	for _, declaration := range f.syntax.Decls {
		if reviewed[declaration] {
			continue
		}
		var used *ast.Ident
		ast.Inspect(declaration, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && used == nil {
				switch selector.Sel.Name {
				case "publish", "request", "newRequest", "oldRequest", "requestWithContext", "oldRequestWithContext",
					"createNewRequestAndSend", "appendBufs", "Dial":
					used = selector.Sel
				}
			}
			return used == nil
		})
		if used != nil {
			return fmt.Errorf("instrument: %s uses %s outside the reviewed NATS declarations", f.token.PositionFor(used.Pos(), false), used.Name)
		}
	}
	return nil
}

func (f *sourceFile) observed() (NativeFileMap, []byte) {
	f.replace(f.syntax.Package, f.syntax.Package, "")
	slices.SortFunc(f.edits, func(a, b edit) int { return cmp.Compare(a.at, b.at) })
	row := NativeFileMap{Path: f.path, OriginalSHA256: digest(f.data)}
	var out bytes.Buffer
	at := 0
	for _, change := range f.edits {
		pos := f.token.Pos(change.at)
		position := f.token.PositionFor(pos, false)
		insertion := NativeInsertion{Line: position.Line, Column: position.Column, Text: change.text}
		for _, declaration := range f.syntax.Decls {
			if declaration.Pos() <= pos && pos < declaration.End() {
				insertion.Declaration = nativeName(declaration)
			}
		}
		row.Insertions = append(row.Insertions, insertion)
		out.Write(f.data[at:change.at])
		fmt.Fprintf(&out, "%s/*line %s%s:%d:%d*/", change.text, nativePositionRoot, f.path, position.Line, position.Column)
		at = change.at
	}
	out.Write(f.data[at:])
	row.GeneratedSHA256 = digest(out.Bytes())
	return row, out.Bytes()
}

func nativeName(declaration ast.Decl) string {
	switch declaration := declaration.(type) {
	case *ast.FuncDecl:
		if declaration.Recv == nil || len(declaration.Recv.List) != 1 {
			return declaration.Name.Name
		}
		receiver := types.ExprString(declaration.Recv.List[0].Type)
		if strings.HasPrefix(receiver, "*") {
			receiver = "(" + receiver + ")"
		}
		return receiver + "." + declaration.Name.Name
	case *ast.GenDecl:
		if len(declaration.Specs) == 1 {
			if spec, ok := declaration.Specs[0].(*ast.TypeSpec); ok {
				return spec.Name.Name
			}
		}
	}
	return ""
}
