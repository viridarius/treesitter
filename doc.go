// Package treesitter is a pure-Go, incremental, tree-sitter-compatible parsing
// runtime: it parses source text with compiled tree-sitter grammars, recovers
// from syntax errors without failing the parse, and re-parses incrementally
// from an edited tree snapshot.
//
// The upstream tree-sitter C runtime v0.27.3 is the behavioral reference. Its
// public concepts map to this package as follows:
//
//	TSLanguage, ts_language_*   Language, LoadLanguage
//	TSParser, ts_parser_new     Parser, NewParser, ParserOption, WithLimits
//	ts_parser_parse_string      Parser.Parse, Parser.ParseIncremental
//	ts_parser_parse, TSInput    Parser.ParseInput, Parser.ParseIncrementalInput, Input
//	TSTree, ts_tree_*           Tree: RootNode, Copy, Release, ChangedRanges
//	ts_tree_edit                Tree.Edit, Tree.EditAll
//	TSNode                      Node
//	TSPoint, TSRange            Point, Range
//	TSInputEdit                 InputEdit
//	TSTreeCursor                TreeCursor
//
// # Lifetime and concurrency
//
//   - A Language is immutable after LoadLanguage and safe for concurrent use by
//     parsers. Its identity is the pointer returned by LoadLanguage.
//   - A Parser is reusable and not safe for concurrent use; it executes at most
//     one parse call at a time (re-entry returns ErrParserBusy). Every parse
//     call is a self-contained session: no state leaks into the next call.
//   - A Tree is one snapshot: its content changes only through Edit and EditAll
//     and it ends with Release. Concurrent read-only use of an unmodified Tree
//     (Node and TreeCursor values) is safe; Edit, EditAll and Release require
//     exclusive access.
//   - A Node or TreeCursor is a non-owning handle into a live Tree snapshot. It
//     never needs a Release; it becomes stale when its Tree is edited (a
//     documented programming error) and is rejected deterministically after
//     Tree.Release.
//
// # Errors
//
// Operational failures are returned as errors that wrap a sentinel (test with
// errors.Is) or a typed error (test with errors.As); see the Err variables and
// GrammarFormatError, GrammarABIError. Malformed source text is not an error:
// Parse returns a Tree whose root reports HasError.
//
// # Trust boundary
//
// Grammar artifacts and serialized scanner state are untrusted input: they are
// validated and can only produce errors. Input readers and other host callbacks
// are the host's own code and are trusted to return; their panics propagate to
// the caller, while the runtime still cleans up its own state.
package treesitter
