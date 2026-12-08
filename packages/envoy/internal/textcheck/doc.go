// Package textcheck holds text-only tests and shared test support for reading source, including
// ModuleImports for a module's direct imports. Its tests' subjects are text rather than behaviour:
// Go source parsed for a lint rule, a README, a guide, a prompt, a pinned constant. None of them
// needs a database or a container, so they are kept apart from the product packages whose suites
// do, and each reaches its subject by a relative path from this directory.
package textcheck
