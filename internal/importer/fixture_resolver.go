package importer

import (
	"fmt"
	"strings"

	"github.com/plate-platform/assure-api/internal/parser"
)

// ─── Stage 4b: Fixture Resolver ────────────────────────────────
//
// Goal: Build a mapping from fixture parameter names (e.g.
// "loginPage") to their class definitions (e.g. "LoginPage"),
// and index all class methods with their extracted steps.
//
// This enables the Helper Resolver (Stage 4c) to inline
// fixture.method() calls into concrete test steps.
//
// Input:  ASTCache
// Output: FixtureMap

// ResolveFixtures scans all parsed files for test.extend() fixture
// definitions and class declarations, building a complete fixture
// map for the project.
func ResolveFixtures(cache *ASTCache) (*FixtureMap, []string) {
	var warnings []string
	fm := &FixtureMap{
		FixtureToClass: make(map[string]string),
		ClassMethods:   make(map[string][]parser.ASTStep),
		ClassFields:    make(map[string]map[string]parser.ASTClassField),
	}

	// Pass 1: collect all class definitions across all files
	classIndex := make(map[string][]parser.ASTClassMethod) // className → methods
	for relPath, ast := range cache.Files {
		for _, cd := range ast.ClassDefs {
			if _, exists := classIndex[cd.Name]; exists {
				warnings = append(warnings, fmt.Sprintf("duplicate class %q in %s", cd.Name, relPath))
			}
			classIndex[cd.Name] = cd.Methods
			// Index class fields for POM field resolution
			if len(cd.Fields) > 0 {
				if _, exists := fm.ClassFields[cd.Name]; !exists {
					fm.ClassFields[cd.Name] = make(map[string]parser.ASTClassField)
				}
				for _, f := range cd.Fields {
					fm.ClassFields[cd.Name][f.Name] = f
				}
			}
		}
	}

	// Pass 2: collect fixture→class mappings from test.extend({})
	for _, ast := range cache.Files {
		for _, fcm := range ast.FixtureClassMap {
			fm.FixtureToClass[fcm.FixtureName] = fcm.ClassName
		}
	}

	// Pass 3: heuristic — if a fixture has no explicit class mapping,
	// try a naming convention match (loginPage → LoginPage)
	for _, ast := range cache.Files {
		for _, fix := range ast.Fixtures {
			if _, mapped := fm.FixtureToClass[fix.Name]; mapped {
				continue
			}
			// Try PascalCase: loginPage → LoginPage
			candidate := toPascalCase(fix.Name)
			if _, exists := classIndex[candidate]; exists {
				fm.FixtureToClass[fix.Name] = candidate
			}
		}
	}

	// Pass 4: for each class that's referenced by a fixture, index its
	// methods into ClassMethods as "ClassName.methodName"
	for fixtureName, className := range fm.FixtureToClass {
		methods, found := classIndex[className]
		if !found {
			warnings = append(warnings, fmt.Sprintf("fixture %q maps to class %q but class not found", fixtureName, className))
			continue
		}
		for _, m := range methods {
			key := className + "." + m.Name
			fm.ClassMethods[key] = m.Steps
		}
	}

	// Also index all class methods regardless of fixture mapping,
	// so bare class references (e.g. from imports) can be resolved.
	for className, methods := range classIndex {
		for _, m := range methods {
			key := className + "." + m.Name
			if _, exists := fm.ClassMethods[key]; !exists {
				fm.ClassMethods[key] = m.Steps
			}
		}
	}

	fmt.Printf("[fixture_resolver]   → %d fixture→class mappings, %d class methods indexed\n",
		len(fm.FixtureToClass), len(fm.ClassMethods))

	return fm, warnings
}

// toPascalCase converts camelCase to PascalCase: "loginPage" → "LoginPage"
func toPascalCase(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
