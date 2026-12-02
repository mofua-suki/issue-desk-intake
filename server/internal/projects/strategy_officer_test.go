package projects

import (
	"context"
	"encoding/json"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/store"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// tokenCall sends path with a PC token instead of the screen session.
func (f *fixture) tokenCall(method, path, token string, input any) (int, Object) {
	f.t.Helper()
	raw, _ := json.Marshal(input)
	r := httptest.NewRequest(method, "http://127.0.0.1:8787"+path, strings.NewReader(string(raw)))
	if method == "POST" {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	out := Object{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (f *fixture) addToken(id, name, token string, delegated bool) {
	f.t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if _, e := f.db.AddPCToken(ctx, store.PCTokenRecord{ID: id, Name: name, Hash: auth.Hash(token), IssuedAt: now}); e != nil {
		f.t.Fatal(e)
	}
	if delegated {
		if _, e := f.db.SetDelegated(ctx, id, true, now); e != nil {
			f.t.Fatal(e)
		}
	}
}

// hostdNamed answers one hostd token as the given host name. The fixture's auth
// store has no shared database, where hostd tokens are kept.
type hostdNamed struct {
	*store.AuthStore
	hash, name string
}

func (h hostdNamed) HostdToken(_ context.Context, hash string) (auth.Token, bool, error) {
	if hash != h.hash {
		return auth.Token{}, false, nil
	}
	return auth.Token{Name: h.name}, true, nil
}

// keyCall sends path from the NAS itself with a fresh one-time key (X-Desk-Key) or
// relay ticket (auth.RelayKeyHeader), and checks the key was consumed, so the
// request was authenticated before the route decided.
func (f *fixture) keyCall(path, header string, input any) (int, Object) {
	f.t.Helper()
	key := uuid() + uuid()[:7]
	hash := auth.Hash(key)
	if header == auth.RelayKeyHeader {
		hash = auth.RelayKeyHash(key)
	}
	ctx := context.Background()
	if e := f.db.AddCLIKey(ctx, hash, f.options.Now().Add(time.Minute)); e != nil {
		f.t.Fatal(e)
	}
	raw, _ := json.Marshal(input)
	r := httptest.NewRequest("POST", "http://127.0.0.1:8787"+path, strings.NewReader(string(raw)))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://127.0.0.1:8787")
	r.Header.Set(header, key)
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	if unused, e := f.db.ConsumeCLIKey(ctx, hash, f.options.Now()); e != nil || unused {
		f.t.Fatal("一時キーで認証されていない", header, unused, e)
	}
	out := Object{}
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

// creationOperations are every operation that starts, changes, approves, creates or files a new project.
var creationOperations = []string{"/api/projects", "/api/projects/" + id + "/chat", "/api/projects/" + id + "/approve", "/api/projects/" + id + "/create", "/api/projects/" + id + "/file"}

func creationBody(path string, p Object) Object {
	switch {
	case path == "/api/projects":
		return Object{"id": id, "text": "別のプロジェクト"}
	case strings.HasSuffix(path, "/chat"):
		return Object{"text": "名前を変える"}
	case strings.HasSuffix(path, "/approve"):
		return Object{"fingerprint": p["fingerprint"]}
	}
	return Object{}
}

// 設定で指名した参謀のトークンは、運用の代行も利用者の発言も無しに、相談から作成まで進められる。
// 同意には参謀からの送信であることと送り手のPC名が残る。
func TestProjectStrategyOfficerCreatesWithoutUserStatement(t *testing.T) {
	f := newFixture(t)
	if code, v := f.call("/api/projects", Object{"id": id, "text": "プロジェクトを作る"}); code != 202 {
		t.Fatalf("create %d %v", code, v)
	}
	f.wait("ready")
	if code, v := f.call("/api/projects/"+id+"/chat", Object{"text": "説明を足す"}); code != 202 {
		t.Fatalf("chat %d %v", code, v)
	}
	p := f.wait("ready")
	// 起票（file）も送れる。登録前なので状態の検査で断られ、権限では断られない。
	if code, v := f.call("/api/projects/"+id+"/file", Object{}); code != 409 {
		t.Fatalf("file %d %v", code, v)
	}
	if code, v := f.call("/api/projects/"+id+"/approve", Object{"fingerprint": p["fingerprint"]}); code != 200 {
		t.Fatalf("approve %d %v", code, v)
	}
	p = f.wait("registered")
	// 参謀のトークンは運用の代行が無くても一覧と詳細を読める。
	if code, _ := f.tokenCall("GET", "/api/projects", officerToken, nil); code != 200 {
		t.Fatal("参謀のトークンが一覧を読めない", code)
	}
	if code, read := f.tokenCall("GET", "/api/projects/"+id, officerToken, nil); code != 200 || read["fingerprint"] != p["fingerprint"] {
		t.Fatal("参謀のトークンが詳細を読めない", code, read)
	}
	approval := fleet.ObjectOrEmpty(p["approval"])
	if approval["via"] != "strategy-officer" || approval["pc"] != "officer" || approval["statement"] != nil || approval["fingerprint"] != p["fingerprint"] || f.git.createCalls != 1 {
		t.Fatal("参謀の同意を記録して作成していない", approval, f.git.createCalls)
	}
}

// 画面、参謀以外のPC別トークン（運用の代行付きを含む）、参謀と同じ名前の hostd トークン、一時キー・中継の一時キーからの作成系の操作は、理由を示して403で断り、相談を変えない。
// 読取（GET）の権限は今のまま（画面と運用代行トークン）。
func TestProjectCreationRejectsSendersOtherThanStrategyOfficer(t *testing.T) {
	f := newFixture(t)
	if code, v := f.call("/api/projects", Object{"id": id, "text": "プロジェクトを作る"}); code != 202 {
		t.Fatalf("create %d %v", code, v)
	}
	p := f.wait("ready")
	plain := "idk_" + strings.Repeat("a", 43)
	delegate := "idk_" + strings.Repeat("b", 43)
	f.addToken("t1", "plain-pc", plain, false)
	f.addToken("t2", "nas", delegate, true)
	// 参謀と同じ名前の hostd トークンを、hostd の保存先（共有DB）の代わりに用意する。
	hostd := "idh_" + strings.Repeat("h", 43)
	a, e := auth.New(auth.Config{PublicURL: "http://127.0.0.1:8787", Now: f.options.Now}, hostdNamed{&store.AuthStore{SQLite: f.db}, auth.Hash(hostd), "officer"})
	if e != nil {
		t.Fatal(e)
	}
	f.options.Auth = a
	f.restart()
	senders := map[string]func(string, Object) (int, Object){
		"screen":    func(path string, body Object) (int, Object) { return f.screenCall(path, body) },
		"plain-pc":  func(path string, body Object) (int, Object) { return f.tokenCall("POST", path, plain, body) },
		"delegated": func(path string, body Object) (int, Object) { return f.tokenCall("POST", path, delegate, body) },
		"hostd":     func(path string, body Object) (int, Object) { return f.tokenCall("POST", path, hostd, body) },
		"cli-key":   func(path string, body Object) (int, Object) { return f.keyCall(path, "X-Desk-Key", body) },
		"relay-key": func(path string, body Object) (int, Object) { return f.keyCall(path, auth.RelayKeyHeader, body) },
	}
	for name, send := range senders {
		for _, path := range creationOperations {
			code, v := send(path, creationBody(path, p))
			if code != 403 || !strings.Contains(fleet.Text(v["error"]), "参謀のPC別トークンからだけ") {
				t.Fatalf("%s %s: %d %v", name, path, code, v)
			}
		}
	}
	after := f.wait("ready")
	if f.git.createCalls != 0 || after["approval"] != nil || len(fleet.List(after["messages"])) != len(fleet.List(p["messages"])) {
		t.Fatal("断った操作が相談を変えた", after, f.git.createCalls)
	}
	if w := projectGET(f, "/api/projects/"+id); w.Code != 200 {
		t.Fatal("画面が相談を読めない", w.Code)
	}
	if code, read := f.tokenCall("GET", "/api/projects/"+id, delegate, nil); code != 200 || read["fingerprint"] != p["fingerprint"] {
		t.Fatal("運用代行トークンが相談を読めない", code, read)
	}
	if code, _ := f.tokenCall("GET", "/api/projects", plain, nil); code != 403 {
		t.Fatal("代行の無いトークンが相談を読めた", code)
	}
}

// 参謀が指名されていない設定では、作成系の操作を参謀だったトークンを含むすべての送り手から断る（画面へ戻さない）。
func TestProjectCreationClosedWithoutStrategyOfficer(t *testing.T) {
	f := newFixture(t)
	if code, v := f.call("/api/projects", Object{"id": id, "text": "プロジェクトを作る"}); code != 202 {
		t.Fatalf("create %d %v", code, v)
	}
	p := f.wait("ready")
	f.options.StrategyOfficer = ""
	f.restart()
	delegate := "idk_" + strings.Repeat("b", 43)
	f.addToken("t2", "nas", delegate, true)
	senders := map[string]func(string, Object) (int, Object){
		"screen":    func(path string, body Object) (int, Object) { return f.screenCall(path, body) },
		"officer":   func(path string, body Object) (int, Object) { return f.call(path, body) },
		"delegated": func(path string, body Object) (int, Object) { return f.tokenCall("POST", path, delegate, body) },
	}
	for name, send := range senders {
		for _, path := range creationOperations {
			code, v := send(path, creationBody(path, p))
			if code != 403 || !strings.Contains(fleet.Text(v["error"]), "指名されていない") {
				t.Fatalf("%s %s: %d %v", name, path, code, v)
			}
		}
	}
	if f.git.createCalls != 0 || f.wait("ready")["approval"] != nil {
		t.Fatal("指名の無い設定で作成へ進んだ")
	}
	if w := projectGET(f, "/api/projects"); w.Code != 200 {
		t.Fatal("指名の無い設定で画面が一覧を読めない", w.Code)
	}
	// 指名が外れたトークンは、運用の代行が無ければ読めない。
	if code, _ := f.tokenCall("GET", "/api/projects/"+id, officerToken, nil); code != 403 {
		t.Fatal("指名の無い設定で代行の無いトークンが読めた", code)
	}
}
