package adminapi

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/store"
)

const officerID = "dddddddd-dddd-4ddd-8ddd-dddddddddddd"

// officerFixture designates the strategy-officer token (without delegation).
func officerFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.token["officer"] = "idk_" + strings.Repeat("o", 43)
	if _, e := f.db.AddPCToken(context.Background(), store.PCTokenRecord{ID: officerID, Name: "strategy-officer", Hash: auth.Hash(f.token["officer"]), IssuedAt: f.now}); e != nil {
		t.Fatal(e)
	}
	f.options.StrategyOfficer = "strategy-officer"
	f.restart()
	return f
}

func (f *fixture) audits() []string {
	f.t.Helper()
	rows, e := f.db.DB().Query("SELECT actor,action FROM admin_audit ORDER BY id")
	if e != nil {
		f.t.Fatal(e)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var actor, action string
		if e = rows.Scan(&actor, &action); e != nil {
			f.t.Fatal(e)
		}
		out = append(out, actor+" "+action)
	}
	return out
}

// 参謀のトークンは代行なしでPCトークンを一覧・発行・付け外し・取り消しでき、値は発行の応答にだけ出て、監査に参謀が残る。
func TestStrategyOfficerIssuesRevokesAndDelegatesTokens(t *testing.T) {
	f := officerFixture(t)
	code, value := f.call("POST", "/api/tokens", "officer", map[string]any{"name": "strategy-officer-pc"})
	status(t, code, 201, value)
	issued := obj(value)
	secret := str(issued["token"])
	if !regexp.MustCompile(`^idk_[A-Za-z0-9_-]{43}$`).MatchString(secret) || issued["name"] != "strategy-officer-pc" || issued["delegate"] != false {
		t.Fatal(value)
	}
	if token, found, e := f.db.PCToken(context.Background(), auth.Hash(secret)); e != nil || !found || token.Name != "strategy-officer-pc" {
		t.Fatal("発行した値で認証できない", token, found, e)
	}
	id := str(issued["id"])
	code, value = f.call("GET", "/api/tokens", "officer", nil)
	status(t, code, 200, value)
	raw, _ := json.Marshal(value)
	if strings.Contains(string(raw), secret) || !strings.Contains(string(raw), `"strategy-officer-pc"`) {
		t.Fatal("一覧に値が出た、または発行したトークンが無い", string(raw))
	}
	for _, c := range []struct {
		body map[string]any
		code int
	}{{map[string]any{"name": "strategy-officer-pc"}, 409}, {map[string]any{"name": "Bad_Name"}, 400}, {map[string]any{"name": "strategy-officer-x", "delegate": true}, 400},
		// Worker などほかのPCの名前（予約の接頭辞の無い名前）では発行できない。
		{map[string]any{"name": "gt12-pro"}, 403}, {map[string]any{"name": "nas"}, 403}, {map[string]any{"name": "strategy-officerx"}, 403}} {
		code, value = f.call("POST", "/api/tokens", "officer", c.body)
		status(t, code, c.code, value)
	}
	for _, delegate := range []bool{true, false} {
		code, value = f.call("POST", "/api/tokens/"+id+"/delegate", "officer", map[string]any{"delegate": delegate})
		status(t, code, 200, value)
		if obj(value)["delegate"] != delegate {
			t.Fatal(value)
		}
	}
	code, value = f.call("POST", "/api/tokens/"+id+"/revoke", "officer", map[string]any{})
	status(t, code, 200, value)
	if _, found, e := f.db.PCToken(context.Background(), auth.Hash(secret)); e != nil || found {
		t.Fatal("取り消したトークンが残った", found, e)
	}
	code, value = f.call("POST", "/api/tokens/"+id+"/revoke", "officer", map[string]any{})
	status(t, code, 404, value)
	want := []string{"token:strategy-officer token:issue", "token:strategy-officer token:delegate", "token:strategy-officer token:delegate", "token:strategy-officer token:revoke"}
	if got := f.audits(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatal("監査の送り手・操作", got)
	}
}

// 参謀は自分のトークンを取り消せず、自分の運用の代行も外せない（付けることはできる）。
func TestStrategyOfficerCannotLockItselfOut(t *testing.T) {
	f := officerFixture(t)
	code, value := f.call("POST", "/api/tokens/"+officerID+"/delegate", "officer", map[string]any{"delegate": true})
	status(t, code, 200, value)
	code, value = f.call("POST", "/api/tokens/"+officerID+"/delegate", "officer", map[string]any{"delegate": false})
	status(t, code, 409, value)
	code, value = f.call("POST", "/api/tokens/"+officerID+"/revoke", "officer", map[string]any{})
	status(t, code, 409, value)
	if token, found, e := f.db.PCToken(context.Background(), auth.Hash(f.token["officer"])); e != nil || !found || !token.Delegated {
		t.Fatal("参謀のトークンか代行が消えた", token, found, e)
	}
}

