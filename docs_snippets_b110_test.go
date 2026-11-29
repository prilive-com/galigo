package galigo_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// B-110: every fenced go block in README.md and docs/*.md builds the way the
// go-check directive before it says (docs/testing.md, "Go blocks in the docs").
// The checker below is test code; TestDocGoBlocksDetects and the U tests prove it.

// docRepoRoot is the repo root: the test runs in the root package's directory.
func docRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := os.Getwd()
	require.NoError(t, err)
	return root
}

// docFiles lists the scanned Markdown files in slash form.
func docFiles() ([]string, error) {
	files, err := filepath.Glob(filepath.Join("docs", "*.md"))
	if err != nil {
		return nil, err
	}
	out := []string{"README.md"}
	for _, f := range files {
		out = append(out, filepath.ToSlash(f))
	}
	sort.Strings(out[1:])
	return out, nil
}

// docGroup is one built set of blocks and what the build reported.
type docGroup struct {
	blocks  []docBlock // all blocks found, skip blocks included
	built   []docBlock // the blocks given to go build, in target order
	errs    []docErr   // extraction and generation errors
	ran     bool       // go build ran
	args    []string
	reports []docErr
}

// runDocGroup extracts, generates and builds the given Markdown files. It never
// fails the test itself: the subtests check what it stored.
func runDocGroup(goPath, root string, files []string, env []string) docGroup {
	var g docGroup
	slashRoot := filepath.ToSlash(root)
	for _, name := range files {
		src, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) // #nosec G304 -- name is a docs file from docFiles or a fixture path in testdata
		if err != nil {
			g.errs = append(g.errs, docErr{File: name, Msg: err.Error()})
			continue
		}
		blocks, errs := extractBlocks(name, src)
		g.errs = append(g.errs, errs...)
		for _, b := range blocks {
			b.Abs = slashRoot + "/" + b.File
			g.blocks = append(g.blocks, b)
		}
	}
	var gens []genFile
	for _, b := range g.blocks {
		if b.Mode == "skip" || b.Mode == "" {
			continue // a block with no valid directive is already an extraction error
		}
		var dirs []docErr // a line directive would move the compiler's messages (B-168)
		if b.Mode == "func" {
			dirs = docLineDirectives(b.File, b.DirLine, b.SigCol, b.Sig)
		}
		dirs = append(dirs, docLineDirectives(b.File, b.First, 1, strings.Join(b.Lines, "\n"))...)
		if len(dirs) > 0 {
			g.errs = append(g.errs, dirs...)
			continue
		}
		k := len(g.built)
		src, err := generate(b, k)
		if err != nil {
			g.errs = append(g.errs, docErr{File: b.File, Line: b.Fence, Msg: err.Error()})
		}
		g.built = append(g.built, b)
		gens = append(gens, genFile{Dir: fmt.Sprintf("b%02d", k), Src: src})
	}
	if len(g.errs) > 0 {
		return g
	}
	if err := checkVirtualAbsent(root); err != nil {
		g.errs = append(g.errs, docErr{Msg: err.Error()})
		return g
	}
	out, rc, args := buildBlocks(goPath, root, gens, env)
	g.ran, g.args = true, args
	g.reports = parseBuild(out, rc, root, g.built)
	return g
}

func docTargets(n int) []string {
	out := make([]string, n)
	for k := range out {
		out[k] = fmt.Sprintf("./docsnippetchk/b%02d", k)
	}
	return out
}

func argsTail(args []string, n int) []string {
	if len(args) < n {
		return args
	}
	return args[len(args)-n:]
}

// TestDocGoBlocks builds every go block of the real docs (B-110).
func TestDocGoBlocks(t *testing.T) {
	root := docRepoRoot(t)
	goPath := requireGo(t, exec.LookPath)
	files, globErr := docFiles()
	g := runDocGroup(goPath, root, files, childEnv(os.Environ()))
	_, statErr := os.Lstat(filepath.Join(root, "docsnippetchk"))

	t.Run("scanned_set", func(t *testing.T) {
		require.NoError(t, globErr)
		assert.Equal(t, []string{"README.md", "docs/architecture.md", "docs/configuration.md", "docs/errors.md", "docs/testing.md"}, files)
	})
	t.Run("block_counts", func(t *testing.T) {
		counts := map[string]int{}
		for _, b := range g.blocks {
			counts[b.File]++
		}
		assert.Equal(t, map[string]int{"README.md": 7, "docs/architecture.md": 7, "docs/configuration.md": 6, "docs/errors.md": 8, "docs/testing.md": 17}, counts)
		assert.Empty(t, g.errs)
	})
	t.Run("skips", func(t *testing.T) {
		type skip struct {
			File    string
			Ordinal int
			Reason  string
		}
		var got []skip
		for _, b := range g.blocks {
			if b.Mode == "skip" {
				got = append(got, skip{b.File, b.Ordinal, b.Reason})
			}
		}
		assert.Equal(t, []skip{
			{"docs/architecture.md", 6, "imports k8s.io/client-go, which is not a galigo dependency"},
			{"docs/testing.md", 16, "a sketch of a type in package engine; the real one is cmd/galigo-testbot/engine/steps_geo.go"},
		}, got)
	})
	t.Run("build", func(t *testing.T) {
		require.Truef(t, g.ran, "build not run: %d extraction errors", len(g.errs))
		assert.Equal(t, docTargets(43), argsTail(g.args, 43))
		assert.Empty(t, g.reports)
	})
	t.Run("no_repo_write", func(t *testing.T) {
		assert.Truef(t, errors.Is(statErr, fs.ErrNotExist), "docsnippetchk in the repo root: %v", statErr)
	})
}

const docFixtures = "testdata/docsnippets_b110"

const docNote = "a package-load error stopped the build; the other blocks were not checked"

// docGroupA is the expected report list of each group-A fixture (go1.27.4).
var docGroupA = []struct {
	name string
	want []docErr
}{
	{"F1_after_use", []docErr{{"", 6, 5, "undefined: nope"}}},
	{"F1_decls_type", []docErr{{"", 7, 27, "undefined: nope"}}},
	{"F1_file_type", []docErr{{"", 7, 9, "undefined: nope"}}},
	{"F1_func_type", []docErr{{"", 7, 5, "undefined: nope"}}},
	{"F1_indented", []docErr{{"", 8, 8, "undefined: nope"}}},
	{"F1_line_ignored", []docErr{{"", 17, 13, "cannot use s (variable of type string) as int value in variable declaration"}}},
	{"F1_params_alias", []docErr{{"", 3, 31, "undefined: docp_sender.Clientx"}, {"", 3, 49, "undefined: docp_sender.Nope"}, {"", 3, 59, "undefined: docp_tg.Nope2"}}},
	{"F1_params_indented", []docErr{{"", 5, 43, "undefined: galigo.Bott"}}},
	{"F1_params_long", []docErr{{"", 3, 239, "undefined: BadU"}, {"", 3, 254, "undefined: docp_sender.BadA"}}},
	{"F1_params_long_nocol", []docErr{{"", 3, 0, "undefined: docp_sender.BadB"}, {"", 3, 0, "undefined: docp_sender.BadC"}}},
	{"F1_params_nospace", []docErr{{"", 3, 28, "undefined: docp_sender.Nope0"}, {"", 3, 41, "undefined: docp_sender.Nope1"}, {"", 3, 54, "undefined: docp_sender.Nope2"}, {"", 3, 67, "undefined: docp_sender.Nope3"}, {"", 3, 80, "undefined: docp_sender.Nope4"}, {"", 3, 93, "undefined: docp_sender.Nope5"}, {"", 3, 106, "undefined: docp_sender.Nope6"}, {"", 3, 119, "undefined: docp_sender.Nope7"}}},
	{"F1_params_syntax", []docErr{{"", 3, 250, "label Missing not defined"}, {"", 6, 6, "syntax error: unexpected ) at end of statement"}}},
	{"F1_params_tab", []docErr{{"", 3, 40, "undefined: galigo.Bott"}}},
	{"F1_params_typo", []docErr{{"", 3, 33, "undefined: galigo.Bott"}}},
	{"F1_return", nil},
	{"F1_same_line", []docErr{{"", 5, 13, "undefined: missing"}}},
	{"F1_syntax", []docErr{{"", 6, 6, "syntax error: unexpected ) at end of statement"}}},
	{"F2_chan_nested", []docErr{{"", 6, 2, "declared and not used: unused"}}},
	{"F2_chan_top", []docErr{{"", 5, 1, "channel element type too large (>64kB)"}}},
	{"F2_noBody", []docErr{{"", 6, 2, "declared and not used: unused"}}},
	{"F2_noBody_used", []docErr{{"", 10, 6, "missing function body"}}},
	{"F3_bare_const", []docErr{{"", 5, 1, `tg.ParseModeMarkdown (constant "Markdown" of string type tg.ParseMode) is not used`}}},
	{"F3_nested", []docErr{{"", 8, 2, "declared and not used: msg"}, {"", 8, 7, "declared and not used: err"}}},
	{"F3_range", []docErr{{"", 5, 5, "declared and not used: k"}, {"", 5, 8, "declared and not used: v"}}},
	{"F3_top", nil},
	{"F4_alias_in_body", []docErr{{"", 9, 5, "undefined: docp_sender"}}},
	{"F4_same_path_used", nil},
	{"F4_shown_gap", []docErr{{"", 9, 5, "undefined: sender"}}},
	{"F4_shown_unused", []docErr{{"", 5, 8, `"github.com/prilive-com/galigo/sender" imported and not used`}}},
	{"F5_no_main", []docErr{{"", 9, 0, "runtime.main_main·f: function main is undeclared in the main package"}}},
}

func docFixturePath(group, name string) string { return docFixtures + "/" + group + "/" + name + ".md" }

func docWantA() []docErr {
	var all []docErr
	for _, row := range docGroupA {
		for _, e := range row.want {
			e.File = docFixturePath("a", row.name)
			all = append(all, e)
		}
	}
	sortDocErrs(all)
	return all
}

func docOnly(reports []docErr, file string) []docErr {
	var out []docErr
	for _, e := range reports {
		if e.File == file {
			out = append(out, e)
		}
	}
	return out
}

// TestDocGoBlocksDetects builds fixtures with known defects and compares the reports.
func TestDocGoBlocksDetects(t *testing.T) {
	root := docRepoRoot(t)
	goPath := requireGo(t, exec.LookPath)
	var filesA []string
	for _, row := range docGroupA {
		filesA = append(filesA, docFixturePath("a", row.name))
	}
	a := runDocGroup(goPath, root, filesA, childEnv(os.Environ()))
	b := runDocGroup(goPath, root, []string{docFixturePath("b", "F6_load")}, childEnv(os.Environ()))
	f8 := runDocGroup(goPath, root, []string{docFixturePath("b", "F8_line")}, childEnv(os.Environ()))
	goenv := filepath.Join(t.TempDir(), "goenv")
	goenvErr := os.WriteFile(goenv, []byte("GOFLAGS=-n\n"), 0o600)
	a7 := runDocGroup(goPath, root, filesA, childEnv(append(os.Environ(), "GOENV="+goenv)))
	var ctlEnv []string // the same GOENV file, with no GOFLAGS override
	for _, kv := range childEnv(append(os.Environ(), "GOENV="+goenv)) {
		if !strings.HasPrefix(kv, "GOFLAGS=") {
			ctlEnv = append(ctlEnv, kv)
		}
	}
	a7c := runDocGroup(goPath, root, filesA, ctlEnv)
	ran := func(t *testing.T, g docGroup) {
		t.Helper()
		require.Empty(t, g.errs)
		require.True(t, g.ran, "build not run")
	}

	t.Run("group_A_all", func(t *testing.T) {
		ran(t, a)
		assert.Equal(t, docWantA(), a.reports)
	})
	t.Run("group_A_args", func(t *testing.T) {
		ran(t, a)
		var built []string
		for _, bl := range a.built {
			built = append(built, bl.File)
		}
		assert.Equal(t, filesA, built)
		assert.Equal(t, docTargets(len(filesA)), argsTail(a.args, len(filesA)))
		assert.Contains(t, a.args, "-gcflags=-e", "the child build must report every error, not stop at 10")
	})
	for _, row := range docGroupA {
		t.Run(row.name, func(t *testing.T) {
			ran(t, a)
			file := docFixturePath("a", row.name)
			var want []docErr
			for _, e := range row.want {
				e.File = file
				want = append(want, e)
			}
			assert.Equal(t, want, docOnly(a.reports, file))
		})
	}
	t.Run("F6_load", func(t *testing.T) {
		ran(t, b)
		file := docFixturePath("b", "F6_load")
		assert.Equal(t, []docErr{
			{file, 5, 8, "cannot find module providing package example.invalid/nope: import lookup disabled by -mod=readonly"},
			{docOutput, 0, 0, docNote},
		}, b.reports)
	})
	t.Run("F8_line", func(t *testing.T) {
		file := docFixturePath("b", "F8_line")
		const pre = "line directive in a Go block is not supported: "
		assert.Equal(t, []docErr{
			{file, 3, 23, pre + strconv.Quote("/*line s.md:1:1*/")},
			{file, 6, 1, pre + strconv.Quote("//line other.md:50")},
			{file, 9, 23, pre + strconv.Quote("/*line q.md:0*/")},
			{file, 21, 9, pre + strconv.Quote("/*line :5:1*/")},
			{file, 27, 1, pre + strconv.Quote("//line :7")},
			{file, 36, 26, pre + strconv.Quote("/*line q.md:2:4*/")},
		}, f8.errs)
		assert.False(t, f8.ran, "a checker error must stop the build")
		var built []int
		for _, bl := range f8.built {
			built = append(built, bl.Ordinal)
		}
		assert.Equal(t, []int{3}, built, "a block with a line directive must not be generated")
	})
	t.Run("F7_goenv", func(t *testing.T) {
		require.NoError(t, goenvErr)
		ran(t, a7)
		assert.Equal(t, docWantA(), a7.reports)
	})
	t.Run("F7_goenv_control", func(t *testing.T) {
		require.NoError(t, goenvErr)
		ran(t, a7c)
		seen := false
		for _, e := range a7c.reports {
			seen = seen || strings.Contains(e.Msg, "$WORK")
		}
		assert.Truef(t, seen, "the GOENV file's GOFLAGS=-n did not reach the child build: %v", a7c.reports)
	})
}

// --- U1, U2, U3: extractBlocks ---

