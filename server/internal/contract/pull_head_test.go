package contract

import "testing"

func TestPullHeadIsAcceptsDeletedBranchRef(t *testing.T) {
	for _, tc := range []struct {
		name string
		head map[string]any
		want bool
	}{
		{"branch exists", map[string]any{"ref": "work", "label": "work"}, true},
		{"branch deleted", map[string]any{"ref": "refs/pull/9/head", "label": "work"}, true},
		{"deleted branch of another name", map[string]any{"ref": "refs/pull/9/head", "label": "other"}, false},
		{"another PR ref", map[string]any{"ref": "refs/pull/8/head", "label": "work"}, false},
		{"other branch", map[string]any{"ref": "other", "label": "other"}, false},
		{"no head", nil, false},
	} {
		if got := PullHeadIs(tc.head, 9, "work"); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
	if PullHeadIs(map[string]any{"ref": "", "label": ""}, 9, "") {
		t.Error("an empty branch must not match")
	}
}
