# AGENTS.md — treesitter

> A pure-Go, incremental, tree-sitter-compatible parsing runtime. Zero CGO; neutral API; no GUI or editor imports.

## What is treesitter

`treesitter` is a parsing runtime for Go written in pure Go, behaviour-compatible with a pinned release of the
upstream tree-sitter runtime: incremental re-parsing from edits, error recovery, GLR conflicts, external scanners,
and the query / highlight model. Grammars are compiled tables plus, where needed, Go external scanners.

## Status

Early development: the parser runtime is implemented for Go grammars compiled to the versioned artifact format
(grammar ABI 15) — grammar loading, parsing from bytes and chunked input, incremental edits, tree, node and
cursor traversal, changed ranges, typed errors, limits and cancellation. Queries and highlighting, external
scanners and further grammars are not implemented yet; see [ROADMAP.md](ROADMAP.md) and
[docs/conformance/ledger.json](docs/conformance/ledger.json).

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

- Root package `treesitter`: thin public facade — types, options, errors and adapters over the internal engine.
- `internal/lang` and `internal/lang/codec`: decoded grammar tables and the versioned grammar artifact format.
- `internal/lex`: lexer and DFA over a chunked random-access source.
- `internal/tree`: immutable subtree storage, snapshots, edits, changed ranges, nodes and cursors.
- `internal/parse`: GLR parser engine, reuse, limits, cancellation and the parser session.
- `internal/parity` and `internal/apicheck`: test-only conformance harness and structural checks.
- `cmd/treesitter-grammar`: grammar compiler from a generated `parser.c` to the versioned artifact.
- `testdata/grammar`: pinned Go grammar artifact (test data) used by tests and examples.

## Links

- [README.md](README.md) — purpose, status, requirements
- [ROADMAP.md](ROADMAP.md) — vision and non-goals
- [docs/conformance/ledger.json](docs/conformance/ledger.json) — machine-readable conformance status
- [CHANGELOG.md](CHANGELOG.md)
- [CONTRIBUTING.md](CONTRIBUTING.md)
- [SECURITY.md](SECURITY.md)