func TestDocGoBlocksExtract(t *testing.T) {
	const d = "<!-- go-check: func() -->\n"
	rows := []struct {
		name, src string
		want      []docErr
	}{
		{"no_directive", "```go\nx := 1\n```\n", []docErr{{"x.md", 1, 0, "Go fence without a go-check directive"}}},
		{"blank_after_directive", d + "\n```go\nx\n```\n", []docErr{
			{"x.md", 1, 0, "go-check directive not followed by a Go fence"},
			{"x.md", 3, 0, "Go fence without a go-check directive"},
		}},
		{"directive_then_bash", d + "```bash\necho\n```\n", []docErr{{"x.md", 1, 0, "go-check directive not followed by a Go fence"}}},
		{"unknown_mode", "<!-- go-check: run -->\n```go\nx\n```\n", []docErr{{"x.md", 1, 0, `unknown go-check mode "run"`}}},
		{"skip_no_reason", "<!-- go-check: skip -->\n```go\nx\n```\n", []docErr{{"x.md", 1, 0, "go-check skip needs a reason"}}},
		{"bad_signature", "<!-- go-check: func(a b c) -->\n```go\nx\n```\n", []docErr{{"x.md", 1, 0, "go-check func signature does not parse: func(a b c)"}}},
		{"bad_signature_tab", "<!-- go-check: func(a\tb /*line\tq.md:0*/ c) -->\n```go\nx\n```\n", []docErr{{"x.md", 1, 0, "go-check func signature does not parse: func(a   b /*line    q.md:0*/ c)"}}},
		{"unclosed_go_fence", d + "```go\nx\n", []docErr{{"x.md", 2, 0, "unclosed fence"}}},
		{"list_go_unclosed", "- item\n\n  " + d + "  ```go\n  x := 1\n\nafter\n", []docErr{{"x.md", 4, 0, "unclosed fence"}}},
		{"indent_mismatch", d + "   ```go\n   x\n   ```\n", []docErr{{"x.md", 1, 0, "go-check directive indent differs from its Go fence"}}},
		{"bad_directive", "<!-- go-check func() -->\n```go\nx\n```\n", []docErr{
			{"x.md", 1, 0, "malformed go-check directive"},
			{"x.md", 2, 0, "Go fence without a go-check directive"},
		}},
		{"comment_open_at_eof", "<!-- a note\n```go\nx\n```\n", []docErr{{"x.md", 1, 0, "HTML comment not closed"}}},
		{"tilde_go", "~~~go\nx\n~~~\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: ~~~go"}}},
		{"four_ticks_go", "````go\nx\n````\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: ````go"}}},
		{"upper_Go", "```Go\nx\n```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: ```Go"}}},
		{"golang", "```golang\nx\n```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: ```golang"}}},
		{"go_title", "```go title\nx\n```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: ```go title"}}},
		{"quote_go", "> ```go\n> x\n> ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: > ```go"}}},
		{"quote_nested", "> > ```go\n> > x\n> > ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: > > ```go"}}},
		{"quote_tight", ">> ```go\n>> x\n>> ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: >> ```go"}}},
		{"quote_indented_code", ">     ```bash\n> ```go\n> x\n> ```\n", []docErr{{"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"go_tab_title", "```go\ttitle\nx\n```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: ```go\ttitle"}}},
		{"list_marker_go", "- ```go\n  x\n  ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: - ```go"}}},
		{"quote_directive", "> <!-- go-check: func() -->\n> ```go\n> x\n> ```\n", []docErr{{"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"quote_bad_directive", "> <!-- go-check func() -->\n", nil},
		{"list_marker_star", "* ```go\n  x\n  ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: * ```go"}}},
		{"list_marker_plus", "+ ```go\n  x\n  ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: + ```go"}}},
		{"list_marker_ordered", "1. ```go\n   x\n   ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: 1. ```go"}}},
		{"list_marker_paren", "1) ```go\n   x\n   ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: 1) ```go"}}},
		{"list_quote_go", "- > ```go\n  > x := nope\n  > ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: - > ```go"}}},
		{"nested_list_go", "- - ```go\n    x := 1\n    ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: - - ```go"}}},
		{"quote_tab_go", "> \t```go\n> x\n> ```\n", []docErr{{"x.md", 1, 0, "unsupported Go fence form: > \t```go"}}},
		{"quote_tab_code", ">\t  ```bash\n> ```go\n> x\n> ```\n", []docErr{{"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"nested_list_outer_go", "10. Outer\n    - Inner\n\n    ```go\n    _ = nope\n    ```\n", []docErr{{"x.md", 4, 0, "unsupported Go fence form: ```go"}}},
		{"quoted_list_go", "> - Item\n>\n>     ```go\n>     _ = nope\n>     ```\n", []docErr{{"x.md", 3, 0, "unsupported Go fence form: >     ```go"}}},
		{"list_quote_outdent", "- > ```bash\n> ```go\n> _ = nope\n> ```\n", []docErr{{"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"list_comment_outdent", "- Item\n\n  <!-- Note\n\n```go\n_ = nope\n```\n\n-->\n", []docErr{{"x.md", 5, 0, "Go fence without a go-check directive"}}},
		{"list_para_closer", "1. Run:\n   ```bash\n   make\n   ```\nThen text.\n\n   ```bash\n   echo\n```\n\n" + d + "```go\nx := nope\n```\n",
			[]docErr{{"x.md", 9, 0, "fence closer is less indented than its list item"}}},
		{"list_lazy_closer", "- item\nlazy\n\n  ```bash\n  echo\n```\n\n```go\nx := 1\n```\n", []docErr{
			{"x.md", 6, 0, "fence closer is less indented than its list item"},
			{"x.md", 8, 0, "Go fence without a go-check directive"},
		}},
		{"thematic_break_code", "* * *\n\n    ```go\n    _ = nope\n    ```\n", []docErr{{"x.md", 3, 0, "unsupported Go fence form: ```go"}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			_, errs := extractBlocks("x.md", []byte(row.src))
			assert.Equal(t, row.want, errs)
		})
	}
}

// docShape is the part of a docBlock the fence rows compare.
type docShape struct {
	Fence, First int
	Mode         string
	Lines        []string
}

func docShapes(blocks []docBlock) []docShape {
	var out []docShape
	for _, b := range blocks {
		out = append(out, docShape{b.Fence, b.First, b.Mode, b.Lines})
	}
	return out
}

func TestDocGoBlocksFences(t *testing.T) {
	const goBlock = "<!-- go-check: func() -->\n```go\nx := 1\n```\n"
	at := func(fence int) []docShape { return []docShape{{fence, fence + 1, "func", []string{"x := 1"}}} }
	rows := []struct {
		name, src string
		want      []docShape
	}{
		{"go_in_bash", "```bash\n<!-- go-check: func() -->\n```go\n```\n\n" + goBlock, at(7)},
		{"quote_in_bash", "```bash\n> ```go\n```\n\n" + goBlock, at(6)},
		{"quote_bash_quoted", "> ```bash\n> ```go\n> ```\n\n" + goBlock, at(6)},
		{"inline_ticks_line", "```go`x`\n\n" + goBlock, at(4)},
		{"go_in_four_ticks", "````text\n```go\n````\n\n" + goBlock, at(6)},
		{"go_in_tilde", "~~~\n```go\n~~~\n\n" + goBlock, at(6)},
		{"ticks_in_tilde", "~~~\n```\n" + goBlock + "~~~\n\n" + goBlock, at(10)},
		{"short_in_four", "````\n```\n" + goBlock + "````\n\n" + goBlock, at(10)},
		{"go_in_comment", "<!--\n```go\nx\n```\n-->\n\n" + goBlock, at(8)},
		{"midline_comment", "Text with `<!--` in it.\n\n" + goBlock, at(4)},
		{"closer_trailing_space", "<!-- go-check: func() -->\n```go\nx := 1\n```  \n\nafter\n", at(2)},
		{"quote_comment", "> <!--\n> ```go\n> -->\n\n" + goBlock, at(6)},
		{"quote_comment_unclosed", "> <!--\n\n" + goBlock, at(4)},
		{"quote_ends_at_blank", "> ```bash\n> echo\n\n" + goBlock, at(5)},
		{"quote_ticks_in_bash", "```bash\n> ```\n```\n\n" + goBlock, at(6)},
		{"list_marker_bash", "- ```bash\n  echo\n  ```\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []docShape{{6, 7, "func", []string{"  x := 1"}}}},
		{"quote_nested_spaced_bash", ">  > ```bash\n>  > ```go\n>  > ```\n\n" + goBlock, at(6)},
		{"quote_nested_bash", "> > ```bash\n> > ```go\n> > ```\n\n" + goBlock, at(6)},
		{"quote_tight_bash", ">> ```bash\n>> ```go\n>> ```\n\n" + goBlock, at(6)},
		{"indent4_closer_top", "```markdown\n1. Step\n    ```go\n    code\n    ```\n```\n\n" + goBlock, at(9)},
		{"indent_closer_list", "1. Step\n\n   ```bash\n   echo\n       ```\n   ```\n\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n",
			[]docShape{{9, 10, "func", []string{"   x := 1"}}}},
		{"root_indent_bash", "    ```bash\n\n" + goBlock, at(4)},
		{"list_outdent", "- ```bash\n  echo\n\n" + goBlock, at(5)},
		{"nested_list_bash", "- - ```bash\n    echo\n    ```\n\n" + goBlock, at(6)},
		{"list_ended_fence", "- item\n\nafter\n\n  ```bash\n  echo\n```\n\n" + goBlock, at(10)},
		{"list_then_fence", "- a\n```bash\nx\n```\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []docShape{{6, 7, "func", []string{"  x := 1"}}}},
		{"list_fence_outdent", "- item\n\n  ```bash\n  echo\n\n" + goBlock, at(7)},
		{"list_item", "- item\n\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", []docShape{{4, 5, "func", []string{"   x := 1"}}}},
		{"list_heading_fence", "- item\n# Title\n  ```bash\n  echo\n```\n\n" + goBlock, at(8)},
		{"list_hr_fence", "- item\n***\n  ```bash\n  echo\n```\n\n" + goBlock, at(8)},
		{"list_heading_indented", "- item\n# Title\n    ```text\n  <!-- go-check: func() -->\n  ```go\n  x := nope\n  ```\n",
			[]docShape{{5, 6, "func", []string{"  x := nope"}}}},
		{"ordered_marker_width", "1. Step\n\n   ```bash\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []docShape{{5, 6, "func", []string{"  x := 1"}}}},
		{"quote_list_no_track", "> - q\n\n  ```bash\n  echo\n```\n\n" + goBlock, at(8)},
		{"space_only_blank", "- a\n\n  ```bash\n \n  echo\n  ```\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n",
			[]docShape{{9, 10, "func", []string{"  x := 1"}}}},
		{"ordered_two_digits", "10. Step\n\n    ```bash\n    echo\n    ```\n\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n",
			[]docShape{{8, 9, "func", []string{"    x := 1"}}}},
		{"comment_end_midline", "<!-- a\n--> text\n\n" + goBlock, at(5)},
		{"comment_after_item", "- item\n<!-- c\n```go\nx\n```\n-->\n\n" + goBlock, at(9)},
		{"break_in_item", "10. a\n\n    ***\n\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", []docShape{{6, 7, "func", []string{"    x := 1"}}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			blocks, errs := extractBlocks("x.md", []byte(row.src))
			assert.Empty(t, errs)
			assert.Equal(t, row.want, docShapes(blocks))
		})
	}
}

// TestDocGoBlocksSigCol checks the signature and its column taken from the raw directive line (B-168).
func TestDocGoBlocksSigCol(t *testing.T) {
	block := func(dirLine, indent string) string {
		return dirLine + "\n" + indent + "```go\n" + indent + "x := 1\n" + indent + "```\n"
	}
	rows := []struct {
		name, md, sig string
		col           int
	}{
		{"top", block("<!-- go-check: func() -->", ""), "()", 20},
		{"results", block("<!-- go-check: func(a int) (string, error) -->", ""), "(a int) (string, error)", 20},
		{"list_item", "- item\n\n" + block("   <!-- go-check: func() -->", "   "), "()", 23},
		{"tab_list_item", "-\titem\n\n" + block("\t<!-- go-check: func(a int) -->", "\t"), "(a int)", 21},
		{"tab_in_sig", block("<!-- go-check: func(a\tint) -->", ""), "(a\tint)", 20},
		{"trailing_tab", block("<!-- go-check: func() int\t-->", ""), "() int", 20},
		{"tab_in_comment", block("<!-- go-check: func(x /*line\tq.md:0*/ int) -->", ""), "(x /*line\tq.md:0*/ int)", 20},
		{"sig_bad_line_dir", block("<!-- go-check: func(x /*line q.md:0*/ int) -->", ""), "(x /*line q.md:0*/ int)", 20},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			blocks, errs := extractBlocks("x.md", []byte(row.md))
			require.Empty(t, errs)
			require.Len(t, blocks, 1)
			assert.Equal(t, "func", blocks[0].Mode)
			assert.Equal(t, row.sig, blocks[0].Sig)
			assert.Equal(t, row.col, blocks[0].SigCol)
		})
	}
}

// TestDocGoBlocksLineDirective checks which comments count as line directives,
// under go1.27.4's compiler rule (B-168).
func TestDocGoBlocksLineDirective(t *testing.T) {
	const pre = "line directive in a Go block is not supported: "
	at := func(line, col int, raw string) docErr { return docErr{"x.md", line, col, pre + strconv.Quote(raw)} }
	rows := []struct {
		name      string
		line, col int
		src       string
		want      []docErr
	}{
		{"col1", 10, 1, "//line x.md:1", []docErr{at(10, 1, "//line x.md:1")}},
		{"no_name", 10, 1, "//line :5", []docErr{at(10, 1, "//line :5")}},
		{"second_line", 10, 1, "x := 1\n//line a:1", []docErr{at(11, 1, "//line a:1")}},
		{"mid_block", 10, 1, "é := /*line x:1:1*/ 1", []docErr{at(10, 7, "/*line x:1:1*/")}},
		{"multiline_block", 10, 1, "a := /*line q:9\n:3*/ 1", []docErr{at(10, 6, "/*line q:9\n:3*/")}},
		{"bad_number", 10, 1, "//line x:y", []docErr{at(10, 1, "//line x:y")}},
		{"trailing_cr", 10, 1, "//line x:1\r", []docErr{at(10, 1, "//line x:1")}},
		{"two_and_adjusted", 10, 1, "//line x.md:100\nx := 1\ny := /*line z:1:1*/ 2", []docErr{at(10, 1, "//line x.md:100"), at(12, 6, "/*line z:1:1*/")}},
		{"after_bad_token", 10, 1, "x := \"open\n//line a:1", []docErr{at(11, 1, "//line a:1")}},
		{"sig_base", 3, 20, "(a /*line s.md:1:1*/ int)", []docErr{at(3, 23, "/*line s.md:1:1*/")}},
		{"indented", 10, 1, "  //line x:1", nil},
		{"tab_indented", 10, 1, "\t//line x:1", nil},
		{"code_before", 10, 1, "x := 1 //line x:1", nil},
		{"line_nocolon", 10, 1, "//line nocolon", nil},
		{"block_nocolon", 10, 1, "/*line nocolon*/ /* note: not a directive */", nil},
		{"space_before_line", 10, 1, "// line x:1", nil},
		{"line_nospace", 10, 1, "//linex:1", nil},
		{"block_nospace", 10, 1, "/*linex:1*/", nil},
		{"line_tab", 10, 1, "//line\tx:1", nil},
		{"block_tab", 10, 1, "/*line\tx:1*/", nil},
		{"line_inner_cr", 10, 1, "//li\rne x:40", nil},
		{"block_inner_cr", 10, 1, "/*li\rne x:52:2*/", nil},
		{"unclosed", 10, 1, "/*line x:1:1", nil},
		{"slash_opener", 10, 1, "x := 1 /*/ ordinary comment */", nil},
		{"slash_opener_unclosed", 10, 1, "x := 1 /*/ not closed", nil},
		{"slash_opener_dir", 10, 1, "x := /*/line x:1*/ /*line y:2*/ 1", []docErr{at(10, 20, "/*line y:2*/")}},
		{"raw_string", 10, 1, "s := `\n//line x:1\n`", nil},
		{"plain_comment", 10, 1, "// note: a colon", nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, docLineDirectives("x.md", row.line, row.col, row.src))
		})
	}
}

func TestDocGoBlocksCRLF(t *testing.T) {
	t.Run("same_blocks", func(t *testing.T) {
		const lf = "- item\n\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n"
		b1, e1 := extractBlocks("x.md", []byte(lf))
		b2, e2 := extractBlocks("x.md", []byte(strings.ReplaceAll(lf, "\n", "\r\n")))
		assert.Empty(t, e1)
		assert.Empty(t, e2)
		require.Len(t, b1, 1)
		assert.Equal(t, b1, b2)
	})
}

// --- U4: generate ---

func TestDocGoBlocksGenerate(t *testing.T) {
	block := func(directive, body string) string {
		return "<!-- go-check: " + directive + " -->\n```go\n" + body + "```\n"
	}
	const head = "package docblk\n"
	const fn = "//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() {\n//line /r/x.md:3:1\n"
	rows := []struct {
		name, md, want string
	}{
		{"func_wrapper", block("func(ctx context.Context) error", "import \"errors\"\n\n_ = ctx\nreturn errors.New(\"x\")\n"),
			head + "import (\n\tdocp_context \"context\"\n)\n//line /r/x.md:3:1\nimport \"errors\"\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/(ctx docp_context/*line :1:32*/.Context) error {\n//line /r/x.md:4:1\n\n_ = ctx\nreturn errors.New(\"x\")\n}\n"},
		{"use_define", block("func()", "msg, err := f()\n"),
			head + fn + "msg, err := f(); _, _ = msg, err /*line :3:16*/\n}\n"},
		{"use_blank", block("func()", "_, err := f()\n"),
			head + fn + "_, err := f(); _ = err /*line :3:14*/\n}\n"},
		{"use_var", block("func()", "var a, b = f()\n"),
			head + fn + "var a, b = f(); _, _ = a, b /*line :3:15*/\n}\n"},
		{"use_blank_var", block("func()", "var _ = f()\n"),
			head + fn + "var _ = f()\n}\n"},
		{"use_return", block("func() int", "x := 1; return x\n"),
			head + "//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() int {\n//line /r/x.md:3:1\nx := 1; _ = x /*line :3:7*/; return x\n}\n"},
		{"use_same_line", block("func()", "x := 1; _ = missing\n"),
			head + fn + "x := 1; _ = x /*line :3:7*/; _ = missing\n}\n"},
		{"use_multiline", block("func()", "msg, err := f(\n\t1,\n)\n"),
			head + fn + "msg, err := f(\n\t1,\n); _, _ = msg, err /*line :5:2*/\n}\n"},
		{"no_use_nested", block("func()", "if true {\n\tx := 1\n}\nselect {\ncase x := <-ch:\n}\n_ = func() {\n\ty := 2\n}\n"),
			head + fn + "if true {\n\tx := 1\n}\nselect {\ncase x := <-ch:\n}\n_ = func() {\n\ty := 2\n}\n}\n"},
		{"parse_error_passthrough", block("func(a, b int)", "x := time.Second\n_ = T{...}\n"),
			head + "//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/(a,\n/*line :1:23*/ b int) {\n//line /r/x.md:3:1\nx := time.Second\n_ = T{...}\n}\n"},
		{"file_verbatim", block("file", "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println() }\n"),
			"//line /r/x.md:3:1\npackage main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println() }\n"},
		{"plain_imports", block("func()", "_ = time.Second\n_ = fmt.Sprint()\n"),
			head + "import (\n\t\"fmt\"\n\t\"time\"\n)\n" + fn + "_ = time.Second\n_ = fmt.Sprint()\n}\n"},
		{"scope_after_if", block("func()", "if time := 1; time > 0 {\n}\n_ = time.Second\n"),
			head + "import (\n\t\"time\"\n)\n" + fn + "if time := 1; time > 0 {\n}\n_ = time.Second\n}\n"},
		{"shadow_local", block("func()", "log := slog.Default(); log.Info(\"x\")\n"),
			head + "import (\n\t\"log/slog\"\n)\n" + fn + "log := slog.Default(); _ = log /*line :3:22*/; log.Info(\"x\")\n}\n"},
		{"type_switch_case", block("func(x any)", "switch time := x.(type) {\ncase time.Duration:\n\t_ = time\n}\n"),
			head + "import (\n\t\"time\"\n)\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/(x any) {\n//line /r/x.md:3:1\nswitch time := x.(type) {\ncase time.Duration:\n\t_ = time\n}\n}\n"},
		{"alias_params", block("func(client *sender.Client)", "import \"github.com/prilive-com/galigo/tg\"\n\n_ = tg.ParseModeHTML\n_ = sender.SendMessageRequest{}\n"),
			head + "import (\n\tdocp_sender \"github.com/prilive-com/galigo/sender\"\n)\n//line /r/x.md:3:1\nimport \"github.com/prilive-com/galigo/tg\"\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/(client *docp_sender/*line :1:35*/.Client) {\n//line /r/x.md:4:1\n\n_ = tg.ParseModeHTML\n_ = sender.SendMessageRequest{}\n}\n"},
		{"alias_results", block("func() *sender.Client", "import \"fmt\"\n\n_ = fmt.Sprint()\nreturn nil\n"),
			head + "import (\n\tdocp_sender \"github.com/prilive-com/galigo/sender\"\n)\n//line /r/x.md:3:1\nimport \"fmt\"\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() *docp_sender/*line :1:30*/.Client {\n//line /r/x.md:4:1\n\n_ = fmt.Sprint()\nreturn nil\n}\n"},
		{"alias_unique", block("func(client *sender.Client)", "import \"fmt\"\n\ndocp_sender := fmt.Sprint(client)\n"),
			head + "import (\n\tdocp_sender1 \"github.com/prilive-com/galigo/sender\"\n)\n//line /r/x.md:3:1\nimport \"fmt\"\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/(client *docp_sender1/*line :1:35*/.Client) {\n//line /r/x.md:4:1\n\ndocp_sender := fmt.Sprint(client); _ = docp_sender /*line :5:34*/\n}\n"},
		{"import_comment_closer", block("func()", "import (\n\t\"fmt\"\n) // fmt\n\n_ = fmt.Sprint()\n"),
			head + "//line /r/x.md:3:1\nimport (\n\t\"fmt\"\n) // fmt\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() {\n//line /r/x.md:6:1\n\n_ = fmt.Sprint()\n}\n"},
		{"import_two_decls", block("func()", "import \"fmt\"\nimport \"os\"\n\n_ = fmt.Sprint(os.Args)\n"),
			head + "//line /r/x.md:3:1\nimport \"fmt\"\nimport \"os\"\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() {\n//line /r/x.md:5:1\n\n_ = fmt.Sprint(os.Args)\n}\n"},
		{"import_same_line", block("func()", "import \"fmt\"; _ = fmt.Sprint(1)\n"),
			head + fn + "import \"fmt\"; _ = fmt.Sprint(1)\n}\n"},
		{"import_block_comment", block("func()", "import \"fmt\" /* a\nb */\n_ = fmt.Sprint()\n"),
			head + fn + "import \"fmt\" /* a\nb */\n_ = fmt.Sprint()\n}\n"},
		{"import_line_directive", block("func()", "//line demo.go:100\nimport \"fmt\"\n\n_ = fmt.Sprint()\n"),
			head + "//line /r/x.md:3:1\n//line demo.go:100\nimport \"fmt\"\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() {\n//line /r/x.md:5:1\n\n_ = fmt.Sprint()\n}\n"},
		{"import_empty_group", block("func()", "import ()\n\n_ = errors.New(\"x\")\n"),
			head + "//line /r/x.md:3:1\nimport ()\n//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/() {\n//line /r/x.md:4:1\n\n_ = errors.New(\"x\")\n}\n"},
		{"import_not_leading", block("func()", "_ = 1\nimport \"fmt\"\n"),
			head + fn + "_ = 1\nimport \"fmt\"\n}\n"},
		{"comma_break_tokens", block("func(a int /* , */, b struct{ X int `json:\"b,omitempty\"` }) (int, error)", "return 0, nil\n"),
			head + "//line /r/x.md:1:1\nfunc docBlock00/*line :1:20*/(a int /* , */,\n/*line :1:35*/ b struct{ X int `json:\"b,omitempty\"` }) (int,\n/*line :1:81*/ error) {\n//line /r/x.md:3:1\nreturn 0, nil\n}\n"},
		{"names_in_comments", block("func()", "// time.Second in a comment\n_ = \"fmt.Sprint\"\n"),
			head + fn + "// time.Second in a comment\n_ = \"fmt.Sprint\"\n}\n"},
	}
	gen := func(t *testing.T, md string) string {
		t.Helper()
		blocks, errs := extractBlocks("x.md", []byte(md))
		require.Empty(t, errs)
		require.Len(t, blocks, 1)
		blocks[0].Abs = "/r/x.md"
		src, err := generate(blocks[0], 0)
		require.NoError(t, err)
		return src
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, gen(t, row.md))
		})
	}
	t.Run("decls_file_no_use", func(t *testing.T) {
		const decls = "var x = 1\n\nfunc f() {\n\ty := 2\n}\n"
		assert.Equal(t, head+"//line /r/x.md:3:1\n"+decls, gen(t, block("decls", decls)))
		assert.Equal(t, "//line /r/x.md:3:1\npackage p\n\nvar x = 1\n", gen(t, block("file", "package p\n\nvar x = 1\n")))
	})
	t.Run("stray_brace", func(t *testing.T) {
		for _, body := range []string{"}\nfunc helper() {\n", "}\ntype T struct {\n", "}\ntype T struct{}\nfunc (T) docBlock00() {\n"} {
			blocks, errs := extractBlocks("x.md", []byte(block("func()", body)))
			require.Empty(t, errs)
			require.Len(t, blocks, 1)
			blocks[0].Abs = "/r/x.md"
			var err error
			require.NotPanics(t, func() { _, err = generate(blocks[0], 0) }, body)
			assert.EqualError(t, err, "block is not a function body: its braces do not match the wrapper", body)
		}
	})
}

// --- U5: parseBuild ---

func TestDocGoBlocksParse(t *testing.T) {
	var blocks []docBlock
	for k := range 8 {
		blocks = append(blocks, docBlock{File: "README.md", Fence: 10 * (k + 1)})
	}
	blocks[7].File = "docs/x.md"
	const grp = "# github.com/prilive-com/galigo/docsnippetchk/"
	const mod = "github.com/prilive-com/galigo/docsnippetchk/"
	raw := func(rc int, out string) docErr {
		return docErr{docOutput, 0, 0, fmt.Sprintf("go build output not attributed (exit %d):\n%s", rc, out)}
	}
	note := docErr{docOutput, 0, 0, docNote}
	const unknownG = "# github.com/prilive-com/galigo/sender\nsender/x.go:1:1: oops\n" + grp + "b00\n./README.md:12:1: msg\n"
	const loadCycle = "package " + mod + "b02\n\timports " + mod + "b03\n\timports " + mod + "b02: import cycle not allowed\n"
	const sortTail = "docs/x.md:5:1: load\n"
	rows := []struct {
		name, root, out string
		rc              int
		want            []docErr
	}{
		{"col", "/r", grp + "b00\n./README.md:12:1: msg\n", 1, []docErr{{"README.md", 12, 1, "msg"}}},
		{"no_col", "/r", grp + "b00\n./README.md:12: msg\n", 1, []docErr{{"README.md", 12, 0, "msg"}}},
		{"no_dot", "/r", grp + "b00\nREADME.md:12:1: msg\n", 1, []docErr{{"README.md", 12, 1, "msg"}}},
		{"drive_slash", "C:/r", grp + "b00\nC:/r/README.md:12:3: msg\n", 1, []docErr{{"README.md", 12, 3, "msg"}}},
		{"md_backslash", "C:/r", grp + "b00\nC:\\r\\README.md:12:3: msg\n", 1, []docErr{{"README.md", 12, 3, "msg"}}},
		{"temp_path", "/r", grp + "b03\n../ov/b03.go:4:20: undefined: x\n", 1, []docErr{{"README.md", 40, 0, "undefined: x"}}},
		{"temp_path_windows", "C:/r", grp + "b03\nC:\\Users\\x\\Temp\\T\\001\\b03.go:4:20: undefined: x\n", 1, []docErr{{"README.md", 40, 0, "undefined: x"}}},
		{"virtual_ungrouped", "/r", "docsnippetchk/b06/s.go:2:8: cannot find module providing package x\n", 1,
			[]docErr{{"README.md", 70, 0, "cannot find module providing package x"}, note}},
		{"virtual_backslash_ungrouped", "C:/r", "docsnippetchk\\b06\\s.go:2:8: cannot find module providing package x\n", 1,
			[]docErr{{"README.md", 70, 0, "cannot find module providing package x"}, note}},
		{"no_path_line", "/r", grp + "b04\nruntime.main_main·f: function main is undeclared in the main package\n", 1,
			[]docErr{{"README.md", 50, 0, "runtime.main_main·f: function main is undeclared in the main package"}}},
		{"continuation", "/r", grp + "b00\n./README.md:12:5: cannot use x\n\thave (int)\n\twant (string)\n", 1,
			[]docErr{{"README.md", 12, 5, "cannot use x\n\thave (int)\n\twant (string)"}}},
		{"load_md", "/r", "docs/x.md:10:8: cannot find module providing package example.invalid/nope: import lookup disabled by -mod=readonly\n", 1,
			[]docErr{{"docs/x.md", 10, 8, "cannot find module providing package example.invalid/nope: import lookup disabled by -mod=readonly"}, note}},
		{"load_package", "/r", "package " + mod + "b02: build constraints exclude all Go files in /r/docsnippetchk/b02\n", 1,
			[]docErr{{"README.md", 30, 0, "package " + mod + "b02: build constraints exclude all Go files in /r/docsnippetchk/b02"}, note}},
		{"load_cycle", "/r", loadCycle, 1, []docErr{{"README.md", 30, 0, strings.TrimSuffix(loadCycle, "\n")}, note}},
		{"unknown_grouped", "/r", unknownG, 1, []docErr{{"README.md", 12, 1, "msg"}, raw(1, unknownG)}},
		{"unknown_ungrouped", "/r", "go: something odd\n", 1, []docErr{raw(1, "go: something odd\n"), note}},
		{"rc1_empty", "/r", "", 1, []docErr{raw(1, "")}},
		{"rc0_error", "/r", grp + "b00\n./README.md:12:1: msg\n", 0, []docErr{{"README.md", 12, 1, "msg"}}},
		{"unused_only", "/r", grp + "b00\n./README.md:12:2: declared and not used: x\n" + grp + "b01\n./README.md:22:2: declared and not used: x\n", 1,
			[]docErr{{"README.md", 12, 2, "declared and not used: x"}, {"README.md", 22, 2, "declared and not used: x"}}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			assert.Equal(t, row.want, parseBuild(row.out, row.rc, row.root, blocks))
		})
	}
	t.Run("sorted", func(t *testing.T) {
		g0 := grp + "b00\n./README.md:12:5: a2\n./README.md:12:2: a1\n"
		g1 := grp + "b01\n./README.md:22:3: b\n"
		g2 := grp + "b02\n./README.md:32:1: c\n"
		want := []docErr{
			{"README.md", 12, 2, "a1"}, {"README.md", 12, 5, "a2"}, {"README.md", 22, 3, "b"}, {"README.md", 32, 1, "c"},
			{"docs/x.md", 5, 1, "load"}, note,
		}
		assert.Equal(t, want, parseBuild(sortTail+g1+g0+g2, 1, "/r", blocks))
		assert.Equal(t, want, parseBuild(sortTail+g2+g0+g1, 1, "/r", blocks))
	})
}

// --- U6, U7, U8 ---

func TestDocGoBlocksEnv(t *testing.T) {
	t.Run("override", func(t *testing.T) {
		base := []string{"PATH=/bin", "GOFLAGS=-n", "GOWORK=/x/go.work", "GOTOOLCHAIN=go1.27.4", "HOME=/h"}
		assert.Equal(t, []string{"PATH=/bin", "HOME=/h", "GOFLAGS=-mod=readonly -buildvcs=false", "GOWORK=off", "GOTOOLCHAIN=local"}, childEnv(base))
	})
}

func TestDocGoBlocksVirtual(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "docsnippetchk"), 0o700))
		assert.Error(t, checkVirtualAbsent(dir))
	})
	t.Run("absent", func(t *testing.T) {
		assert.NoError(t, checkVirtualAbsent(t.TempDir()))
	})
}

