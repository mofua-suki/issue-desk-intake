package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCodexSchemaTransportKeepsLocalUniqueValidation(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		valid        bool
	}{
		{"distinct", `{"uniqueItems":[1,2]}`, true},
		{"duplicate", `{"uniqueItems":[1,1]}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := testRequest(t, "codex")
			source := []byte(`{"type":"object","additionalProperties":false,"required":["uniqueItems"],"properties":{"uniqueItems":{"anyOf":[{"type":"array","items":{"type":"integer"},"uniqueItems":true},{"type":"null"}]}}}`)
			if err := os.WriteFile(request.SchemaFile, source, 0600); err != nil {
				t.Fatal(err)
			}
			var transport string
			calls := 0
			runner := Runner{Execute: func(_ context.Context, r ProcessRequest) (ProcessResult, error) {
				if r.Arguments[0] == "login" {
					return ProcessResult{Stdout: []byte("Logged in using ChatGPT")}, nil
				}
				calls++
				output := ""
				for i, arg := range r.Arguments {
					if arg == "--output-schema" {
						transport = r.Arguments[i+1]
					}
					if arg == "-o" {
						output = r.Arguments[i+1]
					}
				}
				raw, err := os.ReadFile(transport)
				if err != nil {
					t.Fatal(err)
				}
				var schema map[string]any
				if err = json.Unmarshal(raw, &schema); err != nil {
					t.Fatal(err)
				}
				props := schema["properties"].(map[string]any)
				array := props["uniqueItems"].(map[string]any)["anyOf"].([]any)[0].(map[string]any)
				if _, found := array["uniqueItems"]; found {
					t.Fatal("provider rejected unsupported uniqueItems")
				}
				if _, found := props["uniqueItems"]; !found {
					t.Fatal("property was removed")
				}
				if transport == request.SchemaFile {
					t.Fatal("original schema used for transport")
				}
				if err = os.WriteFile(output, []byte(tc.answer), 0600); err != nil {
					t.Fatal(err)
				}
				return ProcessResult{Stdout: []byte(`{"type":"turn.completed","usage":{"input_tokens":3,"cached_input_tokens":0,"output_tokens":1}}`)}, nil
			}}
			_, err := runner.Call(context.Background(), request)
			if tc.valid && err != nil {
				t.Fatal(err)
			}
			var failure *Failure
			if !tc.valid && (!errors.As(err, &failure) || failure.Kind != "format") {
				t.Fatalf("duplicate accepted: %v", err)
			}
			if calls != 1 {
				t.Fatalf("calls=%d", calls)
			}
			raw, readErr := os.ReadFile(request.SchemaFile)
			if readErr != nil || string(raw) != string(source) {
				t.Fatal("original schema changed")
			}
			if _, statErr := os.Stat(transport); !os.IsNotExist(statErr) {
				t.Fatal("transport schema left behind")
			}
		})
	}
}

// Codex strict output rejects the whole call with invalid_json_schema when an
// object schema leaves a property out of required or allows extra properties.
// The transport copy of every shipped schema must satisfy both rules.
func TestShippedSchemasSatisfyCodexStrictOutput(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "schemas", "*.schema.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("schemas: %v %d", err, len(files))
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			transport, err := writeCodexSchema(t.TempDir(), raw)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := os.ReadFile(transport)
			if err != nil {
				t.Fatal(err)
			}
			var document map[string]any
			if err = json.Unmarshal(encoded, &document); err != nil {
				t.Fatal(err)
			}
			for _, problem := range codexStrictProblems(document, "#") {
				t.Error(problem)
			}
		})
	}
}

func TestCodexSchemaRequiresOptionalPropertyOnlyInTransport(t *testing.T) {
	source := `{"type":"object","additionalProperties":false,"required":["a"],"properties":{"a":{"type":"string"},"none":{"type":"boolean"}}}`
	var original map[string]any
	if err := json.Unmarshal([]byte(source), &original); err != nil {
		t.Fatal(err)
	}
	if problems := codexStrictProblems(original, "#"); len(problems) != 1 {
		t.Fatalf("original problems = %v", problems)
	}
	codexSchema(original)
	if problems := codexStrictProblems(original, "#"); len(problems) != 0 {
		t.Fatalf("transport problems = %v", problems)
	}
	required := original["required"].([]any)
	if len(required) != 2 || required[0] != "a" || required[1] != "none" {
		t.Fatalf("required = %v", required)
	}
	file := filepath.Join(t.TempDir(), "schema.json")
	if err := os.WriteFile(file, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	schema, err := Compile(file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Validate(schema, []byte(`{"a":"ok"}`)); err != nil {
		t.Fatalf("original schema must keep none optional: %v", err)
	}
}

func codexStrictProblems(node any, path string) []string {
	problems := []string{}
	switch value := node.(type) {
	case map[string]any:
		if properties, ok := value["properties"].(map[string]any); ok {
			required := map[string]bool{}
			if list, ok := value["required"].([]any); ok {
				for _, name := range list {
					if text, ok := name.(string); ok {
						required[text] = true
					}
				}
			}
			for name := range properties {
				if !required[name] {
					problems = append(problems, fmt.Sprintf("%s: property %q is not in required", path, name))
				}
			}
			if value["additionalProperties"] != false {
				problems = append(problems, fmt.Sprintf("%s: additionalProperties must be false", path))
			}
		}
		for key, child := range value {
			problems = append(problems, codexStrictProblems(child, path+"/"+key)...)
		}
	case []any:
		for i, child := range value {
			problems = append(problems, codexStrictProblems(child, fmt.Sprintf("%s/%d", path, i))...)
		}
	}
	return problems
}
