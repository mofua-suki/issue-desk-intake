package adminapi

import (
	"net/http"
	"testing"
)

func TestFailurePatternsRecordAndList(t *testing.T) {
	f := newFixture(t)
	input := map[string]any{"id": "failure-1", "kind": "reply", "project": "owner/repo", "what": "誤った範囲", "cause": "確認不足", "next": "範囲を確認", "evidence": "issue 1"}
	code, value := f.call(http.MethodPost, "/api/failure-patterns", "delegate", input)
	status(t, code, 200, value)
	result := value.(map[string]any)
	if result["created"] != true {
		t.Fatal(result)
	}
	record := result["record"].(map[string]any)
	for _, key := range []string{"id", "kind", "project", "what", "cause", "next", "evidence"} {
		if record[key] != input[key] {
			t.Fatalf("%s: %v", key, record)
		}
	}
	if record["pc"] != "delegate" || record["at"] != iso(f.now) {
		t.Fatal(record)
	}
	input["what"] = "変更"
	code, value = f.call(http.MethodPost, "/api/failure-patterns", "delegate", input)
	status(t, code, 200, value)
	if value.(map[string]any)["created"] != false || value.(map[string]any)["record"].(map[string]any)["what"] != "誤った範囲" {
		t.Fatal(value)
	}
	f.restart()
	for _, tc := range []struct {
		query string
		count int
	}{{"", 1}, {"?kind=reply&project=owner%2Frepo", 1}, {"?kind=filing", 0}, {"?project=other%2Frepo", 0}} {
		code, value = f.call(http.MethodGet, "/api/failure-patterns"+tc.query, "delegate", nil)
		status(t, code, 200, value)
		page := value.(map[string]any)
		count, _ := integer(page["total"])
		if count != int64(tc.count) {
			t.Fatal(page)
		}
		if tc.count == 1 && page["items"].([]any)[0].(map[string]any)["what"] != "誤った範囲" {
			t.Fatal(page)
		}
	}
}

func TestFailurePatternsRejectNonDelegate(t *testing.T) {
	f := newFixture(t)
	input := map[string]any{"id": "failure-1", "kind": "reply", "what": "失敗", "cause": "原因", "next": "対策", "evidence": "issue 1"}
	_, before := f.call(http.MethodGet, "/api/failure-patterns", "delegate", nil)
	for _, credential := range []string{"worker", "cli", "screen"} {
		code, value := f.call(http.MethodPost, "/api/failure-patterns", credential, input)
		status(t, code, 403, value)
	}
	_, after := f.call(http.MethodGet, "/api/failure-patterns", "delegate", nil)
	if before.(map[string]any)["total"] != after.(map[string]any)["total"] {
		t.Fatalf("before=%v after=%v", before, after)
	}
}