type docFakeTB struct{ fatal, skip int }

func (f *docFakeTB) Fatalf(string, ...any) { f.fatal++ }
func (f *docFakeTB) Skipf(string, ...any)  { f.skip++ }

func TestDocGoBlocksRequireGo(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		var tb docFakeTB
		got := requireGo(&tb, func(string) (string, error) { return "", exec.ErrNotFound })
		assert.Equal(t, docFakeTB{fatal: 1}, tb)
		assert.Empty(t, got)
	})
	t.Run("found", func(t *testing.T) {
		var tb docFakeTB
		got := requireGo(&tb, func(string) (string, error) { return "/usr/bin/go", nil })
		assert.Equal(t, docFakeTB{}, tb)
		assert.Equal(t, "/usr/bin/go", got)
	})
}

// --- the checker ---

// docBlock is one fenced go block found in a Markdown file.
type docBlock struct {
	File    string   // Markdown path, slash form, relative to the repo root
	Abs     string   // absolute Markdown path, slash form, for //line (set by the caller)
	Ordinal int      // 1-based number of the Go block in File
	DirLine int      // line of the directive (0 = none)
	Fence   int      // line of the opening fence
	First   int      // line of the first content line
	Mode    string   // "file", "decls", "func" or "skip"; "" without a valid directive
	Sig     string   // for "func": the signature after "func"
	SigCol  int      // for "func": byte column of "(" in the directive line (B-168)
	Reason  string   // for "skip"
	Lines   []string // content lines as written
}

