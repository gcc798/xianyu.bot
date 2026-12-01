package architecture

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

const modulePath = "github.com/gcc798/xianyu.bot/"

func TestBusinessPackagesDoNotDependOnInfrastructure(t *testing.T) {
	serverRoot := filepath.Clean(filepath.Join("..", ".."))
	for _, packagePath := range []string{"internal/rag", "internal/service", "internal/agent"} {
		t.Run(packagePath, func(t *testing.T) {
			checkImports(t, filepath.Join(serverRoot, packagePath), func(importPath string) bool {
				return strings.HasPrefix(importPath, modulePath+"internal/infra")
			})
		})
	}
}

func TestInfrastructureDoesNotDependOnBusinessPackages(t *testing.T) {
	serverRoot := filepath.Clean(filepath.Join("..", ".."))
	checkImports(t, filepath.Join(serverRoot, "internal/infra"), func(importPath string) bool {
		for _, businessPackage := range []string{"api", "agent", "service", "worker"} {
			if strings.HasPrefix(importPath, modulePath+"internal/"+businessPackage) {
				return true
			}
		}
		return false
	})
}

func TestAPIDoesNotDependOnInfrastructure(t *testing.T) {
	serverRoot := filepath.Clean(filepath.Join("..", ".."))
	checkImports(t, filepath.Join(serverRoot, "internal/api"), func(importPath string) bool {
		return strings.HasPrefix(importPath, modulePath+"internal/infra")
	})
}

func checkImports(t *testing.T, root string, forbidden func(string) bool) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imported := range file.Imports {
			importPath := strings.Trim(imported.Path.Value, "\"")
			if forbidden(importPath) {
				t.Errorf("%s imports forbidden package %s", path, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan package imports: %v", err)
	}
}
