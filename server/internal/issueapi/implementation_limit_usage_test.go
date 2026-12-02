package issueapi

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/fleet"
)

func grantForRetry(t *testing.T, f *fixture, target string, expires time.Time, revoked any) {
	t.Helper()
	_, err := f.pg.Exec(`INSERT INTO permission_grants(id,kind,target,expires_at,revoked_at,evidence_quote,evidence_stated_at,created_by,created_at) VALUES('grant-1','implementation-limit-retry',$1,$2,$3,'許可', $4,'test',$4)`, target, expires, revoked, time.Now())
	if err != nil {
		t.Fatal(err)
	}
}
func retryInput(action string) Object {
	return Object{"id": "11111111-1111-4111-8111-111111111111", "project": "owner/repo", "number": 1, "action": action, "text": "原因を確認し修正します", "implementationLimitRetry": true}
}
func TestImplementationLimitRetryUsage(t *testing.T) {
	for _, status := range []string{"failed", "held"} {
		for _, action := range []string{"retry", "reply"} {
			t.Run(status+"/"+action, func(t *testing.T) {
				f := usageHoldFixture(t, 101, 0, 100)
				if status == "failed" {
					if _, err := f.pg.Exec(`UPDATE jobs SET status='failed',hold_reason=NULL WHERE id=$1`, f.job); err != nil {
						t.Fatal(err)
					}
				}
				grantForRetry(t, f, "owner/repo", time.Now().Add(time.Hour), nil)
				code, v := f.call("POST", "/api/comment", "delegate", retryInput(action))
				if code != 200 {
					t.Fatalf("%d %#v", code, v)
				}
				job, err := f.options.Jobs.Get(f.ctx, f.job)
				if err != nil {
					t.Fatal(err)
				}
				a := fleet.Items(job.View["overLimitApprovals"])
				if job.Status != "queued" || len(a) != 1 {
					t.Fatalf("%s %#v", job.Status, a)
				}
				approval := fleet.ObjectOrEmpty(a[0])
				if approval["grantId"] != "grant-1" || approval["kind"] != "usage" {
					t.Fatal(approval)
				}
			})
		}
	}
}
func TestImplementationLimitRetryRunAndUsage(t *testing.T) {
	f := usageHoldFixture(t, 101, 0, 100)
	f.options.RunLimit = 4
	f.restart()
	if _, err := f.pg.Exec(`UPDATE jobs SET status='failed',hold_reason=NULL,generation=3 WHERE id=$1`, f.job); err != nil {
		t.Fatal(err)
	}
	grantForRetry(t, f, "owner/repo", time.Now().Add(time.Hour), nil)
	code, v := f.call("POST", "/api/comment", "delegate", retryInput("retry"))
	if code != 200 {
		t.Fatalf("%d %#v", code, v)
	}
	job, err := f.options.Jobs.Get(f.ctx, f.job)
	if err != nil {
		t.Fatal(err)
	}
	a := fleet.Items(job.View["overLimitApprovals"])
	if len(a) != 1 {
		t.Fatal(a)
	}
	approval := fleet.ObjectOrEmpty(a[0])
	if approval["kind"] != "run_and_usage" || approval["grantId"] != "grant-1" || approval["usageLimit"] != float64(100) || !strings.Contains(fmt.Sprint(approval["usageReason"]), "上限") {
		t.Fatal(approval)
	}
}
func TestImplementationLimitRetryGrantLimits(t *testing.T) {
	for _, name := range []string{"two", "missing", "expired", "revoked", "other"} {
		t.Run(name, func(t *testing.T) {
			f := usageHoldFixture(t, 101, 0, 100)
			expiry := time.Now().Add(time.Hour)
			target := "owner/repo"
			var revoked any
			if name == "expired" {
				expiry = time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
			}
			if name == "revoked" {
				revoked = time.Now()
			}
			if name == "other" {
				target = "owner/other"
			}
			if name != "missing" {
				grantForRetry(t, f, target, expiry, revoked)
			}
			if name == "two" {
				if _, err := f.pg.Exec(`UPDATE jobs SET view=jsonb_set(view,'{overLimitApprovals}','[{"grantId":"a"},{"grantId":"b"}]'::jsonb) WHERE id=$1`, f.job); err != nil {
					t.Fatal(err)
				}
			}
			code, v := f.call("POST", "/api/comment", "delegate", retryInput("retry"))
			reason := "有効な期限付き上限許可がありません"
			if name == "two" {
				reason = "累計2回"
			}
			if code != 409 || !strings.Contains(fmt.Sprint(v), reason) {
				t.Fatalf("%d %#v", code, v)
			}
		})
	}
}
func TestImplementationLimitRetryExistingPaths(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		tokens, generation, limit int
		grant                     bool
		wantApproval              bool
	}{
		{"runs", 10, 3, 4, true, true},
		{"unknown", -1, 1, 10, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := usageHoldFixture(t, tc.tokens, tc.generation, 100)
			f.options.RunLimit = int64(tc.limit)
			f.restart()
			if _, err := f.pg.Exec(`UPDATE jobs SET status='failed',hold_reason=NULL WHERE id=$1`, f.job); err != nil {
				t.Fatal(err)
			}
			if tc.grant {
				grantForRetry(t, f, "owner/repo", time.Now().Add(time.Hour), nil)
			}
			code, v := f.call("POST", "/api/comment", "delegate", retryInput("retry"))
			if code != 200 {
				t.Fatalf("%d %#v", code, v)
			}
			job, err := f.options.Jobs.Get(f.ctx, f.job)
			if err != nil {
				t.Fatal(err)
			}
			approvals := fleet.Items(job.View["overLimitApprovals"])
			if tc.wantApproval {
				if len(approvals) != 1 || fleet.ObjectOrEmpty(approvals[0])["grantId"] != "grant-1" || fleet.ObjectOrEmpty(approvals[0])["kind"] != nil {
					t.Fatal(approvals)
				}
			} else if len(approvals) != 0 {
				t.Fatal(approvals)
			}
		})
	}
	for _, tc := range []struct {
		name, actor string
		change      func(Object)
		want        int
	}{
		{"screen", "screen", func(Object) {}, 400}, {"undelegated", "nas", func(Object) {}, 403}, {"empty", "delegate", func(o Object) { o["text"] = "" }, 400}, {"combined", "delegate", func(o Object) {
			o["overLimitStatement"] = "共通番号1の上限超過を承認します"
			o["instructionAt"] = "2026-11-01T08:58:00+09:00"
		}, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := usageHoldFixture(t, 101, 0, 100)
			input := retryInput("retry")
			tc.change(input)
			code, v := f.call("POST", "/api/comment", tc.actor, input)
			if code != tc.want {
				t.Fatalf("%d %#v", code, v)
			}
		})
	}
}