// docErr is one report: a checker error or a compiler message at its Markdown place.
type docErr struct {
	File      string
	Line, Col int // Col 0 = none printed
	Msg       string
}

// genFile is one generated Go file; Dir is its virtual package directory (bNN).
type genFile struct{ Dir, Src string }

// docOutput is the place of a report that names no Markdown line.
const docOutput = "<go build output>"

var docDirectiveRE = regexp.MustCompile(`^<!-- go-check: (.*) -->$`)

// docFence returns the fence character, run length and info string of an
// opener line (text after indent and quote markers), or ok false.
func docFence(text string) (ch byte, n int, info string, ok bool) {
	text = docTrimIndent(text)
	if text == "" || (text[0] != '`' && text[0] != '~') {
		return 0, 0, "", false
	}
	ch = text[0]
	for n < len(text) && text[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, "", false
	}
	info = strings.TrimSpace(text[n:])
	if ch == '`' && strings.Contains(info, "`") {
		return 0, 0, "", false
	}
	return ch, n, info, true
}

// docExpandTabs replaces each tab with spaces up to the next tab stop of 4
// (CommonMark 2.2). Only the copy used to find fences is expanded.
func docExpandTabs(s string) string {
	if !strings.Contains(s, "\t") {
		return s
	}
	var b strings.Builder
	for _, c := range []byte(s) {
		if c == '\t' {
			b.WriteString("    "[b.Len()%4:])
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// docTrimIndent removes up to 3 leading spaces (CommonMark: 4 start indented code).
func docTrimIndent(s string) string {
	i := 0
	for i < 3 && i < len(s) && s[i] == ' ' {
		i++
	}
	return s[i:]
}

// docQuote removes the indent and up to limit block-quote markers (all for limit < 0).
// A nested marker may have up to 3 spaces before it; each marker takes one optional
// space after it, and the text keeps any further indent (CommonMark 5.1). The
// caller expands tabs first.
func docQuote(line string, limit int) (depth int, text string) {
	text = strings.TrimLeft(line, " \t")
	for limit < 0 || depth < limit {
		rest := text
		if depth > 0 {
			rest = docTrimIndent(text)
		}
		if !strings.HasPrefix(rest, ">") {
			break
		}
		depth++
		text = rest[1:]
		text = strings.TrimPrefix(text, " ")
	}
	return depth, text
}

// docListRE matches a list marker and the spaces after it (CommonMark 5.2).
var docListRE = regexp.MustCompile(`^(?:[-+*]|\d{1,9}[.)])[ \t]+`)

// docHTMLRE matches the start of an HTML block other than a comment (CommonMark 4.6 kinds 1, 3-7),
// wider than the spec and cmark 0.31.2: any tag name, any line rest, "<![" in any case.
var docHTMLRE = regexp.MustCompile(`^<(?:/?[A-Za-z][A-Za-z0-9-]*(?:[ \t\v\f/>]|$)|\?|!(?:[A-Za-z]|\[))`)

// docBody removes spaces, block-quote markers and list markers at any indent.
func docBody(s string) string {
	for {
		s = strings.TrimLeft(s, " ")
		if strings.HasPrefix(s, ">") {
			s = s[1:]
			continue
		}
		if m := docListRE.FindString(s); m != "" {
			s = s[len(m):]
			continue
		}
		return s
	}
}

// docHeadingRE matches an ATX heading and docBreakRE a thematic break (CommonMark 4.1, 4.2).
var (
	docHeadingRE = regexp.MustCompile(`^#{1,6}(?:[ \t]|$)`)
	docBreakRE   = regexp.MustCompile(`^(?:(?:\*[ \t]*){3,}|(?:-[ \t]*){3,}|(?:_[ \t]*){3,})$`)
)

func docGoish(info string) bool {
	fields := strings.Fields(info)
	if len(fields) == 0 {
		return false
	}
	word := strings.ToLower(fields[0])
	return word == "go" || word == "golang"
}

// docMode parses a directive's MODE text; line is the raw directive line.
func docMode(b *docBlock, mode, line string) string {
	switch {
	case mode == "file" || mode == "decls":
		b.Mode = mode
	case mode == "skip" || strings.HasPrefix(mode, "skip "):
		b.Reason = strings.TrimSpace(strings.TrimPrefix(mode, "skip"))
		if b.Reason == "" {
			return "go-check skip needs a reason"
		}
		b.Mode = "skip"
	case strings.HasPrefix(mode, "func("):
		// The signature as written: only blanks and "<!-- go-check:" stand before
		// its "(", and the compiler counts bytes, so a tab stays a tab (B-168).
		at := strings.IndexByte(line, '(')
		sig := strings.TrimRight(line[at:strings.LastIndex(line, "-->")], " \t")
		// A line directive is reported at its place by runDocGroup; a parse
		// error (a bad line number) would hide it.
		if len(docLineDirectives("", 1, at+1, sig)) == 0 {
			if e, err := parser.ParseExpr("func" + sig); err != nil {
				return "go-check func signature does not parse: " + mode
			} else if _, ok := e.(*ast.FuncType); !ok {
				return "go-check func signature does not parse: " + mode
			}
		}
		b.Mode, b.Sig, b.SigCol = "func", sig, at+1
	default:
		return fmt.Sprintf("unknown go-check mode %q", mode)
	}
	return ""
}

// extractBlocks finds the go blocks of one Markdown file (PLAN.md §4, Markdown rules).
func extractBlocks(name string, src []byte) ([]docBlock, []docErr) {
	var blocks []docBlock
	var errs []docErr
	fail := func(line int, msg string) { errs = append(errs, docErr{File: name, Line: line, Msg: msg}) }
	type fence struct {
		ch           byte
		n, depth, at int
		col          int       // at depth 0: the column of its container (a list item), 0 at top level
		base         int       // the base column of its opening line, or its list item's column
		block        *docBlock // nil for a fence that is not a Go block
	}
	type directive struct {
		line   int
		indent string
		block  docBlock
		ok     bool
	}
	type htmlComment struct{ line, depth, col int } // col: as fence.col
	var open *fence
	var dir *directive
	var comment *htmlComment // an open HTML comment
	listCol := -1            // content column of the open list item at depth 0 (-1 = none)
	listInd := 0             // the indent of that item's marker
	quoteList := false       // a list marker was seen in the current block quote
	listUnsure := false      // the reader cannot tell where that item ends, so a fence or comment in it is loud
	prevBlank := false
	ordinal := 0
	lines := strings.Split(string(src), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	endLF := len(src) > 0 && src[len(src)-1] == '\n'
	for i, line := range lines {
		ln := i + 1
		if i < len(lines)-1 || endLF {
			line = strings.TrimSuffix(line, "\r") // CRLF; a lone CR stays and is reported
		}
		if strings.Contains(line, "\r") || ln == 1 && strings.HasPrefix(line, "\ufeff") {
			fail(ln, "unsupported byte order mark or carriage return") // CommonMark 2.1; cmark skips a BOM
		}
		x := docExpandTabs(line) // the copy used to find fences and markers
		depth, text := docQuote(x, -1)
		ind := len(x) - len(strings.TrimLeft(x, " ")) // indent at depth 0
		blank, wasBlank := strings.Trim(x, " ") == "", prevBlank
		prevBlank = blank
		if !blank && ind < listCol && strings.TrimSpace(x) == "" {
			listUnsure = true // a U+00A0, \v, \f or U+0085 line is text (CommonMark 4.9): it may end an item that has no lazy paragraph
		}
		if blank {
			quoteList = false // a blank line (spaces only, CommonMark 4.9) ends the block quote, and its lists
		}
		base := 0 // the column a first ">" or a comment is measured from
		if listCol >= 0 && ind >= listCol {
			base = listCol
		}
		if comment != nil {
			d := depth
			if ind-comment.col > 3 {
				d = 0 // a first ">" 4 or more columns in is not a marker (CommonMark 5.1)
			}
			switch {
			case !blank && ind < comment.col:
				comment = nil // the list item ended, and its comment with it
			case d >= comment.depth:
				if strings.Contains(line, "-->") {
					comment = nil
				}
				continue
			default:
				comment = nil // the block quote ended, and its comment with it
			}
		}
		qb := base
		if open != nil && open.depth > 0 {
			qb = open.base // a quoted fence keeps the base of its opening line
		}
		if depth > 0 && ind-qb > 3 && (open == nil || open.depth > 0 || ind < open.col) {
			// A first ">" 4 or more columns in is indented code or text, not a quote (CommonMark 5.1); it ends a quoted fence.
			fail(ln, "unsupported block quote form: "+strings.TrimSpace(line))
			open = nil
			continue
		}
		if open != nil && !blank && ind < open.col { // the list item ended, and its fence with it
			_, inner := docQuote(x, open.depth)
			if ch, n, info, ok := docFence(inner); ok && ch == open.ch && n >= open.n && info == "" {
				fail(ln, "fence closer is less indented than its list item")
				open = nil
				continue
			}
			if open.block != nil {
				fail(open.at, "unclosed fence")
			}
			open = nil
		}
		if open != nil && !blank && ind < open.base {
			// A quoted fence opened in a list item: a less indented line ends the item, and the fence with it
			// (at depth 0 the base is the fence's column, so the item end above has run).
			fail(ln, "unsupported block quote form: "+strings.TrimSpace(line))
			open = nil
		}
		if open != nil {
			if depth >= open.depth {
				_, inner := docQuote(x, open.depth)
				if ch, n, info, ok := docFence(inner); ok && ch == open.ch && n >= open.n && info == "" &&
					(open.depth > 0 || ind <= open.col+3) {
					if open.block != nil {
						blocks = append(blocks, *open.block)
					}
					open = nil
					continue
				}
				if open.block != nil {
					open.block.Lines = append(open.block.Lines, line)
				}
				continue
			}
			open = nil // the block quote ended, and its fence with it
		}
		if depth == 0 && !blank {
			if docBreakRE.MatchString(text) {
				if ind < listCol {
					listCol = -1 // a thematic break, not a list marker, ends the list
					if ind == 0 {
						listInd = 0
					}
				}
			} else if m := docListRE.FindString(text); m != "" {
				listUnsure = false
				if w := len(strings.TrimRight(m, " ")); m == text || len(m)-w > 4 {
					m = m[:w+1] // an empty item, or 5+ spaces: the content starts one column after the marker (CommonMark 5.2)
					// Such an item ends at a blank line or any less indented line, and its marker may be paragraph
					// text; the reader does not follow either.
					listUnsure = true
				}
				listCol, listInd = ind+len(m), ind
			} else if listCol >= 0 && ind < listCol && (wasBlank || docHeadingRE.MatchString(text) ||
				ind < 4 && strings.HasPrefix(text, "<!--") && strings.Contains(text, "-->")) {
				// A less indented line after a blank line, a heading, or a one-line comment (an HTML block
				// interrupts a paragraph, CommonMark 4.6) ends the list.
				listCol = -1
				if ind == 0 {
					listInd = 0
				}
			}
		}
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		ch, n, info, isFence := docFence(text)
		col, fdepth := 0, depth
		outerFence := false
		if isFence && depth == 0 {
			if listCol >= 0 && ind < listCol {
				listCol = -1 // a fence less indented than the item ends the list
				if ind == 0 {
					listInd = 0
				}
			}
			if listCol >= 0 {
				col = listCol
			}
			if ind-col >= 4 {
				isFence = false // indented code, not a fence (CommonMark 4.4)
			}
			// An indented fence after an indented item, where the list column ended (above, or on an earlier
			// line), may belong to an outer item: the reader keeps one list column, not a stack.
			outerFence = isFence && listInd > 0 && ind > 0 && listCol < 0
		}
		listFence := false
		rest := text
		for !isFence { // list and quote markers, in any order
			r := docTrimIndent(rest)
			if m := docListRE.FindString(r); m != "" {
				rest = r[len(m):]
				quoteList = quoteList || fdepth > 0
				if fdepth == 0 {
					col = len(x) - len(rest) // the list content column
				}
			} else if strings.HasPrefix(r, ">") {
				rest = strings.TrimPrefix(r[1:], " ")
				fdepth++
			} else {
				quoteList = quoteList || fdepth > 0 && docListRE.MatchString(r+" ") // a bare marker ends the line
				break
			}
			ch, n, info, isFence = docFence(rest)
			listFence = isFence
		}
		goOpener := isFence && !listFence && depth == 0 && ch == '`' && n == 3 && info == "go"
		if outerFence && (goOpener || !docGoish(info)) { // a Go-ish fence that is not an opener is reported below
			fail(ln, "unsupported list form: "+strings.TrimSpace(line)) // its fence may end with an outer item
		}
		if dir != nil && dir.line == ln-1 && !goOpener {
			fail(dir.line, "go-check directive not followed by a Go fence")
			dir = nil
		}
		if lead := docTrimIndent(text); strings.HasPrefix(lead, "<!--") {
			if m := docDirectiveRE.FindStringSubmatch(text); depth == 0 && m != nil {
				d := directive{line: ln, indent: indent}
				d.block.DirLine = ln
				if msg := docMode(&d.block, m[1], line); msg != "" {
					fail(ln, msg)
				} else {
					d.ok = true
				}
				dir = &d
				continue
			}
			if depth == 0 && strings.HasPrefix(text, "<!-- go-check") {
				fail(ln, "malformed go-check directive")
			}
			if ind-base <= 3 {
				if !strings.Contains(lead, "-->") {
					if ind > 0 && ind < listCol || depth == 0 && listUnsure && listCol >= 0 && ind >= listCol ||
						depth > 0 && (listCol >= 0 || quoteList || strings.HasPrefix(text, " ")) {
						fail(ln, "unsupported HTML block form: "+strings.TrimSpace(line))
					} else {
						comment = &htmlComment{ln, depth, base}
					}
				}
				continue
			}
		}
		if !isFence {
			if b := docBody(rest); docHTMLRE.MatchString(b) || strings.HasPrefix(b, "<!--") && !strings.Contains(b, "-->") {
				fail(ln, "unsupported HTML block form: "+strings.TrimSpace(line))
			}
			// A Go fence line this reader cannot place (indented code, a container it does not follow) is loud.
			if _, _, lone, ok := docFence(docBody(rest)); ok && docGoish(lone) {
				fail(ln, "unsupported Go fence form: "+strings.TrimSpace(line))
			}
			continue
		}
		if fdepth > 0 && quoteList && !docGoish(info) { // a quoted Go-ish fence is reported below
			// A fence in a list item inside a block quote: the reader keeps no list there, so it cannot end the fence.
			fail(ln, "unsupported block quote form: "+strings.TrimSpace(line))
		}
		if fdepth == 0 && listUnsure && listCol >= 0 { // a fence in an item that may have ended (listUnsure)
			fail(ln, "unsupported list form: "+strings.TrimSpace(line))
		}
		open = &fence{ch: ch, n: n, depth: fdepth, at: ln, col: col, base: max(base, col)}
		if !goOpener {
			if docGoish(info) {
				fail(ln, "unsupported Go fence form: "+strings.TrimSpace(line))
			}
			continue
		}
		ordinal++
		b := docBlock{File: name, Ordinal: ordinal, Fence: ln, First: ln + 1}
		switch {
		case dir == nil || dir.line != ln-1:
			fail(ln, "Go fence without a go-check directive")
		case dir.indent != indent:
			fail(dir.line, "go-check directive indent differs from its Go fence")
		case dir.ok:
			b.DirLine, b.Mode, b.Sig, b.SigCol, b.Reason = dir.block.DirLine, dir.block.Mode, dir.block.Sig, dir.block.SigCol, dir.block.Reason
		}
		dir = nil
		open.block = &b
	}
	if dir != nil {
		fail(dir.line, "go-check directive not followed by a Go fence")
	}
	if open != nil && open.depth == 0 {
		fail(open.at, "unclosed fence")
	}
	if comment != nil {
		fail(comment.line, "HTML comment not closed")
	}
	return blocks, errs
}

// docImports maps a package name a block may use without importing it to its path.
var docImports = map[string]string{
	"galigo": "github.com/prilive-com/galigo", "tg": "github.com/prilive-com/galigo/tg",
	"sender": "github.com/prilive-com/galigo/sender", "receiver": "github.com/prilive-com/galigo/receiver",
	"engine": "github.com/prilive-com/galigo/cmd/galigo-testbot/engine", "testutil": "github.com/prilive-com/galigo/internal/testutil",
	"context": "context", "time": "time", "slog": "log/slog", "log": "log", "errors": "errors", "fmt": "fmt",
	"http": "net/http", "httptest": "net/http/httptest", "os": "os", "signal": "os/signal", "syscall": "syscall",
	"testing": "testing", "assert": "github.com/stretchr/testify/assert", "require": "github.com/stretchr/testify/require",
	"json": "encoding/json", "strings": "strings", "sync": "sync", "atomic": "sync/atomic", "io": "io", "bytes": "bytes",
}

// docLineDirectives reports each comment in src that go1.27.4's compiler reads
// as a line directive (cmd/compile/doc.go, "Line Directives"): "//line " at
// column 1 or "/*line " anywhere, with a colon after "line ". (line, col) is the
// Markdown place of src's first byte (B-168).
func docLineDirectives(file string, line, col int, src string) []docErr {
	var out []docErr
	fset := token.NewFileSet()
	f := fset.AddFile("", -1, len(src))
	var s scanner.Scanner
	s.Init(f, []byte(src), nil, scanner.ScanComments)
	for {
		pos, tok, _ := s.Scan()
		if tok == token.EOF {
			return out
		}
		if tok != token.COMMENT {
			continue
		}
		p := fset.PositionFor(pos, false) // go/scanner applies line directives itself
		raw := src[p.Offset:]             // the comment as written: go/scanner drops a CR inside it
		var text string
		if strings.HasPrefix(raw, "//") {
			raw, _, _ = strings.Cut(raw, "\n")
			raw = strings.TrimSuffix(raw, "\r")
			if p.Column != 1 {
				continue
			}
			text = raw[2:]
		} else {
			end := strings.Index(raw[2:], "*/") // the closer starts after the opener: "/*/" is not closed
			if end < 0 {
				continue // not closed: the compiler reports only that
			}
			raw, text = raw[:end+4], raw[2:end+2]
		}
		if strings.HasPrefix(text, "line ") && strings.Contains(text[len("line "):], ":") {
			out = append(out, docErr{file, line + p.Line - 1, col + p.Column - 1, "line directive in a Go block is not supported: " + strconv.Quote(raw)})
		}
	}
}

// docEdit replaces src[from:to] with text.
type docEdit struct {
	from, to int
	text     string
}

func docApply(src string, edits []docEdit) string {
	sort.Slice(edits, func(i, j int) bool { return edits[i].from > edits[j].from })
	for _, e := range edits {
		src = src[:e.from] + e.text + src[e.to:]
	}
	return src
}

// docUnresolvedBases returns the names X of selectors X.Sel that name no
// declaration in the file: go/parser's Unresolved, plus a type-switch case
// qualifier that resolves to the switch's own binding (PLAN.md §13.3).
func docUnresolvedBases(f *ast.File) map[string]bool {
	unresolved := map[*ast.Ident]bool{}
	for _, id := range f.Unresolved {
		unresolved[id] = true
	}
	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSwitchStmt)
		if !ok {
			return true
		}
		as, ok := ts.Assign.(*ast.AssignStmt)
		if !ok || len(as.Lhs) != 1 {
			return true
		}
		bind, ok := as.Lhs[0].(*ast.Ident)
		if !ok || bind.Obj == nil {
			return true
		}
		for _, st := range ts.Body.List {
			for _, e := range st.(*ast.CaseClause).List {
				ast.Inspect(e, func(n ast.Node) bool {
					if sel, ok := n.(*ast.SelectorExpr); ok {
						if id, ok := sel.X.(*ast.Ident); ok && id.Obj == bind.Obj {
							unresolved[id] = true
						}
					}
					return true
				})
			}
		}
		return true
	})
	bases := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && unresolved[id] {
				bases[id.Name] = true
			}
		}
		return true
	})
	return bases
}

