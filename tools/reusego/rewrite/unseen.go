package main

import (
	"go/ast"
	"slices"
	"strconv"
	"strings"
)

// A declaration is unseen where its own body makes an operation that Go's test logger does not
// report. internal/testlog reports what the os package tells it, and loggedOS names every os
// function that reaches a testlog call (logged_os.go, which logged_os_test.go rebuilds from the Go
// release in use, so no list here is kept by hand). Everything else that reaches the kernel from
// Go is unseen: an os function outside that set, the syscall and x/sys packages, a program start,
// and a dial.
//
// The kinds are what a shared set-up must claim, one claim per declaration that ran in its span
// (packages/envoy/internal/sharedsetup). A declaration marks itself, so the marks of a span name
// the declarations that ran in it, and an unseen one that no claim names leaves every record of
// the process incomplete.
const (
	UnseenProgram   = "program"   // starts a program: what the child reads is in no record
	UnseenDial      = "dial"      // opens a connection, so what answers is outside this process
	UnseenSyscall   = "syscall"   // reaches the kernel below the os package
	UnseenOS        = "os"        // an os function that makes no testlog call
	UnseenDirectory = "directory" // reads a directory's entries, which the logger names by the open alone
)

// A package of the network: a declaration that names one at all makes a dial, because the call
// may be on a value it holds (`(&net.Dialer{}).DialContext`, `client.Do`, `pool.Query`) and no
// reading of one declaration can resolve that. The kind is therefore coarse on purpose, and errs
// towards unseen: a declaration wrongly called unseen leaves a record incomplete, which is safe,
// while one wrongly called seen lets an incomplete record pass as whole.
//
// The list is of the last element of an import path, as importNames gives it.
var dialPackages = map[string]bool{
	"grpc": true, "gws": true, "http": true, "http2": true, "httputil": true, "nats": true,
	"natsgo": true, "net": true, "pgconn": true, "pgx": true, "pgxpool": true, "smtp": true,
	"sql": true, "tls": true, "websocket": true,
}

// unseenCall gives the kind of an unseen operation a call makes, or "" where it makes none.
// pkg is the last element of the callee's import path and name the function or method called.
func unseenCall(pkg, name string) string {
	switch pkg {
	case "exec":
		if name == "Command" || name == "CommandContext" || name == "LookPath" {
			return UnseenProgram
		}
	case "syscall", "unix", "windows":
		if name != "" && name[0] >= 'A' && name[0] <= 'Z' {
			return UnseenSyscall
		}
	case "os":
		switch name {
		case "StartProcess":
			return UnseenProgram
		}
		if !slices.Contains(loggedOS, name) {
			return UnseenOS
		}
	}
	if dialPackages[pkg] {
		return UnseenDial
	}
	return ""
}

// unseenOf is the kinds of unseen operation the declaration's own body makes, sorted and without
// a repeat. It reads the file's imports, so a package named by another name in this file is still
// found, and a selector on a value of the same spelling as a package is read as that package,
// which over-counts rather than missing one.
func unseenOf(file *ast.File, decl ast.Decl) []string {
	names := importNames(file)
	var kinds []string
	add := func(kind string) {
		if kind != "" && !slices.Contains(kinds, kind) {
			kinds = append(kinds, kind)
		}
	}
	// Every selector, not every call: a declaration that writes net.Dialer{} or http.DefaultClient
	// makes its dial through a value, and the call on it names no package at all.
	ast.Inspect(decl, func(node ast.Node) bool {
		selector, ok := node.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if ident, ok := selector.X.(*ast.Ident); ok {
			add(unseenCall(names[ident.Name], selector.Sel.Name))
		}
		return true
	})
	slices.Sort(kinds)
	return kinds
}

// importNames maps the name a file uses for each import to the last element of its path, which is
// what unseenCall takes: `unix` for golang.org/x/sys/unix, `exec` for os/exec.
func importNames(file *ast.File) map[string]string {
	names := map[string]string{}
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		last := path[strings.LastIndex(path, "/")+1:]
		local := last
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == "_" || local == "." {
			continue
		}
		names[local] = last
	}
	return names
}
