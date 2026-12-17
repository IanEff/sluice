package architecture_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const modulePath = "github.com/ianeff/sluice"

type listedPackage struct {
	ImportPath string   `json:"ImportPath"`
	Dir        string   `json:"Dir"`
	GoFiles    []string `json:"GoFiles"`
	Imports    []string `json:"Imports"`
}

func TestOrchestratorIsPureStdlib(t *testing.T) {
	t.Parallel()

	pkgs := listModulePackages(t)
	target := modulePath + "/internal/orchestrator"

	var orch *listedPackage
	for i := range pkgs {
		if pkgs[i].ImportPath == target {
			orch = &pkgs[i]
			break
		}
	}
	if orch == nil {
		t.Fatalf("package %q not found in go list output", target)
	}

	forbiddenStdlib := []string{"os/exec", "net/http"}
	for _, imp := range orch.Imports {
		firstSeg, _, _ := strings.Cut(imp, "/")
		if strings.Contains(firstSeg, ".") {
			t.Errorf("%s imports non-stdlib package %q", target, imp)
		}
		if slices.Contains(forbiddenStdlib, imp) || strings.HasPrefix(imp, "net/http/") {
			t.Errorf("%s imports forbidden I/O package %q", target, imp)
		}
	}
}

// TestFoundationPackagesStayBelowLeaves pins the packages leaf adapters may
// share. internal/sandbox imports only the standard library, so it knows
// nothing about run state, git, or agent vendors. internal/executor adds only
// internal/sandbox, so process supervision stays one layer that agent turns
// and verify checks both go through, and swapping the sandbox backend touches
// no leaf.
func TestFoundationPackagesStayBelowLeaves(t *testing.T) {
	t.Parallel()

	allowed := map[string][]string{
		modulePath + "/internal/sandbox":  nil,
		modulePath + "/internal/executor": {modulePath + "/internal/sandbox"},
	}
	byPath := make(map[string]listedPackage)
	for _, pkg := range listModulePackages(t) {
		byPath[pkg.ImportPath] = pkg
	}
	for target, internal := range allowed {
		pkg, ok := byPath[target]
		if !ok {
			t.Errorf("package %q not found in go list output", target)
			continue
		}
		for _, imp := range pkg.Imports {
			firstSeg, _, _ := strings.Cut(imp, "/")
			if strings.Contains(firstSeg, ".") && !slices.Contains(internal, imp) {
				t.Errorf("%s imports %q; it may import only the standard library and %q", target, imp, internal)
			}
		}
	}
}

func TestLeafPackagesDoNotCrossImport(t *testing.T) {
	t.Parallel()

	pkgs := listModulePackages(t)
	leafNames := []string{"store", "workspace", "verify", "agent", "config"}

	leafSet := make(map[string]bool, len(leafNames))
	for _, name := range leafNames {
		leafSet[modulePath+"/internal/"+name] = true
	}

	byPath := make(map[string]listedPackage, len(pkgs))
	for _, p := range pkgs {
		byPath[p.ImportPath] = p
	}

	for _, name := range leafNames {
		self := modulePath + "/internal/" + name
		pkg, ok := byPath[self]
		if !ok {
			t.Fatalf("expected leaf package %q not found in module", self)
		}
		for _, imp := range pkg.Imports {
			if imp != self && leafSet[imp] {
				t.Errorf("leaf package %q cross-imports sibling leaf %q; route coupling through internal/orchestrator or cmd/sluice", self, imp)
			}
			if strings.HasPrefix(imp, modulePath+"/cmd/") {
				t.Errorf("leaf package %q imports CLI package %q", self, imp)
			}
		}
	}
}

func TestNoLibraryExitOrPanic(t *testing.T) {
	t.Parallel()

	pkgs := listModulePackages(t)
	fset := token.NewFileSet()
	checkedFiles := 0

	for _, pkg := range pkgs {
		if pkg.ImportPath == modulePath+"/cmd" || strings.HasPrefix(pkg.ImportPath, modulePath+"/cmd/") {
			continue
		}
		for _, name := range pkg.GoFiles {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			fullPath := filepath.Join(pkg.Dir, name)
			fileAST, err := parser.ParseFile(fset, fullPath, nil, 0)
			if err != nil {
				t.Fatalf("ParseFile(%s) err: %v", fullPath, err)
			}
			checkedFiles++
			checkForbiddenTerminators(t, fset, fileAST)
		}
	}

	if checkedFiles == 0 {
		t.Fatal("checked 0 non-test Go files outside cmd/; expected library source files")
	}
}

func checkForbiddenTerminators(t *testing.T, fset *token.FileSet, fileAST *ast.File) {
	t.Helper()

	osAliases := map[string]bool{"os": true}
	logAliases := map[string]bool{"log": true}
	for _, imp := range fileAST.Imports {
		importPath := strings.Trim(imp.Path.Value, `"`)
		if imp.Name == nil || imp.Name.Name == "_" || imp.Name.Name == "." {
			continue
		}
		switch importPath {
		case "os":
			osAliases[imp.Name.Name] = true
		case "log":
			logAliases[imp.Name.Name] = true
		}
	}

	ast.Inspect(fileAST, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}

		switch fn := call.Fun.(type) {
		case *ast.Ident:
			if fn.Name == "panic" {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d:%d: library code calls panic()", pos.Filename, pos.Line, pos.Column)
			}
		case *ast.SelectorExpr:
			pkgIdent, ok := fn.X.(*ast.Ident)
			if !ok {
				return true
			}
			if osAliases[pkgIdent.Name] && fn.Sel.Name == "Exit" {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d:%d: library code calls %s.Exit()", pos.Filename, pos.Line, pos.Column, pkgIdent.Name)
			}
			if logAliases[pkgIdent.Name] && (strings.HasPrefix(fn.Sel.Name, "Fatal") || strings.HasPrefix(fn.Sel.Name, "Panic")) {
				pos := fset.Position(call.Pos())
				t.Errorf("%s:%d:%d: library code calls %s.%s()", pos.Filename, pos.Line, pos.Column, pkgIdent.Name, fn.Sel.Name)
			}
		}
		return true
	})
}

func listModulePackages(t *testing.T) []listedPackage {
	t.Helper()

	repoRoot := filepath.Join("..", "..")
	cmd := exec.CommandContext(t.Context(), "go", "list", "-json", "./...")
	cmd.Dir = repoRoot
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go list -json ./... failed: %v\n%s", err, stderr.String())
	}

	dec := json.NewDecoder(&stdout)
	var pkgs []listedPackage
	for {
		var p listedPackage
		if err := dec.Decode(&p); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("decode go list JSON: %v", err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		t.Fatal("go list -json ./... returned 0 packages")
	}
	return pkgs
}