func docImportDecl(specs []string) string {
	if len(specs) == 0 {
		return ""
	}
	sort.Strings(specs)
	return "import (\n\t" + strings.Join(specs, "\n\t") + "\n)\n"
}

// docImportLines returns how many leading lines of a func block hold its import
// declarations (0 = none), read with go/scanner so comments and layout do not matter.
// An import declaration counts only when the rest of its line is empty or a "//"
// comment; otherwise nothing is hoisted and the compiler reports the import.
func docImportLines(lines []string) int {
	src := strings.Join(lines, "\n")
	fset := token.NewFileSet()
	file := fset.AddFile("", fset.Base(), len(src))
	var s scanner.Scanner
	s.Init(file, []byte(src), nil, 0)
	end := 0
	for {
		_, tok, _ := s.Scan()
		for tok == token.SEMICOLON {
			_, tok, _ = s.Scan()
		}
		if tok != token.IMPORT {
			return end
		}
		pos, tok, lit := s.Scan()
		want := token.STRING
		if tok == token.LPAREN {
			want = token.RPAREN
		}
		for tok != want && tok != token.EOF {
			pos, tok, lit = s.Scan()
		}
		if tok == token.EOF {
			return end
		}
		at := file.Offset(pos) + max(len(lit), 1) // byte offsets: a //line comment does not move them
		rest, _, _ := strings.Cut(src[at:], "\n")
		rest = strings.TrimSpace(rest)
		if rest != "" && !strings.HasPrefix(rest, "//") {
			return 0
		}
		end = 1 + strings.Count(src[:at], "\n")
	}
}

// generate writes the Go file for block k (PLAN.md §4, Modes, Generated imports, Line mapping).
func generate(b docBlock, k int) (string, error) {
	lineDir := func(line int) string { return fmt.Sprintf("//line %s:%d:1\n", b.Abs, line) }
	body := strings.Join(b.Lines, "\n") + "\n"
	if len(b.Lines) == 0 {
		body = ""
	}
	switch b.Mode {
	case "file":
		return lineDir(b.First) + body, nil
	case "decls", "func":
	default:
		return "", fmt.Errorf("block mode %q is not built", b.Mode)
	}
	const pkg = "package docblk\n"
	var src string
	var hoistLines int
	var sigOff int // offset of the signature's "(" in src
	if b.Mode == "decls" {
		src = pkg + lineDir(b.First) + body
	} else {
		hoistLines = docImportLines(b.Lines)
		src = pkg
		if hoistLines > 0 {
			src += lineDir(b.First) + strings.Join(b.Lines[:hoistLines], "\n") + "\n"
		}
		// The short /*line :L:C*/ form keeps the Markdown file of the //line
		// before it, so a long checkout path never pushes a column past 255.
		src += lineDir(b.DirLine) + fmt.Sprintf("func docBlock%02d/*line :%d:%d*/", k, b.DirLine, b.SigCol)
		sigOff = len(src)
		src += b.Sig + " {\n"
		if hoistLines < len(b.Lines) {
			src += lineDir(b.First+hoistLines) + strings.Join(b.Lines[hoistLines:], "\n") + "\n"
		}
		src += "}\n"
	}
	var edits []docEdit
	if b.Mode == "func" {
		// A line break and a column reset after each comma of the signature keep
		// the physical header lines short: the compiler stores at most column 255
		// (cmd/internal/src/pos.go). A newline after a comma adds no semicolon.
		// A comma-free segment whose generated line passes 254 bytes (the header
		// and each alias add bytes) can still print a wrong column (backlog B-180).
		sf := token.NewFileSet().AddFile("", -1, len(b.Sig))
		var sc scanner.Scanner
		sc.Init(sf, []byte(b.Sig), nil, 0)
		for pos, tok, _ := sc.Scan(); tok != token.EOF; pos, tok, _ = sc.Scan() {
			if tok == token.COMMA {
				i := sf.Offset(pos)
				edits = append(edits, docEdit{sigOff + i, sigOff + i + 1, fmt.Sprintf(",\n/*line :%d:%d*/", b.DirLine, b.SigCol+i+1)})
			}
		}
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "s.go", src, 0)
	if err != nil {
		return docApply(src, edits), nil //nolint:nilerr // the compiler reports the syntax error at its Markdown line
	}
	off := func(p token.Pos) int { return fset.PositionFor(p, false).Offset }
	var fd *ast.FuncDecl // the wrapper, in func mode
	if b.Mode == "func" {
		var ok bool
		fd, ok = f.Decls[len(f.Decls)-1].(*ast.FuncDecl)
		if !ok || fd.Recv != nil || fd.Name.Name != fmt.Sprintf("docBlock%02d", k) {
			return "", errors.New("block is not a function body: its braces do not match the wrapper")
		}
	}
	shown := false // the block shows an import declaration, maybe an empty one
	for _, d := range f.Decls {
		if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.IMPORT {
			shown = true
		}
	}
	var specs []string
	if !shown {
		for name := range docUnresolvedBases(f) {
			if p, ok := docImports[name]; ok {
				specs = append(specs, strconv.Quote(p))
			}
		}
	} else if b.Mode == "func" {
		idents := map[string]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok {
				idents[id.Name] = true
			}
			return true
		})
		alias := map[string]string{}
		ast.Inspect(fd.Type, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			id, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			p, ok := docImports[id.Name]
			if !ok {
				return true
			}
			if alias[id.Name] == "" {
				a := "docp_" + id.Name
				for i := 1; idents[a]; i++ {
					a = fmt.Sprintf("docp_%s%d", id.Name, i)
				}
				alias[id.Name] = a
				specs = append(specs, a+" "+strconv.Quote(p))
			}
			// The reset puts the "." after the longer alias back at its Markdown column.
			reset := fmt.Sprintf("/*line :%d:%d*/", b.DirLine, b.SigCol+off(id.End())-sigOff)
			edits = append(edits, docEdit{off(id.Pos()), off(id.End()), alias[id.Name] + reset})
			return true
		})
	}
	if b.Mode == "func" {
		for _, st := range fd.Body.List {
			var names []string
			switch st := st.(type) {
			case *ast.AssignStmt:
				if st.Tok == token.DEFINE {
					for _, e := range st.Lhs {
						if id, ok := e.(*ast.Ident); ok && id.Name != "_" {
							names = append(names, id.Name)
						}
					}
				}
			case *ast.DeclStmt:
				if gd, ok := st.Decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
					for _, sp := range gd.Specs {
						for _, id := range sp.(*ast.ValueSpec).Names {
							if id.Name != "_" {
								names = append(names, id.Name)
							}
						}
					}
				}
			}
			if len(names) == 0 {
				continue
			}
			end := fset.PositionFor(st.End(), true)
			blanks := strings.TrimSuffix(strings.Repeat("_, ", len(names)), ", ")
			text := fmt.Sprintf("; %s = %s /*line :%d:%d*/", blanks, strings.Join(names, ", "), end.Line, end.Column)
			edits = append(edits, docEdit{off(st.End()), off(st.End()), text})
		}
	}
	src = docApply(src, edits)
	return pkg + docImportDecl(specs) + strings.TrimPrefix(src, pkg), nil
}

// buildBlocks runs one go build of the generated files through an overlay (PLAN.md §4, Build).
func buildBlocks(goPath, root string, files []genFile, env []string) (out string, rc int, args []string) {
	tmp, err := os.MkdirTemp("", "docsnippet")
	if err != nil {
		return err.Error(), -1, nil
	}
	defer os.RemoveAll(tmp)
	replace := map[string]string{}
	targets := make([]string, 0, len(files))
	for _, f := range files {
		p := filepath.Join(tmp, f.Dir+".go")
		if err = os.WriteFile(p, []byte(f.Src), 0o600); err != nil {
			return err.Error(), -1, nil
		}
		replace[filepath.Join(root, "docsnippetchk", f.Dir, "s.go")] = p
		targets = append(targets, "./docsnippetchk/"+f.Dir)
	}
	ov, err := json.Marshal(map[string]any{"Replace": replace})
	if err == nil {
		err = os.WriteFile(filepath.Join(tmp, "overlay.json"), ov, 0o600)
	}
	if err != nil {
		return err.Error(), -1, nil
	}
	argv := append([]string{"build", "-overlay=" + filepath.Join(tmp, "overlay.json"), "-gcflags=-e", "-o", os.DevNull}, targets...)
	cmd := exec.Command(goPath, argv...) // #nosec G204 -- goPath is the go that exec.LookPath found; the arguments are fixed flags and generated package paths
	cmd.Dir, cmd.Env = root, env
	b, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		rc = exit.ExitCode()
	case err != nil:
		return string(b) + err.Error(), -1, cmd.Args
	}
	return string(b), rc, cmd.Args
}

