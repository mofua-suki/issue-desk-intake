package ai

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

// Codex sends --output-schema as an OpenAI strict structured output. The API
// rejects the whole call (HTTP 400 invalid_json_schema) when an object schema
// lists a property that is not in "required", or allows additional properties.
// The intake then fails every consultation within seconds, so every schema the
// server ships must pass these rules after the transport conversion.
func TestServerSchemasSatisfyCodexStrictOutput(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "schemas", "*.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no schemas found")
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err := json.Unmarshal(data, &document); err != nil {
				t.Fatal(err)
			}
			codexSchema(document)
			for _, problem := range strictProblems(document, "$") {
				t.Error(problem)
			}
		})
	}
}

func TestStrictProblemsReportsOptionalProperty(t *testing.T) {
	schema := map[string]any{"type": "object", "additionalProperties": false, "required": []any{"known"}, "properties": map[string]any{"known": map[string]any{"type": "boolean"}, "none": map[string]any{"type": "boolean"}}}
	problems := strictProblems(schema, "$")
	if len(problems) != 1 {
		t.Fatalf("problems: %v", problems)
	}
}

func strictProblems(schema map[string]any, path string) []string {
	var problems []string
	if properties, ok := schema["properties"].(map[string]any); ok {
		if schema["additionalProperties"] != false {
			problems = append(problems, path+": additionalProperties must be false")
		}
		required := map[string]bool{}
		if list, ok := schema["required"].([]any); ok {
			for _, name := range list {
				if text, ok := name.(string); ok {
					required[text] = true
				}
			}
		}
		var missing []string
		for name := range properties {
			if !required[name] {
				missing = append(missing, name)
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("%s: required lacks %v", path, missing))
		}
	}
	for _, keyword := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		if entries, ok := schema[keyword].(map[string]any); ok {
			names := make([]string, 0, len(entries))
			for name := range entries {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				if child, ok := entries[name].(map[string]any); ok {
					problems = append(problems, strictProblems(child, path+"."+keyword+"."+name)...)
				}
			}
		}
	}
	for _, keyword := range []string{"items", "additionalProperties", "contains", "not", "if", "then", "else"} {
		if child, ok := schema[keyword].(map[string]any); ok {
			problems = append(problems, strictProblems(child, path+"."+keyword)...)
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if entries, ok := schema[keyword].([]any); ok {
			for i, entry := range entries {
				if child, ok := entry.(map[string]any); ok {
					problems = append(problems, strictProblems(child, fmt.Sprintf("%s.%s[%d]", path, keyword, i))...)
				}
			}
		}
	}
	return problems
}
