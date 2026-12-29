# Conformance ledger

`ledger.json` is the machine-readable conformance record of this module: one cell per grammar × feature,
each with an explicit status against the pinned upstream oracle. It carries no silent grey cells — every
feature in the product scope is listed, including those not yet implemented.

## Schema

| Field | Meaning |
|---|---|
| `schemaVersion` | ledger schema version (1) |
| `oracle` | the pinned upstream runtime used as the behavioural oracle (tree-sitter v0.27.3, commit `a1e07467…`) |
| `corpus.manifestSha256` | SHA-256 of the fixed parity corpus manifest (inputs and upstream expectations) |
| `grammars[]` | pinned grammar identity: repo, tag, commit, ABI, licence, artifact path and hashes, upstream source hash |
| `cells[]` | one conformance cell |

Each cell carries `caseId` (stable), `grammar`, `abi`, `semanticProfile` (`compatibility` against the C
runtime, or `native` for an intentional divergence — always linked to its ADR), `feature`, a description,
`inputHash` (corpus manifest, artifact or fixed input-set hash), `oracle` and `oraclePin`, the reproduction
`command`, `status`, and `evidence` (tests and artifact hashes).

## Status vocabulary

| Status | Meaning |
|---|---|
| `PASS` | verified against the pinned oracle (or the documented contract) with the listed evidence |
| `FAIL` | verified mismatch |
| `INCONCLUSIVE` | measured but not decidable (for example noisy timing; never reported as PASS) |
| `NOT_CHECKED` | in scope, not yet measured in this release |
| `UNSUPPORTED` | not implemented; declared capability pending |

## Reproducing

- Unit and contract cells run with `go test ./...` on a clean checkout.
- Oracle cells (`internal/parity`) require the pinned parity corpus and the recorded C oracle dumps, which
  are distributed privately with the upstream fixtures; those tests skip cleanly when the corpus is absent
  and otherwise assert the pinned hashes and row counts in `ledger.json`.
- The grammar artifact `testdata/grammar/go.tsgrammar` is deterministic: `go test ./cmd/treesitter-grammar`
  regenerates it from the vendored pinned `parser.c` and requires byte-identical output.

Performance measurements (allocation, GC, retained memory, peak RSS, timing with spread) are published
with release evidence rather than as conformance cells; timing that is not reproducible is reported as
INCONCLUSIVE.
