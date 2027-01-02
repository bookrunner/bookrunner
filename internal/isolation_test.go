package internal_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestServicesDoNotImportEachOther(t *testing.T) {
	root := repoRoot(t)
	assertNoImport(t, filepath.Join(root, "cmd", "trigger"), "github.com/bookrunner/bookrunner/internal/controller")
	assertNoImport(t, filepath.Join(root, "cmd", "trigger"), "github.com/bookrunner/bookrunner/cmd/controller")
	assertNoImport(t, filepath.Join(root, "internal", "trigger"), "github.com/bookrunner/bookrunner/internal/controller")
	assertNoImport(t, filepath.Join(root, "internal", "trigger"), "github.com/bookrunner/bookrunner/cmd/controller")
	assertNoImport(t, filepath.Join(root, "cmd", "controller"), "github.com/bookrunner/bookrunner/internal/trigger")
	assertNoImport(t, filepath.Join(root, "cmd", "controller"), "github.com/bookrunner/bookrunner/cmd/trigger")
	assertNoImport(t, filepath.Join(root, "internal", "controller"), "github.com/bookrunner/bookrunner/internal/trigger")
	assertNoImport(t, filepath.Join(root, "internal", "controller"), "github.com/bookrunner/bookrunner/cmd/trigger")
	assertNoImport(t, filepath.Join(root, "internal", "notify"), "github.com/bookrunner/bookrunner/internal/controller")
	assertNoImport(t, filepath.Join(root, "internal", "notify"), "github.com/bookrunner/bookrunner/internal/trigger")
	assertNoImport(t, filepath.Join(root, "internal", "notify"), "github.com/bookrunner/bookrunner/cmd/controller")
	assertNoImport(t, filepath.Join(root, "internal", "notify"), "github.com/bookrunner/bookrunner/cmd/trigger")
	assertNoImport(t, filepath.Join(root, "internal", "controller"), "github.com/bookrunner/bookrunner/internal/notify")
	assertNoImport(t, filepath.Join(root, "internal", "trigger"), "github.com/bookrunner/bookrunner/internal/notify")
	assertNoImport(t, filepath.Join(root, "cmd", "trigger"), "github.com/bookrunner/bookrunner/internal/notify")
	assertNoImport(t, filepath.Join(root, "cmd", "ui"), "github.com/bookrunner/bookrunner/internal/controller")
	assertNoImport(t, filepath.Join(root, "cmd", "ui"), "github.com/bookrunner/bookrunner/internal/trigger")
	assertNoImport(t, filepath.Join(root, "cmd", "ui"), "github.com/bookrunner/bookrunner/internal/notify")
	assertNoImport(t, filepath.Join(root, "internal", "ui"), "github.com/bookrunner/bookrunner/internal/controller")
	assertNoImport(t, filepath.Join(root, "internal", "ui"), "github.com/bookrunner/bookrunner/internal/trigger")
	assertNoImport(t, filepath.Join(root, "internal", "ui"), "github.com/bookrunner/bookrunner/internal/notify")
	assertNoImport(t, filepath.Join(root, "internal", "controller"), "github.com/bookrunner/bookrunner/internal/ui")
	assertNoImport(t, filepath.Join(root, "internal", "trigger"), "github.com/bookrunner/bookrunner/internal/ui")
	assertNoImport(t, filepath.Join(root, "internal", "notify"), "github.com/bookrunner/bookrunner/internal/ui")
	assertNoImport(t, filepath.Join(root, "cmd", "controller"), "github.com/bookrunner/bookrunner/internal/ui")
	assertNoImport(t, filepath.Join(root, "cmd", "trigger"), "github.com/bookrunner/bookrunner/internal/ui")
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), ".."))
}

func assertNoImport(t *testing.T, dir, forbidden string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range file.Imports {
			got := strings.Trim(imp.Path.Value, `"`)
			if got == forbidden || strings.HasPrefix(got, forbidden+"/") {
				t.Errorf("%s imports %s", path, got)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
}
