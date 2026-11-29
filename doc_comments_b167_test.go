package galigo_test

import (
	"fmt"
	"go/ast"
	"go/doc"
	"go/doc/comment"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// B-167: a doc comment holds no code block (godoc never compiles one), and no
// Example function has an output comment (go test would run it against
// Telegram). Go code for a doc comment goes in a testable Example in the
// package's example_test.go (docs/testing.md, "Go blocks in the docs").

// docHit is one code block in a doc comment.
type docHit struct {
	File  string // slash path of the physical file
	Line  int    // physical line of the doc comment group
	Block int    // the block's number in its group, from 1
	First string // the block's first line
}

func (h docHit) String() string {
	return fmt.Sprintf("%s:%d: doc comment code block %d starting %q; move Go code to an Example in example_test.go, other text to prose",
		h.File, h.Line, h.Block, h.First)
}

// docCodeBlocks returns every code block in the doc comments of file: the
// package doc and the docs of declarations, specs, struct fields and interface
// methods. Function bodies are not entered: godoc never shows their comments.
func docCodeBlocks(fset *token.FileSet, file *ast.File) []docHit {
	var groups []*ast.CommentGroup
	add := func(g *ast.CommentGroup) {
		if g != nil {
			groups = append(groups, g)
		}
	}
	add(file.Doc)
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BlockStmt:
			return false
		case *ast.FuncDecl:
			add(n.Doc)
		case *ast.GenDecl:
			add(n.Doc)
		case *ast.TypeSpec:
			add(n.Doc)
		case *ast.ValueSpec:
			add(n.Doc)
		case *ast.ImportSpec:
			add(n.Doc)
		case *ast.Field:
			add(n.Doc)
		}
		return true
	})
	var hits []docHit
	var p comment.Parser
	for _, g := range groups {
		pos := fset.PositionFor(g.Pos(), false)
		n := 0
		for _, b := range p.Parse(g.Text()).Content {
			code, ok := b.(*comment.Code)
			if !ok {
				continue
			}
			n++
			first, _, _ := strings.Cut(code.Text, "\n")
			hits = append(hits, docHit{File: filepath.ToSlash(pos.Filename), Line: pos.Line, Block: n, First: first})
		}
	}
	return hits
}

// skipDocDir reports whether the walk from root leaves out the directory at
// path: the directories the go tool leaves out of ./... (testdata, names that
// start with "." or "_", directories below a vendor directory, and nested
// modules, which hold a go.mod file). A vendor directory's own Go files are a
// package that ./... builds (cmd/internal/pkgpattern), so they are walked. The
// name of root itself does not count.
func skipDocDir(root, path, name string) bool {
	parent := filepath.Dir(path)
	if name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || (parent != filepath.Clean(root) && filepath.Base(parent) == "vendor") {
		return true
	}
	info, err := os.Stat(filepath.Join(path, "go.mod"))
	return err == nil && !info.IsDir()
}

// goFilesInTree returns the slash paths, relative to root, of the .go files
// below root: only _test.go files when tests is true, else only the others.
// Like go/build, it leaves out files whose names start with "." or "_".
func goFilesInTree(root string, tests bool) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipDocDir(root, path, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || strings.HasSuffix(name, "_test.go") != tests {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	return files, err
}

// docCodeBlocksInTree parses every non-test .go file below root (build tags
// are not evaluated) and returns the doc comment code blocks and the files.
func docCodeBlocksInTree(root string) ([]docHit, []string, error) {
	files, err := goFilesInTree(root, false)
	if err != nil {
		return nil, nil, err
	}
	fset := token.NewFileSet()
	var hits []docHit
	for _, rel := range files {
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, parser.ParseComments)
		if err != nil {
			return nil, nil, fmt.Errorf("parse %s: %w", rel, err)
		}
		for _, h := range docCodeBlocks(fset, f) {
			h.File = rel
			hits = append(hits, h)
		}
	}
	return hits, files, nil
}

// docWalkCoverage fails a walk that cannot have seen the module: fewer than
// 100 files, or doc.go or sender/doc.go not among them.
func docWalkCoverage(files []string) error {
	if len(files) < 100 {
		return fmt.Errorf("parsed %d non-test .go files, want at least 100", len(files))
	}
	for _, want := range []string{"doc.go", "sender/doc.go"} {
		if !slices.Contains(files, want) {
			return fmt.Errorf("did not parse %s", want)
		}
	}
	return nil
}

