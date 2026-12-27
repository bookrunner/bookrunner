package v1alpha1_test

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

func TestGeneratedCRDsContainSpecValidationRules(t *testing.T) {
	root := repoRoot(t)
	specDocs := loadCRDs(t, filepath.Join(root, "specs", "runbook-crds.yaml"))
	generated := map[string]map[string]any{}
	for _, name := range []string{
		"bookrunner.github.io_runbooks.yaml",
		"bookrunner.github.io_runbookexecutions.yaml",
	} {
		docs := loadCRDs(t, filepath.Join(root, "config", "crd", "bases", name))
		for kind, doc := range docs {
			generated[kind] = doc
		}
	}

	for kind, spec := range specDocs {
		got, ok := generated[kind]
		if !ok {
			t.Errorf("generated CRDs are missing %s", kind)
			continue
		}
		var missing []string
		compareRules(kind, spec, got, &missing)
		if len(missing) > 0 {
			sort.Strings(missing)
			t.Errorf("%s is missing validation rules:\n%s", kind, strings.Join(missing, "\n"))
		}
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test file path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func loadCRDs(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	out := map[string]map[string]any{}
	for _, chunk := range strings.Split(string(raw), "\n---\n") {
		chunk = strings.TrimSpace(chunk)
		if chunk == "" {
			continue
		}
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(chunk), &doc); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		kind := nestedString(doc, "spec", "names", "kind")
		if kind == "" {
			t.Fatalf("%s: CRD is missing spec.names.kind", path)
		}
		out[kind] = doc
	}
	return out
}

func compareRules(path string, spec, got any, missing *[]string) {
	switch specVal := spec.(type) {
	case map[string]any:
		gotMap, ok := got.(map[string]any)
		if !ok {
			*missing = append(*missing, fmt.Sprintf("%s: generated value is not an object", path))
			return
		}
		for _, key := range validationKeys {
			specItem, hasSpec := specVal[key]
			if !hasSpec {
				continue
			}
			gotItem, hasGot := gotMap[key]
			if !hasGot {
				*missing = append(*missing, fmt.Sprintf("%s.%s: missing", path, key))
				continue
			}
			if !ruleEqual(specItem, gotItem) {
				*missing = append(*missing, fmt.Sprintf("%s.%s: got %#v, want %#v", path, key, gotItem, specItem))
			}
		}
		for key, specItem := range specVal {
			if isValidationKey(key) || key == "description" {
				continue
			}
			gotItem, hasGot := gotMap[key]
			if !hasGot {
				*missing = append(*missing, fmt.Sprintf("%s.%s: missing", path, key))
				continue
			}
			compareRules(path+"."+key, specItem, gotItem, missing)
		}
	case []any:
		gotList, ok := got.([]any)
		if !ok {
			*missing = append(*missing, fmt.Sprintf("%s: generated value is not a list", path))
			return
		}
		if pathHasSuffix(path, "additionalPrinterColumns") || pathHasSuffix(path, "x-kubernetes-validations") || pathHasSuffix(path, "required") || pathHasSuffix(path, "enum") || pathHasSuffix(path, "shortNames") {
			if !ruleEqual(specVal, gotList) {
				*missing = append(*missing, fmt.Sprintf("%s: got %#v, want %#v", path, gotList, specVal))
			}
			return
		}
		if len(gotList) < len(specVal) {
			*missing = append(*missing, fmt.Sprintf("%s: generated list is shorter", path))
			return
		}
		for i := range specVal {
			compareRules(fmt.Sprintf("%s[%d]", path, i), specVal[i], gotList[i], missing)
		}
	}
}

var validationKeys = []string{
	"pattern",
	"minLength",
	"maxLength",
	"minimum",
	"maximum",
	"minItems",
	"maxItems",
	"maxProperties",
	"enum",
	"default",
	"format",
	"required",
	"x-kubernetes-validations",
	"x-kubernetes-list-type",
	"x-kubernetes-list-map-keys",
	"x-kubernetes-map-type",
}

func isValidationKey(key string) bool {
	for _, item := range validationKeys {
		if item == key {
			return true
		}
	}
	return false
}

func ruleEqual(want, got any) bool {
	return reflect.DeepEqual(normalize(want), normalize(got))
}

func normalize(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if k == "description" {
				continue
			}
			out[k] = normalize(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalize(item)
		}
		return out
	case int:
		return int64(val)
	case int32:
		return int64(val)
	case float64:
		if val == float64(int64(val)) {
			return int64(val)
		}
		return val
	default:
		return val
	}
}

func nestedString(doc map[string]any, keys ...string) string {
	var cur any = doc
	for _, key := range keys {
		m, ok := cur.(map[string]any)
		if !ok {
			return ""
		}
		cur = m[key]
	}
	s, _ := cur.(string)
	return s
}

func pathHasSuffix(path, suffix string) bool {
	return strings.HasSuffix(path, suffix)
}
