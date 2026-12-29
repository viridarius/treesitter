// Package extract parses a tree-sitter generated parser.c (Go grammar, ABI 15)
// into the decoded lang.Language tables, ported from the generated C forms:
// #defines, enums, static arrays (designated/positional initializers, 2-D and
// struct arrays, macros), the ts_lex/ts_lex_keywords switch state machines and
// the TSLanguage literal.
package extract

import (
	"fmt"
	"strconv"
	"strings"
)

type tokKind uint8

const (
	tEOF tokKind = iota
	tIdent
	tNumber
	tChar
	tString
	tPunct
)

type token struct {
	kind tokKind
	text string
	i    int64  // number / char value
	s    []byte // string bytes (C escapes decoded, NUL included)
	line int
}

func (t token) is(text string) bool { return t.kind == tPunct && t.text == text }

// preprocess removes preprocessor lines (replacing them with an empty line so
// line numbers stay aligned) and collects numeric #defines.
func preprocess(src []byte) (body []byte, defs map[string]int64) {
	defs = map[string]int64{}
	lines := strings.SplitAfter(string(src), "\n")
	var b strings.Builder
	b.Grow(len(src))
	for _, ln := range lines {
		trim := strings.TrimSpace(ln)
		//nolint:nestif // ported M6 extractor: #define scanning kept identical for parity.
		if strings.HasPrefix(trim, "#") {
			if strings.HasPrefix(trim, "#define") {
				rest := strings.TrimSpace(trim[len("#define"):])
				fields := strings.Fields(rest)
				if len(fields) == 2 {
					if v, err := strconv.ParseInt(fields[1], 0, 64); err == nil {
						defs[fields[0]] = v
					}
				}
			}
			b.WriteString("\n")
			continue
		}
		b.WriteString(ln)
	}
	return []byte(b.String()), defs
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHex(c byte) bool {
	return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// tokenize scans C source into a token slice, skipping whitespace and
// comments. It handles the subset of C present in generated parser.c.
//
//nolint:gocognit,gocyclo,cyclop,funlen // ported M6 extractor: C tokenizer kept identical for parity.
func tokenize(src []byte) ([]token, error) {
	var toks []token
	line := 1
	i := 0
	n := len(src)
	for i < n {
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f' || c == '\v':
			i++
		case c == '/' && i+1 < n && src[i+1] == '/':
			for i < n && src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			i += 2
			for i+1 < n && (src[i] != '*' || src[i+1] != '/') {
				if src[i] == '\n' {
					line++
				}
				i++
			}
			if i+1 >= n {
				return nil, fmt.Errorf("line %d: unterminated block comment", line)
			}
			i += 2
		case isIdentStart(c):
			start := i
			i++
			for i < n && isIdentPart(src[i]) {
				i++
			}
			toks = append(toks, token{kind: tIdent, text: string(src[start:i]), line: line})
		case isDigit(c):
			start := i
			base := 10
			if c == '0' && i+1 < n && (src[i+1] == 'x' || src[i+1] == 'X') {
				base = 16
				i += 2
				hstart := i
				for i < n && isHex(src[i]) {
					i++
				}
				if i == hstart {
					return nil, fmt.Errorf("line %d: bad hex literal", line)
				}
			} else {
				for i < n && isDigit(src[i]) {
					i++
				}
			}
			text := string(src[start:i])
			digits := text
			if base == 16 {
				digits = text[2:]
			}
			v, err := strconv.ParseInt(digits, base, 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: bad number %q: %w", line, text, err)
			}
			toks = append(toks, token{kind: tNumber, text: text, i: v, line: line})
		case c == '\'':
			val, next, err := scanCharLiteral(src, i, line)
			if err != nil {
				return nil, err
			}
			toks = append(toks, token{kind: tChar, text: string(src[i:next]), i: int64(val), line: line})
			i = next
		case c == '"':
			s, next, err := scanStringLiteral(src, i, line)
			if err != nil {
				return nil, err
			}
			toks = append(toks, token{kind: tString, text: string(src[i:next]), s: s, line: line})
			i = next
		default:
			// Multi-character operators used by generated conditions.
			if i+1 < n {
				two := string(src[i : i+2])
				switch two {
				case "==", "!=", "<=", ">=", "&&", "||", "->":
					toks = append(toks, token{kind: tPunct, text: two, line: line})
					i += 2
					continue
				}
			}
			switch c {
			case '{', '}', '[', ']', '(', ')', ',', '=', ';', '.', '&', '*', '-', '+', '<', '>', '!', ':', '?', '~':
				toks = append(toks, token{kind: tPunct, text: string(c), line: line})
				i++
			default:
				return nil, fmt.Errorf("line %d: unexpected character %q", line, c)
			}
		}
	}
	toks = append(toks, token{kind: tEOF, line: line})
	return toks, nil
}

func scanCharLiteral(src []byte, start, line int) (byte, int, error) {
	i := start + 1
	if i >= len(src) {
		return 0, 0, fmt.Errorf("line %d: unterminated char literal", line)
	}
	if src[i] != '\\' {
		v := src[i]
		if i+1 >= len(src) || src[i+1] != '\'' {
			return 0, 0, fmt.Errorf("line %d: bad char literal", line)
		}
		return v, i + 2, nil
	}
	// Escaped char.
	i++
	val, next, err := decodeEscapeByte(src, i, line)
	if err != nil {
		return 0, 0, err
	}
	if next >= len(src) || src[next] != '\'' {
		return 0, 0, fmt.Errorf("line %d: bad char literal after escape", line)
	}
	return val, next + 1, nil
}

// decodeEscapeByte decodes one C escape sequence starting after the backslash.
//
//nolint:gocyclo,cyclop // ported M6 extractor: one branch per C escape sequence, kept identical for parity.
func decodeEscapeByte(src []byte, i, line int) (byte, int, error) {
	if i >= len(src) {
		return 0, 0, fmt.Errorf("line %d: truncated escape", line)
	}
	c := src[i]
	switch c {
	case 'a':
		return 7, i + 1, nil
	case 'b':
		return 8, i + 1, nil
	case 'f':
		return 12, i + 1, nil
	case 'n':
		return 10, i + 1, nil
	case 'r':
		return 13, i + 1, nil
	case 't':
		return 9, i + 1, nil
	case 'v':
		return 11, i + 1, nil
	case '\\':
		return '\\', i + 1, nil
	case '\'':
		return '\'', i + 1, nil
	case '"':
		return '"', i + 1, nil
	case '?':
		return '?', i + 1, nil
	case 'x':
		j := i + 1
		v := 0
		digits := 0
		for j < len(src) && isHex(src[j]) && digits < 2 {
			v = v*16 + hexVal(src[j])
			j++
			digits++
		}
		if digits == 0 {
			return 0, 0, fmt.Errorf("line %d: bad \\x escape", line)
		}
		return byte(v), j, nil
	default:
		if c >= '0' && c <= '7' {
			j := i
			v := 0
			digits := 0
			for j < len(src) && src[j] >= '0' && src[j] <= '7' && digits < 3 {
				v = v*8 + int(src[j]-'0')
				j++
				digits++
			}
			return byte(v), j, nil
		}
		return 0, 0, fmt.Errorf("line %d: unknown escape \\%c", line, c)
	}
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	default:
		return int(c-'A') + 10
	}
}

func scanStringLiteral(src []byte, start, line int) ([]byte, int, error) {
	i := start + 1
	var out []byte
	for i < len(src) {
		c := src[i]
		if c == '"' {
			return out, i + 1, nil
		}
		if c == '\n' {
			return nil, 0, fmt.Errorf("line %d: newline in string literal", line)
		}
		if c == '\\' {
			b, next, err := decodeEscapeByte(src, i+1, line)
			if err != nil {
				return nil, 0, err
			}
			out = append(out, b)
			i = next
			continue
		}
		out = append(out, c)
		i++
	}
	return nil, 0, fmt.Errorf("line %d: unterminated string literal", line)
}