// normPath puts a printed path in the repo-relative slash form, the same way on every OS.
func normPath(p, root string) string {
	p = path.Clean(strings.ReplaceAll(p, `\`, "/"))
	r := strings.TrimSuffix(path.Clean(strings.ReplaceAll(root, `\`, "/")), "/")
	if strings.HasPrefix(p, r+"/") {
		p = p[len(r)+1:]
	}
	return strings.TrimPrefix(p, "./")
}

var (
	docErrLineRE = regexp.MustCompile(`^(.+?\.(?:md|go)):(\d+)(?::(\d+))?: (.*)$`)
	docGroupRE   = regexp.MustCompile(`(?:^|/)docsnippetchk/b(\d+)$`)
	docVirtualRE = regexp.MustCompile(`^docsnippetchk/b(\d+)/s\.go$`)
	docPackageRE = regexp.MustCompile(`^package (\S+?):?(?: |$)`)
)

func sortDocErrs(errs []docErr) {
	rank := func(e docErr) int {
		switch {
		case e.File != docOutput:
			return 0
		case e.Msg == docNote:
			return 2
		}
		return 1
	}
	sort.SliceStable(errs, func(i, j int) bool {
		a, b := errs[i], errs[j]
		if rank(a) != rank(b) {
			return rank(a) < rank(b)
		}
		if a.File != b.File {
			return a.File < b.File
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		if a.Col != b.Col {
			return a.Col < b.Col
		}
		return a.Msg < b.Msg
	})
}

// parseBuild maps the go build output to Markdown places (PLAN.md §4, the output parser).
func parseBuild(out string, rc int, root string, blocks []docBlock) []docErr {
	md := map[string]bool{}
	for _, b := range blocks {
		md[b.File] = true
	}
	block := func(re *regexp.Regexp, s string) int {
		m := re.FindStringSubmatch(s)
		if m == nil {
			return -1
		}
		k, err := strconv.Atoi(m[1])
		if err != nil || k >= len(blocks) {
			return -1
		}
		return k
	}
	var reports []docErr
	raw, load := false, false
	group, inGroup := -1, false
	last := -1 // index of the report a continuation line belongs to
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSuffix(line, "\r")
		switch {
		case line == "":
			continue
		case strings.HasPrefix(line, "# "):
			inGroup, last = true, -1
			group = block(docGroupRE, normPath(line[2:], root))
			continue
		case strings.HasPrefix(line, "\t"):
			if last < 0 {
				raw = true
			} else {
				reports[last].Msg += "\n" + line
			}
			continue
		}
		if !inGroup {
			load = true
		}
		if m := docErrLineRE.FindStringSubmatch(line); m != nil {
			p := normPath(m[1], root)
			ln, _ := strconv.Atoi(m[2])
			col, _ := strconv.Atoi(m[3])
			if md[p] {
				reports = append(reports, docErr{p, ln, col, m[4]})
			} else if k := block(docVirtualRE, p); k >= 0 {
				reports = append(reports, docErr{blocks[k].File, blocks[k].Fence, 0, m[4]})
			} else if inGroup && group >= 0 {
				reports = append(reports, docErr{blocks[group].File, blocks[group].Fence, 0, m[4]})
			} else {
				raw, last = true, -1
				continue
			}
			last = len(reports) - 1
			continue
		}
		if m := docPackageRE.FindStringSubmatch(line); m != nil && !inGroup {
			if k := block(docGroupRE, m[1]); k >= 0 {
				reports = append(reports, docErr{blocks[k].File, blocks[k].Fence, 0, line})
				last = len(reports) - 1
				continue
			}
		}
		if inGroup && group >= 0 {
			reports = append(reports, docErr{blocks[group].File, blocks[group].Fence, 0, line})
			last = len(reports) - 1
			continue
		}
		raw, last = true, -1
	}
	if raw || (rc != 0 && len(reports) == 0) {
		reports = append(reports, docErr{docOutput, 0, 0, fmt.Sprintf("go build output not attributed (exit %d):\n%s", rc, out)})
	}
	if load {
		reports = append(reports, docErr{docOutput, 0, 0, docNote})
	}
	sortDocErrs(reports)
	return reports
}

// childEnv is the child build's env: the parent's, with GOFLAGS, GOWORK and GOTOOLCHAIN fixed.
func childEnv(base []string) []string {
	var out []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "GOFLAGS") || strings.EqualFold(k, "GOWORK") || strings.EqualFold(k, "GOTOOLCHAIN") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOFLAGS=-mod=readonly -buildvcs=false", "GOWORK=off", "GOTOOLCHAIN=local")
}

// checkVirtualAbsent fails when the virtual package directory exists on disk.
func checkVirtualAbsent(root string) error {
	_, err := os.Lstat(filepath.Join(root, "docsnippetchk"))
	switch {
	case err == nil:
		return errors.New("docsnippetchk exists in the repo root; the overlay build needs it absent")
	case errors.Is(err, fs.ErrNotExist):
		return nil
	}
	return err
}

// fatalSkipper is the part of testing.TB that requireGo uses.
type fatalSkipper interface {
	Fatalf(format string, args ...any)
	Skipf(format string, args ...any)
}

// requireGo finds the go command; without one the test fails (it does not skip).
func requireGo(tb fatalSkipper, look func(string) (string, error)) string {
	p, err := look("go")
	if err != nil {
		tb.Fatalf("go command not found: %v", err)
		return ""
	}
	return p
}

// TestDocGoBlocksHTML (B-169): raw HTML blocks, HTML comments, far ">" lines, list and quote forms the reader
// cannot follow, BOM and CR. Each row pins the built blocks and every error.
func TestDocGoBlocksHTML(t *testing.T) {
	type fm struct {
		Fence int
		Mode  string
	}
	rows := []struct {
		name, src string
		blocks    []fm
		errs      []docErr
	}{
		{"A1_comment_3sp_quote_bash", "> <!--\n   > ```bash\n> -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"A1c_bare_ord_text_ind_comment", "1.\n    text\n    <!--\n   ```bash\n   -->\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}}},
		{"A1d_bare_ord_text_blank_ind_comment", "1.\n    text\n\n    <!--\n   ```bash\n   -->\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported HTML block form: <!--"}}},
		{"A1e_top_ind_comment_code", "    <!--\n```bash\n-->\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!--"}}},
		{"A2_comment_3sp_quote_go", "> <!--\n   > ```go\n> -->\n", nil, nil},
		{"A2_div_quote_space", "<div>\n> \n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}}},
		{"A3_quote_div_quote2", "> <div>\n>>\n> ```bash\n>\n> x\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: > <div>"}}},
		{"A3c_item_quote_comment_control", "- a\n\n  > <!--\n  > ```bash\n  > -->\n\n  <!-- go-check: decls -->\n  ```go\n  var x = 1\n  ```\n", []fm{{8, "decls"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: > <!--"}}},
		{"A4_doctype_quote", "<!DOCTYPE\n> x\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!DOCTYPE"}}},
		{"A5_bom_later_on_line1", "x\ufeff\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, nil},
		{"A5_div_nbsp", "<div>\n\u00a0\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}}},
		{"A6_ord10_item_comment", "10. Step\n\n    <!--\n    ```bash\n    -->\n\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", []fm{{8, "func"}}, nil},
		{"A7_mid_bom_text", "text\n\ufeffword\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, nil},
		{"A8_one_line_comment_ind4", "    <!-- c -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, nil},
		{"AD2_pre_selfclose", "<pre/>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <pre/>"}}},
		{"AD2b_pre_selfclose_closed", "<pre/>\n```bash\n\n```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <pre/>"}}},
		{"AL1_empty_item_blank_div", "-\n\n  <div>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <div>"}}},
		{"AL2_empty_item_blank_comment", "-\n\n  <!--\n```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"AM1_quote_item_div_phantom", "> - <div>\n> ```bash\n>\n> ```\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: > - <div>"}, {"x.md", 2, 0, "unsupported block quote form: > ```bash"}, {"x.md", 5, 0, "unsupported Go fence form: > ```go"}}},
		{"AM4_quote_list_para_ord2_span", "> - a\n> 2. <span>\n>    ```bash\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: > 2. <span>"}, {"x.md", 3, 0, "unsupported block quote form: >    ```bash"}}},
		{"AM5_quote_item_pre", "> - <pre>\n> ```bash\n> </pre>\n> ```\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: > - <pre>"}, {"x.md", 2, 0, "unsupported block quote form: > ```bash"}, {"x.md", 5, 0, "unsupported Go fence form: > ```go"}}},
		{"AN1_nested_back_outer_div", "- a\n  - b\n  <div>\n```bash\n\n```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <div>"}}},
		{"AN2_nested_back_outer_comment", "- a\n  - b\n  <!--\n```bash\n-->\n```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}}},
		{"AP4_item_lazy_dash", "- a\nb\n---\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported HTML block form: <span>"}}},
		{"AT_para_ord2_go", "text\n2. ```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported Go fence form: 2. ```go"}, {"x.md", 4, 0, "unclosed fence"}}},
		{"A_div_quote_empty", "<div>\n>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}}},
		{"C1_lower_cdata", "<![cdata[\n```bash\n]]>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <![cdata["}}},
		{"C1a1_short_comment_ends_list_indented_go", "- a\n<!-->\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", nil, []docErr{{"x.md", 3, 0, "go-check directive not followed by a Go fence"}, {"x.md", 4, 0, "unsupported Go fence form: ```go"}}},
		{"C1a1c_comment3_ends_ordinal_list_indented_go", "1. a\n <!--->\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", nil, []docErr{{"x.md", 3, 0, "go-check directive not followed by a Go fence"}, {"x.md", 4, 0, "unsupported Go fence form: ```go"}}},
		{"C1a5_short_comment_ends_list_bash_fence", "- a\n<!-->\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, nil},
		{"C1a6_indented4_comment_is_lazy", "1.   a\n    <!-->\n     <!-- go-check: func() -->\n     ```go\n     x := 1\n     ```\n", []fm{{4, "func"}}, nil},
		{"C1b1_tab_line_clears_quote_list", "> - a\n\t\n> ```bash\n> x\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"C1b2_space_line_clears_quote_list", "> - a\n  \n> ```bash\n> x\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"C1b_mixed_cdata", "<![CData[\n```bash\n]]>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <![CData["}}},
		{"C1o1_nbsp_line_keeps_nested_list", "- outer\n  - inner\n\u00a0\nstill lazy\n  <!-->\n  ```bash\n<!-- go-check: file -->\n```go\npackage sample\n```\n", nil, []docErr{{"x.md", 6, 0, "unsupported list form: ```bash"}}},
		{"C1o1b_vt_line_keeps_nested_list", "- a\n  - b\n\v\nlazy\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"C1o2_nested_quote_comment_after_quote_list", "> - item\n>   > <!--\n> > <div>\n> >\n> > ```go\n> > package sample\n> > ```\n> > -->\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: >   > <!--"}, {"x.md", 3, 0, "unsupported HTML block form: > > <div>"}, {"x.md", 5, 0, "unsupported Go fence form: > > ```go"}}},
		{"C1o2f_quote_list_then_quote_comment", "> - item\n> <!--\n> <div>\n> -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: > <!--"}, {"x.md", 3, 0, "unsupported HTML block form: > <div>"}}},
		{"C1o3_nested_bare_quote_marker_go", "> > -\n> >   ```bash\n> > ```go\n> > x := 1\n> > ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: > >   ```bash"}}},
		{"C1q_quoted_fence_keeps_open_base", "- a\n\n  > ```bash\n    > x\n  > ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"C2_LQ1_quote_item_nested_quote_div", "> - a\n>\n>     > <div>\n>   > ```bash\n>   > </div>\n>   >\n>   > ```go\n>   > x := 1\n>   > ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: >     > <div>"}, {"x.md", 4, 0, "unsupported block quote form: >   > ```bash"}}},
		{"C2_LQ4_quote_item_ind_div_control", "> - a\n>\n>     <div>\n>   ```bash\n>   </div>\n>\n>   ```go\n>   x := 1\n>   ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: >     <div>"}, {"x.md", 4, 0, "unsupported block quote form: >   ```bash"}}},
		{"C2_LQ5_quote_item_nested_quote_go", "> - a\n>\n>     > ```go\n>     > x := 1\n>     > ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported Go fence form: >     > ```go"}}},
		{"C2_LQ6_quote_item_ind_marker_div", "> - a\n>\n>     > - <div>\n>   >   ```bash\n>   >   </div>\n>   >\n>   > ```go\n>   > x := 1\n>   > ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: >     > - <div>"}, {"x.md", 4, 0, "unsupported block quote form: >   >   ```bash"}}},
		{"C2_marker_comment_dirgo", "- <!--\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{3, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <!--"}}},
		{"C2a1_comment_text_after_end_ends_list", "- a\n<!-- x --> tail\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", nil, []docErr{{"x.md", 3, 0, "go-check directive not followed by a Go fence"}, {"x.md", 4, 0, "unsupported Go fence form: ```go"}}},
		{"C2a2_comment_indent3_ends_list", "   - a\n   <!-- x -->\n     <!-- go-check: func() -->\n     ```go\n     x := 1\n     ```\n", nil, []docErr{{"x.md", 3, 0, "go-check directive not followed by a Go fence"}, {"x.md", 4, 0, "unsupported Go fence form: ```go"}}},
		{"C2b1_ff_line_keeps_nested_list", "- a\n  - b\n\f\nlazy\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"C2b2_nel_line_keeps_nested_list", "- a\n  - b\n\u0085\nlazy\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"C2o1_empty_item_comment_keeps_list", "-  \n  <!-- x -->\n   ```bash\n<div>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}, {"x.md", 4, 0, "unsupported HTML block form: <div>"}}},
		{"C2o1b_empty_item_nbsp_keeps_list", "-  \n   ```bash\n\n  \u00a0\n   ~~~bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n~~~bash\n~~~\n", []fm{{7, "func"}}, []docErr{{"x.md", 2, 0, "unsupported list form: ```bash"}}},
		{"C2o1c_empty_item_nbsp_keeps_comment", "-  \n   <!--\n\n  \u00a0\n   ~~~bash\n   -->\n<!-- go-check: func() -->\n```go\nx := 1\n```\n~~~bash\n~~~\n", []fm{{8, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <!--"}, {"x.md", 5, 0, "unsupported list form: ~~~bash"}}},
		{"C2o5_5sp_marker_comment_keeps_list", "-     a\n  <!-->\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C2o6_4sp_marker_comment_ends_list", "-    a\n  <!-->\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, nil},
		{"C2o7_empty_item_col1_comment_ends_list", "-  \n <!-- x -->\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, nil},
		{"C3_LQ2_quote_item_ind_comment", "> - a\n>\n>     <!--\n>   ```bash\n>   -->\n>   ```go\n>   x := 1\n>   ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: >     <!--"}, {"x.md", 4, 0, "unsupported block quote form: >   ```bash"}}},
		{"C3_LQ3_quote_item_comment_item_ends", "> - a\n>\n>   <!--\n> ```go\n> x := 1\n> ```\n> -->\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: >   <!--"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"C3_LQ3b_quote_item_closed_comment", "> - a\n>\n>   <!-- c -->\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"C3_QC1_quote_comment_2sp", ">  <!--\n> ```bash\n> -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: >  <!--"}}},
		{"C3_marker_pre_dirgo", "- <pre>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <pre>"}}},
		{"C3a1_empty_item_blank_ind4_comment", "-  \n\n    <!--\n  ```go\n  x := 1\n  ```\n-->\n", []fm{{4, ""}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}, {"x.md", 4, 0, "unsupported list form: ```go"}, {"x.md", 4, 0, "Go fence without a go-check directive"}}},
		{"C3a2_empty_item_blank_ind5_comment", "-  \n\n     <!--\n  ```go\n  x := 1\n  ```\n-->\n", []fm{{4, ""}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}, {"x.md", 4, 0, "unsupported list form: ```go"}, {"x.md", 4, 0, "Go fence without a go-check directive"}}},
		{"C3a3_empty_ord_item_blank_comment", "1.  \n\n      <!--\n   ```go\n   x := 1\n   ```\n-->\n", []fm{{4, ""}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}, {"x.md", 4, 0, "unsupported list form: ```go"}, {"x.md", 4, 0, "Go fence without a go-check directive"}}},
		{"C3a4_empty_item_blank_ind5_fence", "-  \n\n     ```bash\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3a5_empty_item_col0_text_comment", "-  \nfoo\n    <!--\n  ```go\n  x := 1\n  ```\n-->\n", []fm{{4, ""}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}, {"x.md", 4, 0, "unsupported list form: ```go"}, {"x.md", 4, 0, "Go fence without a go-check directive"}}},
		{"C3a6_empty_item_6sp_blank_comment", "-      \n\n    <!--\n  ```go\n  x := 1\n  ```\n-->\n", []fm{{4, ""}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}, {"x.md", 4, 0, "unsupported list form: ```go"}, {"x.md", 4, 0, "Go fence without a go-check directive"}}},
		{"C3a7_empty_item_blank_text_comment", "-  \n\n  text\n    <!--\n  ```go\n  x := 1\n  ```\n-->\n", []fm{{5, ""}}, []docErr{{"x.md", 4, 0, "unsupported HTML block form: <!--"}, {"x.md", 5, 0, "unsupported list form: ```go"}, {"x.md", 5, 0, "Go fence without a go-check directive"}}},
		{"C3a8_empty_item_blank_comment_directive", "-  \n\n    <!--\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n-->\n", []fm{{5, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}, {"x.md", 5, 0, "unsupported list form: ```go"}}},
		{"C3c1_nbsp_in_item_keeps_paragraph", "- a\n  \u00a0\n  ```bash\n  ```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"C3c2_unsure_list_ended_fence", "-  \n\nfoo\n\n```bash\n```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"C3c3_unsure_list_ended_comment", "-  \n\nfoo\n\n<!--\nx\n-->\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{9, "func"}}, nil},
		{"C3c4_new_marker_clears_unsure", "-  \n- a\n  ```bash\n  ```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"C3c5_unsure_col0_comment", "-  \n<!--\nx\n-->\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"C3c6_empty_item_next_line_fence", "-  \n  ```bash\n  ```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 2, 0, "unsupported list form: ```bash"}}},
		{"C3c7_unsure_item_quoted_fence", "-  \n  > ```bash\n  > ```\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, nil},
		{"C3m1_marker_nbsp_is_content", "-  \u00a0\n   ```bash\n  ```go\n  x := 1\n  ```\n", []fm{{3, ""}}, []docErr{{"x.md", 3, 0, "Go fence without a go-check directive"}}},
		{"C3m2_marker_ff_is_content", "-  \f\n   ```bash\n  ```go\n  x := 1\n  ```\n", []fm{{3, ""}}, []docErr{{"x.md", 3, 0, "Go fence without a go-check directive"}}},
		{"C3o1_empty_item_blank_ind4_fence", "-  \n\n    ```bash\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3o1h_empty_item_blank_fence_html", "-  \n\n    ```bash\n  <div>\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3o1r_empty_item_blank_ind2_fence", "-  \n\n  ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3o2_para_ord2_5sp_fence", "A paragraph\n2.     a\n    ```bash\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3o2b_para_empty_marker_setext", "A paragraph\n-  \n    ```bash\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3o3_5sp_item_col0_text_fence", "-     a\nx\n    ```bash\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"C3o3b_heading_item_nbsp_text_fence", "- ## heading\n\u00a0\ntext\n    ```bash\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"C3o3h_heading_item_nbsp_fence_html", "- ## heading\n\u00a0\ntext\n    ```bash\n  <div>\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"C4_BOM1_bom_div", "\ufeff<div>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"C4_BOM2_bom_bash", "\ufeff```bash\nx\n\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"C4_CR1_cr_div", "text\r<div>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"C4_CR2_cr_bash", "text\r```bash\nx\n\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"C4_PQ1_phantom_quote_bash", "    > ```bash\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported block quote form: > ```bash"}, {"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"C4_PQ2_phantom_quote_bash_blank", "    > ```bash\n>\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported block quote form: > ```bash"}, {"x.md", 3, 0, "unsupported Go fence form: > ```go"}}},
		{"C4_marker_div_dirgo", "- <div>\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{3, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <div>"}}},
		{"C5_item_comment_quote", "- item\n\n  <!-- note\n> quote\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{6, "func"}}, nil},
		{"C6_stale_list_after_div", "- item\n<div>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <div>"}}},
		{"C9_K1_upper", "<PRE>\n```bash\n</PRE>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <PRE>"}}},
		{"C9_K3_pi_after_para", "text\n<?php\n```bash\n?>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <?php"}}},
		{"C9_K4_lower", "<!doctype html>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!doctype html>"}}},
		{"C9_K6_eol", "<div\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div"}}},
		{"C9_K6_tab", "<div\tx>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div\tx>"}}},
		{"C9_K7_close_attr", "</a href=x>\n```bash\n\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: </a href=x>"}}},
		{"C9_K7_upper_tab", "<A\thref=x>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <A\thref=x>"}}},
		{"C9_KV_div_vtab", "<div\vx>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div\vx>"}}},
		{"C9_autolink", "<https://x.org>\n```bash\n\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, nil},
		{"C9_lt_ctx", "<-ctx\n```bash\n\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, nil},
		{"C_marker_comment_go", "- <!--\n\n```go\nx := 1\n```\n-->\n", []fm{{3, ""}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <!--"}, {"x.md", 3, 0, "Go fence without a go-check directive"}}},
		{"D1_far_quote_after_list_fence", "   - ```bash\n    > ```bash\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: > ```bash"}, {"x.md", 3, 0, "unsupported Go fence form: > ```go"}}},
		{"D_lower_doctype", "<!doctype\n```bash\n>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!doctype"}}},
		{"E1_list_comment_blank_line", "- a\n\n  <!--\n\n  ```go\n  -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{9, "func"}}, nil},
		{"E2_crlf_no_final_lf", "text\r\n\r\n<!-- go-check: func() -->\r\n```go\r\nx := 1\r\n```", []fm{{4, "func"}}, nil},
		{"E2_ord10_pad", "10. <!-- c\n    -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: 10. <!-- c"}}},
		{"E_marker_5sp_comment", "-     <!-- code\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: -     <!-- code"}, {"x.md", 4, 0, "unsupported list form: ```go"}}},
		{"F10_after_div_line_span", "<div>\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}, {"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F11_para_indented_span", "text\n    <span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F12_para_item_text_span", "- a\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F13_item_text_ind_span", "- a\n  <span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F14_break_span", "***\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F15_para_span_phantom", "text\n<span>\n```bash\na\n\nb\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{10, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F16_para_quote_span", "text\n> <span>\n> ```bash\n>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: > <span>"}}},
		{"F1_ord1_interrupt_span", "text\n1. <span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: 1. <span>"}}},
		{"F2_dash_alone_span", "-\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F3_setext_eq_span", "text\n===\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"F4_setext_dash_span", "text\n---\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"F4b_indented_eq", "text\n    ===\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"F5_lazy_quote_span", "> text\nlazy\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"F5b_lazy_quote_requote", "> text\nlazy\n> <span>\n> ```go\n> x := 1\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{9, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: > <span>"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"F6_after_fence_span", "```bash\nx\n```\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported HTML block form: <span>"}}},
		{"F7_heading_span", "# T\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F8_after_comment_span", "<!-- c -->\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F9_after_code_span", "    code\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"F_ord2_interrupt_span", "text\n2. <span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: 2. <span>"}}},
		{"G10_tag_multiline", "<a\nb=\"c\">\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a"}}},
		{"G11_upper_tag", "<SPAN CLASS=x>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <SPAN CLASS=x>"}}},
		{"G12_bad_unquoted", "<a b=c`d>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a b=c`d>"}}},
		{"G13_tag_tab_after", "<span>\t\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <span>"}}},
		{"G14_attr_colon", "<a :b _c.d-e:f>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a :b _c.d-e:f>"}}},
		{"G2_selfclose_a", "<a/>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a/>"}}},
		{"G3_spaced_attrs", "<a  b = \"c\"  e='f' g=h >\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a  b = \"c\"  e='f' g=h >"}}},
		{"G5_divx", "<divx>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <divx>"}}},
		{"G6_div_slash_x", "<div/x>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div/x>"}}},
		{"G8_tag_trailing_text", "<a> x\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a> x"}}},
		{"G9_closing_space", "</a >\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: </a >"}}},
		{"G_attr_no_space", "<a b=\"c\"d>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a b=\"c\"d>"}}},
		{"H1_pre_attr", "<pre class=x>\n```bash\n</pre>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <pre class=x>"}}},
		{"H2_prefix_name", "<preview>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <preview>"}}},
		{"H3_div_selfclose", "<div/>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div/>"}}},
		{"H4_div_close_upper", "</DIV>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: </DIV>"}}},
		{"H5_textarea_tab", "<textarea\t\n```bash\n</textarea>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <textarea"}}},
		{"I1_3sp_div", "   <div>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}}},
		{"I2_4sp_div", "    <div>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}}},
		{"I3_item_5sp_div", "- a\n\n      <div>\n  ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <div>"}}},
		{"I4_item_3sp_div", "- a\n\n     <div>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <div>"}}},
		{"K1_open_blank_close", "<script>\n\n```bash\nx </script> y\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <script>"}}},
		{"K1b_other_end_tag", "<pre>\n\n```bash\n</style>\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <pre>"}}},
		{"K2_open_blank_close", "<!--\n\n```bash\nx --> y\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"K3_open_blank_close", "<?php\n\n```bash\nx ?> y\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <?php"}}},
		{"K4_open_blank_close", "<!DOCTYPE html\n\n```bash\nx > y\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!DOCTYPE html"}}},
		{"K5_open_blank_close", "<![CDATA[\n\n```bash\nx ]]> y\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <![CDATA["}}},
		{"L1_nested_outer_fence", "- a\n   - b\n   ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported list form: ```bash"}}},
		{"L1_ord_lazy_sibling", "1. a\nlazy\n2. b\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"L2_nested_outer_fence_blank", "- a\n   - b\n\n   ```bash\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"L2_ord_more_sibling", "1. a\n   more\n2. b\n\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", []fm{{6, "func"}}, nil},
		{"L3_item_ord2_text", "- a\n  2. ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, nil},
		{"L3_top_item_less_indented_fence", "1. a\n  ```bash\nx\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, nil},
		{"L4_nested_fence_at_col0", "- a\n  - b\n```bash\nx\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"L4_quote_lazy_ord2", "> a\n2. <!-- c\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: 2. <!-- c"}}},
		{"L5_nested_go_opener", "- a\n   - b\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", []fm{{4, "func"}}, []docErr{{"x.md", 4, 0, "unsupported list form: ```go"}}},
		{"L6_nested_goish_not_opener", "- a\n   - b\n   ```Go\n   x\n   ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported Go fence form: ```Go"}}},
		{"L7_nested_fence_in_inner_item", "- a\n   - b\n\n     ```bash\n     x\n     ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{9, "func"}}, nil},
		{"L7_para_bullet_span", "a\n- <span>\n  ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: - <span>"}}},
		{"L9_marker_paren_pad", "1)    <!-- c\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: 1)    <!-- c"}}},
		{"O1_bare_ord_ind_comment", "1.\n    <!--\n   ```bash\n   -->\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <!--"}}},
		{"O1b_bare_dash_ind_comment", "-\n    <!--\n  ```bash\n  -->\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <!--"}}},
		{"O2_quote_comment_phantom_bash", "> <!--\n    > ```bash\n> -->\n> ```go\n> var x = 1\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: > ```bash"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"O2b_phantom_bash_quote_div", "    > ```bash\n> <div>\n>\n> ```go\n> var x = 1\n> ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported block quote form: > ```bash"}, {"x.md", 2, 0, "unsupported HTML block form: > <div>"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"O3_stale_list_quote_comment", "- a\n> q\n  > <!--\n> ```bash\n> -->\n> ```go\n> var x = 1\n> ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: > <!--"}}},
		{"O4_quote_ord_wide_item_div", "> 1.    text\n>       - <div>\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: >       - <div>"}}},
		{"O4b_quote_ord_wide_item_div_go", "> 1.    text\n>       - <div>\n>\n> ```go\n> var x = 1\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: >       - <div>"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"O5a_bom_div", "\ufeff<div>\n```bash\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"O5b_cr_div", "intro\r<div>\n```bash\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"O5c_bom_comment", "\ufeff<!--\n```bash\n-->\n\n<!-- go-check: decls -->\n```go\nvar x = 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"OB1_item_div_nbsp", "- <div>\n\u00a0\n```bash\na\n\nb\n```\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{10, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <div>"}}},
		{"OB2_empty_item_ind_span", "-\n\n    <span>\n```bash\na\n\nb\n```\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{11, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"OB2b_quote_ends_item_span", "1. text\n> q\n\n    <span>\n   ```bash\n   a\n\n   b\n   ```\n\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", []fm{{12, "func"}}, []docErr{{"x.md", 4, 0, "unsupported HTML block form: <span>"}}},
		{"OB3_quote_item_comment", "> - <!--\n> ```go\n> x := 1\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: > - <!--"}, {"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"OB4_ind_marker_comment", "    - <!-- note\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <!-- note"}}},
		{"OB5_div_ind_go", "<div>\n    ```go\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}, {"x.md", 2, 0, "unsupported Go fence form: ```go"}}},
		{"OB5b_item_div_ind_go", "- <div>\n      ```go\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{5, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <div>"}, {"x.md", 2, 0, "unsupported Go fence form: ```go"}}},
		{"OB5c_quote_comment_ind_quote", "> <!--\n    > code\n> ```go\n> x\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, []docErr{{"x.md", 2, 0, "unsupported block quote form: > code"}, {"x.md", 3, 0, "unsupported Go fence form: > ```go"}}},
		{"OB6_ref_setext_span", "[id]: /path\n===\n<span>\n```bash\na\n\nb\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{11, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"OB9_div_formfeed", "<div\fx\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div\fx"}}},
		{"OB9b_attr_formfeed", "<a\fb=c>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <a\fb=c>"}}},
		{"P8_blank_script", "<script>\n\n```go\nx := 1\n```\n</script>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{3, ""}, {9, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <script>"}, {"x.md", 3, 0, "Go fence without a go-check directive"}, {"x.md", 6, 0, "unsupported HTML block form: </script>"}}},
		{"Q1_quote_item_cont_fence", "> - a\n>   ```bash\n> <div>\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: >   ```bash"}}},
		{"Q2_3sp_quote_comment", "   > <!-- c\n> x -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, nil},
		{"Q2_quote_list_blank_new_quote_fence", "> - a\n\n> ```bash\n> x\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"Q3_tab_quote_comment", "\t> <!-- indented code\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported block quote form: > <!-- indented code"}}},
		{"Q3_top_list_then_quote_fence", "- a\n> ```bash\n> x\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, nil},
		{"Q4_quote_list_then_top_fence", "> - a\n```bash\nx\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, nil},
		{"Q_phantom_quote_comment", "    > <!-- indented code\n> ```go\n> x := 1\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 1, 0, "unsupported block quote form: > <!-- indented code"}, {"x.md", 2, 0, "unsupported Go fence form: > ```go"}}},
		{"S1_para_search", "text\n<search>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <search>"}}},
		{"S2_para_source", "text\n<source>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <source>"}}},
		{"S3_search_incomplete", "<search\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <search"}}},
		{"S4_source_incomplete", "<source\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <source"}}},
		{"T01_quoted_fence_far_quote_div", "> ```bash\n    > text\n> <div>\n>\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: > text"}, {"x.md", 3, 0, "unsupported HTML block form: > <div>"}, {"x.md", 5, 0, "unsupported Go fence form: > ```go"}}},
		{"T01b_d00940_plain_quote_far", "  > ```\n    > x -->\n   > </pre>\n1. # h\n1) ]]>\n- > ?>\n1. text\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", []fm{{9, "func"}}, []docErr{{"x.md", 2, 0, "unsupported block quote form: > x -->"}, {"x.md", 3, 0, "unsupported HTML block form: > </pre>"}}},
		{"T02_lone_cr_eof", "plain text\r", nil, []docErr{{"x.md", 1, 0, "unsupported byte order mark or carriage return"}}},
		{"T04a_quoted_fence_far_quote_go", "> ```bash\n    > x\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: > x"}, {"x.md", 3, 0, "unsupported Go fence form: > ```go"}}},
		{"T04b_item_quoted_fence_item_end", "- a\n\n  > ```bash\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported block quote form: > ```go"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"T04c_stale_list_far_quote", "- ~~~\n>```bash\n    > x\n> <div>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 3, 0, "unsupported block quote form: > x"}, {"x.md", 4, 0, "unsupported HTML block form: > <div>"}}},
		{"T04d_item_quoted_fence_cont", "- a\n\n  > ```bash\n  > x\n  > ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"T04e_marker_quoted_fence_cont", "- > ```bash\n     > x\n  > ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"T05a_3sp_quote_fence", "   > ```bash\n   > x\n   > ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"T05b_3sp_quote_comment_cont", "> <!--\n   > x\n> -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"T05c_ind_code_marker_bash", "    - ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, nil},
		{"T06_tag_in_comment", "<!--\n<div>\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"T07_fence_content_far_quote", "```bash\n    > x\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"T1_star_alone_span", "*\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"T201_short_comment_nested_outer_fence", "- a\n   <!-->\n   - b\n   ```bash\n<!-- go-check: file -->\n```go\npackage main\nfunc main() {}\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"T202_comment_exit_quoted_list_fence", "1. a\n\t<!--\n> - ```bash\n> <div>\n", nil, []docErr{{"x.md", 3, 0, "unsupported block quote form: > - ```bash"}}},
		{"T206_far_quote_outdent_list_fence", "123. ```bash\n    > x\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: > x"}}},
		{"T207_tab_quote_indented_go", ">\t\t```go\n", nil, []docErr{{"x.md", 1, 0, "unsupported Go fence form: >\t\t```go"}}},
		{"T2_one_alone_span", "1.\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"T3_dash_space_span", "- \n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"T3a1_nested_blank_short_comment_outer_fence", "- a\n   - b\n\n   <!-->\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3a2_nested_blank_text_outer_fence", "- a\n   - b\n\n   c\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3a3_nested_heading_outer_fence", "- a\n   - b\n   # h\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"T3a4_nested_comment_heading_outer_fence", "- a\n   - b\n   <!-->\n   # h\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3a5_nested_blank_comment3_outer_fence", "- a\n   - b\n\n   <!--->\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3a6_nested_break_outer_fence", "- a\n   - b\n   ***\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"T3a7_nested_blank_comment_outer_fence_closed", "- a\n   - b\n\n   <!-->\n   ```bash\nx\n```\n\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", []fm{{10, "file"}}, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3b1_nested_outer_fence_indented_closer", "- a\n   - b\n    ```bash\n    x\n  ```\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```"}}},
		{"T3b3_deep_nested_fence_indented_code", "- a\n      - b\n      ```bash\n", nil, nil},
		{"T3c1_comment_exit_bare_quote_marker_html", "1. a\n\t<!--\n> -\n>   ```bash\n> <div>\n", nil, []docErr{{"x.md", 4, 0, "unsupported block quote form: >   ```bash"}}},
		{"T3c2_comment_exit_bare_quote_marker_go", "1. a\n\t<!--\n> -\n>   ```bash\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported block quote form: >   ```bash"}}},
		{"T3e1_col0_para_after_blank_resets", "- a\n   - b\n\npara\n   ```bash\nx\n```\n\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", []fm{{10, "file"}}, nil},
		{"T3e2_col0_heading_resets", "- a\n   - b\n# h\n   ```bash\nx\n```\n\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", []fm{{9, "file"}}, nil},
		{"T3e3_col0_break_resets", "- a\n   - b\n***\n   ```bash\nx\n```\n\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", []fm{{9, "file"}}, nil},
		{"T3e4_col0_fence_resets", "- a\n   - b\n```bash\nx\n```\n   ```bash\ny\n```\n\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", []fm{{11, "file"}}, nil},
		{"T3l_lazy_col0_keeps_list", "- a\n  - b\nlazy\n   ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 4, 0, "unsupported list form: ```bash"}}},
		{"T3o1_comment_heading_outer_fence", "- outer\n  <!-->\n  - inner\n  # outer heading\n  ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3o1b_comment_break_outer_fence", "- outer\n  <!-->\n  - inner\n  ***\n  ```bash\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", nil, []docErr{{"x.md", 5, 0, "unsupported list form: ```bash"}}},
		{"T3o2_comment_bare_quote_marker_go", "<!-->\n> -\n>   ~~~sh\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported block quote form: >   ~~~sh"}}},
		{"T3o2b_bare_quote_marker_tab_html", "> -\n>\t~~~sh\n> <div>\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: >\t~~~sh"}}},
		{"T3o3_nbsp_lazy_line_quote_list_go", "<!-->\n> - outer\n\u00a0\n>   ~~~sh\n> ```go\n> x := 1\n> ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported block quote form: >   ~~~sh"}}},
		{"T3o3b_nbsp_lazy_line_quote_list_html", "> - outer\n\u00a0\n>   ~~~sh\n> <div>\n", nil, []docErr{{"x.md", 3, 0, "unsupported block quote form: >   ~~~sh"}}},
		{"T3o4_ordinal_item_indented_code", "- a\n\n  123. b\n\n      ~~~sh\n", nil, nil},
		{"T3q1_bare_quote_marker_html", "> -\n>   ```bash\n> <div>\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: >   ```bash"}}},
		{"T3q2_bare_quote_marker_go", "> -\n>   ```bash\n> ```go\n> x\n> ```\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: >   ```bash"}}},
		{"T3q3_bare_quote_ordinal_html", "> 1.\n>   ```bash\n> <div>\n", nil, []docErr{{"x.md", 2, 0, "unsupported block quote form: >   ```bash"}}},
		{"T3q5_bare_top_marker_then_quote_fence", "-\n> ```bash\n> x\n> ```\n\n<!-- go-check: file -->\n```go\npackage sample\nfunc f() {}\n```\n", []fm{{7, "file"}}, nil},
		{"T3s_setext_dash_in_quote", "> a\n> -\n>   ```bash\n> x\n> ```\n", nil, []docErr{{"x.md", 3, 0, "unsupported block quote form: >   ```bash"}}},
		{"T4_dash_then_ind_span", "-\n  <span>\n  ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"T5_para_star_span", "text\n*\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"T6_para_one_span", "text\n1.\n<span>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <span>"}}},
		{"T7_para_ord2_comment", "prose\n2. <!-- not a comment\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n\n-->\n", []fm{{5, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: 2. <!-- not a comment"}}},
		{"XC10_setext_dash_comment", "text\n- \n  <!--\n```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}}},
		{"XC11_short_close_in_item", "- a\n\n  <!-->\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{5, "func"}}, nil},
		{"XC13_item_comment_ok", "- a\n\n  <!-- c\n  x\n  -->\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{8, "func"}}, nil},
		{"XC14_item_ind_comment_code", "- a\n\n      <!-- code\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{6, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!-- code"}}},
		{"XC1_trailing_space_empty_item", "- \n\n  <!--\n```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!--"}}},
		{"XC2_quote_after_item_comment", "1. text\n> q\n\n    <!--\n```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, nil},
		{"XC4_nested_one_line_comment", "- - x\n    <!--\n  y\n  ```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, nil},
		{"XC5_item_comment_nbsp", "- a\n\n  <!--\n\u00a0\n```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, nil},
		{"XC6_item_quote_comment_end", "- a\n\n  > <!--\n> ```go\n> x := 1\n> ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{9, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: > <!--"}, {"x.md", 4, 0, "unsupported Go fence form: > ```go"}}},
		{"XC8_5sp_marker_comment", "-     x\n  <!--\n```bash\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <!--"}}},
		{"Z1_dir_in_item", "1. step\n\n   <!-- go-check: func() -->\n   ```go\n   x := 1\n   ```\n", []fm{{4, "func"}}, nil},
		{"Z2_one_line_comment", "<!-- note -->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, nil},
		{"Z3_comment_multi", "<!--\nnote\n-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, nil},
		{"comment_short_close", "<!-->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, nil},
		{"comment_short_close3", "<!--->\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, nil},
		{"control_list", "- a\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{4, "func"}}, nil},
		{"control_top", "<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{2, "func"}}, nil},
		{"go_in_comment_still_hidden", "<!--\n```go\nx := 1\n```\n-->\n", nil, nil},
		{"html_details_loose_go", "<details>\n<summary>S</summary>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n\n</details>\n", []fm{{5, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <details>"}, {"x.md", 2, 0, "unsupported HTML block form: <summary>S</summary>"}, {"x.md", 9, 0, "unsupported HTML block form: </details>"}}},
		{"html_details_tight_bash_then_go", "<details>\n```bash\n</details>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <details>"}}},
		{"html_details_tight_go", "<details>\n<summary>S</summary>\n```go\nx := 1\n```\n</details>\n", []fm{{3, ""}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <details>"}, {"x.md", 2, 0, "unsupported HTML block form: <summary>S</summary>"}, {"x.md", 3, 0, "Go fence without a go-check directive"}, {"x.md", 6, 0, "unsupported HTML block form: </details>"}}},
		{"html_details_tight_go_dir", "<details>\n<!-- go-check: func() -->\n```go\nx := 1\n```\n</details>\n", []fm{{3, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <details>"}, {"x.md", 6, 0, "unsupported HTML block form: </details>"}}},
		{"html_div_tight_bash_then_go", "<div>\n```bash\necho\n</div>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <div>"}}},
		{"html_pre_go", "<pre>\n```go\nx := 1\n```\n</pre>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{2, ""}, {8, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <pre>"}, {"x.md", 2, 0, "Go fence without a go-check directive"}, {"x.md", 5, 0, "unsupported HTML block form: </pre>"}}},
		{"html_type7_after_para", "text\n<span>\n```bash\necho\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"html_type7_tight_go", "<span>\n```go\nx := 1\n```\n</span>\n", []fm{{2, ""}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <span>"}, {"x.md", 2, 0, "Go fence without a go-check directive"}, {"x.md", 5, 0, "unsupported HTML block form: </span>"}}},
		{"indented_comment_after_para", "text\n    <!-- lazy\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n\n-->\n", []fm{{5, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <!-- lazy"}}},
		{"indented_comment_close_later", "    <!-- not a comment\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n\ntext -->\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!-- not a comment"}}},
		{"indented_comment_in_list", "- item\n\n      <!-- code\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{6, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <!-- code"}}},
		{"indented_comment_open", "    <!-- not a comment\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!-- not a comment"}}},
		{"indented_go", "    ```go\n    x := 1\n    ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported Go fence form: ```go"}}},
		{"indented_quote_bash_then_go", "    > ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported block quote form: > ```bash"}}},
		{"indented_quote_go", "    > ```go\n    > x := 1\n    > ```\n", nil, []docErr{{"x.md", 1, 0, "unsupported block quote form: > ```go"}, {"x.md", 2, 0, "unsupported block quote form: > x := 1"}, {"x.md", 3, 0, "unsupported block quote form: > ```"}}},
		{"nested_list_back_to_outer", "- a\n  - b\n\n  <!-- go-check: func() -->\n  ```go\n  x := 1\n  ```\n", []fm{{5, "func"}}, []docErr{{"x.md", 5, 0, "unsupported list form: ```go"}}},
		{"nested_list_go", "- a\n  - b\n\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", []fm{{5, "func"}}, nil},
		{"nested_list_go_tight", "- a\n  - b\n    <!-- go-check: func() -->\n    ```go\n    x := 1\n    ```\n", []fm{{4, "func"}}, nil},
		{"pi_short", "<?>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{4, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <?>"}}},
		{"quote_list_go", "> - item\n>\n>   <!-- go-check: func() -->\n>   ```go\n>   x := 1\n>   ```\n", nil, []docErr{{"x.md", 4, 0, "unsupported Go fence form: >   ```go"}}},
		{"type1_script_bash_then_go", "<script>\n```bash\n</script>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <script>"}}},
		{"type1_upper_PRE", "<PRE>\n```bash\n</pre>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <PRE>"}}},
		{"type4_doctype", "<!DOCTYPE html>\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{3, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <!DOCTYPE html>"}}},
		{"type5_cdata", "<![CDATA[\n```bash\n]]>\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <![CDATA["}}},
		{"type6_close_tag", "</div>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: </div>"}}},
		{"type6_dir_inside_loose", "<details>\n<!-- go-check: func() -->\n\n```go\nx := 1\n```\n", []fm{{4, ""}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <details>"}, {"x.md", 2, 0, "go-check directive not followed by a Go fence"}, {"x.md", 4, 0, "Go fence without a go-check directive"}}},
		{"type6_ends_at_list_end", "- item\n\n  <div>\n  text\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{6, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <div>"}}},
		{"type6_in_list", "- item\n\n  <details>\n  ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 3, 0, "unsupported HTML block form: <details>"}}},
		{"type6_in_quote", "> <details>\n> ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: > <details>"}}},
		{"type6_list_marker_line", "- <details>\n  ```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{5, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: - <details>"}}},
		{"type6_search", "<search>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <search>"}}},
		{"type6_source_not_in_0312", "<source>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <source>"}}},
		{"type6_upper_DIV", "<DIV class=\"x\">\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <DIV class=\"x\">"}}},
		{"type7_after_list_text", "- item\n  <span>\n  ```bash\n  echo\n  ```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{8, "func"}}, []docErr{{"x.md", 2, 0, "unsupported HTML block form: <span>"}}},
		{"type7_closing_pre", "</pre>\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: </pre>"}}},
		{"type7_img", "<img src=\"a.png\" alt=\"x\">\n```bash\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", nil, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <img src=\"a.png\" alt=\"x\">"}}},
		{"type7_inline_not_block", "<span>text</span>\n```bash\necho\n```\n\n<!-- go-check: func() -->\n```go\nx := 1\n```\n", []fm{{7, "func"}}, []docErr{{"x.md", 1, 0, "unsupported HTML block form: <span>text</span>"}}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			blocks, errs := extractBlocks("x.md", []byte(r.src))
			var got []fm
			for _, b := range blocks {
				got = append(got, fm{b.Fence, b.Mode})
			}
			assert.Equal(t, r.blocks, got, "blocks")
			if len(r.errs) == 0 && len(errs) == 0 {
				return
			}
			assert.Equal(t, r.errs, errs, "errors")
		})
	}
}

