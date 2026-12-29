# Roadmap — treesitter

## Vision

A pure-Go, incremental, tree-sitter-compatible parsing runtime that Go tools can rely on the way they rely
on `regexp`: one module, no CGO, no foreign runtime, a neutral API, and behaviour measured against a pinned
release of the upstream tree-sitter runtime rather than "close enough".

- **Compatibility is measured, not claimed.** The upstream runtime is pinned to tree-sitter v0.27.3; the
  grammar ABI and the first grammar versions are pinned with it; the parity ledger (parsers, queries,
  highlighting, error recovery, external scanners, incremental reparses) is built from a fixed corpus on
  fixed hosts against the C baseline.
- **Incremental by construction.** A reparse after an edit produces the same tree as a full parse; edits are
  byte-offset `InputEdit` values.
- **Zero CGO, minimal dependencies.** The runtime depends on the Go standard library; compiled grammar
  tables and Go external scanners are the only inputs.
- **Neutral API.** No editor, GUI or toolkit types in the public API: highlights are a query + capture API
  with a predicate-evaluation contract; callers own presentation.

The parity gate is a fixed protocol: a pinned upstream release, pinned grammar and tool versions, a fixed
corpus on fixed hosts with one harness, a C baseline, every critical-feature case passing, thresholds
measured relative to that baseline, and provenance and licence records.

## Non-goals

- **Not a CGO binding or a wrapper over another runtime.** No cgo, no WASM host, no foreign process behind
  the API; the runtime is Go code.
- **Not an editor feature.** No themes, token providers, widgets or gogpu / editor imports; syntax
  highlighting is offered only as queries and captures with a documented predicate contract.
- **Not a grammar collection.** The module does not ship a language zoo; grammars are compiled tables (and
  optional Go external scanners) produced by the grammar tooling or the caller, with their own licences and
  versions.
- **Not a new input language.** No syntax or query extensions beyond the pinned upstream format; a difference
  from upstream is a bug or an explicit, documented deviation.
