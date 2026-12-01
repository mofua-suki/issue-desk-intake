package projects

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/gitea"
	"issue-desk-intake/server/internal/store"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func registerBody(repo, placement string) Object {
	return Object{
		"repository":  repo,
		"placement":   placement,
		"description": "既存リポジトリの登録テスト",
		"testCommand": []any{"{node}", "--test"},
		"autoMerge":   true,
		"autoDeploy":  false,
	}
}

func (f *fixture) waitRecord(recordID, status string) Object {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.s.mu.Lock()
		p, e := f.s.load(context.Background(), recordID)
		busy := f.s.running[recordID]
		f.s.mu.Unlock()
		if e == nil && p["status"] == status && !busy {
			return p
		}
		time.Sleep(time.Millisecond)
	}
	p, _ := f.s.Snapshot(context.Background(), recordID)
	f.t.Fatalf("record %s status did not become %s: %v", recordID, status, p)
	return nil
}

func (f *fixture) waitRegisterWaiting(recordID string) Object {
	f.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		f.s.mu.Lock()
		p, e := f.s.load(context.Background(), recordID)
		busy := f.s.running[recordID]
		f.s.mu.Unlock()
		if e == nil && p["status"] == "registering" && !busy && fleet.Text(fleet.ObjectOrEmpty(p["creation"])["waiting"]) != "" {
			return p
		}
		time.Sleep(time.Millisecond)
	}
	p, _ := f.s.Snapshot(context.Background(), recordID)
	f.t.Fatalf("record %s did not settle into registering wait: %v", recordID, p)
	return nil
}

// 参謀のトークンで Gitea に既にあるリポジトリを登録すると、相談・同意・リポジトリ作成を通らずに
// Preflight・Publish・Registered が呼ばれ、進み具合と結果を参謀のトークンで読める。
// 同じリポジトリの重複登録は 409 で断る。
func TestProjectRegisterExistingRepositoryByStrategyOfficer(t *testing.T) {
	f := newFixture(t)
	f.git.repo = Object{"id": float64(42), "default_branch": "main"}
	var answerCalls, preflightCalls, registrationCalls, registeredCalls, submitCalls atomic.Int32
	f.options.Answer = func(context.Context, Object) (Object, error) {
		answerCalls.Add(1)
		return answer(), nil
	}
	f.options.Preflight = func(_ context.Context, d, entry Object) error {
		preflightCalls.Add(1)
		if d["placement"] != "a9max" || entry["name"] != "owner/demo" || entry["displayName"] != "demo" || entry["autoMerge"] != true || entry["autoDeploy"] != false {
			t.Errorf("unexpected preflight arguments: d=%v entry=%v", d, entry)
		}
		return nil
	}
	f.options.Registration = func(ctx context.Context, recordID string, d, entry Object) (bool, error) {
		registrationCalls.Add(1)
		if d["placement"] != "a9max" || entry["name"] != "owner/demo" {
			t.Errorf("unexpected registration arguments: d=%v entry=%v", d, entry)
		}
		if e := f.s.Mark(ctx, recordID, "assignPull", Object{"number": float64(7)}); e != nil {
			return false, e
		}
		return true, nil
	}
	f.options.Registered = func(_ context.Context, entry Object) error {
		registeredCalls.Add(1)
		if entry["name"] != "owner/demo" {
			t.Errorf("unexpected registered entry: %v", entry)
		}
		return nil
	}
	f.options.Submit = func(context.Context, Object) ([]Object, error) {
		submitCalls.Add(1)
		return []Object{{"number": float64(1)}}, nil
	}
	f.restart()

	code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
	if code != 202 {
		t.Fatalf("register %d %v", code, accepted)
	}
	recordID := fleet.Text(accepted["id"])
	if !uuidPattern.MatchString(recordID) || accepted["mode"] != "register" {
		t.Fatalf("unexpected register response: %v", accepted)
	}
	f.waitRecord(recordID, "registered")

	code, read := f.tokenCall("GET", "/api/projects/"+recordID, officerToken, nil)
	if code != 200 {
		t.Fatalf("GET detail %d %v", code, read)
	}
	if read["status"] != "registered" || read["mode"] != "register" || read["approval"] != nil || read["definition"] != nil || read["filing"] != nil || len(fleet.List(read["messages"])) != 0 {
		t.Fatalf("unexpected registered record: %v", read)
	}
	requestedBy := fleet.ObjectOrEmpty(read["requestedBy"])
	if requestedBy["via"] != "strategy-officer" || requestedBy["pc"] != "officer" {
		t.Fatalf("unexpected requestedBy: %v", requestedBy)
	}
	steps := fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(read["creation"])["steps"])
	if fleet.ObjectOrEmpty(steps["registered"])["name"] != "owner/demo" || fleet.Int64(fleet.ObjectOrEmpty(steps["assignPull"])["number"]) != 7 {
		t.Fatalf("unexpected steps: %v", steps)
	}
	if code, _ := f.tokenCall("GET", "/api/projects", officerToken, nil); code != 200 {
		t.Fatalf("GET list %d", code)
	}
	if answerCalls.Load() != 0 || submitCalls.Load() != 0 || f.git.createCalls != 0 || f.git.commits != 0 || f.git.grants != 0 {
		t.Fatalf("consultation/create/filing ran: answer=%d submit=%d create=%d commits=%d grants=%d", answerCalls.Load(), submitCalls.Load(), f.git.createCalls, f.git.commits, f.git.grants)
	}
	if preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 1 {
		t.Fatalf("registration hooks not called once: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
	}

	// 登録専用の記録では相談・同意・作成・起票の操作を受け付けない。
	for _, action := range []string{"chat", "approve", "create", "file"} {
		if code, v := f.call("/api/projects/"+recordID+"/"+action, Object{}); code != 409 {
			t.Fatalf("register record accepted %s: %d %v", action, code, v)
		}
	}

	// 同じリポジトリの重複登録（大文字小文字違いを含む）は 409 で断る。
	code, dup := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
	if code != 409 || !strings.Contains(fleet.Text(dup["error"]), "既に登録") {
		t.Fatalf("duplicate register: %d %v", code, dup)
	}
	if preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 1 {
		t.Fatalf("duplicate re-ran registration hooks: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
	}
}

// 実際の Registration（Preflight・Publish・Registered）を通して、担当表 PR がマージされる前は
// registering のままマージ待ちを示し（registered にしない）、マージ後にローカル設定へ反映して
// registered になることを確かめる。
func TestProjectRegisterUsesRealRegistrationPreflightAndPublish(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.json")
	if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
		t.Fatal(e)
	}
	baseSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headSHA := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	mergeSHA := "cccccccccccccccccccccccccccccccccccccccc"
	baseFiles := map[string]DeskFile{
		assignmentsFile: {Text: `{"hosts":{"a9max":{"repositories":{}}}}`, SHA: "sha-assign"},
		fleetFile:       {Text: `{"hosts":{"a9max":{"repositories":[]}}}`, SHA: "sha-fleet"},
	}
	var mu sync.Mutex
	headFiles := map[string]DeskFile{}
	prMerged := false
	var prCreated, mergeSubmitted, repoCreated atomic.Int32
	giteaMock := apiFunc(func(_ context.Context, method, route string, payload, out any) error {
		mu.Lock()
		defer mu.Unlock()
		var value any
		switch {
		case method == "POST" && route == "/user/repos":
			repoCreated.Add(1)
			return errors.New("unexpected repository creation")
		case method == "GET" && route == "/repos/owner/demo":
			value = Object{"id": float64(42), "default_branch": "main"}
		case method == "GET" && route == "/repos/owner/desk":
			value = Object{"default_branch": "main"}
		case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/pulls/main/"):
			return &gitea.Error{Status: 404}
		case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/branches/"):
			return &gitea.Error{Status: 404}
		case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/contents/"):
			parts := strings.SplitN(strings.TrimPrefix(route, "/repos/owner/desk/contents/"), "?ref=", 2)
			file, ref := parts[0], parts[1]
			source := baseFiles
			if ref == headSHA {
				source = headFiles
			}
			item, ok := source[file]
			if !ok {
				return &gitea.Error{Status: 404}
			}
			value = Object{"content": base64.StdEncoding.EncodeToString([]byte(item.Text)), "sha": item.SHA}
		case method == "POST" && route == "/repos/owner/desk/contents":
			body := fleet.ObjectOrEmpty(payload)
			for _, raw := range fleet.List(body["files"]) {
				item := fleet.ObjectOrEmpty(raw)
				decoded, err := base64.StdEncoding.DecodeString(fleet.Text(item["content"]))
				if err != nil {
					return err
				}
				headFiles[fleet.Text(item["path"])] = DeskFile{Text: string(decoded), SHA: "head-sha"}
			}
			value = Object{"commit": Object{"sha": headSHA}}
		case method == "POST" && route == "/repos/owner/desk/pulls":
			prCreated.Add(1)
			value = Object{"number": float64(9), "head": Object{"sha": headSHA}, "html_url": "https://gitea.invalid/owner/desk/pulls/9"}
		case method == "GET" && route == "/repos/owner/desk/pulls/9":
			if prMerged {
				value = Object{"number": float64(9), "state": "closed", "merged": true, "merge_commit_sha": mergeSHA, "merge_base": baseSHA, "head": Object{"sha": headSHA}}
			} else {
				value = Object{"number": float64(9), "state": "open", "merged": false, "merge_base": baseSHA, "head": Object{"sha": headSHA}}
			}
		case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/pulls/9/files"):
			files := []Object{}
			for name := range headFiles {
				files = append(files, Object{"filename": name, "status": "changed"})
			}
			value = files
		default:
			return errors.New("unexpected route: " + method + " " + route)
		}
		if out != nil {
			raw, _ := json.Marshal(value)
			return json.Unmarshal(raw, out)
		}
		return nil
	})
	var reloaded atomic.Int32
	submitMerge := func(_ context.Context, v Object) (string, error) {
		mergeSubmitted.Add(1)
		if v["repo"] != "owner/desk" || fleet.Int64(v["number"]) != 9 {
			t.Errorf("unexpected merge request: %v", v)
		}
		return "merge-req-1", nil
	}
	reg := NewRegistration(RegistrationOptions{
		Gitea:          giteaMock,
		Repo:           "owner/desk",
		ConfigFile:     configFile,
		RuntimeDir:     dir,
		ValidateConfig: func(Object) error { return nil },
		Reload:         func(Object) error { reloaded.Add(1); return nil },
		SubmitMerge:    submitMerge,
		MergeResult:    func(context.Context, string) (Object, error) { return nil, nil },
	})
	f.options.Gitea = giteaMock
	f.options.ConfigFile = configFile
	f.options.RuntimeDir = dir
	f.options.Preflight = reg.Preflight
	f.options.Registration = reg.Publish
	f.options.Registered = reg.Registered
	f.restart()
	reg.Attach(f.s)

	body := registerBody("owner/demo", "a9max")
	code, accepted := f.call("/api/projects/register", body)
	if code != 202 {
		t.Fatalf("register %d %v", code, accepted)
	}
	recordID := fleet.Text(accepted["id"])

	// マージ前は registered にならず registering のまま、結果にマージ待ちを示す。
	waiting := f.waitRegisterWaiting(recordID)
	if reloaded.Load() != 0 || prCreated.Load() != 1 || mergeSubmitted.Load() != 1 || repoCreated.Load() != 0 {
		t.Fatalf("before merge: pr=%d merge=%d reload=%d create=%d record=%v", prCreated.Load(), mergeSubmitted.Load(), reloaded.Load(), repoCreated.Load(), waiting)
	}
	code, read := f.tokenCall("GET", "/api/projects/"+recordID, officerToken, nil)
	if code != 200 || read["status"] != "registering" {
		t.Fatalf("GET before merge: %d %v", code, read)
	}
	creation := fleet.ObjectOrEmpty(read["creation"])
	if !strings.Contains(fleet.Text(creation["waiting"]), "マージ") {
		t.Fatalf("merge wait not visible in GET response: %v", read)
	}
	steps := fleet.ObjectOrEmpty(creation["steps"])
	if fleet.ObjectOrEmpty(steps["assignMerge"])["merged"] != false || steps["registered"] != nil {
		t.Fatalf("unexpected steps before merge: %v", steps)
	}

	// マージ前に同じ登録を再送しても重複 PR・マージ依頼は作らず、同じ記録でマージ待ちのまま保つ。
	code, resent := f.call("/api/projects/register", body)
	if code != 202 || fleet.Text(resent["id"]) != recordID {
		t.Fatalf("resend before merge: %d %v", code, resent)
	}
	f.waitRegisterWaiting(recordID)
	if prCreated.Load() != 1 || mergeSubmitted.Load() != 1 || reloaded.Load() != 0 {
		t.Fatalf("resend before merge repeated writes: pr=%d merge=%d reload=%d", prCreated.Load(), mergeSubmitted.Load(), reloaded.Load())
	}

	// PR のマージが完了した後は、続きからローカル設定へ反映して registered になる。
	mu.Lock()
	for name, file := range headFiles {
		baseFiles[name] = file
	}
	prMerged = true
	mu.Unlock()

	code, resumed := f.call("/api/projects/register", body)
	if code != 202 || fleet.Text(resumed["id"]) != recordID {
		t.Fatalf("resend after merge: %d %v", code, resumed)
	}
	p := f.waitRecord(recordID, "registered")
	if prCreated.Load() != 1 || mergeSubmitted.Load() != 1 || reloaded.Load() != 1 || repoCreated.Load() != 0 {
		t.Fatalf("unexpected real registration calls: pr=%d merge=%d reload=%d create=%d record=%v", prCreated.Load(), mergeSubmitted.Load(), reloaded.Load(), repoCreated.Load(), p)
	}
	code, read = f.tokenCall("GET", "/api/projects/"+recordID, officerToken, nil)
	if code != 200 || read["status"] != "registered" || fleet.ObjectOrEmpty(read["creation"])["waiting"] != nil {
		t.Fatalf("GET after merge: %d %v", code, read)
	}
	steps = fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(read["creation"])["steps"])
	if fleet.ObjectOrEmpty(steps["assignMerge"])["merged"] != true || fleet.ObjectOrEmpty(steps["registered"])["name"] != "owner/demo" {
		t.Fatalf("unexpected steps after merge: %v", steps)
	}
	raw, err := os.ReadFile(configFile)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := parseObject(string(raw))
	if err != nil || len(fleet.List(cfg["repositories"])) != 1 {
		t.Fatalf("local config not updated: %v %v", cfg, err)
	}
}

