package spawn

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestNoChildIsStartedOutsideTheHelper fails when non-test code under internal/ or cmd/ starts a child
// process with a method of exec.Cmd directly, instead of through spawn.Start or spawn.Run. Those two
// clear the capability sets of the forking thread; a direct call would skip that. A command is found by
// its variable name, cmd, which is how every call site in this repository names it.
func TestNoChildIsStartedOutsideTheHelper(t *testing.T) {
	root := filepath.Join("..", "..")
	banned := map[string]bool{"Start": true, "Run": true, "Output": true, "CombinedOutput": true}
	fset := token.NewFileSet()
	var offenders []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if filepath.Base(path) == "spawn" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || !banned[sel.Sel.Name] {
					return true
				}
				recv, ok := sel.X.(*ast.Ident)
				if ok && recv.Name == "cmd" {
					offenders = append(offenders, fset.Position(call.Pos()).String()+": cmd."+sel.Sel.Name+"()")
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, o := range offenders {
		t.Errorf("child started outside internal/spawn: %s", o)
	}
}
