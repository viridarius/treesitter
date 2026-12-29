// Package apicheck holds structural tests over the treesitter module: the
// exported surface of the root package and the import boundaries between
// packages. It consists of test files only and is imported by nothing.
package apicheck

import (
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
)

const modulePath = "github.com/viridarius/treesitter"

func moduleRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// publicSurface returns the exact expected exported surface of the root
// package (types, functions, sentinel vars and exported methods), sorted.
func publicSurface() []string {
	var out []string
	add := func(kind, name string) { out = append(out, kind+" "+name) }
	for _, name := range []string{
		"FieldID", "GrammarABIError", "GrammarFormatError", "Input", "InputEdit",
		"Language", "Limits", "Node", "Parser", "ParserOption", "Point", "Range",
		"Tree", "TreeCursor",
	} {
		add("type", name)
	}
	for _, name := range []string{"LoadLanguage", "NewParser", "NewTreeCursor", "WithLimits"} {
		add("func", name)
	}
	for _, name := range []string{
		"ErrExternalScannerRequired", "ErrInvalidEdit", "ErrInvalidGrammar",
		"ErrInvalidInput", "ErrInvalidOption", "ErrLanguageMismatch", "ErrNilTree",
		"ErrNodeLimit", "ErrParserBusy", "ErrRangeOverflow", "ErrReleasedTree",
		"ErrUnsupportedGrammarABI", "ErrUnsupportedGrammarFormat", "ErrWorkLimit",
	} {
		add("var", name)
	}
	methods := map[string][]string{
		"GrammarABIError":    {"Error", "Unwrap"},
		"GrammarFormatError": {"Error", "Unwrap"},
		"Node": {
			"Anonymous", "Child", "ChildByFieldID", "ChildByFieldName", "ChildCount",
			"Children", "DescendantCount", "EndByte", "EndPoint", "Equal",
			"FieldNameForChild", "FieldNameForNamedChild", "GrammarType", "HasError",
			"IsError", "IsExtra", "IsMissing", "IsNull", "Named", "NamedChild",
			"NamedChildCount", "NamedChildren", "NextNamedSibling", "NextSibling",
			"Parent", "PrevNamedSibling", "PrevSibling", "SExpr", "StartByte",
			"StartPoint", "Type",
		},
		"Parser":     {"Parse", "ParseIncremental", "ParseIncrementalInput", "ParseInput"},
		"Tree":       {"ChangedRanges", "Copy", "Edit", "EditAll", "Release", "RootNode"},
		"TreeCursor": {"CurrentDescendantIndex", "CurrentDepth", "CurrentFieldID", "CurrentFieldName", "CurrentNode", "GotoFirstChild", "GotoLastChild", "GotoNextSibling", "GotoParent", "GotoPreviousSibling", "Reset"},
	}
	for typ, names := range methods {
		for _, name := range names {
			add("method", typ+"."+name)
		}
	}
	sort.Strings(out)
	return out
}

func rootSourceFiles(t *testing.T, root string) ([]*ast.File, *token.FileSet) {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(root, name), nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		t.Fatal("no root package files found")
	}
	return files, fset
}

