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
// process other than through spawn.Start or spawn.Run. Those two clear the forking thread's capability
// sets; the other ways to start a child do not. It flags:
//   - Start, Run, Output or CombinedOutput called on a variable that holds an exec.Command result, under
//     any name, or on a variable named cmd;
//   - the same methods called directly on an exec.Command or exec.CommandContext call;
//   - os.StartProcess.
//
// Each file is read on its own, so a variable's assignment must be in the same file as its use; every
// call site in this repository is.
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
			offenders = append(offenders, childStartsIn(fset, file, banned)...)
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

// childStartsIn returns the places in one file that start a child outside the helper.
func childStartsIn(fset *token.FileSet, file *ast.File, banned map[string]bool) []string {
	// Names bound to the result of exec.Command or exec.CommandContext.
	commands := map[string]bool{"cmd": true}
	isExecCommand := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := sel.X.(*ast.Ident)
		return ok && pkg.Name == "exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "CommandContext")
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.AssignStmt:
			for i, rhs := range node.Rhs {
				if !isExecCommand(rhs) || i >= len(node.Lhs) {
					continue
				}
				if id, ok := node.Lhs[i].(*ast.Ident); ok {
					commands[id.Name] = true
				}
			}
		case *ast.ValueSpec:
			for i, value := range node.Values {
				if isExecCommand(value) && i < len(node.Names) {
					commands[node.Names[i].Name] = true
				}
			}
		}
		return true
	})

	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		where := fset.Position(call.Pos()).String()
		if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" && sel.Sel.Name == "StartProcess" {
			found = append(found, where+": os.StartProcess")
			return true
		}
		if !banned[sel.Sel.Name] {
			return true
		}
		switch recv := sel.X.(type) {
		case *ast.Ident:
			if commands[recv.Name] {
				found = append(found, where+": "+recv.Name+"."+sel.Sel.Name+"()")
			}
		case *ast.CallExpr:
			if isExecCommand(recv) {
				found = append(found, where+": exec.Command(...)."+sel.Sel.Name+"()")
			}
		}
		return true
	})
	return found
}
