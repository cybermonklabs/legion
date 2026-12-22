// Package actionlintexpr is the GitHub Actions expression lexer, parser and syntax tree of
// actionlint v1.7.12 (https://github.com/rhysd/actionlint/tree/v1.7.12, commit
// 914e7df21a07ef503a81201c76d2b11c789d3fca), copied under actionlint's MIT licence (LICENSE) with
// only the package clause changed.
//
// It is a copy, not an import of github.com/rhysd/actionlint, because actionlint v1.7.12 requires
// go.yaml.in/yaml/v4 v4.0.0-rc.3 and does not compile against the v4.0.0-rc.4 that the Go
// workspace (go.work) selects for Pulumi's pkg/v3, while the repository keeps one version of each
// module. These files import no YAML. Once an actionlint release compiles against the workspace's
// go.yaml.in/yaml/v4, ci-size imports actionlint again and this package goes.
//
// Only ci-size imports it, and only Bazel test targets run ci-size, so no step runs this code.
package actionlintexpr
