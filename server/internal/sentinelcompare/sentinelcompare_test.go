// Package sentinelcompare stops comparing errors with sentinel values by == or
// != (and switch cases). An error wrapped with fmt.Errorf("…: %w", err) no
// longer equals the sentinel, so the check silently takes the wrong branch;
// errors.Is follows the wrapping chain and is the only form allowed.
package sentinelcompare

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// sentinelName is the conventional name of an error value: ErrX for exported
// ones, errX for package-private ones.
var sentinelName = regexp.MustCompile(`^[eE]rr[A-Z0-9_]`)

// namedSentinels are the standard library sentinels not named ErrX.
var namedSentinels = map[string]bool{"io.EOF": true, "context.Canceled": true, "context.DeadlineExceeded": true}

type sourceFile struct {
	rel  string
	file *ast.File
}

// scan reports every ==, != and switch case comparing against a sentinel error
// in the non-test Go files under root, as "path:line: expression". The body of
// an Is method is not reported: it implements the errors.Is match itself.
func scan(root string) ([]string, error) {
	fset := token.NewFileSet()
	packages := map[string][]sourceFile{}
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		packages[dir] = append(packages[dir], sourceFile{filepath.ToSlash(rel), file})
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, files := range packages {
		local := packageSentinels(files)
		for _, f := range files {
			imported := importNames(f.file)
			sentinel := func(e ast.Expr) bool {
				switch x := ast.Unparen(e).(type) {
				case *ast.SelectorExpr:
					pkg, ok := x.X.(*ast.Ident)
					return ok && imported[pkg.Name] && (sentinelName.MatchString(x.Sel.Name) || namedSentinels[pkg.Name+"."+x.Sel.Name])
				case *ast.Ident:
					return local[x.Name]
				}
				return false
			}
			report := func(n ast.Node, text string) {
				out = append(out, fmt.Sprintf("%s:%d: %s", f.rel, fset.Position(n.Pos()).Line, text))
			}
			ast.Inspect(f.file, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.FuncDecl:
					// An Is(target error) bool method is where errors.Is meets ==.
					return x.Recv == nil || x.Name.Name != "Is"
				case *ast.BinaryExpr:
					if (x.Op == token.EQL || x.Op == token.NEQ) && (sentinel(x.X) || sentinel(x.Y)) {
						report(x, x.Op.String()+" による比較")
					}
				case *ast.SwitchStmt:
					if x.Tag == nil {
						return true
					}
					for _, stmt := range x.Body.List {
						for _, e := range stmt.(*ast.CaseClause).List {
							if sentinel(e) {
								report(e, "switch の case による比較")
							}
						}
					}
				}
				return true
			})
		}
	}
	sort.Strings(out)
	return out, nil
}

// packageSentinels returns the package-level variables named like errors.
func packageSentinels(files []sourceFile) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.file.Decls {
			g, ok := decl.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, spec := range g.Specs {
				for _, name := range spec.(*ast.ValueSpec).Names {
					if sentinelName.MatchString(name.Name) {
						out[name.Name] = true
					}
				}
			}
		}
	}
	return out
}

// importNames returns the names the file's imports are referred to by.
func importNames(file *ast.File) map[string]bool {
	out := map[string]bool{}
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		} else if strings.HasPrefix(name, "v") && strings.Count(path, "/") > 0 {
			// github.com/jackc/pgx/v5 is referred to as pgx.
			if _, err := strconv.Atoi(name[1:]); err == nil {
				trimmed := path[:strings.LastIndex(path, "/")]
				name = trimmed[strings.LastIndex(trimmed, "/")+1:]
			}
		}
		out[name] = true
	}
	return out
}

// 製品コードは番兵エラーを == / != / switch の case で比べず errors.Is を使う。
func TestNoSentinelErrorComparison(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	found, err := scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) > 0 {
		t.Fatalf("番兵エラーを直接比べると、包まれたエラー（fmt.Errorf の %%w）で判定が外れる。errors.Is に直す:\n%s", strings.Join(found, "\n"))
	}
}

func TestScanFindsSentinelComparisons(t *testing.T) {
	dir := t.TempDir()
	src := `package x

import (
	"context"
	"database/sql"
	"io"
	pg "github.com/jackc/pgx/v5"
)

var errLocal = io.EOF

type result struct{ Err error }

type wrapped struct{}

func (wrapped) Error() string { return "wrapped" }
func (wrapped) Is(target error) bool { return target == errLocal }

func f(err error, r result, errText string) {
	_ = err == sql.ErrNoRows
	_ = io.EOF != err
	_ = err == pg.ErrNoRows
	_ = err == (errLocal)
	switch err {
	case nil, io.ErrUnexpectedEOF:
	}
	_ = errors.Is(err, sql.ErrNoRows)
	_ = err == nil
	_ = r.Err == nil
	_ = errText == ""
	_ = sql.ErrorCount == 0
	_ = context.Canceled == err
}
`
	for name, text := range map[string]string{"x.go": src, "x_test.go": src} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	found, err := scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"x.go:20: == による比較",
		"x.go:21: != による比較",
		"x.go:22: == による比較",
		"x.go:23: == による比較",
		"x.go:25: switch の case による比較",
		"x.go:32: == による比較",
	}
	if strings.Join(found, "\n") != strings.Join(want, "\n") {
		t.Fatalf("検出 %q、期待 %q", found, want)
	}
}