// examplesWithOutput returns each Example in files that has an output comment,
// as "Example<Name> (file:line)": go test runs exactly those (go/doc decides).
// The line is the Example function's (ex.Code can be the whole file).
func examplesWithOutput(fset *token.FileSet, files []*ast.File) []string {
	var names []string
	for _, f := range files {
		for _, ex := range doc.Examples(f) {
			if ex.Output == "" && !ex.EmptyOutput {
				continue
			}
			pos := f.Pos()
			for _, d := range f.Decls {
				if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "Example"+ex.Name {
					pos = fd.Pos()
				}
			}
			p := fset.PositionFor(pos, false)
			names = append(names, fmt.Sprintf("Example%s (%s:%d)", ex.Name, filepath.ToSlash(p.Filename), p.Line))
		}
	}
	return names
}

// examplesWithOutputInTree parses every _test.go file below root, with its
// comments, and returns the Examples that have an output comment and the
// number of Examples.
func examplesWithOutputInTree(root string) ([]string, int, error) {
	files, err := goFilesInTree(root, true)
	if err != nil {
		return nil, 0, err
	}
	fset := token.NewFileSet()
	var asts []*ast.File
	for _, rel := range files {
		f, err := parser.ParseFile(fset, filepath.Join(root, filepath.FromSlash(rel)), nil, parser.ParseComments)
		if err != nil {
			return nil, 0, fmt.Errorf("parse %s: %w", rel, err)
		}
		asts = append(asts, f)
	}
	return examplesWithOutput(fset, asts), len(doc.Examples(asts...)), nil
}

func TestDocCommentsHaveNoCode(t *testing.T) {
	hits, files, err := docCodeBlocksInTree(".")
	require.NoError(t, err)
	require.NoError(t, docWalkCoverage(files))
	for _, h := range hits {
		t.Error(h)
	}
}

func TestExamplesHaveNoOutput(t *testing.T) {
	names, count, err := examplesWithOutputInTree(".")
	require.NoError(t, err)
	for _, n := range names {
		t.Errorf("%s has an output comment, so go test would run it; remove the comment", n)
	}
	if count < 4 {
		t.Errorf("found %d Examples, want at least 4", count)
	}
}

// parseFixture parses src as the file real.go.
func parseFixture(t *testing.T, src string) (*token.FileSet, *ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "real.go", src, parser.ParseComments)
	require.NoError(t, err)
	return fset, f
}

