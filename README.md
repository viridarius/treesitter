<h1 align="center">treesitter</h1>

<p align="center">
  <strong>A pure-Go, incremental, tree-sitter-compatible parsing runtime</strong><br>
  Zero CGO. No foreign runtime. One parser library for editors, highlighting, linters and code intelligence.<br>
  From the developers of the <a href="https://github.com/gogpu">GoGPU ecosystem</a>.
</p>

<p align="center">
  <a href="https://github.com/viridarius/treesitter/actions/workflows/ci.yml"><img src="https://github.com/viridarius/treesitter/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://pkg.go.dev/github.com/viridarius/treesitter"><img src="https://pkg.go.dev/badge/github.com/viridarius/treesitter.svg" alt="Go Reference"></a>
  <a href="https://codecov.io/gh/viridarius/treesitter"><img src="https://codecov.io/gh/viridarius/treesitter/graph/badge.svg" alt="Codecov"></a>
  <a href="https://github.com/viridarius/treesitter/blob/main/LICENSE"><img src="https://img.shields.io/badge/License-MIT-yellow.svg" alt="License"></a>
</p>

**Requirements:** Go 1.27 or newer

---

## Status

The parser runtime is available for Go grammars compiled to the versioned grammar artifact (grammar ABI 15):
grammar loading, full and incremental parsing from bytes or chunked input, tree, node and cursor traversal,
edits and changed ranges, typed errors, resource limits and context cancellation. Queries and highlighting,
external scanners and further grammars are in development. Feature-level conformance status is tracked in
[docs/conformance/ledger.json](docs/conformance/ledger.json).

## Quick start

```go
func parse(src []byte) (*treesitter.Tree, error) {
	lang, err := treesitter.LoadLanguage(artifact) // built by cmd/treesitter-grammar
	if err != nil {
		return nil, err
	}
	parser, err := treesitter.NewParser(lang)
	if err != nil {
		return nil, err
	}
	return parser.Parse(context.Background(), src)
}
```

Incremental re-parsing applies `InputEdit` values with `Tree.Edit` or `Tree.EditAll` and then calls
`Parser.ParseIncremental` with the old tree. The package examples on pkg.go.dev show parsing from chunked
input, walking with `TreeCursor`, edits, changed ranges and error handling.

## What it is

`treesitter` is a parsing runtime for Go written in pure Go, behaviour-compatible with a pinned release of
the upstream tree-sitter runtime: incremental re-parsing from edits, error recovery, GLR conflicts, external
scanners, and the query / highlight model. Grammars are compiled tables plus, where needed, Go external
scanners. It has no CGO and no dependency on any GUI or editor toolkit, so any Go program can import it.

## Documentation

- [ROADMAP.md](ROADMAP.md) — vision, non-goals and the release gates
- [docs/conformance/ledger.json](docs/conformance/ledger.json) — machine-readable conformance status per feature
- [CHANGELOG.md](CHANGELOG.md)
- [CONTRIBUTING.md](CONTRIBUTING.md)
- [SECURITY.md](SECURITY.md)
- [AGENTS.md](AGENTS.md) — instructions for AI agents working in the repository

## License

[MIT](LICENSE) © Andrey Kolkov and Viridarius contributors