// TestPublicSurface type-checks the root package and checks the exported
// surface: the exact set of exported names, no `any` in exported signatures,
// no exported fields on opaque types, the intentionally non-comparable Node,
// and a doc comment on every exported declaration.
//
//nolint:gocognit // structural check: sequential surface rule passes over the type-checked package.
func TestPublicSurface(t *testing.T) {
	root := moduleRoot(t)
	files, fset := rootSourceFiles(t, root)

	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	pkg, err := conf.Check(modulePath, fset, files, nil)
	if err != nil {
		t.Fatalf("type-check root package: %v", err)
	}
	scope := pkg.Scope()

	// Exact exported surface.
	var got []string
	seen := map[string]bool{}
	add := func(kind, name string) {
		key := kind + " " + name
		if !seen[key] {
			seen[key] = true
			got = append(got, key)
		}
	}
	for _, name := range scope.Names() {
		if !token.IsExported(name) {
			continue
		}
		switch o := scope.Lookup(name).(type) {
		case *types.Func:
			add("func", name)
		case *types.Var:
			add("var", name)
		case *types.TypeName:
			add("type", name)
			named, ok := types.Unalias(o.Type()).(*types.Named)
			if !ok {
				continue
			}
			ms := types.NewMethodSet(types.NewPointer(named))
			for i := 0; i < ms.Len(); i++ {
				m := ms.At(i).Obj()
				if token.IsExported(m.Name()) {
					add("method", name+"."+m.Name())
				}
			}
		default:
			t.Errorf("unexpected exported object %T named %s", o, name)
		}
	}
	sort.Strings(got)
	want := publicSurface()
	if !slices.Equal(got, want) {
		t.Errorf("exported surface changed:\n got: %s\nwant: %s", strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}

	// No `any` / empty interface in exported signatures or exported fields.
	var hasAny func(types.Type) bool
	hasAny = func(typ types.Type) bool {
		switch u := typ.(type) {
		case *types.Alias:
			return hasAny(types.Unalias(u))
		case *types.Named:
			args := u.TypeArgs()
			for i := 0; i < args.Len(); i++ {
				if hasAny(args.At(i)) {
					return true
				}
			}
			return false
		case *types.Pointer:
			return hasAny(u.Elem())
		case *types.Slice:
			return hasAny(u.Elem())
		case *types.Array:
			return hasAny(u.Elem())
		case *types.Chan:
			return hasAny(u.Elem())
		case *types.Map:
			return hasAny(u.Key()) || hasAny(u.Elem())
		case *types.Signature:
			return tupleHasAny(hasAny, u.Params()) || tupleHasAny(hasAny, u.Results())
		case *types.Struct:
			for i := 0; i < u.NumFields(); i++ {
				if hasAny(u.Field(i).Type()) {
					return true
				}
			}
			return false
		case *types.Interface:
			return u.NumMethods() == 0
		default:
			return false
		}
	}
	for _, name := range scope.Names() {
		if !token.IsExported(name) {
			continue
		}
		obj := scope.Lookup(name)
		switch o := obj.(type) {
		case *types.Func:
			if hasAny(o.Type()) {
				t.Errorf("func %s: exported signature contains any", name)
			}
		case *types.Var:
			if hasAny(o.Type()) {
				t.Errorf("var %s: exported type contains any", name)
			}
		case *types.TypeName:
			named, ok := types.Unalias(o.Type()).(*types.Named)
			if !ok {
				continue
			}
			st, isStruct := named.Underlying().(*types.Struct)
			if isStruct {
				for i := 0; i < st.NumFields(); i++ {
					f := st.Field(i)
					if f.Exported() && hasAny(f.Type()) {
						t.Errorf("type %s: exported field %s contains any", name, f.Name())
					}
				}
			} else if hasAny(named.Underlying()) {
				t.Errorf("type %s: exported type contains any", name)
			}
			ms := types.NewMethodSet(types.NewPointer(named))
			for i := 0; i < ms.Len(); i++ {
				m := ms.At(i).Obj()
				if token.IsExported(m.Name()) && hasAny(m.Type()) {
					t.Errorf("method %s.%s: exported signature contains any", name, m.Name())
				}
			}
		}
	}

	// Opaque types have no exported fields.
	for _, name := range []string{"Language", "Parser", "Tree", "Node", "TreeCursor"} {
		obj := scope.Lookup(name)
		if obj == nil {
			t.Errorf("opaque type %s not found", name)
			continue
		}
		st, ok := obj.Type().Underlying().(*types.Struct)
		if !ok {
			t.Errorf("%s: opaque type is not a struct", name)
			continue
		}
		for i := 0; i < st.NumFields(); i++ {
			if st.Field(i).Exported() {
				t.Errorf("%s: opaque type has exported field %s", name, st.Field(i).Name())
			}
		}
	}

	// Node is intentionally non-comparable: the equality contract is Equal.
	if types.Comparable(scope.Lookup("Node").Type()) {
		t.Error("Node must be non-comparable (use Equal)")
	}

	// A doc comment on every exported declaration.
	documented := map[string]bool{}
	hasDoc := func(doc ...*ast.CommentGroup) bool {
		for _, d := range doc {
			if d != nil && strings.TrimSpace(d.Text()) != "" {
				return true
			}
		}
		return false
	}
	for _, f := range files {
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if !token.IsExported(d.Name.Name) {
					continue
				}
				key := "func " + d.Name.Name
				if d.Recv != nil {
					key = "method " + receiverTypeName(d.Recv.List[0].Type) + "." + d.Name.Name
				}
				if hasDoc(d.Doc) {
					documented[key] = true
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if token.IsExported(s.Name.Name) && hasDoc(s.Doc, d.Doc) {
							documented["type "+s.Name.Name] = true
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if !token.IsExported(n.Name) {
								continue
							}
							kind := "var "
							if d.Tok == token.CONST {
								kind = "const "
							}
							if hasDoc(s.Doc, d.Doc) {
								documented[kind+n.Name] = true
							}
						}
					}
				}
			}
		}
	}
	for _, entry := range got {
		if !documented[entry] {
			t.Errorf("%s has no doc comment", entry)
		}
	}
}