// 担当表 PR 作成後やローカル設定反映後に失敗して registration_failed になった記録も、
// 同じリポジトリの再送で 409 にせず同じ記録から再開し、反映済みの段を飛ばして完了する。
func TestProjectRegisterResumesPartialFailuresWithoutDuplicateConflict(t *testing.T) {
	t.Run("after-pull-failure", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		baseSHA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		headSHA := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		mergeSHA := "cccccccccccccccccccccccccccccccccccccccc"
		baseFiles := map[string]DeskFile{
			assignmentsFile: {Text: `{"hosts":{"a9max":{"repositories":{}}}}`, SHA: "sha-assign"},
			fleetFile:       {Text: `{"hosts":{"a9max":{"repositories":[]}}}`, SHA: "sha-fleet"},
		}
		var mu sync.Mutex
		headFiles := map[string]DeskFile{}
		var prCreated, mergeAttempts, reloaded atomic.Int32
		giteaMock := apiFunc(func(_ context.Context, method, route string, payload, out any) error {
			mu.Lock()
			defer mu.Unlock()
			var value any
			switch {
			case method == "GET" && route == "/repos/owner/demo":
				value = Object{"id": float64(42), "default_branch": "main"}
			case method == "GET" && route == "/repos/owner/desk":
				value = Object{"default_branch": "main"}
			case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/pulls/main/"):
				return &gitea.Error{Status: 404}
			case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/branches/"):
				return &gitea.Error{Status: 404}
			case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/contents/"):
				parts := strings.SplitN(strings.TrimPrefix(route, "/repos/owner/desk/contents/"), "?ref=", 2)
				file, ref := parts[0], parts[1]
				source := baseFiles
				if ref == headSHA {
					source = headFiles
				}
				item, ok := source[file]
				if !ok {
					return &gitea.Error{Status: 404}
				}
				value = Object{"content": base64.StdEncoding.EncodeToString([]byte(item.Text)), "sha": item.SHA}
			case method == "POST" && route == "/repos/owner/desk/contents":
				body := fleet.ObjectOrEmpty(payload)
				for _, raw := range fleet.List(body["files"]) {
					item := fleet.ObjectOrEmpty(raw)
					decoded, err := base64.StdEncoding.DecodeString(fleet.Text(item["content"]))
					if err != nil {
						return err
					}
					headFiles[fleet.Text(item["path"])] = DeskFile{Text: string(decoded), SHA: "head-sha"}
				}
				value = Object{"commit": Object{"sha": headSHA}}
			case method == "POST" && route == "/repos/owner/desk/pulls":
				prCreated.Add(1)
				value = Object{"number": float64(11), "head": Object{"sha": headSHA}, "html_url": "https://gitea.invalid/owner/desk/pulls/11"}
			case method == "GET" && route == "/repos/owner/desk/pulls/11":
				value = Object{"number": float64(11), "state": "open", "merged": false, "merge_base": baseSHA, "head": Object{"sha": headSHA}}
			case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/pulls/11/files"):
				files := []Object{}
				for name := range headFiles {
					files = append(files, Object{"filename": name, "status": "changed"})
				}
				value = files
			default:
				return errors.New("unexpected route: " + method + " " + route)
			}
			if out != nil {
				raw, _ := json.Marshal(value)
				return json.Unmarshal(raw, out)
			}
			return nil
		})
		reg := NewRegistration(RegistrationOptions{
			Gitea:          giteaMock,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			SubmitMerge: func(context.Context, Object) (string, error) {
				if mergeAttempts.Add(1) == 1 {
					return "", errors.New("merge queue unavailable")
				}
				return "merge-req-11", nil
			},
			MergeResult: func(context.Context, string) (Object, error) {
				return Object{"status": "merged", "mergeCommit": mergeSHA}, nil
			},
		})
		f.options.Gitea = giteaMock
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		body := registerBody("owner/demo", "a9max")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("initial register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		failed := f.waitRecord(recordID, "registration_failed")
		if prCreated.Load() != 1 || mergeAttempts.Load() != 1 || fleet.ObjectOrEmpty(failed["creation"])["waiting"] != nil {
			t.Fatalf("expected failure after PR creation: pr=%d merge=%d record=%v", prCreated.Load(), mergeAttempts.Load(), failed)
		}

		// 途中まで進んだ記録に別内容を送ると 409 で断る。
		different := registerBody("owner/demo", "a9max")
		different["autoMerge"] = false
		if code, v := f.call("/api/projects/register", different); code != 409 {
			t.Fatalf("mismatched resume: %d %v", code, v)
		}

		// 同じ内容で再送すると既存 PR の作成を飛ばして続きから完了する。
		code, resumed := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resumed["id"]) != recordID {
			t.Fatalf("resume after PR failure: %d %v", code, resumed)
		}
		f.waitRecord(recordID, "registered")
		if prCreated.Load() != 1 || mergeAttempts.Load() != 2 || reloaded.Load() != 1 {
			t.Fatalf("resume repeated PR creation or did not complete: pr=%d merge=%d reload=%d", prCreated.Load(), mergeAttempts.Load(), reloaded.Load())
		}
		if rows := decodeProjectList(t, projectGET(f, "/api/projects")); len(rows) != 1 {
			t.Fatalf("resume duplicated records: %v", rows)
		}
	})

	t.Run("after-local-config-update-failure", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "default_branch": "main"}
		var preflightCalls, registrationCalls, registeredCalls atomic.Int32
		var inLocalRepos atomic.Bool
		f.options.Repositories = func() []string {
			if inLocalRepos.Load() {
				return []string{"owner/demo"}
			}
			return nil
		}
		f.options.Preflight = func(context.Context, Object, Object) error {
			preflightCalls.Add(1)
			return nil
		}
		f.options.Registration = func(ctx context.Context, recordID string, _, _ Object) (bool, error) {
			registrationCalls.Add(1)
			if e := f.s.Mark(ctx, recordID, "assignPull", Object{"number": float64(12)}); e != nil {
				return false, e
			}
			if e := f.s.Mark(ctx, recordID, "assignMerge", Object{"id": "merge-12", "merged": true}); e != nil {
				return false, e
			}
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error {
			if registeredCalls.Add(1) == 1 {
				// ローカル設定へ書き込まれて Repositories() に反映された直後に失敗した状態を再現する。
				inLocalRepos.Store(true)
				return errors.New("reload failed after write")
			}
			return nil
		}
		f.restart()

		body := registerBody("owner/demo", "a9max")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("initial register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRecord(recordID, "registration_failed")
		if !inLocalRepos.Load() {
			t.Fatal("local repositories did not record partial write")
		}

		// Repositories() に既に入っていても、失敗記録の再送は 409 にせず続き（Registered）から再開する。
		code, resumed := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resumed["id"]) != recordID {
			t.Fatalf("resume after local config write: %d %v", code, resumed)
		}
		f.waitRecord(recordID, "registered")
		if preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 2 {
			t.Fatalf("completed stages were not skipped on resume: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}

		// 完了後の再送は 409 で断る。
		if code, dup := f.call("/api/projects/register", body); code != 409 || !strings.Contains(fleet.Text(dup["error"]), "既に登録") {
			t.Fatalf("duplicate after resumed completion: %d %v", code, dup)
		}
	})
}

// 画面、参謀以外の PC 別トークン（運用の代行付きを含む）、参謀と同名の hostd トークン、
// 一時キー・中継キーは POST /api/projects/register を 403 で断る。
// 参謀が未指名の設定ではすべての送り手を 403 で断る。
func TestProjectRegisterRejectsSendersOtherThanStrategyOfficer(t *testing.T) {
	f := newFixture(t)
	f.git.repo = Object{"id": float64(42), "default_branch": "main"}
	var preflightCalls, registrationCalls atomic.Int32
	f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
	f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
		registrationCalls.Add(1)
		return true, nil
	}
	plain := "idk_" + strings.Repeat("a", 43)
	delegate := "idk_" + strings.Repeat("b", 43)
	f.addToken("t1", "plain-pc", plain, false)
	f.addToken("t2", "nas", delegate, true)
	hostd := "idh_" + strings.Repeat("h", 43)
	a, e := auth.New(auth.Config{PublicURL: "http://127.0.0.1:8787", Now: f.options.Now}, hostdNamed{&store.AuthStore{SQLite: f.db}, auth.Hash(hostd), "officer"})
	if e != nil {
		t.Fatal(e)
	}
	f.options.Auth = a
	f.restart()

	body := registerBody("owner/demo", "a9max")
	senders := map[string]func(string, Object) (int, Object){
		"screen":    func(path string, b Object) (int, Object) { return f.screenCall(path, b) },
		"plain-pc":  func(path string, b Object) (int, Object) { return f.tokenCall("POST", path, plain, b) },
		"delegated": func(path string, b Object) (int, Object) { return f.tokenCall("POST", path, delegate, b) },
		"hostd":     func(path string, b Object) (int, Object) { return f.tokenCall("POST", path, hostd, b) },
		"cli-key":   func(path string, b Object) (int, Object) { return f.keyCall(path, "X-Desk-Key", b) },
		"relay-key": func(path string, b Object) (int, Object) { return f.keyCall(path, auth.RelayKeyHeader, b) },
	}
	for name, send := range senders {
		code, v := send("/api/projects/register", body)
		if code != 403 || !strings.Contains(fleet.Text(v["error"]), "参謀のPC別トークンからだけ") {
			t.Fatalf("%s: %d %v", name, code, v)
		}
	}

	f.options.StrategyOfficer = ""
	f.restart()
	for name, send := range map[string]func(string, Object) (int, Object){
		"screen":    func(path string, b Object) (int, Object) { return f.screenCall(path, b) },
		"officer":   func(path string, b Object) (int, Object) { return f.call(path, b) },
		"delegated": func(path string, b Object) (int, Object) { return f.tokenCall("POST", path, delegate, b) },
	} {
		code, v := send("/api/projects/register", body)
		if code != 403 || !strings.Contains(fleet.Text(v["error"]), "指名されていない") {
			t.Fatalf("no officer %s: %d %v", name, code, v)
		}
	}
	if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || f.git.createCalls != 0 {
		t.Fatalf("rejected requests ran registration or creation: preflight=%d registration=%d create=%d", preflightCalls.Load(), registrationCalls.Load(), f.git.createCalls)
	}
}

// Gitea に存在しないリポジトリ・既に登録済みのリポジトリ・不正な入力・owner 未設定・登録先未設定は
// それぞれ仕様どおりの応答コードで断り、リポジトリの作成や担当表の更新を行わない。
func TestProjectRegisterRejectsMissingRepoDuplicateAndInvalidInput(t *testing.T) {
	f := newFixture(t)
	var preflightCalls, registrationCalls atomic.Int32
	f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
	f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
		registrationCalls.Add(1)
		return true, nil
	}
	f.restart()

	// Gitea にリポジトリが無いときは 404 で理由を返して断る。
	code, v := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
	if code != 404 || !strings.Contains(fleet.Text(v["error"]), "存在しません") {
		t.Fatalf("missing repo: %d %v", code, v)
	}
	if rows := decodeProjectList(t, projectGET(f, "/api/projects")); len(rows) != 0 {
		t.Fatalf("missing repo saved record: %v", rows)
	}

	// 受付の登録済み一覧に既にあるリポジトリは、Gitea への問い合わせより先に 409 で断る。
	var giteaCalls atomic.Int32
	f.options.Gitea = apiFunc(func(context.Context, string, string, any, any) error {
		giteaCalls.Add(1)
		return errors.New("gitea should not be called for duplicate")
	})
	f.options.Repositories = func() []string { return []string{"owner/demo"} }
	f.restart()
	code, v = f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
	if code != 409 || !strings.Contains(fleet.Text(v["error"]), "既に登録") || giteaCalls.Load() != 0 {
		t.Fatalf("already registered repo: %d %v giteaCalls=%d", code, v, giteaCalls.Load())
	}

	// 不正な入力（空白のみ・100文字超の displayName を含む）は 400 で断る。
	blankDisplay := registerBody("owner/demo", "a9max")
	blankDisplay["displayName"] = "   "
	longDisplay := registerBody("owner/demo", "a9max")
	longDisplay["displayName"] = strings.Repeat("a", 101)
	for name, bad := range map[string]Object{
		"no-owner":      registerBody("demo", "a9max"),
		"bad-host":      registerBody("owner/demo", "BAD HOST"),
		"blank-display": blankDisplay,
		"long-display":  longDisplay,
		"nas-deploy":    {"repository": "owner/demo", "placement": "nas", "description": "テスト", "testCommand": []any{"{node}", "--test"}, "autoMerge": true, "autoDeploy": true},
		"extra-key":     {"repository": "owner/demo", "placement": "a9max", "description": "テスト", "testCommand": []any{"{node}", "--test"}, "autoMerge": true, "autoDeploy": false, "unknown": true},
	} {
		if code, v := f.call("/api/projects/register", bad); code != 400 {
			t.Fatalf("%s: %d %v", name, code, v)
		}
	}

	// 登録先設定が利用できないときは 503 で断る。
	f.options.Repositories = func() []string { return nil }
	f.options.ConfigFile = ""
	f.restart()
	if code, v := f.call("/api/projects/register", registerBody("owner/demo", "a9max")); code != 503 {
		t.Fatalf("unavailable registration target: %d %v", code, v)
	}

	// projectCreation.owner が未設定のときは 404 で断る。
	f.options.ConfigFile = "fixture"
	f.options.Owner = ""
	f.restart()
	if code, v := f.call("/api/projects/register", registerBody("owner/demo", "a9max")); code != 404 {
		t.Fatalf("owner unset: %d %v", code, v)
	}
	if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || f.git.createCalls != 0 {
		t.Fatalf("rejected requests ran registration or creation: preflight=%d registration=%d create=%d", preflightCalls.Load(), registrationCalls.Load(), f.git.createCalls)
	}
}

