# AGENTS.md — treesitter

> A pure-Go, incremental, tree-sitter-compatible parsing runtime. Zero CGO; neutral API; no GUI or editor imports.

## What is treesitter

`treesitter` is a parsing runtime for Go written in pure Go, behaviour-compatible with a pinned release of the
upstream tree-sitter runtime: incremental re-parsing from edits, error recovery, GLR conflicts, external scanners,
and the query / highlight model. Grammars are compiled tables plus, where needed, Go external scanners.

## Status

Early development: the repository is a scaffold and the public API is not published yet. The design, the pinned
upstream runtime version and the acceptance targets are recorded in [ROADMAP.md](ROADMAP.md).

## Build & test

```bash
go build ./...
go vet ./...
go test ./...
gofmt -l .
golangci-lint run
GOARCH=386 go build ./...   # 32-bit build check, as in CI
```

The Go minimum is the one stated in the Requirements line of [README.md](README.md).

## Project rules (short)

- Pure Go, zero CGO, no foreign runtime; the runtime module is stdlib-only at v0.x unless a dependency is agreed in
  writing before it is added.
- Correctness is measured against the pinned upstream tree-sitter runtime and the fixed corpus: parse trees, error
  recovery, GLR behaviour, queries, highlights, incremental reparse equal to full parse. A difference is a bug
  until proven otherwise.
- Untrusted input — source text, query sources, and grammar data (compiled tables, encoded blobs, serialized
  scanner state): an error, never a panic, a hang or an unbounded allocation. Compiled Go external scanner
  code and host callbacks are trusted caller code, expected to return and to cooperate.
- Public API is typed-first (no `any` by default), modern Go idioms (`iter` etc.), and neutral: no editor, GUI or
  toolkit types.
- No grammar collection in this module: grammars are compiled tables (and optional Go external scanners) with
  their own licences and versions.

## Architecture

Pre-implementation. Planned packages: the parser runtime (lexer, GLR parser state machine,
tree, cursor, language ABI), query (compile, captures, predicates, highlights), incremental reparse (`InputEdit`),
grammar loading and the external scanner interface.

## Links

- [README.md](README.md) — purpose, status, requirements
- [ROADMAP.md](ROADMAP.md) — vision and non-goals
- [CHANGELOG.md](CHANGELOG.md)
- [CONTRIBUTING.md](CONTRIBUTING.md)
- [SECURITY.md](SECURITY.md)