func TestDocCodeBlocksDetector(t *testing.T) {
	type want struct {
		Line  int
		Block int
		First string
	}
	tests := []struct {
		name string
		src  string
		want []want
	}{
		{"2a", "// Package p does x.\n//\n//\tfirst()\n//\tlast()\npackage p\n",
			[]want{{1, 1, "first()"}}},
		{"2b", "package p\n\n// F does x.\n//\n//\tcode()\nfunc F() {}\n",
			[]want{{3, 1, "code()"}}},
		{"2c", "package p\n\ntype T int\n\n// M does x.\n//\n//\tcode()\nfunc (T) M() {}\n",
			[]want{{5, 1, "code()"}}},
		{"2d", "package p\n\n// Consts do x.\n//\n//\tcode()\nconst (\n\tA = 1\n)\n",
			[]want{{3, 1, "code()"}}},
		{"2e", "package p\n\nvar (\n\t// A does x.\n\t//\n\t//\tcode()\n\tA = 1\n)\n",
			[]want{{4, 1, "code()"}}},
		{"2f", "package p\n\ntype (\n\t// T does x.\n\t//\n\t//\tcode()\n\tT int\n)\n",
			[]want{{4, 1, "code()"}}},
		{"2g", "package p\n\ntype S struct {\n\t// F does x.\n\t//\n\t//\tcode()\n\tF int\n}\n",
			[]want{{4, 1, "code()"}}},
		{"2h", "package p\n\ntype I interface {\n\t// M does x.\n\t//\n\t//\tcode()\n\tM()\n}\n",
			[]want{{4, 1, "code()"}}},
		{"2i", "package p\n\nimport (\n\t// fmt does x.\n\t//\n\t//\tcode()\n\t\"fmt\"\n)\n\nvar _ = fmt.Sprint\n",
			[]want{{4, 1, "code()"}}},
		{"2j", "package p\n\n// F does x.\n//\n//\tsame()\n//\n// More text.\n//\n//\tsame()\n//\tother()\nfunc F() {}\n",
			[]want{{3, 1, "same()"}, {3, 2, "same()"}}},
		{"2k", "// Package p does x.\n//\n// # Heading\n//\n// Items:\n//   - one item that is long and\n//     wraps here\n//   - two\npackage p\n\n// F does x.\n//\n//   - a list item\n//\n//go:noinline\nfunc F() {}\n",
			nil},
		{"2l", "package p\n\nfunc F() {\n\t// x\n\t//\n\t//\tcode()\n\t_ = 1\n}\n",
			nil},
		{"2m", "package p\n\nfunc F() {\n\t// T is local.\n\t//\n\t//\tcode()\n\ttype T int\n\t_ = T(0)\n}\n\nvar V = func() {\n\t// U is local.\n\t//\n\t//\tcode()\n\ttype U int\n\t_ = U(0)\n}\n",
			nil},
		{"2n", "package p\n\n// Floating.\n//\n//\tcode()\n\nfunc F() {}\n",
			nil},
		{"2o", "package p\n\n//line virtual.go:400\n\n// F does x.\n//\n//\tcode()\nfunc F() {}\n",
			[]want{{5, 1, "code()"}}},
		{"2p", "package p\n\n// A does x.\n//\n//\tsame()\nfunc A() {}\n\n// B does x.\n//\n//\tsame()\nfunc B() {}\n",
			[]want{{3, 1, "same()"}, {8, 1, "same()"}}},
		{"2q", "package p\n\n// F does x.\n//\n//    code()\nfunc F() {}\n",
			[]want{{3, 1, "code()"}}},
		{"2r", "package p\n\n/*\nF does x.\n\n    code()\n*/\nfunc F() {}\n",
			[]want{{3, 1, "code()"}}},
		{"2s", "package p\r\n\r\n// F does x.\r\n//\r\n//\tcode()\r\nfunc F() {}\r\n\r\n// G does x.\r\n//\r\n//   - a list item\r\nfunc G() {}\r\n",
			[]want{{3, 1, "code()"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "2s" {
				require.Contains(t, tt.src, "\r\n", "the CRLF row must hold CRLF")
			}
			fset, f := parseFixture(t, tt.src)
			var got []want
			for _, h := range docCodeBlocks(fset, f) {
				assert.Equal(t, "real.go", h.File, "the physical file, never a //line name")
				got = append(got, want{h.Line, h.Block, h.First})
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

// writeTree writes files (slash path -> content) below a new temp dir; a path
// that ends in "/" is a directory.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if strings.HasSuffix(p, "/") {
			require.NoError(t, os.MkdirAll(full, 0o750))
			continue
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	return root
}

func TestDocCodeBlocksInTreeSkips(t *testing.T) {
	const block = "// Package x does x.\n//\n//\tcode()\npackage x\n"
	const test = "package x\n"
	root := writeTree(t, map[string]string{
		"a.go":               block,
		"sub/a.go":           block,
		"vendor/a.go":        block,
		"x/vendor/a.go":      block,
		"vendor/v/a.go":      block,
		"x/vendor/y/a.go":    block,
		"testdata/a.go":      block,
		".x/a.go":            block,
		"_x/a.go":            block,
		"nested/go.mod":      "module nested\n",
		"nested/a.go":        block,
		"m/go.mod/":          "",
		"m/a.go":             block,
		"a_test.go":          block,
		"sub/b_test.go":      test,
		"vendor/v/v_test.go": test,
		"nested/n_test.go":   test,
		"notgo.txt":          "not Go",
		"tag/a.go":           "//go:build ignore\n\n" + block,
	})
	hits, files, err := docCodeBlocksInTree(root)
	require.NoError(t, err)
	found := map[string]bool{}
	for _, h := range hits {
		found[h.File] = true
	}
	for _, tt := range []struct {
		name, file string
		want       bool
	}{
		{"root-file", "a.go", true},
		{"sub-file", "sub/a.go", true},
		{"vendor-package", "vendor/a.go", true},
		{"vendor-sub", "vendor/v/a.go", false},
		{"nested-vendor-package", "x/vendor/a.go", true},
		{"nested-vendor-sub", "x/vendor/y/a.go", false},
		{"testdata", "testdata/a.go", false},
		{"dot-dir", ".x/a.go", false},
		{"underscore-dir", "_x/a.go", false},
		{"nested-module", "nested/a.go", false},
		{"gomod-dir", "m/a.go", true},
		{"test-file", "a_test.go", false},
		{"build-ignored", "tag/a.go", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, found[tt.file], "hit in %s", tt.file)
			assert.Equal(t, tt.want, slices.Contains(files, tt.file), "%s parsed", tt.file)
		})
	}
	t.Run("tests-listing", func(t *testing.T) {
		got, err := goFilesInTree(root, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"a_test.go", "sub/b_test.go"}, got)
	})
	t.Run("underscore-root", func(t *testing.T) {
		parent := t.TempDir()
		root := filepath.Join(parent, "_root")
		require.NoError(t, os.MkdirAll(root, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(root, "a.go"), []byte(block), 0o600))
		hits, _, err := docCodeBlocksInTree(root)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		assert.Equal(t, "a.go", hits[0].File)
	})
	t.Run("vendor-root", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "vendor")
		for _, rel := range []string{"a/a.go", "vendor/v/a.go"} {
			require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(rel)), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte(block), 0o600))
		}
		hits, _, err := docCodeBlocksInTree(root + string(filepath.Separator))
		require.NoError(t, err)
		require.Len(t, hits, 1)
		assert.Equal(t, "a/a.go", hits[0].File)
	})
	t.Run("dot-underscore-files", func(t *testing.T) {
		dir := writeTree(t, map[string]string{
			"a.go": block, ".b.go": block, "_c.go": block,
			"d_test.go": "package x\n", ".e_test.go": "package x\n", "_f_test.go": "package x\n",
		})
		hits, _, err := docCodeBlocksInTree(dir)
		require.NoError(t, err)
		require.Len(t, hits, 1)
		assert.Equal(t, "a.go", hits[0].File)
		got, err := goFilesInTree(dir, true)
		require.NoError(t, err)
		assert.Equal(t, []string{"d_test.go"}, got)
	})
	t.Run("parse-error", func(t *testing.T) {
		bad := writeTree(t, map[string]string{
			"good.go": "package x\n",
			"bad.go":  "//go:build ignore\n\npackage x\n\nvar =\n",
		})
		_, _, err := docCodeBlocksInTree(bad)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bad.go")
	})
}

