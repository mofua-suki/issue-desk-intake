package ai

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
)

// Codex strict output does not support uniqueItems and rejects the whole call
// (invalid_json_schema) when an object leaves a property out of required. Only
// the transport copy drops uniqueItems and lists every property as required;
// Call still validates answers against the original schema.
func writeCodexSchema(work string, data []byte) (string, error) {
	var document map[string]any
	if err := json.Unmarshal(data, &document); err != nil {
		return "", failed("schema", "AI回答のスキーマが不正です", false)
	}
	codexSchema(document)
	encoded, err := json.Marshal(document)
	if err != nil {
		return "", err
	}
	file := filepath.Join(work, "codex-schema.json")
	if err := os.WriteFile(file, encoded, 0600); err != nil {
		return "", err
	}
	return file, nil
}

func codexSchema(schema map[string]any) {
	delete(schema, "uniqueItems")
	if properties, ok := schema["properties"].(map[string]any); ok {
		requireEveryProperty(schema, properties)
	}
	// These values are maps of schemas, not schemas themselves. In particular,
	// a property named uniqueItems must retain its definition and required entry.
	for _, keyword := range []string{"properties", "patternProperties", "$defs", "definitions", "dependentSchemas"} {
		if entries, ok := schema[keyword].(map[string]any); ok {
			for _, entry := range entries {
				if child, ok := entry.(map[string]any); ok {
					codexSchema(child)
				}
			}
		}
	}
	for _, keyword := range []string{"items", "additionalProperties", "contains", "not", "if", "then", "else", "propertyNames", "unevaluatedProperties", "unevaluatedItems"} {
		if child, ok := schema[keyword].(map[string]any); ok {
			codexSchema(child)
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf", "prefixItems"} {
		if entries, ok := schema[keyword].([]any); ok {
			for _, entry := range entries {
				if child, ok := entry.(map[string]any); ok {
					codexSchema(child)
				}
			}
		}
	}
}

// An optional property stays optional in the original schema, so the answer is
// still checked against it locally; the transport copy only makes the model
// always fill it.
func requireEveryProperty(schema, properties map[string]any) {
	listed := map[string]bool{}
	required := []any{}
	if existing, ok := schema["required"].([]any); ok {
		for _, name := range existing {
			if text, ok := name.(string); ok {
				listed[text] = true
			}
			required = append(required, name)
		}
	}
	missing := []string{}
	for name := range properties {
		if !listed[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return
	}
	sort.Strings(missing)
	for _, name := range missing {
		required = append(required, name)
	}
	schema["required"] = required
}