// NAS 配置の待ち（PR マージ済み・NAS 未反映）は、実行中の重複送信を 409 で断りつつ、
// 待機中は同じ内容の再送および周期復旧（Recover）のどちらでも続きから完了し、
// 完了後も起票は呼ばれない。
func TestProjectRegisterNASWaitRecoversWithoutFiling(t *testing.T) {
	f := newFixture(t)
	f.git.repo = Object{"id": float64(42), "default_branch": "main"}
	entered := make(chan struct{})
	release := make(chan struct{})
	var blockFirst sync.Once
	var nasReady atomic.Bool
	var registrationCalls, submitCalls atomic.Int32
	f.options.Home = func(string) string {
		if nasReady.Load() {
			return "nas"
		}
		return ""
	}
	f.options.Registration = func(ctx context.Context, recordID string, _, _ Object) (bool, error) {
		registrationCalls.Add(1)
		blockFirst.Do(func() {
			close(entered)
			<-release
		})
		if e := f.s.Mark(ctx, recordID, "pull", Object{"number": float64(15)}); e != nil {
			return false, e
		}
		if e := f.s.Mark(ctx, recordID, "merged", Object{"commit": "dddddddddddddddddddddddddddddddddddddddd"}); e != nil {
			return false, e
		}
		return nasReady.Load(), nil
	}
	f.options.Submit = func(context.Context, Object) ([]Object, error) {
		submitCalls.Add(1)
		return []Object{{"number": float64(1)}}, nil
	}
	f.restart()

	body := registerBody("owner/demo", "nas")
	code, accepted := f.call("/api/projects/register", body)
	if code != 202 {
		t.Fatalf("register %d %v", code, accepted)
	}
	recordID := fleet.Text(accepted["id"])
	<-entered

	// 実行中の重複送信は 409 で断る。
	if code, v := f.call("/api/projects/register", body); code != 409 || !strings.Contains(fleet.Text(v["error"]), "進行中") {
		t.Fatalf("active in-progress duplicate: %d %v", code, v)
	}
	close(release)

	p := f.waitRegisterWaiting(recordID)
	if fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(p["creation"])["steps"])["registered"] != nil {
		t.Fatalf("NAS wait bypassed: %v", p)
	}
	if !strings.Contains(fleet.Text(fleet.ObjectOrEmpty(p["creation"])["waiting"]), "NAS") {
		t.Fatalf("NAS wait reason missing: %v", p)
	}

	// 待機中に内容の異なる送信は 409 で断る。
	different := registerBody("owner/demo", "nas")
	different["autoMerge"] = false
	if code, v := f.call("/api/projects/register", different); code != 409 || !strings.Contains(fleet.Text(v["error"]), "進行中") {
		t.Fatalf("mismatched waiting duplicate: %d %v", code, v)
	}

	// NAS の準備が整ったら、同じ登録の再送で続きから完了する（反映済みの Registration は再実行しない）。
	nasReady.Store(true)
	code, resumed := f.call("/api/projects/register", body)
	if code != 202 || fleet.Text(resumed["id"]) != recordID {
		t.Fatalf("resend to resume NAS wait: %d %v", code, resumed)
	}
	f.waitRecord(recordID, "registered")
	if registrationCalls.Load() != 1 || f.git.createCalls != 0 || submitCalls.Load() != 0 {
		t.Fatalf("unexpected calls after NAS resend resume: reg=%d create=%d submit=%d", registrationCalls.Load(), f.git.createCalls, submitCalls.Load())
	}

	// 別の NAS 待機記録は再起動後の Recover（作成と同じ周期復旧の仕組み）でも続きから完了する。
	nasReady.Store(false)
	f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
		if method == "GET" && route == "/repos/owner/demo2" {
			raw, _ := json.Marshal(Object{"id": float64(43), "default_branch": "main"})
			return json.Unmarshal(raw, out)
		}
		return &gitea.Error{Status: 404}
	})
	f.restart()
	code, accepted2 := f.call("/api/projects/register", registerBody("owner/demo2", "nas"))
	if code != 202 {
		t.Fatalf("second NAS register: %d %v", code, accepted2)
	}
	recordID2 := fleet.Text(accepted2["id"])
	f.waitRegisterWaiting(recordID2)
	nasReady.Store(true)
	f.restart()
	if e := f.s.Recover(context.Background()); e != nil {
		t.Fatal(e)
	}
	f.waitRecord(recordID2, "registered")
	if e := f.s.Recover(context.Background()); e != nil {
		t.Fatal(e)
	}
	if f.git.createCalls != 0 || submitCalls.Load() != 0 {
		t.Fatalf("unexpected create/filing during register recovery: create=%d submit=%d", f.git.createCalls, submitCalls.Load())
	}
}

type deskRegistrationHarness struct {
	mu           sync.Mutex
	repoExists   bool
	createdRepo  Object
	createdHead  Object
	baseFiles    map[string]DeskFile
	headFiles    map[string]DeskFile
	headStatuses map[string]string
	prNumber     int64
	prMerged     bool
	baseSHA      string
	headSHA      string
	mergeSHA     string
	prCreated    atomic.Int32
	repoCreated  atomic.Int32
}

func newDeskRegistrationHarness(placement string, repoExists bool) *deskRegistrationHarness {
	return &deskRegistrationHarness{
		repoExists: repoExists,
		baseFiles: map[string]DeskFile{
			assignmentsFile: {Text: fmt.Sprintf(`{"hosts":{%q:{"repositories":{}}}}`, placement), SHA: "sha-assign"},
			fleetFile:       {Text: fmt.Sprintf(`{"hosts":{%q:{"repositories":[]}}}`, placement), SHA: "sha-fleet"},
		},
		headFiles:    map[string]DeskFile{},
		headStatuses: map[string]string{},
		prNumber:     9,
		baseSHA:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		headSHA:      "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		mergeSHA:     "cccccccccccccccccccccccccccccccccccccccc",
	}
}

func (h *deskRegistrationHarness) Do(_ context.Context, method, route string, payload, out any) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var value any
	prRoute := fmt.Sprintf("/repos/owner/desk/pulls/%d", h.prNumber)
	switch {
	case method == "GET" && route == "/user":
		value = Object{"login": "owner"}
	case method == "POST" && route == "/user/repos":
		h.repoCreated.Add(1)
		h.repoExists = true
		h.createdRepo = Object{"id": float64(42), "default_branch": "main"}
		value = h.createdRepo
	case method == "GET" && route == "/repos/owner/demo":
		if !h.repoExists {
			return &gitea.Error{Status: 404}
		}
		if h.createdRepo != nil {
			value = h.createdRepo
		} else {
			value = Object{"id": float64(42), "default_branch": "main"}
		}
	case method == "GET" && route == "/repos/owner/demo/branches/main":
		if h.createdHead == nil {
			return &gitea.Error{Status: 404}
		}
		value = h.createdHead
	case method == "POST" && route == "/repos/owner/demo/contents":
		h.createdHead = Object{"commit": Object{"id": h.baseSHA}}
		value = Object{"commit": Object{"sha": h.baseSHA}}
	case method == "GET" && route == "/users/intake":
		value = Object{"login": "intake"}
	case method == "GET" && route == "/users/missing":
		return &gitea.Error{Status: 404}
	case method == "PUT" && route == "/repos/owner/demo/collaborators/intake":
		return nil
	case method == "GET" && route == "/repos/owner/desk":
		value = Object{"default_branch": "main"}
	case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/pulls/main/"):
		return &gitea.Error{Status: 404}
	case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/branches/"):
		return &gitea.Error{Status: 404}
	case method == "GET" && strings.HasPrefix(route, "/repos/owner/desk/contents/"):
		parts := strings.SplitN(strings.TrimPrefix(route, "/repos/owner/desk/contents/"), "?ref=", 2)
		file, ref := parts[0], parts[1]
		source := h.baseFiles
		if ref == h.headSHA {
			source = h.headFiles
		}
		item, ok := source[file]
		if !ok {
			return &gitea.Error{Status: 404}
		}
		value = Object{"content": base64.StdEncoding.EncodeToString([]byte(item.Text)), "sha": item.SHA}
	case method == "POST" && route == "/repos/owner/desk/contents":
		body := fleet.ObjectOrEmpty(payload)
		for _, raw := range fleet.List(body["files"]) {
			item := fleet.ObjectOrEmpty(raw)
			decoded, err := base64.StdEncoding.DecodeString(fleet.Text(item["content"]))
			if err != nil {
				return err
			}
			path := fleet.Text(item["path"])
			h.headFiles[path] = DeskFile{Text: string(decoded), SHA: "head-sha"}
			if fleet.Text(item["operation"]) == "create" {
				h.headStatuses[path] = "added"
			} else {
				h.headStatuses[path] = "changed"
			}
		}
		value = Object{"commit": Object{"sha": h.headSHA}}
	case method == "POST" && route == "/repos/owner/desk/pulls":
		h.prCreated.Add(1)
		value = Object{"number": float64(h.prNumber), "head": Object{"sha": h.headSHA}, "html_url": fmt.Sprintf("https://gitea.invalid/owner/desk/pulls/%d", h.prNumber)}
	case method == "GET" && route == prRoute:
		if h.prMerged {
			value = Object{"number": float64(h.prNumber), "state": "closed", "merged": true, "merge_commit_sha": h.mergeSHA, "merge_base": h.baseSHA, "head": Object{"sha": h.headSHA}}
		} else {
			value = Object{"number": float64(h.prNumber), "state": "open", "merged": false, "merge_base": h.baseSHA, "head": Object{"sha": h.headSHA}}
		}
	case method == "GET" && strings.HasPrefix(route, prRoute+"/files"):
		files := []Object{}
		for name := range h.headFiles {
			status := h.headStatuses[name]
			if status == "" {
				status = "changed"
			}
			files = append(files, Object{"filename": name, "status": status})
		}
		value = files
	default:
		return errors.New("unexpected route: " + method + " " + route)
	}
	if out != nil {
		raw, _ := json.Marshal(value)
		return json.Unmarshal(raw, out)
	}
	return nil
}

// 再送でも周期の復旧（Recover）でも、registered にする前に Gitea でリポジトリの存在を確かめ直し、
// 消えていれば registration_blocked にして理由を残す（registered にしない）。
func TestProjectRegisterRechecksGiteaRepositoryOnEveryResume(t *testing.T) {
	t.Run("resend-after-nas-wait", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "default_branch": "main"}
		var nasReady atomic.Bool
		var registeredCalls atomic.Int32
		f.options.Home = func(string) string {
			if nasReady.Load() {
				return "nas"
			}
			return ""
		}
		f.options.Registration = func(ctx context.Context, recordID string, _, _ Object) (bool, error) {
			if e := f.s.Mark(ctx, recordID, "pull", Object{"number": float64(15)}); e != nil {
				return false, e
			}
			if e := f.s.Mark(ctx, recordID, "merged", Object{"commit": "dddddddddddddddddddddddddddddddddddddddd"}); e != nil {
				return false, e
			}
			return false, nil
		}
		f.options.Registered = func(context.Context, Object) error {
			registeredCalls.Add(1)
			return nil
		}
		f.restart()

		body := registerBody("owner/demo", "nas")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRegisterWaiting(recordID)

		// NAS の準備が整う前に Gitea からリポジトリが消えた状態で再送すると registration_blocked になる。
		f.git.mu.Lock()
		f.git.repo = nil
		f.git.mu.Unlock()
		nasReady.Store(true)

		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend after repo deletion: %d %v", code, resent)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if !strings.Contains(fleet.Text(creation["reason"]), "存在しません") || creation["waiting"] != nil || registeredCalls.Load() != 0 {
			t.Fatalf("missing repo was not blocked on resend: registered=%d record=%v", registeredCalls.Load(), blockedRec)
		}
	})

	t.Run("recover-after-nas-wait", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "default_branch": "main"}
		var nasReady atomic.Bool
		var registeredCalls atomic.Int32
		f.options.Home = func(string) string {
			if nasReady.Load() {
				return "nas"
			}
			return ""
		}
		f.options.Registration = func(ctx context.Context, recordID string, _, _ Object) (bool, error) {
			if e := f.s.Mark(ctx, recordID, "pull", Object{"number": float64(16)}); e != nil {
				return false, e
			}
			if e := f.s.Mark(ctx, recordID, "merged", Object{"commit": "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"}); e != nil {
				return false, e
			}
			return false, nil
		}
		f.options.Registered = func(context.Context, Object) error {
			registeredCalls.Add(1)
			return nil
		}
		f.restart()

		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "nas"))
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRegisterWaiting(recordID)

		f.git.mu.Lock()
		f.git.repo = nil
		f.git.mu.Unlock()
		nasReady.Store(true)
		f.restart()

		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if !strings.Contains(fleet.Text(creation["reason"]), "存在しません") || creation["waiting"] != nil || registeredCalls.Load() != 0 {
			t.Fatalf("missing repo was not blocked on recover: registered=%d record=%v", registeredCalls.Load(), blockedRec)
		}
	})

	t.Run("resend-after-local-config-failure", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "default_branch": "main"}
		var registeredCalls atomic.Int32
		f.options.Registration = func(ctx context.Context, recordID string, _, _ Object) (bool, error) {
			if e := f.s.Mark(ctx, recordID, "assignPull", Object{"number": float64(17)}); e != nil {
				return false, e
			}
			if e := f.s.Mark(ctx, recordID, "assignMerge", Object{"id": "merge-17", "merged": true}); e != nil {
				return false, e
			}
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error {
			if registeredCalls.Add(1) == 1 {
				return errors.New("reload failed")
			}
			return nil
		}
		f.restart()

		body := registerBody("owner/demo", "a9max")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRecord(recordID, "registration_failed")

		f.git.mu.Lock()
		f.git.repo = nil
		f.git.mu.Unlock()

		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend after local failure: %d %v", code, resent)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		if !strings.Contains(fleet.Text(fleet.ObjectOrEmpty(blockedRec["creation"])["reason"]), "存在しません") || registeredCalls.Load() != 1 {
			t.Fatalf("missing repo after local failure was not blocked: registered=%d record=%v", registeredCalls.Load(), blockedRec)
		}
	})

	t.Run("recover-with-registered-step-before-finish", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = nil
		regSpec, err := parseRegisterRequest(registerBody("owner/demo", "a9max"))
		if err != nil {
			t.Fatal(err)
		}
		recordID := uuid()
		record := Object{
			"id":           recordID,
			"mode":         "register",
			"title":        "owner/demo",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": regSpec,
			"creation": Object{
				"steps": Object{
					"assignPull":     Object{"number": float64(18)},
					"assignMerge":    Object{"id": "merge-18", "merged": true},
					"placementReady": Object{"placement": "a9max"},
					"registered":     Object{"name": "owner/demo"},
				},
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err = f.s.save(context.Background(), record)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		if !strings.Contains(fleet.Text(fleet.ObjectOrEmpty(blockedRec["creation"])["reason"]), "存在しません") {
			t.Fatalf("registered step bypassed Gitea check: %v", blockedRec)
		}
	})

	t.Run("resend-while-waiting-for-merge", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "default_branch": "main"}
		f.options.Registration = func(ctx context.Context, recordID string, _, _ Object) (bool, error) {
			if e := f.s.Mark(ctx, recordID, "assignPull", Object{"number": float64(19)}); e != nil {
				return false, e
			}
			if e := f.s.Mark(ctx, recordID, "assignMerge", Object{"id": "merge-19", "merged": false}); e != nil {
				return false, e
			}
			return false, nil
		}
		f.restart()

		body := registerBody("owner/demo", "a9max")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRegisterWaiting(recordID)

		f.git.mu.Lock()
		f.git.repo = nil
		f.git.mu.Unlock()

		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend while waiting for merge: %d %v", code, resent)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if !strings.Contains(fleet.Text(creation["reason"]), "存在しません") || creation["waiting"] != nil {
			t.Fatalf("missing repo while waiting for merge was not blocked: %v", blockedRec)
		}
	})
}

