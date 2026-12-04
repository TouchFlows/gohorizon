// Package architecture holds the tests that keep the open-core boundary true: the core must not
// depend on commercial code, and the packages that the handoff names as independent stay that way
// (docs/HANDOFF-OPEN-CORE-ARCHITECTURE.md §3A, §5.1; docs/architecture/open-core-design.md §4).
package architecture

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	modulePath       = "github.com/gohorizon/gohorizon/"
	commercialModule = "modules/commercial"
)

// importGraph maps a package directory, relative to the repository root, to the
// module-internal directories its non-test files import, also relative to the root.
type importGraph map[string][]string

// loadGraph parses the imports of every non-test Go file under the given top-level directories.
func loadGraph(root string, dirs ...string) (importGraph, error) {
	graph := importGraph{}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			pkg := filepath.ToSlash(rel)
			graph[pkg] = graph[pkg]
			for _, spec := range file.Imports {
				target, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return err
				}
				if internal, ok := strings.CutPrefix(target, modulePath); ok {
					graph[pkg] = append(graph[pkg], internal)
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return graph, nil
}

// violations returns one message per broken rule. The rules:
//   - nothing in the core imports a commercial module;
//   - internal packages do not import cmd/, the composition root;
//   - pkg/ is public and imports nothing private (internal/, cmd/);
//   - internal/redis is a leaf: it imports no other module-internal package, so key ownership
//     stays in one place.
func violations(graph importGraph) []string {
	var out []string
	for pkg, imports := range graph {
		for _, imp := range imports {
			switch {
			case strings.HasPrefix(imp, commercialModule):
				out = append(out, pkg+" imports commercial module "+imp)
			case strings.HasPrefix(pkg, "internal/") && strings.HasPrefix(imp, "cmd/"):
				out = append(out, pkg+" imports composition root "+imp)
			case strings.HasPrefix(pkg, "pkg/") && (strings.HasPrefix(imp, "internal/") || strings.HasPrefix(imp, "cmd/")):
				out = append(out, pkg+" is public but imports private "+imp)
			case pkg == "internal/redis" && strings.HasPrefix(imp, "internal/"):
				out = append(out, pkg+" must stay a leaf but imports "+imp)
			}
		}
	}
	return out
}

func TestCoreRespectsTheOpenCoreBoundary(t *testing.T) {
	graph, err := loadGraph(filepath.Join("..", ".."), "internal", "cmd", "pkg")
	if err != nil {
		t.Fatalf("loadGraph: %v", err)
	}
	for _, want := range []string{"internal/redis", "pkg/jobs"} {
		if _, ok := graph[want]; !ok {
			t.Fatalf("loaded %d packages without %s; the walk found nothing to check", len(graph), want)
		}
	}
	for _, v := range violations(graph) {
		t.Error(v)
	}
}

func TestViolationsFlagEachRule(t *testing.T) {
	cases := map[string]struct {
		graph importGraph
		want  string
	}{
		"core imports commercial": {
			graph: importGraph{"internal/api": {commercialModule + "/fleet"}},
			want:  "internal/api imports commercial module " + commercialModule + "/fleet",
		},
		"internal imports cmd": {
			graph: importGraph{"internal/supervisor": {"cmd/gohorizon"}},
			want:  "internal/supervisor imports composition root cmd/gohorizon",
		},
		"public package imports internal": {
			graph: importGraph{"pkg/jobs": {"internal/redis"}},
			want:  "pkg/jobs is public but imports private internal/redis",
		},
		"redis imports another internal package": {
			graph: importGraph{"internal/redis": {"internal/config"}},
			want:  "internal/redis must stay a leaf but imports internal/config",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := violations(tc.graph)
			if len(got) != 1 || got[0] != tc.want {
				t.Fatalf("violations() = %q, want [%q]", got, tc.want)
			}
		})
	}
}

func TestCleanGraphHasNoViolations(t *testing.T) {
	graph := importGraph{
		"cmd/gohorizon":       {"internal/supervisor", "internal/api"},
		"internal/supervisor": {"internal/redis", "internal/jobs"},
		"internal/redis":      nil,
	}
	if got := violations(graph); len(got) != 0 {
		t.Fatalf("violations() = %q, want none", got)
	}
}