// 参謀以外のPC別トークン（代行付きを含む）・hostd・一時キーはトークンの操作を断られ、画面は一覧と付け外しだけを今までどおりできる。
// 参謀が指名されていなければ、参謀だったトークンも断られる。
func TestTokenOperationsForOtherSenders(t *testing.T) {
	f := officerFixture(t)
	target := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	operations := []struct {
		method, path string
		body         map[string]any
	}{
		{"GET", "/api/tokens", nil},
		{"POST", "/api/tokens", map[string]any{"name": "other-pc"}},
		{"POST", "/api/tokens/" + target + "/delegate", map[string]any{"delegate": true}},
		{"POST", "/api/tokens/" + target + "/revoke", map[string]any{}},
	}
	for _, credential := range []string{"worker", "delegate", "hostd", "cli"} {
		for _, op := range operations {
			code, value := f.call(op.method, op.path, credential, op.body)
			status(t, code, 403, value)
		}
	}
	for i, want := range []int{200, 403, 200, 403} {
		code, value := f.call(operations[i].method, operations[i].path, "screen", operations[i].body)
		status(t, code, want, value)
	}
	if got := f.audits(); len(got) != 1 || got[0] != "screen token:delegate" {
		t.Fatal("画面の付け外しの監査", got)
	}
	f.options.StrategyOfficer = ""
	f.restart()
	for _, op := range operations {
		code, value := f.call(op.method, op.path, "officer", op.body)
		status(t, code, 403, value)
	}
}

// hostdNamed answers every hostd token as the given host name.
type hostdNamed struct {
	*store.SQLite
	name string
}

func (h hostdNamed) HostdToken(context.Context, string) (auth.Token, bool, error) {
	return auth.Token{Name: h.name}, true, nil
}

// 参謀は自分が発行したトークンだけを取り消し・付け外しでき、ほかのPCのトークン（同じ名前で発行し直されたものを含む）は403。
// 監査の対象は <id>:<name>。参謀と同じ名前の hostd トークンは参謀として扱わない。
func TestStrategyOfficerActsOnlyOnTokensItIssued(t *testing.T) {
	f := officerFixture(t)
	worker := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, op := range []struct {
		path string
		body map[string]any
	}{
		{"/api/tokens/" + worker + "/delegate", map[string]any{"delegate": true}},
		{"/api/tokens/bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb/delegate", map[string]any{"delegate": false}},
		{"/api/tokens/" + worker + "/revoke", map[string]any{}},
	} {
		code, value := f.call("POST", op.path, "officer", op.body)
		status(t, code, 403, value)
	}
	if token, found, e := f.db.PCToken(context.Background(), auth.Hash(f.token["worker"])); e != nil || !found || token.Delegated {
		t.Fatal("参謀がほかのPCのトークンを変えた", token, found, e)
	}
	code, value := f.call("POST", "/api/tokens", "officer", map[string]any{"name": "strategy-officer-helper"})
	status(t, code, 201, value)
	id := str(obj(value)["id"])
	code, value = f.call("POST", "/api/tokens/"+id+"/delegate", "officer", map[string]any{"delegate": true})
	status(t, code, 200, value)
	// 管理CLIで同じ名前を発行し直したトークンは、参謀が発行したものではない。
	if _, e := f.db.RevokePCToken(context.Background(), "strategy-officer-helper"); e != nil {
		t.Fatal(e)
	}
	reissued := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
	if _, e := f.db.AddPCToken(context.Background(), store.PCTokenRecord{ID: reissued, Name: "strategy-officer-helper", Hash: auth.Hash("idk_" + strings.Repeat("e", 43)), IssuedAt: f.now}); e != nil {
		t.Fatal(e)
	}
	code, value = f.call("POST", "/api/tokens/"+reissued+"/revoke", "officer", map[string]any{})
	status(t, code, 403, value)
	rows, e := f.db.DB().Query("SELECT action,target FROM admin_audit ORDER BY id")
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	targets := []string{}
	for rows.Next() {
		var action, target string
		if e = rows.Scan(&action, &target); e != nil {
			t.Fatal(e)
		}
		targets = append(targets, action+" "+target)
	}
	if want := []string{"token:issue " + id + ":strategy-officer-helper", "token:delegate " + id + ":strategy-officer-helper"}; strings.Join(targets, "|") != strings.Join(want, "|") {
		t.Fatal("監査の対象", targets)
	}

	a, e := auth.New(auth.Config{PublicURL: "http://127.0.0.1:8787", Now: func() time.Time { return f.now }}, hostdNamed{f.db, "strategy-officer"})
	if e != nil {
		t.Fatal(e)
	}
	f.options.Auth = a
	f.restart()
	for _, op := range []struct {
		method, path string
		body         map[string]any
	}{
		{"GET", "/api/tokens", nil},
		{"POST", "/api/tokens", map[string]any{"name": "from-hostd"}},
		{"POST", "/api/tokens/" + id + "/delegate", map[string]any{"delegate": false}},
		{"POST", "/api/tokens/" + reissued + "/revoke", map[string]any{}},
	} {
		code, value = f.call(op.method, op.path, "hostd", op.body)
		status(t, code, 403, value)
	}
}
