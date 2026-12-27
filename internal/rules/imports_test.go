package rules

import (
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

func TestPackageDoesNotImportKubernetesClient(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), entry.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range file.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if path == "k8s.io/client-go" || strings.HasPrefix(path, "k8s.io/client-go/") {
				t.Errorf("%s imports Kubernetes client %s", entry.Name(), path)
			}
			if strings.Contains(path, "controller-runtime") {
				t.Errorf("%s imports controller-runtime %s", entry.Name(), path)
			}
		}
	}
}
