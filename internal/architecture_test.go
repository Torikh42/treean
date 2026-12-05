package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

const (
	modulePrefix  = "github.com/torikh42/treean/internal/"
	sharedPkg     = "github.com/torikh42/treean/internal/shared"
	modulesPrefix = "github.com/torikh42/treean/internal/modules/"
)

var legacyInternalPrefixes = []string{
	modulePrefix + "domain",
	modulePrefix + "handler",
	modulePrefix + "service",
	modulePrefix + "repository",
	modulePrefix + "routes",
	modulePrefix + "middleware",
	modulePrefix + "redisstore",
	modulePrefix + "security",
	modulePrefix + "config",
	modulePrefix + "worker",
}

func TestModuleArchitectureBoundaries(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}

		rel := filepath.ToSlash(path)
		if rel == "architecture_test.go" {
			return nil
		}

		fileAST, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			t.Errorf("parsing %s: %v", rel, parseErr)
			return nil
		}

		for _, imp := range fileAST.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			checkImportRule(t, rel, importPath)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walking internal directory: %v", err)
	}
}

func checkImportRule(t *testing.T, relPath, importPath string) {
	t.Helper()

	switch {
	case strings.HasPrefix(relPath, "shared/"):
		if isStdlibImport(importPath) || importPath == "github.com/google/uuid" {
			return
		}
		t.Errorf("%s: internal/shared must only import stdlib or github.com/google/uuid, got %q", relPath, importPath)

	case strings.HasPrefix(relPath, "contracts/"):
		if isStdlibImport(importPath) || importPath == "github.com/google/uuid" || importPath == sharedPkg {
			return
		}
		t.Errorf("%s: internal/contracts must only import stdlib, github.com/google/uuid, or internal/shared, got %q", relPath, importPath)

	case strings.HasPrefix(relPath, "platform/"):
		if strings.HasPrefix(importPath, modulesPrefix) {
			t.Errorf("%s: internal/platform must not import modules (%q)", relPath, importPath)
		}
		forbidLegacyImports(t, relPath, importPath)

	case strings.HasPrefix(relPath, "modules/"):
		ownModule := moduleNameFromRelPath(relPath)
		if strings.HasPrefix(importPath, modulesPrefix) {
			targetModule := strings.SplitN(strings.TrimPrefix(importPath, modulesPrefix), "/", 2)[0]
			if targetModule != ownModule {
				t.Errorf("%s: module %q must not directly import sibling module %q (%q)", relPath, ownModule, targetModule, importPath)
			}
		}
		forbidLegacyImports(t, relPath, importPath)
	}
}

func forbidLegacyImports(t *testing.T, relPath, importPath string) {
	t.Helper()
	for _, legacy := range legacyInternalPrefixes {
		if importPath == legacy || strings.HasPrefix(importPath, legacy+"/") {
			t.Errorf("%s: modular packages must not import legacy package %q", relPath, importPath)
		}
	}
}

func moduleNameFromRelPath(relPath string) string {
	trimmed := strings.TrimPrefix(relPath, "modules/")
	return strings.SplitN(trimmed, "/", 2)[0]
}

func isStdlibImport(importPath string) bool {
	firstSegment := strings.SplitN(importPath, "/", 2)[0]
	return !strings.Contains(firstSegment, ".")
}