func tupleHasAny(hasAny func(types.Type) bool, tup *types.Tuple) bool {
	for i := 0; i < tup.Len(); i++ {
		if hasAny(tup.At(i).Type()) {
			return true
		}
	}
	return false
}

func receiverTypeName(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.StarExpr:
		return receiverTypeName(e.X)
	case *ast.Ident:
		return e.Name
	case *ast.IndexExpr:
		return receiverTypeName(e.X)
	case *ast.IndexListExpr:
		return receiverTypeName(e.X)
	default:
		return fmt.Sprintf("%T", expr)
	}
}

// allowedEdges is the module-internal import graph of the S2A package map
// (.pm/plans/20261229-s2a-package-map.md §5). Keys are module-relative package
// directories ("." is the root package); values are the only internal packages
// each package's non-test files may import.
var allowedEdges = map[string][]string{
	".": {
		"internal/text", "internal/lang", "internal/lang/codec", "internal/lex",
		"internal/tree", "internal/parse", "internal/query",
	},
	"internal/lex":                            {"internal/lang", "internal/text"},
	"internal/tree":                           {"internal/lang", "internal/text"},
	"internal/parse":                          {"internal/lang", "internal/lex", "internal/tree", "internal/text"},
	"internal/lang/codec":                     {"internal/lang"},
	"internal/query":                          {"internal/lang", "internal/tree", "internal/text", "internal/query/pattern"},
	"internal/query/pattern":                  {"internal/lang"},
	"internal/parity":                         {"internal/lang", "internal/tree", "internal/text"},
	"cmd/treesitter-grammar":                  {"internal/lang", "internal/lang/codec", "cmd/treesitter-grammar/internal/extract"},
	"cmd/treesitter-grammar/internal/extract": {"internal/lang", "internal/lang/codec", "internal/text"},
}

type pkgInfo struct {
	rel         string // module-relative directory, "." for the root package
	name        string
	imports     []string
	testImports []string
	hasNonTest  bool
}

type importKind int

const (
	kindStdlib importKind = iota
	kindModule
	kindExternal
)

// classify splits an import path into stdlib, module-internal (with its
// module-relative directory) or external.
func classify(imp string) (string, importKind) {
	if imp == modulePath {
		return ".", kindModule
	}
	if rest, ok := strings.CutPrefix(imp, modulePath+"/"); ok {
		return rest, kindModule
	}
	first := imp
	if i := strings.IndexByte(first, '/'); i >= 0 {
		first = first[:i]
	}
	if strings.Contains(first, ".") {
		return "", kindExternal
	}
	return "", kindStdlib
}

