package issueapi

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/testutil"
)

func fixtureAssignments(t *testing.T) map[string]any {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(`{"pollSeconds":300,"hosts":{"nas":{"maxImplementations":1,"repositories":{"owner/repo":{"rank":1}}},"other":{"maxImplementations":1}},"repositories":{}}`), &raw); err != nil {
		t.Fatal(err)
	}
	a, err := fleet.NormalizeAssignments(raw)
	if err != nil {
		t.Fatal(err)
	}
	return a.Output
}

type handoverAPI struct{ *fakeAPI }

func (a handoverAPI) Pages(ctx context.Context, route string) ([]Object, error) {
	if strings.HasSuffix(route, "/labels") {
		return []Object{{"id": 42, "name": "host/gt12"}, {"id": 43, "name": "host/surface"}}, nil
	}
	return a.fakeAPI.Pages(ctx, route)
}
func (a handoverAPI) Do(ctx context.Context, method, route string, data, out any) error {
	if method == "PUT" && strings.HasSuffix(route, "/labels") {
		return nil
	}
	return a.fakeAPI.Do(ctx, method, route, data, out)
}

func TestShippedAssignmentsHandoverPostgres(t *testing.T) {
	output := testutil.ShippedAssignments(t)
	if _, ok := output["hosts"].([]string); !ok {
		t.Fatalf("hosts must be an array: %T", output["hosts"])
	}
	f := newFixture(t)
	f.options.Config["assignments"] = output
	f.options.Gitea = handoverAPI{f.api}
	f.api.issue["body"] = "<!-- issue-desk:11111111-1111-4111-8111-111111111111 -->"
	f.restart()
	for i, tc := range []struct {
		host   string
		status int
	}{{"gt12", 200}, {"unknown-host", 400}, {"surface", 200}, {"a9-max", 400}} {
		input := Object{"id": fmt.Sprintf("%08d-1111-4111-8111-111111111111", i+1), "project": "owner/repo", "number": 2, "host": tc.host}
		code, value := f.call("POST", "/api/handover", "screen", input)
		if code != tc.status || (code == 200 && fleet.ObjectOrEmpty(value)["host"] != tc.host) {
			t.Fatalf("%s: %d %v", tc.host, code, value)
		}
	}
	if f.api.commentCalls != 2 {
		t.Fatalf("comments: %d", f.api.commentCalls)
	}
}

func TestShippedAssignmentsHome(t *testing.T) {
	output := testutil.ShippedAssignments(t)
	s := &Service{}
	for repo, value := range fleet.ObjectOrEmpty(output["repositories"]) {
		if got := s.home(strings.ToUpper(repo), Object{"assignments": output}); got != value {
			t.Fatalf("%s: %q != %v", repo, got, value)
		}
	}
	if got := s.home("unknown/repo", Object{"assignments": output}); got != "" {
		t.Fatal(got)
	}
}

func TestCloseOwnerUsesAssignmentRepresentativePostgres(t *testing.T) {
	for _, tc := range []struct {
		name, actor, host string
		allowed           bool
	}{
		{"nas other host", "nas", "other", false},
		{"nas no mapping", "nas", "", false},
		{"other nas host", "other", "nas", false},
		{"other no mapping", "other", "", false},
		{"other own host", "other", "other", true},
		{"delegate other host", "delegate", "nas", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			input := Object{"id": "55555555-5555-4555-8555-555555555555", "project": "owner/repo", "number": 1, "reason": "resolved", "description": "対応済み", "comment": "終了"}
			assignments := fixtureAssignments(t)
			repositories := map[string]any{}
			if tc.host != "" {
				repositories["owner/repo"] = tc.host
			}
			assignments["repositories"] = repositories
			f.options.Config["assignments"] = assignments
			entered := make(chan struct{})
			release := make(chan struct{})
			f.options.Answer = func(ctx context.Context, _ Object) (Object, error) {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
				return Object{"decision": "decline"}, nil
			}
			f.restart()
			defer close(release)
			code, value := f.call("POST", "/api/issues/close", tc.actor, input)
			wantCode := 403
			if tc.allowed {
				wantCode = 200
			}
			if code != wantCode {
				t.Fatalf("close: got %d %v, want %d", code, value, wantCode)
			}
			if tc.allowed {
				select {
				case <-entered:
				case <-time.After(30 * time.Second):
					t.Fatal("review callback was not reached")
				}
			}
			var count int
			if err := f.app.DB().QueryRowContext(f.ctx, "SELECT count(*) FROM close_requests WHERE id = ?", input["id"]).Scan(&count); err != nil {
				t.Fatal(err)
			}
			wantCount := 0
			if tc.allowed {
				wantCount = 1
			}
			if count != wantCount {
				t.Fatalf("saved requests: got %d, want %d", count, wantCount)
			}
			if tc.allowed {
				record, err := f.s.read(f.ctx, "close_requests", fleet.Text(input["id"]))
				if err != nil || record["status"] != "reviewing" {
					t.Fatalf("reviewing request: %v, %v", record, err)
				}
			}
		})
	}
}

func TestAssignmentHasHost(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		host  string
		want  bool
	}{
		{"normalized", []string{"nas", "other"}, "other", true},
		{"decoded", []any{"nas", "other"}, "nas", true},
		{"unknown", []any{"nas"}, "other", false},
		{"case sensitive", []string{"nas"}, "NAS", false},
		{"missing", nil, "nas", false},
		{"empty", []any{}, "nas", false},
		{"mixed", []any{map[string]any{"host": "nas"}, 1, "other"}, "nas", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := assignmentHasHost(tc.value, tc.host); got != tc.want {
				t.Fatalf("assignmentHasHost(%v, %q) = %v, want %v", tc.value, tc.host, got, tc.want)
			}
		})
	}
}
