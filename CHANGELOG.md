# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- Initial project structure: module `github.com/viridarius/treesitter`, CI, lint and release gates.
- Public parsing runtime: `LoadLanguage` for the versioned grammar artifact format (grammar ABI 15),
  `Parser` with byte and chunked `Input` parsing, incremental `Tree.Edit`/`EditAll` and re-parsing, `Tree`,
  `Node` and `TreeCursor` traversal, `ChangedRanges`, typed errors, resource limits and context cancellation.
- Grammar compiler `cmd/treesitter-grammar` (generated `parser.c` to versioned artifact, deterministic output)
  and a pinned `tree-sitter-go` v0.25.0 grammar artifact under `testdata/grammar`.
- Machine-readable conformance ledger `docs/conformance/ledger.json`.