//nolint:gocognit // filesystem walk: explicit prune rules for private and nested-module directories.
func discoverPackages(root string) ([]*pkgInfo, error) {
	byDir := map[string]*pkgInfo{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			base := d.Name()
			if strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") ||
				base == "testdata" || base == "vendor" || base == "node_modules" ||
				base == "tmp" || base == "dist" || base == "docs" {
				return filepath.SkipDir
			}
			// A nested module is not part of this module's package graph.
			if _, serr := os.Stat(filepath.Join(path, "go.mod")); serr == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if perr != nil {
			return fmt.Errorf("parse %s: %w", rel, perr)
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		p := byDir[dir]
		if p == nil {
			p = &pkgInfo{rel: dir}
			byDir[dir] = p
		}
		isTest := strings.HasSuffix(d.Name(), "_test.go")
		if !isTest {
			p.name = f.Name.Name
			p.hasNonTest = true
		}
		for _, imp := range f.Imports {
			v := strings.Trim(imp.Path.Value, `"`)
			if isTest {
				p.testImports = append(p.testImports, v)
			} else {
				p.imports = append(p.imports, v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	pkgs := make([]*pkgInfo, 0, len(byDir))
	for _, p := range byDir {
		pkgs = append(pkgs, p)
	}
	sort.Slice(pkgs, func(i, j int) bool { return pkgs[i].rel < pkgs[j].rel })
	return pkgs, nil
}

// checkImports runs the structural import-boundary rules over root and returns
// every rule violation as a message, so the same checker can validate both the
// real module and synthetic mini-modules in negative tests.
func checkImports(root string) ([]string, error) {
	pkgs, err := discoverPackages(root)
	if err != nil {
		return nil, err
	}
	var problems []string
	if len(pkgs) == 0 || pkgs[0].rel != "." {
		problems = append(problems, "root package not discovered")
	}
	for _, p := range pkgs {
		problems = append(problems, checkPublicPackage(p)...)
		problems = append(problems, checkNonTestImports(p)...)
		problems = append(problems, checkTestImports(p)...)
	}
	return problems, nil
}

func checkPublicPackage(p *pkgInfo) []string {
	if !p.hasNonTest || p.name == "main" {
		return nil
	}
	var problems []string
	internalPath := p.rel == "internal" || strings.HasPrefix(p.rel, "internal/") ||
		strings.Contains(p.rel, "/internal/") || strings.HasPrefix(p.rel, "cmd/")
	if !internalPath && p.rel != "." {
		problems = append(problems, fmt.Sprintf("package %q is public: the module root must be the only public package", p.rel))
	}
	if p.rel == "." && p.name != "treesitter" {
		problems = append(problems, fmt.Sprintf("root package name is %q, want treesitter", p.name))
	}
	return problems
}

func checkNonTestImports(p *pkgInfo) []string {
	var problems []string
	for _, imp := range p.imports {
		rel, kind := classify(imp)
		switch kind {
		case kindStdlib:
		case kindExternal:
			problems = append(problems, fmt.Sprintf("%s imports external package %q: the module is stdlib-only", p.rel, imp))
		case kindModule:
			if !allowedEdge(p.rel, rel) {
				problems = append(problems, fmt.Sprintf("%s imports %s: not an allowed module-internal edge", p.rel, rel))
			}
		}
	}
	return problems
}

func checkTestImports(p *pkgInfo) []string {
	var problems []string
	for _, imp := range p.testImports {
		_, kind := classify(imp)
		if kind == kindExternal {
			problems = append(problems, fmt.Sprintf("%s test imports external package %q: the module is stdlib-only", p.rel, imp))
		}
	}
	return problems
}

// TestImportRules checks the package map's import boundaries, the single
// public package rule and stdlib-only imports across the module.
func TestImportRules(t *testing.T) {
	root := moduleRoot(t)
	problems, err := checkImports(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, problem := range problems {
		t.Error(problem)
	}
}

func allowedEdge(from, to string) bool {
	if to == "." {
		return false // internal packages never import the root
	}
	const extract = "cmd/treesitter-grammar/internal/extract"
	if to == extract {
		// Go visibility already restricts this nested internal package to its
		// command subtree; assert the same in the rule table.
		return from != extract && strings.HasPrefix(from, "cmd/treesitter-grammar")
	}
	return slices.Contains(allowedEdges[from], to)
}

// TestGoModStdlibOnly checks that go.mod declares this module and no
// dependencies.
func TestGoModStdlibOnly(t *testing.T) {
	root := moduleRoot(t)
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	hasModule := false
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if rest, ok := strings.CutPrefix(line, "module "); ok {
			if strings.TrimSpace(rest) != modulePath {
				t.Errorf("go.mod module path is %q, want %q", strings.TrimSpace(rest), modulePath)
			}
			hasModule = true
		}
		if strings.HasPrefix(line, "require") || strings.HasPrefix(line, "replace") {
			t.Errorf("go.mod must stay stdlib-only, found %q", line)
		}
	}
	if !hasModule {
		t.Error("go.mod has no module line")
	}
}

// syntheticModuleFiles is a minimal valid module tree whose internal packages
// satisfy the package-map import rules. Negative cases add one forbidden edge.
func syntheticModuleFiles() map[string]string {
	return map[string]string{
		"go.mod":                                             "module " + modulePath + "\n\ngo 1.27.0\n",
		"doc.go":                                             "package treesitter\n",
		"internal/text/text.go":                              "package text\n",
		"internal/lang/lang.go":                              "package lang\n",
		"internal/lang/codec/codec.go":                       "package codec\n",
		"internal/lex/lexer.go":                              "package lex\n",
		"internal/tree/tree.go":                              "package tree\n",
		"internal/parse/parser.go":                           "package parse\n",
		"internal/parity/nodetable.go":                       "package parity\n",
		"cmd/treesitter-grammar/main.go":                     "package main\n",
		"cmd/treesitter-grammar/internal/extract/extract.go": "package extract\n",
	}
}

func writeSyntheticModule(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestImportRulesNegative proves the import gate rejects each forbidden edge
// and structural violation using synthetic mini-modules.
func TestImportRulesNegative(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		body string
		want string
	}{
		{
			name: "internal_to_root",
			rel:  "internal/tree/tree.go",
			body: "package tree\n\nimport _ \"github.com/viridarius/treesitter\"\n",
			want: "internal/tree imports .: not an allowed module-internal edge",
		},
		{
			name: "tree_to_parse",
			rel:  "internal/tree/tree.go",
			body: "package tree\n\nimport _ \"github.com/viridarius/treesitter/internal/parse\"\n",
			want: "internal/tree imports internal/parse: not an allowed module-internal edge",
		},
		{
			name: "lex_to_tree",
			rel:  "internal/lex/lexer.go",
			body: "package lex\n\nimport _ \"github.com/viridarius/treesitter/internal/tree\"\n",
			want: "internal/lex imports internal/tree: not an allowed module-internal edge",
		},
		{
			name: "parse_to_codec",
			rel:  "internal/parse/parser.go",
			body: "package parse\n\nimport _ \"github.com/viridarius/treesitter/internal/lang/codec\"\n",
			want: "internal/parse imports internal/lang/codec: not an allowed module-internal edge",
		},
		{
			name: "root_to_apicheck",
			rel:  "doc.go",
			body: "package treesitter\n\nimport _ \"github.com/viridarius/treesitter/internal/apicheck\"\n",
			want: ". imports internal/apicheck: not an allowed module-internal edge",
		},
		{
			name: "root_to_parity",
			rel:  "doc.go",
			body: "package treesitter\n\nimport _ \"github.com/viridarius/treesitter/internal/parity\"\n",
			want: ". imports internal/parity: not an allowed module-internal edge",
		},
		{
			name: "parse_to_parity",
			rel:  "internal/parse/parser.go",
			body: "package parse\n\nimport _ \"github.com/viridarius/treesitter/internal/parity\"\n",
			want: "internal/parse imports internal/parity: not an allowed module-internal edge",
		},
		{
			name: "non_cmd_to_extract",
			rel:  "internal/tree/tree.go",
			body: "package tree\n\nimport _ \"github.com/viridarius/treesitter/cmd/treesitter-grammar/internal/extract\"\n",
			want: "internal/tree imports cmd/treesitter-grammar/internal/extract: not an allowed module-internal edge",
		},
		{
			name: "external_import",
			rel:  "internal/text/text.go",
			body: "package text\n\nimport _ \"example.com/dep\"\n",
			want: "internal/text imports external package \"example.com/dep\": the module is stdlib-only",
		},
		{
			name: "second_public_package",
			rel:  "public/public.go",
			body: "package public\n",
			want: "package \"public\" is public: the module root must be the only public package",
		},
	}

	base := writeSyntheticModule(t, syntheticModuleFiles())
	if problems, err := checkImports(base); err != nil {
		t.Fatal(err)
	} else if len(problems) != 0 {
		t.Fatalf("synthetic baseline must pass, got problems: %v", problems)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			files := syntheticModuleFiles()
			files[tc.rel] = tc.body
			root := writeSyntheticModule(t, files)
			problems, err := checkImports(root)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(problems, "\n")
			if !strings.Contains(joined, tc.want) {
				t.Fatalf("checkImports problems = %q, want substring %q", joined, tc.want)
			}
		})
	}
}

// Root non-test line budget: the root package is a thin facade over internal
// packages. Measured 1,506 lines (including doc comments) on 2026-12-29 across
// 11 files; the ceiling leaves headroom for the public surface without letting
// algorithms move back into the root.
const rootNonTestLineCeiling = 2500

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := strings.Count(string(data), "\n")
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// rootFileImportProblems checks one root file's imports against the facade
// allowlist (stdlib plus allowed internal packages; never apicheck or parity).
func rootFileImportProblems(path, name string, allowedInternal map[string]bool) ([]string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", name, err)
	}
	var problems []string
	for _, imp := range f.Imports {
		v := strings.Trim(imp.Path.Value, `"`)
		rel, kind := classify(v)
		switch kind {
		case kindStdlib:
		case kindExternal:
			problems = append(problems, fmt.Sprintf("root file %s imports external package %q", name, v))
		case kindModule:
			if rel == "internal/apicheck" || rel == "internal/parity" {
				problems = append(problems, fmt.Sprintf("root file %s imports test-only package %q", name, rel))
			} else if !allowedInternal[rel] {
				problems = append(problems, fmt.Sprintf("root file %s imports %q outside the facade allowlist", name, rel))
			}
		}
	}
	return problems, nil
}

// codecImportProblems checks the codec-isolation rule: internal/lang/codec is
// imported only by the root facade, the cmd subtree and tests.
func codecImportProblems(root string) ([]string, error) {
	pkgs, err := discoverPackages(root)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, p := range pkgs {
		for _, imp := range p.imports {
			rel, kind := classify(imp)
			if kind == kindModule && rel == "internal/lang/codec" &&
				p.rel != "." && !strings.HasPrefix(p.rel, "cmd/treesitter-grammar") {
				problems = append(problems, fmt.Sprintf("package %s imports internal/lang/codec: codec is allowed only in the root facade, the cmd subtree and tests", p.rel))
			}
		}
	}
	return problems, nil
}

// TestRootThin checks the root facade stays thin: a non-test line ceiling, an
// import allowlist (stdlib plus the facade's internal packages only), the
// explicit ban on importing internal/apicheck and internal/parity, and the
// codec-isolation rule (codec only in the root, the cmd subtree and tests).
func TestRootThin(t *testing.T) {
	root := moduleRoot(t)
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	allowedInternal := map[string]bool{
		"internal/text": true, "internal/lang": true, "internal/lang/codec": true,
		"internal/lex": true, "internal/tree": true, "internal/parse": true,
	}
	totalLines, fileCount := 0, 0
	var problems []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		p := filepath.Join(root, name)
		data, rerr := os.ReadFile(p)
		if rerr != nil {
			t.Fatal(rerr)
		}
		totalLines += countLines(data)
		fileCount++
		fileProblems, perr := rootFileImportProblems(p, name, allowedInternal)
		if perr != nil {
			t.Fatal(perr)
		}
		problems = append(problems, fileProblems...)
	}
	if fileCount == 0 {
		t.Fatal("no root non-test Go files found")
	}
	if totalLines > rootNonTestLineCeiling {
		problems = append(problems, fmt.Sprintf("root non-test lines %d exceed ceiling %d", totalLines, rootNonTestLineCeiling))
	}
	t.Logf("root facade: files=%d non-test lines=%d ceiling=%d", fileCount, totalLines, rootNonTestLineCeiling)

	codecProblems, derr := codecImportProblems(root)
	if derr != nil {
		t.Fatal(derr)
	}
	problems = append(problems, codecProblems...)
	for _, problem := range problems {
		t.Error(problem)
	}
}