// TestDocGoBlocksHTMLStart (B-169): docHTMLRE and docBody, one named subtest per row.
func TestDocGoBlocksHTMLStart(t *testing.T) {
	re := []struct {
		name, in string
		want     bool
	}{
		{"open_div", "<div>", true}, {"open_upper", "<DIV>", true}, {"close_div", "</div>", true}, {"name_eol", "<div", true},
		{"follow_space", "<div x", true}, {"follow_tab", "<div\tx", true}, {"follow_vtab", "<div\vx", true}, {"follow_ff", "<div\fx", true},
		{"self_close", "<pre/>", true}, {"pre", "<pre>", true}, {"script", "<script", true}, {"short_tag", "<a>", true},
		{"inline_pair", "<span>text</span>", true}, {"dash_name", "<x-y>", true}, {"digit_name", "<h1>", true},
		{"close_attr", "</a href=x>", true}, {"pi_php", "<?php", true}, {"pi_bare", "<?", true}, {"decl_doctype", "<!doctype html>", true},
		{"decl_upper", "<!DOCTYPE", true}, {"cdata", "<![CDATA[", true}, {"cdata_lower", "<![cdata[", true}, {"cdata_bare", "<![", true},
		{"comment_open", "<!--", false}, {"comment_closed", "<!-- x -->", false}, {"comment_empty", "<!-->", false}, {"arrow", "<-ctx", false},
		{"space_name", "< div>", false}, {"autolink", "<https://x.org>", false}, {"email", "<a@b.c>", false}, {"digit_first", "<1a>", false},
		{"bang_only", "<!", false}, {"bang_digit", "<!1", false}, {"dot_name", "<a.b>", false},
		{"colon_name", "<a:b>", false}, {"text_first", "text <div>", false}, {"lead_space", " <div>", false},
	}
	for _, c := range re {
		t.Run("re_"+c.name, func(t *testing.T) {
			if g := docHTMLRE.MatchString(c.in); g != c.want {
				t.Errorf("docHTMLRE.MatchString(%q) = %v, want %v", c.in, g, c.want)
			}
		})
	}
	body := []struct{ name, in, want string }{
		{"spaces", "   <div>", "<div>"}, {"quote", "> <div>", "<div>"}, {"quote2", ">><div>", "<div>"},
		{"ind_quote_item", "  > - <div>", "<div>"}, {"wide_item", "1.    text", "text"}, {"two_items", "- - x", "x"}, {"paren_item", "10) a", "a"},
		{"quote_items_comment", "> 1.    - <!--", "<!--"},
		{"empty_item", "- ", ""}, {"bare_quote", ">", ""},
	}
	for _, c := range body {
		t.Run("body_"+c.name, func(t *testing.T) {
			if g := docBody(c.in); g != c.want {
				t.Errorf("docBody(%q) = %q, want %q", c.in, g, c.want)
			}
		})
	}
}