func TestDocWalkCoverage(t *testing.T) {
	list := func(n int, named ...string) []string {
		files := append([]string(nil), named...)
		for i := len(files); i < n; i++ {
			files = append(files, fmt.Sprintf("f%03d.go", i))
		}
		return files
	}
	for _, tt := range []struct {
		name    string
		files   []string
		wantErr string
	}{
		{"99-files", list(99, "doc.go", "sender/doc.go"), "parsed 99"},
		{"no-doc.go", list(100, "sender/doc.go", "other/doc.go"), "did not parse doc.go"},
		{"no-sender-doc.go", list(100, "doc.go", "other/sender/doc.go"), "did not parse sender/doc.go"},
		{"100-files", list(100, "doc.go", "sender/doc.go"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := docWalkCoverage(tt.files)
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestExamplesWithOutput(t *testing.T) {
	for _, tt := range []struct {
		name string
		body string
		want string // prefix of the one result; "" means no result
		line int    // the line of the Example function in real.go
	}{
		{"output", "func ExampleA() {\n\t// Output: x\n}\n", "ExampleA (", 3},
		{"lower-case", "func ExampleA() {\n\t// output: x\n}\n", "ExampleA (", 3},
		{"unordered", "func ExampleA() {\n\t// Unordered output: x\n}\n", "ExampleA (", 3},
		{"empty", "func ExampleA() {\n\t// Output:\n}\n", "ExampleA (", 3},
		{"block-comment", "func ExampleA() {\n\t/* Output: x */\n}\n", "ExampleA (", 3},
		{"no-marker", "func ExampleA() {\n\tprintln(\"// Output: literal text\")\n}\n", "", 0},
		{"package-example", "func Example() {\n\t// Output: x\n}\n", "Example (", 3},
		{"with-helper", "func helper() {}\n\nfunc ExampleA() {\n\t// Output: x\n}\n", "ExampleA (", 5},
		{"helper-after", "func ExampleA() {\n\t// Output: x\n}\n\nfunc helper() {}\n", "ExampleA (", 3},
		{"method-same-name", "func ExampleA() {\n\t// Output: x\n}\n\ntype T struct{}\n\nfunc (T) ExampleA() {}\n", "ExampleA (", 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fset, f := parseFixture(t, "package p_test\n\n"+tt.body)
			got := examplesWithOutput(fset, []*ast.File{f})
			if tt.want == "" {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.True(t, strings.HasPrefix(got[0], tt.want), "got %q, want prefix %q", got[0], tt.want)
			assert.Contains(t, got[0], fmt.Sprintf("real.go:%d)", tt.line))
		})
	}
	t.Run("tree", func(t *testing.T) {
		root := writeTree(t, map[string]string{
			"a_test.go": "package x_test\n\nfunc ExampleA() {\n\t// Output: x\n}\n\nfunc ExampleB() {}\n",
		})
		names, count, err := examplesWithOutputInTree(root)
		require.NoError(t, err)
		assert.Equal(t, 2, count)
		require.Len(t, names, 1)
		assert.True(t, strings.HasPrefix(names[0], "ExampleA ("), "got %q", names[0])
	})
}