// 担当表 PR のマージ依頼が失敗で確定した記録を再送したときは、保存済みのマージ依頼 ID を使い回さず、
// 同じ開いている PR（同じ head）に対して新しいマージ依頼を出し直して完了できる。
func TestProjectRegisterReissuesMergeRequestAfterFailure(t *testing.T) {
	t.Run("a9max-after-recover-blocked", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		h := newDeskRegistrationHarness("a9max", true)
		var mu sync.Mutex
		submittedPayloads := []Object{}
		submittedIDs := []string{}
		results := map[string]Object{}
		var reloaded atomic.Int32
		reg := NewRegistration(RegistrationOptions{
			Gitea:          h,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			SubmitMerge: func(_ context.Context, v Object) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				submittedPayloads = append(submittedPayloads, clone(v))
				reqID := fmt.Sprintf("merge-req-%d", len(submittedPayloads))
				submittedIDs = append(submittedIDs, reqID)
				return reqID, nil
			},
			MergeResult: func(_ context.Context, reqID string) (Object, error) {
				mu.Lock()
				defer mu.Unlock()
				res, ok := results[reqID]
				if !ok {
					return nil, nil
				}
				return clone(res), nil
			},
		})
		f.options.Gitea = h
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		body := registerBody("owner/demo", "a9max")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("initial register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRegisterWaiting(recordID)

		// 1回目のマージ依頼が失敗で確定し、Recover で registration_blocked になる（Recover 自体は出し直さない）。
		mu.Lock()
		results["merge-req-1"] = Object{"status": "failed"}
		mu.Unlock()
		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		if !strings.Contains(fleet.Text(fleet.ObjectOrEmpty(blockedRec["creation"])["reason"]), "マージ") {
			t.Fatalf("expected merge failure block reason: %v", blockedRec)
		}
		mu.Lock()
		firstCount := len(submittedIDs)
		mu.Unlock()
		if firstCount != 1 || h.prCreated.Load() != 1 {
			t.Fatalf("Recover unexpectedly reissued merge or PR: merges=%d prs=%d", firstCount, h.prCreated.Load())
		}

		// 2回目のマージ依頼は成功する設定にし、同じ内容で再送する。
		mu.Lock()
		results["merge-req-2"] = Object{"status": "merged", "mergeCommit": h.mergeSHA}
		mu.Unlock()
		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend after merge failure: %d %v", code, resent)
		}
		done := f.waitRecord(recordID, "registered")
		mu.Lock()
		defer mu.Unlock()
		if h.prCreated.Load() != 1 || len(submittedIDs) != 2 || submittedIDs[0] == submittedIDs[1] || reloaded.Load() != 1 {
			t.Fatalf("failed merge was not reissued on same PR: prs=%d ids=%v reload=%d", h.prCreated.Load(), submittedIDs, reloaded.Load())
		}
		if fleet.Int64(submittedPayloads[1]["number"]) != h.prNumber || fleet.Text(submittedPayloads[1]["head"]) != h.headSHA || fleet.Int64(submittedPayloads[1]["attempt"]) != 2 {
			t.Fatalf("unexpected retry merge payload: %v", submittedPayloads[1])
		}
		assignMerge := fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(done["creation"])["steps"])["assignMerge"])
		if assignMerge["id"] != "merge-req-2" || assignMerge["merged"] != true {
			t.Fatalf("unexpected assignMerge step after retry: %v", assignMerge)
		}
	})

	t.Run("nas-reissue-on-same-open-pr", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		h := newDeskRegistrationHarness("nas", true)
		var mu sync.Mutex
		submittedIDs := []string{}
		var nasReady atomic.Bool
		var reloaded atomic.Int32
		reg := NewRegistration(RegistrationOptions{
			Gitea:          h,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			Home: func(string) string {
				if nasReady.Load() {
					return "nas"
				}
				return ""
			},
			SubmitMerge: func(_ context.Context, v Object) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				reqID := fmt.Sprintf("nas-merge-%d", len(submittedIDs)+1)
				submittedIDs = append(submittedIDs, reqID)
				if fleet.Int64(v["number"]) != h.prNumber || fleet.Text(v["head"]) != h.headSHA {
					t.Errorf("unexpected NAS merge payload: %v", v)
				}
				return reqID, nil
			},
			MergeResult: func(_ context.Context, reqID string) (Object, error) {
				if reqID == "nas-merge-1" {
					return Object{"status": "failed"}, nil
				}
				if reqID == "nas-merge-2" {
					return Object{"status": "merged", "mergeCommit": h.mergeSHA}, nil
				}
				return nil, nil
			},
		})
		f.options.Gitea = h
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Home = reg.o.Home
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		body := registerBody("owner/demo", "nas")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("initial NAS register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRecord(recordID, "registration_blocked")

		nasReady.Store(true)
		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend NAS after merge failure: %d %v", code, resent)
		}
		f.waitRecord(recordID, "registered")
		mu.Lock()
		defer mu.Unlock()
		if h.prCreated.Load() != 1 || len(submittedIDs) != 2 || reloaded.Load() != 1 {
			t.Fatalf("unexpected NAS retry calls: prs=%d ids=%v reload=%d", h.prCreated.Load(), submittedIDs, reloaded.Load())
		}
	})

	t.Run("preexisting-blocked-record-with-saved-failed-id", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		h := newDeskRegistrationHarness("a9max", true)
		body := registerBody("owner/demo", "a9max")
		regSpec, err := parseRegisterRequest(body)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := PlanDeskChange(h.baseFiles, registrationEntryFromSpec(regSpec), "a9max")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range changes {
			h.headFiles[c.Path] = DeskFile{Text: c.Text, SHA: "head-sha"}
			h.headStatuses[c.Path] = "changed"
		}

		var mu sync.Mutex
		submittedIDs := []string{}
		var reloaded atomic.Int32
		reg := NewRegistration(RegistrationOptions{
			Gitea:          h,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			SubmitMerge: func(_ context.Context, v Object) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				if fleet.Int64(v["number"]) != h.prNumber || fleet.Text(v["head"]) != h.headSHA || fleet.Int64(v["attempt"]) != 2 {
					t.Errorf("unexpected reissue payload: %v", v)
				}
				reqID := "merge-req-2"
				submittedIDs = append(submittedIDs, reqID)
				return reqID, nil
			},
			MergeResult: func(_ context.Context, reqID string) (Object, error) {
				if reqID == "merge-req-1" {
					return Object{"status": "failed"}, nil
				}
				if reqID == "merge-req-2" {
					return Object{"status": "merged", "mergeCommit": h.mergeSHA}, nil
				}
				return nil, nil
			},
		})
		f.options.Gitea = h
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		// 以前の形式で assignMerge.id に失敗済みの ID が残ったまま registration_blocked の記録を用意する。
		recordID := uuid()
		saved := Object{
			"id":           recordID,
			"mode":         "register",
			"title":        "owner/demo",
			"status":       "registration_blocked",
			"messages":     []any{},
			"questions":    []any{},
			"registration": regSpec,
			"creation": Object{
				"reason": "担当表のマージが完了していません。結果を確認してください。",
				"steps": Object{
					"assignPull":  Object{"number": float64(h.prNumber), "head": h.headSHA, "base": "main", "branch": "project-assign-" + recordID},
					"assignMerge": Object{"id": "merge-req-1", "head": h.headSHA, "merged": false},
				},
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err = f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend preexisting blocked record: %d %v", code, resent)
		}
		done := f.waitRecord(recordID, "registered")
		mu.Lock()
		defer mu.Unlock()
		if h.prCreated.Load() != 0 || len(submittedIDs) != 1 || submittedIDs[0] != "merge-req-2" || reloaded.Load() != 1 {
			t.Fatalf("preexisting failed merge ID was not replaced: prs=%d ids=%v reload=%d", h.prCreated.Load(), submittedIDs, reloaded.Load())
		}
		assignMerge := fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(done["creation"])["steps"])["assignMerge"])
		if assignMerge["id"] != "merge-req-2" || assignMerge["merged"] != true {
			t.Fatalf("unexpected assignMerge step: %v", assignMerge)
		}
	})
}

// 既存の作成の流れ（mode が register でないとき）では Publish の挙動が変わらないことを確かめる。
// 非 NAS（a9max）の作成は担当表 PR のマージ完了を待たずに登録を完了し、NAS の作成は従来どおりマージと反映を待つ。
func TestPublishPreservesCreationFlowWithoutWaitingForNonNASMerge(t *testing.T) {
	t.Run("a9max-creation-does-not-wait-for-merge", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		h := newDeskRegistrationHarness("a9max", false)
		var mergeSubmitted, mergeResultCalls, reloaded atomic.Int32
		reg := NewRegistration(RegistrationOptions{
			Gitea:          h,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			SubmitMerge: func(context.Context, Object) (string, error) {
				mergeSubmitted.Add(1)
				return "create-merge-1", nil
			},
			MergeResult: func(context.Context, string) (Object, error) {
				mergeResultCalls.Add(1)
				return nil, nil
			},
		})
		f.options.Gitea = h
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Answer = func(context.Context, Object) (Object, error) {
			v := answer()
			fleet.ObjectOrEmpty(v["project"])["placement"] = "a9max"
			return v, nil
		}
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		if code, v := f.call("/api/projects", Object{"id": id, "text": "a9maxのプロジェクトを作る"}); code != 202 {
			t.Fatalf("create consultation: %d %v", code, v)
		}
		p := f.wait("ready")
		if code, v := f.call("/api/projects/"+id+"/approve", Object{"fingerprint": p["fingerprint"]}); code != 200 {
			t.Fatalf("approve: %d %v", code, v)
		}
		done := f.wait("registered")
		if h.repoCreated.Load() != 1 || h.prCreated.Load() != 1 || mergeSubmitted.Load() != 1 || mergeResultCalls.Load() != 0 || reloaded.Load() != 1 {
			t.Fatalf("a9max creation flow changed: repo=%d pr=%d merge=%d result=%d reload=%d record=%v", h.repoCreated.Load(), h.prCreated.Load(), mergeSubmitted.Load(), mergeResultCalls.Load(), reloaded.Load(), done)
		}
		steps := fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(done["creation"])["steps"])
		if fleet.ObjectOrEmpty(steps["assignMerge"])["id"] != "create-merge-1" || fleet.ObjectOrEmpty(steps["registered"])["name"] != "owner/demo" {
			t.Fatalf("unexpected creation steps: %v", steps)
		}
	})

	t.Run("nas-creation-still-waits-for-merge", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		h := newDeskRegistrationHarness("nas", false)
		var mergeDone, nasReady atomic.Bool
		var mergeSubmitted, reloaded atomic.Int32
		reg := NewRegistration(RegistrationOptions{
			Gitea:          h,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			Home: func(string) string {
				if nasReady.Load() {
					return "nas"
				}
				return ""
			},
			SubmitMerge: func(context.Context, Object) (string, error) {
				mergeSubmitted.Add(1)
				return "nas-create-merge-1", nil
			},
			MergeResult: func(context.Context, string) (Object, error) {
				if !mergeDone.Load() {
					return nil, nil
				}
				return Object{"status": "merged", "mergeCommit": h.mergeSHA}, nil
			},
		})
		f.options.Gitea = h
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Home = reg.o.Home
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		if code, v := f.call("/api/projects", Object{"id": id, "text": "NASのプロジェクトを作る"}); code != 202 {
			t.Fatalf("create consultation: %d %v", code, v)
		}
		p := f.wait("ready")
		if code, v := f.call("/api/projects/"+id+"/approve", Object{"fingerprint": p["fingerprint"]}); code != 200 {
			t.Fatalf("approve: %d %v", code, v)
		}
		waiting := f.wait("creating")
		if reloaded.Load() != 0 || fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(waiting["creation"])["steps"])["registered"] != nil {
			t.Fatalf("NAS creation did not wait for merge: reload=%d record=%v", reloaded.Load(), waiting)
		}

		mergeDone.Store(true)
		nasReady.Store(true)
		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		f.wait("registered")
		if h.repoCreated.Load() != 1 || h.prCreated.Load() != 1 || mergeSubmitted.Load() != 1 || reloaded.Load() != 1 {
			t.Fatalf("NAS creation recovery calls unexpected: repo=%d pr=%d merge=%d reload=%d", h.repoCreated.Load(), h.prCreated.Load(), mergeSubmitted.Load(), reloaded.Load())
		}
	})
}

