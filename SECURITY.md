# Security Policy

## Supported Versions

| Version | Supported |
| ------- | --------- |
| 0.x (latest minor) | ✅ |

## Reporting a Vulnerability

**Do not open a public issue for security vulnerabilities.**

Report privately via GitHub Security Advisories:
https://github.com/viridarius/treesitter/security/advisories/new

Please include the affected version, a minimal reproduction, and the impact you see.

- Initial response: within 72 hours
- Fix and disclosure: coordinated with the reporter; credit given unless you prefer otherwise

## Threat Model and Trust Boundaries

- **Untrusted input:** the source text a caller parses, the query / highlight sources (`.scm`), and grammar
  data — compiled grammar tables, encoded blobs and serialized scanner state. A parser runtime is the first
  thing an editor or a language tool feeds hostile files to.
- **Trust boundaries:** the caller's Go code — including compiled Go external scanner code and host
  callbacks — is trusted code, expected to return and to cooperate. Grammar data — compiled grammar tables,
  encoded blobs and serialized scanner state — is untrusted data whatever its source and is validated:
  malformed data is rejected with a typed error. The input text and the query strings are untrusted as
  well. The runtime does not read files, open sockets or start processes on its own.
- **Goal on hostile input:** an error, never a panic, a hang or an unbounded allocation; memory and work
  proportional to the input and the grammar's declared limits, never driven by a count, length or offset
  the input declares unchecked.
- **In scope:** crashes, panics, infinite loops, stack exhaustion and memory exhaustion reachable through the
  public parse, query and incremental-edit APIs on crafted input, and any place where a compiled grammar
  table or table-derived index can read or write outside its documented contract.
- **Out of scope:** trusted caller code (including compiled Go external scanner code and host callbacks;
  a scanner panic is recovered into a typed error at the runtime boundary, but the runtime cannot preempt
  arbitrary scanner code and does not promise to contain a hostile infinite loop), the semantics of a
  particular grammar (its conflicts and error recovery quality are the grammar's), and the performance of
  grammars the caller chose. Malformed grammar data from any source stays in scope: tables, encoded blobs
  and serialized scanner state are validated as untrusted data and rejected with typed errors.
- **What this repo does not do:** it does not set timeouts, size limits or cancellation on the caller's
  behalf (a caller bounds input size and context deadlines), it does not sandbox external scanners (they
  are compiled Go code chosen by the caller), and it does not authenticate or authorize anything.