// 作成の流れの記録がリポジトリ作成より先まで進んでいる（steps あり、または repo 記録あり）ときは、
// creation_failed・creation_blocked を含む状態によらず同じリポジトリの登録を 409 で断り、
// 理由にその作成記録の id と状態を含める。
func TestProjectRegisterRejectsConflictWithCreationRecordWithProgress(t *testing.T) {
	t.Run("creation-failed-with-steps", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"}
		var preflightCalls, registrationCalls atomic.Int32
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.restart()

		creationID := uuid()
		d := definition()
		saved := Object{
			"id":         creationID,
			"status":     "creation_failed",
			"messages":   []any{},
			"questions":  []any{},
			"definition": d,
			"approval":   Object{"fingerprint": Fingerprint(d)},
			"creation": Object{
				"fingerprint": Fingerprint(d),
				"steps":       Object{"requested": Object{"name": "owner/demo"}},
				"error":       "処理を完了できませんでした。",
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err := f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		code, v := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
		reason := fleet.Text(v["error"])
		if code != 409 || !strings.Contains(reason, creationID) || !strings.Contains(reason, "creation_failed") {
			t.Fatalf("expected 409 with creation id and status: code=%d body=%v", code, v)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 {
			t.Fatalf("conflicting creation record ran registration: preflight=%d registration=%d", preflightCalls.Load(), registrationCalls.Load())
		}
	})

	t.Run("creation-blocked-with-recorded-repo", func(t *testing.T) {
		f := newFixture(t)
		f.git.repo = Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"}
		var preflightCalls, registrationCalls atomic.Int32
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.restart()

		creationID := uuid()
		d := definition()
		saved := Object{
			"id":         creationID,
			"status":     "creation_blocked",
			"messages":   []any{},
			"questions":  []any{},
			"definition": d,
			"approval":   Object{"fingerprint": Fingerprint(d)},
			"creation": Object{
				"fingerprint": Fingerprint(d),
				"steps":       Object{},
				"repo":        "owner/demo",
				"reason":      "作成を停止しました。",
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err := f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		code, v := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		reason := fleet.Text(v["error"])
		if code != 409 || !strings.Contains(reason, creationID) || !strings.Contains(reason, "creation_blocked") {
			t.Fatalf("expected 409 with blocked creation id and status: code=%d body=%v", code, v)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 {
			t.Fatalf("conflicting blocked creation record ran registration: preflight=%d registration=%d", preflightCalls.Load(), registrationCalls.Load())
		}
	})

	t.Run("prefers-recorded-repo-name-over-configured-owner", func(t *testing.T) {
		f := newFixture(t)
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && (route == "/repos/legacy/demo" || route == "/repos/owner/demo") {
				full := strings.TrimPrefix(route, "/repos/")
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": full, "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		f.restart()

		creationID := uuid()
		d := definition()
		saved := Object{
			"id":         creationID,
			"status":     "creation_failed",
			"messages":   []any{},
			"questions":  []any{},
			"definition": d,
			"approval":   Object{"fingerprint": Fingerprint(d)},
			"creation": Object{
				"fingerprint": Fingerprint(d),
				"steps":       Object{"requested": Object{"name": "legacy/demo"}},
				"error":       "処理を完了できませんでした。",
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err := f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		// steps.requested.name の legacy/demo とは競合する。
		code, v := f.call("/api/projects/register", registerBody("legacy/demo", "a9max"))
		reason := fleet.Text(v["error"])
		if code != 409 || !strings.Contains(reason, creationID) || !strings.Contains(reason, "creation_failed") {
			t.Fatalf("expected 409 against recorded steps.requested.name: code=%d body=%v", code, v)
		}

		// 現在の設定 owner から組み立てた owner/demo とは誤って競合しない。
		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		if code != 202 {
			t.Fatalf("expected owner/demo not to conflict with legacy/demo creation record: code=%d body=%v", code, accepted)
		}
		f.waitRecord(fleet.Text(accepted["id"]), "registered")
	})
}

// OWNER/DEMO で送っても Gitea の応答の full_name（owner/demo）を正の名前として使い、
// 記録・担当表・fleet・ローカル設定の全部に owner/demo が入る。既に owner/demo が登録済みなら 409 で断る。
func TestProjectRegisterCanonicalizesRepositoryNameFromGiteaFullName(t *testing.T) {
	t.Run("normalizes-to-gitea-full-name", func(t *testing.T) {
		f := newFixture(t)
		dir := t.TempDir()
		configFile := filepath.Join(dir, "config.json")
		if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
			t.Fatal(e)
		}
		h := newDeskRegistrationHarness("a9max", true)
		giteaMock := apiFunc(func(ctx context.Context, method, route string, payload, out any) error {
			if method == "GET" && (route == "/repos/OWNER/DEMO" || route == "/repos/owner/demo") {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return h.Do(ctx, method, route, payload, out)
		})
		var reloaded atomic.Int32
		reg := NewRegistration(RegistrationOptions{
			Gitea:          giteaMock,
			Repo:           "owner/desk",
			ConfigFile:     configFile,
			RuntimeDir:     dir,
			ValidateConfig: func(Object) error { return nil },
			Reload:         func(Object) error { reloaded.Add(1); return nil },
			SubmitMerge:    func(context.Context, Object) (string, error) { return "merge-canon-1", nil },
			MergeResult: func(context.Context, string) (Object, error) {
				return Object{"status": "merged", "mergeCommit": h.mergeSHA}, nil
			},
		})
		f.options.Gitea = giteaMock
		f.options.ConfigFile = configFile
		f.options.RuntimeDir = dir
		f.options.Preflight = reg.Preflight
		f.options.Registration = reg.Publish
		f.options.Registered = reg.Registered
		f.restart()
		reg.Attach(f.s)

		code, accepted := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
		if code != 202 {
			t.Fatalf("register OWNER/DEMO: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		done := f.waitRecord(recordID, "registered")
		if reloaded.Load() != 1 {
			t.Fatalf("reload count=%d record=%v", reloaded.Load(), done)
		}

		// 記録の title・registration・steps がすべて正の名前 owner/demo になっている。
		regField := fleet.ObjectOrEmpty(done["registration"])
		steps := fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(done["creation"])["steps"])
		if done["title"] != "owner/demo" || regField["repository"] != "owner/demo" || regField["owner"] != "owner" || regField["name"] != "demo" || regField["displayName"] != "demo" || fleet.ObjectOrEmpty(steps["registered"])["name"] != "owner/demo" {
			t.Fatalf("record did not use canonical full_name: %v", done)
		}

		// 担当表（assignments.json）と fleet.json が owner/demo で書かれている。
		h.mu.Lock()
		assignText := h.headFiles[assignmentsFile].Text
		fleetText := h.headFiles[fleetFile].Text
		h.mu.Unlock()
		assignObj, err := parseObject(assignText)
		if err != nil {
			t.Fatal(err)
		}
		assignRepos := fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(assignObj["hosts"])["a9max"])["repositories"])
		if assignRepos["owner/demo"] == nil || assignRepos["OWNER/DEMO"] != nil {
			t.Fatalf("assignments did not use canonical full_name: %v", assignRepos)
		}
		fleetObj, err := parseObject(fleetText)
		if err != nil {
			t.Fatal(err)
		}
		fleetRepos := fleet.List(fleet.ObjectOrEmpty(fleet.ObjectOrEmpty(fleetObj["hosts"])["a9max"])["repositories"])
		if len(fleetRepos) != 1 || fleet.ObjectOrEmpty(fleetRepos[0])["name"] != "owner/demo" || fleet.ObjectOrEmpty(fleetRepos[0])["displayName"] != "demo" {
			t.Fatalf("fleet did not use canonical full_name: %v", fleetRepos)
		}

		// ローカル設定（config.json）も owner/demo で書かれている。
		raw, err := os.ReadFile(configFile)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := parseObject(string(raw))
		if err != nil {
			t.Fatal(err)
		}
		localRepos := fleet.List(cfg["repositories"])
		if len(localRepos) != 1 || fleet.ObjectOrEmpty(localRepos[0])["name"] != "owner/demo" || fleet.ObjectOrEmpty(localRepos[0])["displayName"] != "demo" {
			t.Fatalf("local config did not use canonical full_name: %v", localRepos)
		}

		// 既に owner/demo が登録済みなら、OWNER/DEMO の再送は 409 で断る。
		code, dup := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
		if code != 409 || !strings.Contains(fleet.Text(dup["error"]), "既に登録") {
			t.Fatalf("duplicate OWNER/DEMO: %d %v", code, dup)
		}
	})

	t.Run("rejects-when-owner-demo-already-registered", func(t *testing.T) {
		f := newFixture(t)
		f.options.Repositories = func() []string { return []string{"owner/demo"} }
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/owner/alias" {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		f.restart()

		// 大文字小文字違い（OWNER/DEMO）は Gitea 照会より先に 409。
		code, v := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
		if code != 409 || !strings.Contains(fleet.Text(v["error"]), "既に登録") {
			t.Fatalf("case-insensitive duplicate: %d %v", code, v)
		}

		// Gitea の応答の full_name が既登録の owner/demo だった場合も 409。
		code, v = f.call("/api/projects/register", registerBody("owner/alias", "a9max"))
		if code != 409 || !strings.Contains(fleet.Text(v["error"]), "既に登録") {
			t.Fatalf("canonical full_name duplicate: %d %v", code, v)
		}
	})
}

// 進み具合の無い registration_blocked・registration_failed の記録があっても、
// 同じリポジトリが既に Repositories() に登録済みなら再送を 409 で断る。
func TestProjectRegisterNoProgressBlockedRecordChecksRegisteredRepositories(t *testing.T) {
	for _, status := range []string{"registration_blocked", "registration_failed"} {
		t.Run(status, func(t *testing.T) {
			f := newFixture(t)
			f.git.repo = Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"}
			var preflightCalls, registrationCalls, registeredCalls atomic.Int32
			f.options.Repositories = func() []string { return []string{"owner/demo"} }
			f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
			f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
				registrationCalls.Add(1)
				return true, nil
			}
			f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
			f.restart()

			regSpec, err := parseRegisterRequest(registerBody("owner/demo", "a9max"))
			if err != nil {
				t.Fatal(err)
			}
			recordID := uuid()
			saved := Object{
				"id":           recordID,
				"mode":         "register",
				"title":        "owner/demo",
				"status":       status,
				"messages":     []any{},
				"questions":    []any{},
				"registration": regSpec,
				"creation":     Object{"steps": Object{}, "reason": "停止しました。"},
				"revision":     1,
				"createdAt":    "2026-11-01T00:00:00.000Z",
			}
			f.s.mu.Lock()
			err = f.s.save(context.Background(), saved)
			f.s.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}

			code, v := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
			if code != 409 || !strings.Contains(fleet.Text(v["error"]), "既に登録") {
				t.Fatalf("expected 409 for no-progress %s with registered repo: %d %v", status, code, v)
			}
			if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
				t.Fatalf("registered repo re-ran hooks: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
			}
		})
	}
}

// ensureRegisterRepoExists は Gitea の 500（一時的な失敗）の間は registering のまま待ちにし、
// 404 なら registration_blocked にし、200 へ戻れば registered まで進む。
func TestProjectRegisterTransientGiteaErrorsWaitAndRecover(t *testing.T) {
	t.Run("500-waits-then-recovers-to-registered", func(t *testing.T) {
		f := newFixture(t)
		var giteaStatus atomic.Int32
		giteaStatus.Store(200)
		var repoChecks, preflightCalls, registrationCalls, registeredCalls atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/owner/demo" {
				n := repoChecks.Add(1)
				if n == 1 {
					// 受付時の存在確認だけ 200 を返し、直後のバックグラウンド確認から 500 にする。
					giteaStatus.Store(500)
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				switch giteaStatus.Load() {
				case 500:
					return &gitea.Error{Status: 500}
				case 404:
					return &gitea.Error{Status: 404}
				default:
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
			}
			return &gitea.Error{Status: 404}
		})
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])

		// Gitea が 500 を返す間は registration_failed にせず registering のまま待つ。
		waiting := f.waitRegisterWaiting(recordID)
		creation := fleet.ObjectOrEmpty(waiting["creation"])
		if fleet.Text(creation["waiting"]) == "" || creation["error"] != nil || repoChecks.Load() < 2 {
			t.Fatalf("500 did not keep registering wait: checks=%d record=%v", repoChecks.Load(), waiting)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("500 proceeded past existence check: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}

		// 500 のまま Recover しても registering を保つ。
		before := repoChecks.Load()
		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		f.waitRegisterWaiting(recordID)
		if repoChecks.Load() <= before {
			t.Fatalf("Recover did not recheck Gitea: before=%d after=%d", before, repoChecks.Load())
		}

		// Gitea が 200 に戻れば次の Recover で registered まで進む。
		giteaStatus.Store(200)
		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		done := f.waitRecord(recordID, "registered")
		if fleet.ObjectOrEmpty(done["creation"])["waiting"] != nil || preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 1 {
			t.Fatalf("did not complete after Gitea recovered: preflight=%d registration=%d registered=%d record=%v", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load(), done)
		}
	})

	t.Run("500-waits-then-404-blocks-then-200-resend-registers", func(t *testing.T) {
		f := newFixture(t)
		var giteaStatus atomic.Int32
		giteaStatus.Store(200)
		var repoChecks, registeredCalls atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/owner/demo" {
				if repoChecks.Add(1) == 1 {
					giteaStatus.Store(500)
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				switch giteaStatus.Load() {
				case 500:
					return &gitea.Error{Status: 500}
				case 404:
					return &gitea.Error{Status: 404}
				default:
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
			}
			return &gitea.Error{Status: 404}
		})
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		body := registerBody("owner/demo", "a9max")
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRegisterWaiting(recordID)

		// 404 に変わったら registration_blocked に遷移する。
		giteaStatus.Store(404)
		if e := f.s.Recover(context.Background()); e != nil {
			t.Fatal(e)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if !strings.Contains(fleet.Text(creation["reason"]), "存在しません") || creation["waiting"] != nil || registeredCalls.Load() != 0 {
			t.Fatalf("404 did not block registration: registered=%d record=%v", registeredCalls.Load(), blockedRec)
		}

		// 200 に戻ったあとに再送すれば同じ記録から registered に進む。
		giteaStatus.Store(200)
		code, resent := f.call("/api/projects/register", body)
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend after 200 recovery: %d %v", code, resent)
		}
		f.waitRecord(recordID, "registered")
		if registeredCalls.Load() != 1 {
			t.Fatalf("registeredCalls=%d", registeredCalls.Load())
		}
	})

	t.Run("resend-waiting-record-during-gitea-500-returns-202-with-same-id", func(t *testing.T) {
		f := newFixture(t)
		var giteaStatus atomic.Int32
		giteaStatus.Store(200)
		var repoChecks, preflightCalls, registrationCalls, registeredCalls atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && (route == "/repos/owner/demo" || route == "/repos/OWNER/DEMO") {
				if repoChecks.Add(1) == 1 {
					giteaStatus.Store(500)
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				if giteaStatus.Load() == 500 {
					return &gitea.Error{Status: 500}
				}
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		if code != 202 {
			t.Fatalf("initial register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		f.waitRegisterWaiting(recordID)

		// Gitea が 500 の間に待ちの記録を再送しても 502 にせず、同じ id で 202 を返す。
		code, resent := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend during Gitea 500: %d %v", code, resent)
		}
		if resent["title"] != "owner/demo" || fleet.ObjectOrEmpty(resent["registration"])["repository"] != "owner/demo" {
			t.Fatalf("resend during Gitea 500 overwrote canonical name: %v", resent)
		}
		f.waitRegisterWaiting(recordID)
		if rows := decodeProjectList(t, projectGET(f, "/api/projects")); len(rows) != 1 {
			t.Fatalf("resend during Gitea 500 duplicated records: %v", rows)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("500 proceeded past existence check: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}

		// Gitea が 200 に戻れば Recover で registered まで完了する。
		giteaStatus.Store(200)
		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		done := f.waitRecord(recordID, "registered")
		if done["title"] != "owner/demo" || preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 1 {
			t.Fatalf("did not complete after Gitea recovered: preflight=%d registration=%d registered=%d record=%v", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load(), done)
		}
	})
}

// 周期復旧で登録の記録の再開が 503 で失敗しても、ログを残して次の記録へ進み、
// どの記録が先に 503 を受けても、同じ周期で作成・起票の記録の復旧が止まらずに行われる。
func TestProjectRecoverContinuesAfterRegister503Failure(t *testing.T) {
	t.Run("missing-gitea-credentials-503-recovers-subsequent-creation-and-filing", func(t *testing.T) {
		f := newFixture(t)
		f.options.Gitea = nil
		f.options.Repositories = func() []string { return []string{"owner/filed-demo"} }
		f.options.Submit = func(_ context.Context, _ Object) ([]Object, error) {
			return []Object{{"project": "owner/filed-demo", "number": float64(12)}}, nil
		}
		f.restart()

		makeRegisterRec := func(repo, createdAt string) (string, Object) {
			regSpec, err := parseRegisterRequest(registerBody(repo, "a9max"))
			if err != nil {
				t.Fatal(err)
			}
			recID := uuid()
			return recID, Object{
				"id":           recID,
				"mode":         "register",
				"title":        repo,
				"status":       "registering",
				"messages":     []any{},
				"questions":    []any{},
				"registration": regSpec,
				"creation":     Object{"steps": Object{}},
				"revision":     1,
				"createdAt":    createdAt,
			}
		}

		// 保存順の昇順・降順のどちらで読まれても 503 になる登録記録を前後に配置する。
		registerFirstID, registerFirstRec := makeRegisterRec("owner/other-first", "2026-11-01T00:00:00.000Z")
		thinkingID := uuid()
		thinkingRec := Object{
			"id":                   thinkingID,
			"provider":             "codex",
			"consultationProvider": "codex",
			"status":               "thinking",
			"messages":             []any{Object{"id": thinkingID, "role": "user", "text": "新しいプロジェクトを作る"}},
			"questions":            []any{},
			"definition":           nil,
			"fingerprint":          nil,
			"approval":             nil,
			"revision":             1,
			"createdAt":            "2026-11-01T00:00:01.000Z",
		}
		filedDef := definition()
		filedDef["name"] = "filed-demo"
		fleet.ObjectOrEmpty(fleet.List(filedDef["splitIssues"])[0])["project"] = "owner/filed-demo"
		filingID := uuid()
		filingRec := Object{
			"id":         filingID,
			"provider":   "codex",
			"status":     "registered",
			"messages":   []any{Object{"id": filingID, "role": "user", "text": "作成済みプロジェクト"}},
			"questions":  []any{},
			"definition": filedDef,
			"approval":   Object{"fingerprint": Fingerprint(filedDef)},
			"creation": Object{
				"fingerprint": Fingerprint(filedDef),
				"steps": Object{
					"created":    Object{"branch": "main"},
					"committed":  Object{"commit": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					"registered": Object{"name": "owner/filed-demo"},
				},
			},
			"filing":    Object{"status": "failed"},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:02.000Z",
		}
		registerLastID, registerLastRec := makeRegisterRec("owner/other-last", "2026-11-01T00:00:03.000Z")

		f.s.mu.Lock()
		for _, rec := range []Object{registerFirstRec, thinkingRec, filingRec, registerLastRec} {
			if err := f.s.save(context.Background(), rec); err != nil {
				f.s.mu.Unlock()
				t.Fatal(err)
			}
		}
		f.s.mu.Unlock()

		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatalf("Recover stopped on single 503 failure: %v", err)
		}
		f.waitRecord(thinkingID, "ready")

		deadline := time.Now().Add(3 * time.Second)
		filed := false
		for time.Now().Before(deadline) {
			f.s.mu.Lock()
			p, loadErr := f.s.load(context.Background(), filingID)
			busy := f.s.running[filingID]
			f.s.mu.Unlock()
			if loadErr == nil && fleet.ObjectOrEmpty(p["filing"])["status"] == "filed" && !busy {
				filed = true
				break
			}
			time.Sleep(time.Millisecond)
		}
		if !filed {
			snap, _ := f.s.Snapshot(context.Background(), filingID)
			t.Fatalf("filing record behind failed register did not recover: %v", snap)
		}

		// 失敗した登録記録は保持され、周期ループ自体も停止せず待機を続ける。
		for _, regID := range []string{registerFirstID, registerLastID} {
			regSnap, err := f.s.Snapshot(context.Background(), regID)
			if err != nil || regSnap["status"] != "registering" {
				t.Fatalf("register record %s altered unexpectedly: %v %v", regID, regSnap, err)
			}
		}
		loopCtx, cancelLoop := context.WithCancel(context.Background())
		ready := make(chan struct{})
		loopDone := make(chan error, 1)
		go func() { loopDone <- f.s.runRecovery(loopCtx, false, func() { close(ready) }) }()
		select {
		case <-ready:
		case err := <-loopDone:
			t.Fatalf("recovery loop exited instead of continuing: %v", err)
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for recovery loop to stay running")
		}
		cancelLoop()
		select {
		case err := <-loopDone:
			if err != nil {
				t.Fatalf("recovery loop returned error on cancel: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for recovery loop to stop")
		}
	})

	t.Run("acquire-503-on-first-record-still-recovers-creating-record", func(t *testing.T) {
		f := newFixture(t)
		var mu sync.Mutex
		repos := map[string]Object{
			"owner/other": {"id": float64(99), "full_name": "owner/other", "default_branch": "main"},
		}
		branches := map[string]Object{}
		var nextRepoID atomic.Int64
		nextRepoID.Store(100)
		var createdRepos atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, payload, out any) error {
			mu.Lock()
			defer mu.Unlock()
			var value any
			switch {
			case method == "GET" && route == "/user":
				value = Object{"login": "owner"}
			case method == "POST" && route == "/user/repos":
				name := fleet.Text(fleet.ObjectOrEmpty(payload)["name"])
				full := "owner/" + name
				createdRepos.Add(1)
				repo := Object{"id": float64(nextRepoID.Add(1)), "full_name": full, "default_branch": "main"}
				repos[full] = repo
				value = repo
			case method == "GET" && strings.HasPrefix(route, "/repos/owner/") && strings.HasSuffix(route, "/branches/main"):
				full := strings.TrimSuffix(strings.TrimPrefix(route, "/repos/"), "/branches/main")
				b, ok := branches[full]
				if !ok {
					return &gitea.Error{Status: 404}
				}
				value = b
			case method == "POST" && strings.HasPrefix(route, "/repos/owner/") && strings.HasSuffix(route, "/contents"):
				full := strings.TrimSuffix(strings.TrimPrefix(route, "/repos/"), "/contents")
				branches[full] = Object{"commit": Object{"id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
				value = Object{"commit": Object{"sha": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
			case method == "GET" && strings.HasPrefix(route, "/repos/owner/") && strings.Count(route, "/") == 3:
				full := strings.TrimPrefix(route, "/repos/")
				repo, ok := repos[full]
				if !ok {
					return &gitea.Error{Status: 404}
				}
				value = repo
			case method == "GET" && route == "/users/intake":
				value = Object{"login": "intake"}
			case method == "GET" && route == "/users/missing":
				return &gitea.Error{Status: 404}
			case method == "PUT" && strings.Contains(route, "/collaborators/intake"):
				return nil
			default:
				return errors.New("unexpected route: " + method + " " + route)
			}
			if out != nil {
				raw, _ := json.Marshal(value)
				return json.Unmarshal(raw, out)
			}
			return nil
		})
		registerID := uuid()
		var failRegisterAcquire atomic.Bool
		failRegisterAcquire.Store(true)
		var acquireCalls, registerAcquireFailed atomic.Int32
		var seenMu sync.Mutex
		var seenFirstPass []string
		f.options.Acquire = func(ctx context.Context, _ string) (context.Context, func(), error) {
			recID, _ := ctx.Value(recoverRecordIDKey{}).(string)
			acquireCalls.Add(1)
			if failRegisterAcquire.Load() {
				seenMu.Lock()
				seenFirstPass = append(seenFirstPass, recID)
				seenMu.Unlock()
				if recID == registerID {
					registerAcquireFailed.Add(1)
					return nil, nil, problem(503, "プロジェクトの登録先が設定されていません。")
				}
			}
			return ctx, func() {}, nil
		}
		f.restart()

		makeCreatingRec := func(name, createdAt string) (string, Object) {
			d := definition()
			d["name"] = name
			fleet.ObjectOrEmpty(fleet.List(d["splitIssues"])[0])["project"] = "owner/" + name
			recID := uuid()
			return recID, Object{
				"id":         recID,
				"provider":   "codex",
				"status":     "creating",
				"messages":   []any{Object{"id": recID, "role": "user", "text": "作成中 " + name}},
				"questions":  []any{},
				"definition": d,
				"approval":   Object{"fingerprint": Fingerprint(d)},
				"creation": Object{
					"fingerprint": Fingerprint(d),
					"steps":       Object{},
				},
				"revision":  1,
				"createdAt": createdAt,
			}
		}

		// 作成の記録2件と登録の記録1件を保存し、登録の記録の Acquire が 503 を受けても
		// 同じ Recover 内で作成の記録2件が復旧されることを確かめる。
		creatingID1, creatingRec1 := makeCreatingRec("demo", "2026-11-01T00:00:00.000Z")
		creatingID2, creatingRec2 := makeCreatingRec("demo2", "2026-11-01T00:00:01.000Z")
		regSpec, err := parseRegisterRequest(registerBody("owner/other", "a9max"))
		if err != nil {
			t.Fatal(err)
		}
		registerRec := Object{
			"id":           registerID,
			"mode":         "register",
			"title":        "owner/other",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": regSpec,
			"creation":     Object{"steps": Object{}},
			"revision":     1,
			"createdAt":    "2026-11-01T00:00:02.000Z",
		}
		f.s.mu.Lock()
		for _, rec := range []Object{creatingRec1, creatingRec2, registerRec} {
			if err := f.s.save(context.Background(), rec); err != nil {
				f.s.mu.Unlock()
				t.Fatal(err)
			}
		}
		f.s.mu.Unlock()

		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatalf("Recover failed when register record returned 503: %v", err)
		}
		f.waitRecord(creatingID1, "registered")
		f.waitRecord(creatingID2, "registered")
		f.s.mu.Lock()
		regSnap, loadErr := f.s.load(context.Background(), registerID)
		regBusy := f.s.running[registerID]
		f.s.mu.Unlock()
		if loadErr != nil || regSnap["status"] != "registering" || regBusy {
			t.Fatalf("register record should remain idle registering after Acquire 503: busy=%v err=%v rec=%v", regBusy, loadErr, regSnap)
		}
		seenMu.Lock()
		firstPass := append([]string(nil), seenFirstPass...)
		seenMu.Unlock()
		if registerAcquireFailed.Load() != 1 || acquireCalls.Load() != 3 || len(firstPass) != 3 || firstPass[0] != registerID {
			t.Fatalf("Recover did not fail register Acquire first and recover creating records: failed=%d calls=%d seen=%v registerID=%s", registerAcquireFailed.Load(), acquireCalls.Load(), firstPass, registerID)
		}

		// 次の Recover で 503 を受けた登録の記録も完了する。
		failRegisterAcquire.Store(false)
		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatalf("second Recover failed: %v", err)
		}
		f.waitRecord(registerID, "registered")
		if createdRepos.Load() != 2 || acquireCalls.Load() != 4 {
			t.Fatalf("expected 2 created repos and 4 acquire calls after recovery, got repos=%d calls=%d", createdRepos.Load(), acquireCalls.Load())
		}
	})
}

// Preflight・Publish 完了後の2回目の存在確認が 500 で待ちに戻っても、
// 既に公開済みであることが steps に保存されているため、200 に戻った再開では Publish をやり直さず registered になる。
func TestProjectRegisterSecondCheck500DoesNotRerunPublish(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.json")
	if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
		t.Fatal(e)
	}
	h := newDeskRegistrationHarness("a9max", true)
	var repoChecks atomic.Int32
	var secondCheckStatus atomic.Int32
	secondCheckStatus.Store(500)
	giteaMock := apiFunc(func(ctx context.Context, method, route string, payload, out any) error {
		if method == "GET" && route == "/repos/owner/demo" {
			n := repoChecks.Add(1)
			// 1回目: 受付時、2回目: 裏処理の1回目確認、3回目: Publish 後の2回目確認。
			if n == 3 && secondCheckStatus.Load() == 500 {
				return &gitea.Error{Status: 500}
			}
			raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
			return json.Unmarshal(raw, out)
		}
		return h.Do(ctx, method, route, payload, out)
	})
	var preflightCalls, publishCalls, registeredCalls, reloaded atomic.Int32
	reg := NewRegistration(RegistrationOptions{
		Gitea:          giteaMock,
		Repo:           "owner/desk",
		ConfigFile:     configFile,
		RuntimeDir:     dir,
		ValidateConfig: func(Object) error { return nil },
		Reload:         func(Object) error { reloaded.Add(1); return nil },
		SubmitMerge:    func(context.Context, Object) (string, error) { return "merge-second-check-1", nil },
		MergeResult: func(context.Context, string) (Object, error) {
			return Object{"status": "merged", "mergeCommit": h.mergeSHA}, nil
		},
	})
	f.options.Gitea = giteaMock
	f.options.ConfigFile = configFile
	f.options.RuntimeDir = dir
	f.options.Preflight = func(ctx context.Context, d, entry Object) error {
		preflightCalls.Add(1)
		return reg.Preflight(ctx, d, entry)
	}
	f.options.Registration = func(ctx context.Context, recordID string, d, entry Object) (bool, error) {
		publishCalls.Add(1)
		return reg.Publish(ctx, recordID, d, entry)
	}
	f.options.Registered = func(ctx context.Context, entry Object) error {
		registeredCalls.Add(1)
		return reg.Registered(ctx, entry)
	}
	f.restart()
	reg.Attach(f.s)

	code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
	if code != 202 {
		t.Fatalf("register: %d %v", code, accepted)
	}
	recordID := fleet.Text(accepted["id"])
	waiting := f.waitRegisterWaiting(recordID)
	steps := registerSteps(waiting)
	if steps["placementReady"] == nil || steps["registered"] != nil {
		t.Fatalf("expected placementReady saved before 2nd check wait: steps=%v record=%v", steps, waiting)
	}
	if preflightCalls.Load() != 1 || publishCalls.Load() != 1 || h.prCreated.Load() != 1 || registeredCalls.Load() != 0 {
		t.Fatalf("unexpected counts before recovery: preflight=%d publish=%d pr=%d registered=%d", preflightCalls.Load(), publishCalls.Load(), h.prCreated.Load(), registeredCalls.Load())
	}

	// Gitea が 200 に戻ったら、Recover で Publish をやり直さず registered になる。
	secondCheckStatus.Store(200)
	if err := f.s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := f.waitRecord(recordID, "registered")
	if preflightCalls.Load() != 1 || publishCalls.Load() != 1 || h.prCreated.Load() != 1 || registeredCalls.Load() != 1 || reloaded.Load() != 1 {
		t.Fatalf("Publish ran more than once on recovery: preflight=%d publish=%d pr=%d registered=%d reload=%d record=%v", preflightCalls.Load(), publishCalls.Load(), h.prCreated.Load(), registeredCalls.Load(), reloaded.Load(), done)
	}
	if fleet.ObjectOrEmpty(done["creation"])["waiting"] != nil || fleet.ObjectOrEmpty(registerSteps(done)["registered"])["name"] != "owner/demo" {
		t.Fatalf("unexpected final record: %v", done)
	}
}

// 存在確認の失敗のうち、応答の解読の失敗（一時的でない失敗）は理由付きの registration_blocked にし、
// HTTP 408 は一時的な失敗として registering の待ちにしてから復旧できる。
func TestProjectRegisterGiteaCheckErrorClassification(t *testing.T) {
	t.Run("decode-failure-blocks-with-reason", func(t *testing.T) {
		f := newFixture(t)
		var repoChecks, preflightCalls, registrationCalls, registeredCalls atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/owner/demo" {
				if repoChecks.Add(1) == 1 {
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				// 応答の JSON 解読の失敗を再現する。
				return json.Unmarshal([]byte("{"), out)
			}
			return &gitea.Error{Status: 404}
		})
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if fleet.Text(creation["reason"]) == "" || creation["waiting"] != nil || creation["error"] != nil {
			t.Fatalf("decode error did not transition to registration_blocked with reason: %v", blockedRec)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("decode error proceeded to registration: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}
	})

	t.Run("http-408-waits-then-recovers", func(t *testing.T) {
		f := newFixture(t)
		var repoChecks, preflightCalls, registrationCalls, registeredCalls atomic.Int32
		var status408 atomic.Bool
		status408.Store(true)
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/owner/demo" {
				if repoChecks.Add(1) == 1 {
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				if status408.Load() {
					return &gitea.Error{Status: 408}
				}
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		waiting := f.waitRegisterWaiting(recordID)
		creation := fleet.ObjectOrEmpty(waiting["creation"])
		if fleet.Text(creation["waiting"]) == "" || creation["error"] != nil || creation["reason"] != nil {
			t.Fatalf("HTTP 408 did not stay in registering wait: %v", waiting)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("HTTP 408 proceeded past check: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}

		status408.Store(false)
		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		done := f.waitRecord(recordID, "registered")
		if fleet.ObjectOrEmpty(done["creation"])["waiting"] != nil || preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 1 {
			t.Fatalf("HTTP 408 wait did not recover: preflight=%d registration=%d registered=%d record=%v", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load(), done)
		}
	})

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "status-0-transport-error", err: &gitea.Error{Status: 0}},
		{name: "eof", err: io.EOF},
		{name: "unexpected-eof", err: io.ErrUnexpectedEOF},
		{name: "dns-error", err: &net.DNSError{Err: "no such host", Name: "gitea.invalid"}},
		{name: "problem-503", err: problem(503, "Giteaの資格情報がありません。")},
	} {
		t.Run(tc.name+"-waits-then-recovers", func(t *testing.T) {
			f := newFixture(t)
			var repoChecks, preflightCalls, registrationCalls, registeredCalls atomic.Int32
			var failing atomic.Bool
			failing.Store(true)
			f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
				if method == "GET" && route == "/repos/owner/demo" {
					if repoChecks.Add(1) == 1 {
						raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
						return json.Unmarshal(raw, out)
					}
					if failing.Load() {
						return tc.err
					}
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				return &gitea.Error{Status: 404}
			})
			f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
			f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
				registrationCalls.Add(1)
				return true, nil
			}
			f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
			f.restart()

			code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
			if code != 202 {
				t.Fatalf("register: %d %v", code, accepted)
			}
			recordID := fleet.Text(accepted["id"])
			waiting := f.waitRegisterWaiting(recordID)
			creation := fleet.ObjectOrEmpty(waiting["creation"])
			if fleet.Text(creation["waiting"]) == "" || creation["error"] != nil || creation["reason"] != nil {
				t.Fatalf("%s did not stay in registering wait: %v", tc.name, waiting)
			}
			if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
				t.Fatalf("%s proceeded past check: preflight=%d registration=%d registered=%d", tc.name, preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
			}

			failing.Store(false)
			if err := f.s.Recover(context.Background()); err != nil {
				t.Fatal(err)
			}
			done := f.waitRecord(recordID, "registered")
			if fleet.ObjectOrEmpty(done["creation"])["waiting"] != nil || preflightCalls.Load() != 1 || registrationCalls.Load() != 1 || registeredCalls.Load() != 1 {
				t.Fatalf("%s wait did not recover: preflight=%d registration=%d registered=%d record=%v", tc.name, preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load(), done)
			}
		})
	}
}

// 裏の処理（Recover）や既存の registering 記録の再利用でも Gitea の full_name を正の名前として守る。
// 進み具合が無い記録が OWNER/DEMO なら owner/demo に直して続け、進み具合がある記録なら理由付きの registration_blocked にする。
func TestProjectRegisterBackgroundCanonicalNameGuard(t *testing.T) {
	t.Run("no-progress-record-fixed-to-canonical-full-name", func(t *testing.T) {
		f := newFixture(t)
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && (route == "/repos/OWNER/DEMO" || route == "/repos/owner/demo") {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		var mu sync.Mutex
		var seenPreflight, seenRegistration, seenRegistered string
		f.options.Preflight = func(_ context.Context, _, entry Object) error {
			mu.Lock()
			seenPreflight = fleet.Text(entry["name"])
			mu.Unlock()
			return nil
		}
		f.options.Registration = func(_ context.Context, _ string, _, entry Object) (bool, error) {
			mu.Lock()
			seenRegistration = fleet.Text(entry["name"])
			mu.Unlock()
			return true, nil
		}
		f.options.Registered = func(_ context.Context, entry Object) error {
			mu.Lock()
			seenRegistered = fleet.Text(entry["name"])
			mu.Unlock()
			return nil
		}
		f.restart()

		regSpec, err := parseRegisterRequest(registerBody("OWNER/DEMO", "a9max"))
		if err != nil {
			t.Fatal(err)
		}
		recordID := uuid()
		saved := Object{
			"id":           recordID,
			"mode":         "register",
			"title":        "OWNER/DEMO",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": regSpec,
			"creation":     Object{"steps": Object{}},
			"revision":     1,
			"createdAt":    "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err = f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		done := f.waitRecord(recordID, "registered")
		regField := fleet.ObjectOrEmpty(done["registration"])
		if done["title"] != "owner/demo" || regField["repository"] != "owner/demo" || regField["owner"] != "owner" || regField["name"] != "demo" || regField["displayName"] != "demo" {
			t.Fatalf("no-progress record was not fixed to canonical name: %v", done)
		}
		if fleet.ObjectOrEmpty(registerSteps(done)["registered"])["name"] != "owner/demo" {
			t.Fatalf("registered step did not record canonical name: %v", done)
		}
		mu.Lock()
		defer mu.Unlock()
		if seenPreflight != "owner/demo" || seenRegistration != "owner/demo" || seenRegistered != "owner/demo" {
			t.Fatalf("hooks did not receive canonical name: preflight=%q registration=%q registered=%q", seenPreflight, seenRegistration, seenRegistered)
		}
	})

	t.Run("with-progress-record-blocks-on-canonical-mismatch", func(t *testing.T) {
		f := newFixture(t)
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/OWNER/DEMO" {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		var preflightCalls, registrationCalls, registeredCalls atomic.Int32
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		regSpec, err := parseRegisterRequest(registerBody("OWNER/DEMO", "a9max"))
		if err != nil {
			t.Fatal(err)
		}
		recordID := uuid()
		saved := Object{
			"id":           recordID,
			"mode":         "register",
			"title":        "OWNER/DEMO",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": regSpec,
			"creation": Object{
				"steps": Object{"assignPull": Object{"number": float64(21)}},
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err = f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if fleet.Text(creation["reason"]) == "" || creation["waiting"] != nil || creation["error"] != nil {
			t.Fatalf("with-progress name mismatch was not blocked with reason: %v", blockedRec)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("blocked record ran hooks: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}
	})

	t.Run("resend-reusing-registering-uses-gitea-full-name", func(t *testing.T) {
		f := newFixture(t)
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && (route == "/repos/OWNER/DEMO" || route == "/repos/owner/demo") {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		f.restart()

		regSpec, err := parseRegisterRequest(registerBody("owner/demo", "a9max"))
		if err != nil {
			t.Fatal(err)
		}
		recordID := uuid()
		saved := Object{
			"id":           recordID,
			"mode":         "register",
			"title":        "owner/demo",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": regSpec,
			"creation":     Object{"steps": Object{}, "waiting": "Gitea でリポジトリの存在確認を再試行するまで待っています。"},
			"revision":     1,
			"createdAt":    "2026-11-01T00:00:00.000Z",
		}
		f.s.mu.Lock()
		err = f.s.save(context.Background(), saved)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		// 大文字の入力で既存の registering 記録を再送しても、Gitea の full_name（owner/demo）を守る。
		code, resent := f.call("/api/projects/register", registerBody("OWNER/DEMO", "a9max"))
		if code != 202 || fleet.Text(resent["id"]) != recordID {
			t.Fatalf("resend reusing registering record: %d %v", code, resent)
		}
		if resent["title"] != "owner/demo" || fleet.ObjectOrEmpty(resent["registration"])["repository"] != "owner/demo" {
			t.Fatalf("resend overwrote canonical name with input: %v", resent)
		}
		done := f.waitRecord(recordID, "registered")
		if done["title"] != "owner/demo" || fleet.ObjectOrEmpty(done["registration"])["repository"] != "owner/demo" {
			t.Fatalf("final record did not keep canonical name: %v", done)
		}
	})

	t.Run("explicit-display-name-preserved-on-canonicalization", func(t *testing.T) {
		f := newFixture(t)
		var repoChecks atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && (route == "/repos/OWNER/DEMO" || route == "/repos/owner/demo") {
				if repoChecks.Add(1) == 1 {
					// 受付時は full_name が空で通り、裏の処理で正の名前 owner/demo に補正される流れを再現する。
					raw, _ := json.Marshal(Object{"id": float64(42), "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		var mu sync.Mutex
		var seenPreflightName, seenPreflightDisplay string
		var seenRegistrationDisplay, seenRegisteredDisplay string
		f.options.Preflight = func(_ context.Context, _, entry Object) error {
			mu.Lock()
			seenPreflightName = fleet.Text(entry["name"])
			seenPreflightDisplay = fleet.Text(entry["displayName"])
			mu.Unlock()
			return nil
		}
		f.options.Registration = func(_ context.Context, _ string, _, entry Object) (bool, error) {
			mu.Lock()
			seenRegistrationDisplay = fleet.Text(entry["displayName"])
			mu.Unlock()
			return true, nil
		}
		f.options.Registered = func(_ context.Context, entry Object) error {
			mu.Lock()
			seenRegisteredDisplay = fleet.Text(entry["displayName"])
			mu.Unlock()
			return nil
		}
		f.restart()

		body := registerBody("OWNER/DEMO", "a9max")
		body["displayName"] = "DEMO"
		code, accepted := f.call("/api/projects/register", body)
		if code != 202 {
			t.Fatalf("register with explicit displayName: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		done := f.waitRecord(recordID, "registered")
		regField := fleet.ObjectOrEmpty(done["registration"])
		if done["title"] != "owner/demo" || regField["repository"] != "owner/demo" || regField["owner"] != "owner" || regField["name"] != "demo" || regField["displayName"] != "DEMO" {
			t.Fatalf("explicit displayName was altered by canonicalization: %v", done)
		}
		mu.Lock()
		defer mu.Unlock()
		if seenPreflightName != "owner/demo" || seenPreflightDisplay != "DEMO" || seenRegistrationDisplay != "DEMO" || seenRegisteredDisplay != "DEMO" {
			t.Fatalf("hooks did not preserve explicit displayName: name=%q preflight=%q registration=%q registered=%q", seenPreflightName, seenPreflightDisplay, seenRegistrationDisplay, seenRegisteredDisplay)
		}
	})
}

// 待ちの間に同じリポジトリが登録済み（Repositories() に含まれる状態）になったら、
// 進み具合の無い registering 記録の Recover は理由付きの registration_blocked にし、担当表 PR を作らない。
func TestProjectRegisterRecoverBlocksWhenRegisteredDuringWait(t *testing.T) {
	f := newFixture(t)
	dir := t.TempDir()
	configFile := filepath.Join(dir, "config.json")
	if e := os.WriteFile(configFile, []byte(`{"repositories":[]}`), 0600); e != nil {
		t.Fatal(e)
	}
	h := newDeskRegistrationHarness("a9max", true)
	var giteaStatus atomic.Int32
	giteaStatus.Store(200)
	var repoChecks atomic.Int32
	giteaMock := apiFunc(func(ctx context.Context, method, route string, payload, out any) error {
		if method == "GET" && route == "/repos/owner/demo" {
			if repoChecks.Add(1) == 1 {
				// 受付時だけ 200 を返し、直後の裏処理は 500 で待ちにする。
				giteaStatus.Store(500)
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			if giteaStatus.Load() == 500 {
				return &gitea.Error{Status: 500}
			}
			raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
			return json.Unmarshal(raw, out)
		}
		return h.Do(ctx, method, route, payload, out)
	})
	var mergeSubmitted, reloaded atomic.Int32
	var alreadyRegistered atomic.Bool
	reg := NewRegistration(RegistrationOptions{
		Gitea:          giteaMock,
		Repo:           "owner/desk",
		ConfigFile:     configFile,
		RuntimeDir:     dir,
		ValidateConfig: func(Object) error { return nil },
		Reload:         func(Object) error { reloaded.Add(1); return nil },
		SubmitMerge: func(context.Context, Object) (string, error) {
			mergeSubmitted.Add(1)
			return "merge-unexpected", nil
		},
		MergeResult: func(context.Context, string) (Object, error) { return nil, nil },
	})
	f.options.Gitea = giteaMock
	f.options.ConfigFile = configFile
	f.options.RuntimeDir = dir
	f.options.Preflight = reg.Preflight
	f.options.Registration = reg.Publish
	f.options.Registered = reg.Registered
	f.options.Repositories = func() []string {
		if alreadyRegistered.Load() {
			return []string{"owner/demo"}
		}
		return nil
	}
	f.restart()
	reg.Attach(f.s)

	code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
	if code != 202 {
		t.Fatalf("register: %d %v", code, accepted)
	}
	recordID := fleet.Text(accepted["id"])
	waiting := f.waitRegisterWaiting(recordID)
	if len(registerSteps(waiting)) != 0 || h.prCreated.Load() != 0 {
		t.Fatalf("expected no-progress waiting record before Recover: pr=%d record=%v", h.prCreated.Load(), waiting)
	}

	// 待ちの間に同じリポジトリが登録済みになった後、Gitea が戻って Recover が走る。
	alreadyRegistered.Store(true)
	giteaStatus.Store(200)
	if err := f.s.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	blockedRec := f.waitRecord(recordID, "registration_blocked")
	creation := fleet.ObjectOrEmpty(blockedRec["creation"])
	if !strings.Contains(fleet.Text(creation["reason"]), "既に登録") || creation["waiting"] != nil || creation["error"] != nil {
		t.Fatalf("expected registration_blocked with duplicate reason: %v", blockedRec)
	}
	if h.prCreated.Load() != 0 || mergeSubmitted.Load() != 0 || reloaded.Load() != 0 {
		t.Fatalf("Recover created placement PR for already-registered repo: pr=%d merge=%d reload=%d", h.prCreated.Load(), mergeSubmitted.Load(), reloaded.Load())
	}
}

// 進み具合の無い記録の配置先を変えて再送すると、Gitea の応答で full_name が空でも
// 新しい配置先が反映されて登録が進み、保存済みのリポジトリ名も壊れない。
func TestProjectRegisterResendNoProgressUpdatesPlacementWhenFullNameEmpty(t *testing.T) {
	f := newFixture(t)
	var repoChecks atomic.Int32
	f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
		if method == "GET" && (route == "/repos/owner/demo" || route == "/repos/OWNER/DEMO") {
			if repoChecks.Add(1) <= 2 {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			// 再送時は full_name が空の 200 を返す。
			raw, _ := json.Marshal(Object{"id": float64(42), "default_branch": "main"})
			return json.Unmarshal(raw, out)
		}
		return &gitea.Error{Status: 404}
	})
	var mu sync.Mutex
	var preflightPlacements, registrationPlacements []string
	f.options.Preflight = func(_ context.Context, d, _ Object) error {
		placement := fleet.Text(d["placement"])
		mu.Lock()
		preflightPlacements = append(preflightPlacements, placement)
		mu.Unlock()
		if placement == "a9max" {
			return block("配置先の担当表がありません。")
		}
		return nil
	}
	f.options.Registration = func(_ context.Context, _ string, d, _ Object) (bool, error) {
		mu.Lock()
		registrationPlacements = append(registrationPlacements, fleet.Text(d["placement"]))
		mu.Unlock()
		return true, nil
	}
	f.options.Home = func(string) string { return "nas" }
	f.restart()

	code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
	if code != 202 {
		t.Fatalf("initial register: %d %v", code, accepted)
	}
	recordID := fleet.Text(accepted["id"])
	blockedRec := f.waitRecord(recordID, "registration_blocked")
	if len(registerSteps(blockedRec)) != 0 {
		t.Fatalf("expected no-progress blocked record: %v", blockedRec)
	}

	// 配置先を nas へ変えて再送すると、full_name が空でも新しい配置先で同じ記録が進む。
	code, resent := f.call("/api/projects/register", registerBody("OWNER/DEMO", "nas"))
	if code != 202 || fleet.Text(resent["id"]) != recordID {
		t.Fatalf("resend with new placement: %d %v", code, resent)
	}
	if resent["title"] != "owner/demo" || fleet.ObjectOrEmpty(resent["registration"])["repository"] != "owner/demo" || fleet.ObjectOrEmpty(resent["registration"])["placement"] != "nas" {
		t.Fatalf("resend did not update placement while keeping repository name: %v", resent)
	}
	done := f.waitRecord(recordID, "registered")
	regField := fleet.ObjectOrEmpty(done["registration"])
	if done["title"] != "owner/demo" || regField["repository"] != "owner/demo" || regField["placement"] != "nas" {
		t.Fatalf("final record did not keep updated placement and repository name: %v", done)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(preflightPlacements) != 2 || preflightPlacements[0] != "a9max" || preflightPlacements[1] != "nas" {
		t.Fatalf("unexpected preflight placements: %v", preflightPlacements)
	}
	if len(registrationPlacements) != 1 || registrationPlacements[0] != "nas" {
		t.Fatalf("unexpected registration placements: %v", registrationPlacements)
	}
}

// 待ちの間に同名の作成記録（requested あり）ができた場合や、裏の名前補正先が
// ほかの進行中の登録記録と重複した場合は、Recover で理由付きの registration_blocked にする。
func TestProjectRegisterRecoverBlocksOnConflictingCreationOrCanonicalRecord(t *testing.T) {
	t.Run("creation-record-with-requested-added-during-wait", func(t *testing.T) {
		f := newFixture(t)
		var giteaStatus atomic.Int32
		giteaStatus.Store(200)
		var repoChecks, preflightCalls, registrationCalls, registeredCalls atomic.Int32
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && route == "/repos/owner/demo" {
				if repoChecks.Add(1) == 1 {
					giteaStatus.Store(500)
					raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
					return json.Unmarshal(raw, out)
				}
				if giteaStatus.Load() == 500 {
					return &gitea.Error{Status: 500}
				}
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		code, accepted := f.call("/api/projects/register", registerBody("owner/demo", "a9max"))
		if code != 202 {
			t.Fatalf("register: %d %v", code, accepted)
		}
		recordID := fleet.Text(accepted["id"])
		waiting := f.waitRegisterWaiting(recordID)
		if len(registerSteps(waiting)) != 0 {
			t.Fatalf("expected no-progress waiting record: %v", waiting)
		}

		// 待ちの間に同名の作成記録（steps.requested あり）が保存された後、Gitea が戻って Recover が走る。
		creationID := uuid()
		d := definition()
		creationRec := Object{
			"id":         creationID,
			"status":     "creation_failed",
			"messages":   []any{},
			"questions":  []any{},
			"definition": d,
			"approval":   Object{"fingerprint": Fingerprint(d)},
			"creation": Object{
				"fingerprint": Fingerprint(d),
				"steps":       Object{"requested": Object{"name": "owner/demo"}},
				"error":       "処理を完了できませんでした。",
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:05.000Z",
		}
		f.s.mu.Lock()
		err := f.s.save(context.Background(), creationRec)
		f.s.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}

		giteaStatus.Store(200)
		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		blockedRec := f.waitRecord(recordID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		reason := fleet.Text(creation["reason"])
		if !strings.Contains(reason, creationID) || !strings.Contains(reason, "creation_failed") || creation["waiting"] != nil || creation["error"] != nil {
			t.Fatalf("expected registration_blocked with conflicting creation reason: %v", blockedRec)
		}
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("conflicting creation record ran registration hooks: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}
	})

	t.Run("canonical-name-collides-with-other-registering-record", func(t *testing.T) {
		f := newFixture(t)
		f.options.Gitea = apiFunc(func(_ context.Context, method, route string, _, out any) error {
			if method == "GET" && (route == "/repos/owner/alias" || route == "/repos/owner/demo") {
				raw, _ := json.Marshal(Object{"id": float64(42), "full_name": "owner/demo", "default_branch": "main"})
				return json.Unmarshal(raw, out)
			}
			return &gitea.Error{Status: 404}
		})
		var preflightCalls, registrationCalls, registeredCalls atomic.Int32
		f.options.Home = func(string) string { return "" }
		f.options.Preflight = func(context.Context, Object, Object) error { preflightCalls.Add(1); return nil }
		f.options.Registration = func(context.Context, string, Object, Object) (bool, error) {
			registrationCalls.Add(1)
			return true, nil
		}
		f.options.Registered = func(context.Context, Object) error { registeredCalls.Add(1); return nil }
		f.restart()

		// 既に owner/demo の登録記録が NAS 反映待ちで進行中であり、別に進み具合の無い owner/alias が存在する。
		otherSpec, err := parseRegisterRequest(registerBody("owner/demo", "nas"))
		if err != nil {
			t.Fatal(err)
		}
		otherID := uuid()
		otherRec := Object{
			"id":           otherID,
			"mode":         "register",
			"title":        "owner/demo",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": otherSpec,
			"creation": Object{
				"waiting": "担当表へのNASの反映を待っています。",
				"steps": Object{
					"pull":   Object{"number": float64(31)},
					"merged": Object{"commit": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				},
			},
			"revision":  1,
			"createdAt": "2026-11-01T00:00:00.000Z",
		}
		aliasSpec, err := parseRegisterRequest(registerBody("owner/alias", "a9max"))
		if err != nil {
			t.Fatal(err)
		}
		aliasID := uuid()
		aliasRec := Object{
			"id":           aliasID,
			"mode":         "register",
			"title":        "owner/alias",
			"status":       "registering",
			"messages":     []any{},
			"questions":    []any{},
			"registration": aliasSpec,
			"creation":     Object{"steps": Object{}},
			"revision":     1,
			"createdAt":    "2026-11-01T00:00:01.000Z",
		}
		f.s.mu.Lock()
		for _, rec := range []Object{otherRec, aliasRec} {
			if err := f.s.save(context.Background(), rec); err != nil {
				f.s.mu.Unlock()
				t.Fatal(err)
			}
		}
		f.s.mu.Unlock()

		if err := f.s.Recover(context.Background()); err != nil {
			t.Fatal(err)
		}
		blockedRec := f.waitRecord(aliasID, "registration_blocked")
		creation := fleet.ObjectOrEmpty(blockedRec["creation"])
		if !strings.Contains(fleet.Text(creation["reason"]), "進行中") || creation["waiting"] != nil || creation["error"] != nil {
			t.Fatalf("canonical collision did not block alias record with reason: %v", blockedRec)
		}
		f.waitRegisterWaiting(otherID)
		if preflightCalls.Load() != 0 || registrationCalls.Load() != 0 || registeredCalls.Load() != 0 {
			t.Fatalf("canonical collision ran registration hooks: preflight=%d registration=%d registered=%d", preflightCalls.Load(), registrationCalls.Load(), registeredCalls.Load())
		}
	})
}
