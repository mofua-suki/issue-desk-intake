package adminapi

import (
	"context"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/store"
)

func delegationFixture(t *testing.T) *fixture {
	t.Helper()
	f := repairFixture(t)
	f.token["officer"] = "idk_" + strings.Repeat("o", 43)
	if _, e := f.db.AddPCToken(context.Background(), store.PCTokenRecord{ID: officerID, Name: "strategy-officer", Hash: auth.Hash(f.token["officer"]), IssuedAt: f.now}); e != nil {
		t.Fatal(e)
	}
	f.options.StrategyOfficer = "strategy-officer"
	f.restart()
	return f
}

func delegationInput(id string, projects []string, statedAt time.Time) map[string]any {
	return map[string]any{
		"id":       id,
		"kind":     "implementation-limit-retry",
		"projects": projects,
		"evidence": map[string]any{
			"quote":    "上限超えの再試行を参謀に委任する",
			"statedAt": iso(statedAt),
		},
	}
}

func problemMessage(t *testing.T, value any, want string) {
	t.Helper()
	got := str(obj(value)["error"])
	if got != want {
		t.Fatalf("error=%q want=%q value=%v", got, want, value)
	}
}

func TestStrategistDelegationRegisterIdempotencyAndAuth(t *testing.T) {
	f := delegationFixture(t)
	id := "11111111111111111111111111111111"
	thirtyDaysAgo := f.now.Add(-30 * 24 * time.Hour)
	input := delegationInput(id, []string{"mofua-suki/a"}, thirtyDaysAgo)

	// 参謀（代行なし）は30日前の発言時刻でも登録できる。
	code, value := f.call("POST", "/api/strategist-delegations", "officer", input)
	status(t, code, 201, value)
	created := obj(value)
	if created["id"] != id || created["kind"] != "implementation-limit-retry" || created["status"] != "active" || created["createdBy"] != "token:strategy-officer" || created["revokedAt"] != nil || created["revokedBy"] != nil {
		t.Fatal(value)
	}
	if ev := obj(created["evidence"]); ev["quote"] != "上限超えの再試行を参謀に委任する" || ev["statedAt"] != iso(thirtyDaysAgo) {
		t.Fatal(value)
	}

	// 同じ内容の再送は200（オフセット表記が違う同時刻も同一扱い）、内容違いは409。
	code, value = f.call("POST", "/api/strategist-delegations", "officer", input)
	status(t, code, 200, value)
	sameInstantJST := delegationInput(id, []string{"mofua-suki/a"}, thirtyDaysAgo)
	obj(sameInstantJST["evidence"])["statedAt"] = thirtyDaysAgo.In(time.FixedZone("JST", 9*3600)).Format(time.RFC3339)
	code, value = f.call("POST", "/api/strategist-delegations", "officer", sameInstantJST)
	status(t, code, 200, value)
	diff := delegationInput(id, []string{"mofua-suki/b"}, thirtyDaysAgo)
	code, value = f.call("POST", "/api/strategist-delegations", "officer", diff)
	status(t, code, 409, value)
	diffTime := delegationInput(id, []string{"mofua-suki/a"}, thirtyDaysAgo.Add(time.Second))
	code, value = f.call("POST", "/api/strategist-delegations", "officer", diffTime)
	status(t, code, 409, value)

	// 未来の発言時刻は400。
	code, value = f.call("POST", "/api/strategist-delegations", "officer", delegationInput("22222222222222222222222222222222", []string{"*"}, f.now.Add(time.Minute)))
	status(t, code, 400, value)

	// 代行付きPCも201で登録できる。
	delegateID := "33333333333333333333333333333333"
	code, value = f.call("POST", "/api/strategist-delegations", "delegate", delegationInput(delegateID, []string{"*"}, thirtyDaysAgo))
	status(t, code, 201, value)
	if obj(value)["createdBy"] != "token:delegate" {
		t.Fatal(value)
	}

	// 代行なしPC・画面・一時キー・hostdはすべての操作が403。
	ops := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/strategist-delegations", nil},
		{"GET", "/api/strategist-delegations/" + id, nil},
		{"POST", "/api/strategist-delegations", delegationInput("44444444444444444444444444444444", []string{"*"}, thirtyDaysAgo)},
		{"POST", "/api/strategist-delegations/" + id + "/revoke", map[string]any{}},
	}
	for _, credential := range []string{"worker", "screen", "cli", "hostd"} {
		for _, op := range ops {
			code, value = f.call(op.method, op.path, credential, op.body)
			status(t, code, 403, value)
		}
	}
}

func TestPermissionGrantWithStrategistDelegation(t *testing.T) {
	f := delegationFixture(t)
	delegationA := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	delegationWildcard := "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	thirtyDaysAgo := f.now.Add(-30 * 24 * time.Hour)
	eightDaysAgo := f.now.Add(-8 * 24 * time.Hour)

	code, value := f.call("POST", "/api/strategist-delegations", "officer", delegationInput(delegationA, []string{"mofua-suki/a"}, thirtyDaysAgo))
	status(t, code, 201, value)

	// 同じ正しい入力でも delegationId なしは7日の制限で400。
	grantForA := map[string]any{
		"id":         "10101010101010101010101010101010",
		"kind":       "implementation-limit-retry",
		"target":     "Mofua-suki/A",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":    "委任に基づき再試行する",
			"statedAt": iso(eightDaysAgo),
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantForA)
	status(t, code, 400, value)
	problemMessage(t, value, "根拠の引用と7日以内の発言時刻を指定してください。")

	// 同じ入力に有効な delegationId を付ければ8日前の発言時刻でも201。
	obj(grantForA["evidence"])["delegationId"] = delegationA
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantForA)
	status(t, code, 201, value)
	if obj(obj(value)["evidence"])["delegationId"] != delegationA {
		t.Fatal("evidence.delegationId が一致しません", value)
	}
	// 委任が有効な間の同じ内容の再送は200で冪等。
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantForA)
	status(t, code, 200, value)
	code, value = f.call("GET", "/api/permission-grants/10101010101010101010101010101010", "delegate", nil)
	status(t, code, 200, value)
	if obj(obj(value)["evidence"])["delegationId"] != delegationA {
		t.Fatal("取得した許可の evidence.delegationId が一致しません", value)
	}

	// host-ssh は有効な target でも delegationId 付きは種類の制限で400（8日前・現在とも）。
	for _, statedAt := range []time.Time{eightDaysAgo, f.now} {
		hostSSHGrant := grantInput(f, "30303030303030303030303030303030", "host-ssh", "test-host:repair")
		obj(hostSSHGrant["evidence"])["statedAt"] = iso(statedAt)
		obj(hostSSHGrant["evidence"])["delegationId"] = delegationA
		code, value = f.call("POST", "/api/permission-grants", "delegate", hostSSHGrant)
		status(t, code, 400, value)
		problemMessage(t, value, "この許可の種類では委任の記録を指定できません。")
	}
	// 同じ host-ssh の入力から delegationId を外せば201（対象・入力自体は有効）。
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantInput(f, "30303030303030303030303030303030", "host-ssh", "test-host:repair"))
	status(t, code, 201, value)

	// 委任があっても未来の statedAt は400。
	futureGrant := map[string]any{
		"id":         "35353535353535353535353535353535",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/a",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":        "未来の発言時刻",
			"statedAt":     iso(f.now.Add(time.Minute)),
			"delegationId": delegationA,
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "delegate", futureGrant)
	status(t, code, 400, value)
	problemMessage(t, value, "根拠の引用と未来でない発言時刻を指定してください。")

	// projects ["mofua-suki/a"] の委任で target mofua-suki/b は409。
	grantWrongProject := map[string]any{
		"id":         "40404040404040404040404040404040",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/b",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":        "対象外のリポジトリ",
			"statedAt":     iso(eightDaysAgo),
			"delegationId": delegationA,
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantWrongProject)
	status(t, code, 409, value)
	problemMessage(t, value, "委任の記録が無効です。")

	// projects ["*"] の委任なら target mofua-suki/b も201。
	code, value = f.call("POST", "/api/strategist-delegations", "officer", delegationInput(delegationWildcard, []string{"*"}, thirtyDaysAgo))
	status(t, code, 201, value)

	// 許可の evidence.statedAt が委任の stated_at より前なら409。
	grantBeforeDelegation := map[string]any{
		"id":         "45454545454545454545454545454545",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/b",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":        "委任より前の発言時刻",
			"statedAt":     iso(thirtyDaysAgo.Add(-time.Second)),
			"delegationId": delegationWildcard,
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantBeforeDelegation)
	status(t, code, 409, value)
	problemMessage(t, value, "委任の記録が無効です。")

	// 委任の stated_at と同時刻なら201。
	grantWildcard := map[string]any{
		"id":         "50505050505050505050505050505050",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/b",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":        "全リポジトリの委任で再試行する",
			"statedAt":     iso(thirtyDaysAgo),
			"delegationId": delegationWildcard,
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "delegate", grantWildcard)
	status(t, code, 201, value)
	if obj(obj(value)["evidence"])["delegationId"] != delegationWildcard {
		t.Fatal(value)
	}
}

func TestPermissionGrantDelegationCallerRestrictions(t *testing.T) {
	f := delegationFixture(t)
	delegationID := "dddddddddddddddddddddddddddddddd"
	thirtyDaysAgo := f.now.Add(-30 * 24 * time.Hour)
	eightDaysAgo := f.now.Add(-8 * 24 * time.Hour)

	code, value := f.call("POST", "/api/strategist-delegations", "officer", delegationInput(delegationID, []string{"*"}, thirtyDaysAgo))
	status(t, code, 201, value)

	// 画面と一時キーのCLIは delegationId を付けると400。
	for _, tc := range []struct {
		credential, id, target string
	}{
		{"screen", "81818181818181818181818181818181", "mofua-suki/screen"},
		{"cli", "82828282828282828282828282828282", "mofua-suki/cli"},
	} {
		withDelegation := map[string]any{
			"id":         tc.id,
			"kind":       "implementation-limit-retry",
			"target":     tc.target,
			"ttlSeconds": 600,
			"evidence": map[string]any{
				"quote":        "画面やCLIから委任を使う",
				"statedAt":     iso(f.now),
				"delegationId": delegationID,
			},
		}
		code, value = f.call("POST", "/api/permission-grants", tc.credential, withDelegation)
		status(t, code, 400, value)
		problemMessage(t, value, "委任の記録は参謀のトークンか運用の代行を許したPC別トークンだけが指定できます。")

		// delegationId を外せば従来のとおり201。
		withoutDelegation := grantInput(f, tc.id, "implementation-limit-retry", tc.target)
		code, value = f.call("POST", "/api/permission-grants", tc.credential, withoutDelegation)
		status(t, code, 201, value)
	}

	// 参謀トークン（代行なし）は delegationId 付きなら201、delegationId なしは従来のとおり403。
	officerGrant := map[string]any{
		"id":         "83838383838383838383838383838383",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/officer",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":        "参謀が委任に基づき再試行する",
			"statedAt":     iso(eightDaysAgo),
			"delegationId": delegationID,
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "officer", officerGrant)
	status(t, code, 201, value)
	if obj(value)["createdBy"] != "token:strategy-officer" {
		t.Fatal(value)
	}
	code, value = f.call("POST", "/api/permission-grants", "officer", grantInput(f, "84848484848484848484848484848484", "implementation-limit-retry", "mofua-suki/officer-no-del"))
	status(t, code, 403, value)

	// 代行なしの一般PCトークンは delegationId 付きでも403。
	code, value = f.call("POST", "/api/permission-grants", "worker", map[string]any{
		"id":         "85858585858585858585858585858585",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/worker",
		"ttlSeconds": 600,
		"evidence": map[string]any{
			"quote":        "代行なしPCで委任を使う",
			"statedAt":     iso(eightDaysAgo),
			"delegationId": delegationID,
		},
	})
	status(t, code, 403, value)
}

func TestStrategistDelegationRevokeCascadesAndAudits(t *testing.T) {
	f := delegationFixture(t)
	delegationID := "cccccccccccccccccccccccccccccccc"
	grantID := "60606060606060606060606060606060"
	eightDaysAgo := f.now.Add(-8 * 24 * time.Hour)

	code, value := f.call("POST", "/api/strategist-delegations", "officer", delegationInput(delegationID, []string{"mofua-suki/a"}, f.now.Add(-30*24*time.Hour)))
	status(t, code, 201, value)

	originalGrant := map[string]any{
		"id":         grantID,
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/a",
		"ttlSeconds": 3600,
		"evidence": map[string]any{
			"quote":        "委任に基づく再試行",
			"statedAt":     iso(eightDaysAgo),
			"delegationId": delegationID,
		},
	}
	code, value = f.call("POST", "/api/permission-grants", "delegate", originalGrant)
	status(t, code, 201, value)

	// revoke すると委任と紐づく有効な許可が同じトランザクションで revoked になる。
	code, value = f.call("POST", "/api/strategist-delegations/"+delegationID+"/revoke", "officer", map[string]any{})
	status(t, code, 200, value)
	if obj(value)["status"] != "revoked" || obj(value)["revokedBy"] != "token:strategy-officer" || obj(value)["revokedAt"] != iso(f.now) {
		t.Fatal(value)
	}
	revokedAt := obj(value)["revokedAt"]

	// 取消済みの再送は変えず200。
	f.now = f.now.Add(time.Minute)
	code, value = f.call("POST", "/api/strategist-delegations/"+delegationID+"/revoke", "officer", map[string]any{})
	status(t, code, 200, value)
	if obj(value)["revokedAt"] != revokedAt {
		t.Fatal("取消の再送で時刻が変わりました", value)
	}

	// 一覧は active（既定）から消え、all では revoked として返る。
	code, value = f.call("GET", "/api/strategist-delegations", "officer", nil)
	status(t, code, 200, value)
	if len(obj(value)["delegations"].([]any)) != 0 {
		t.Fatal("取消済みが active 一覧に残っています", value)
	}
	code, value = f.call("GET", "/api/strategist-delegations?status=all", "officer", nil)
	status(t, code, 200, value)
	all := obj(value)["delegations"].([]any)
	if len(all) != 1 || obj(all[0])["status"] != "revoked" {
		t.Fatal(value)
	}

	// 紐づく有効な許可も revoked になっている。
	code, value = f.call("GET", "/api/permission-grants/"+grantID, "delegate", nil)
	status(t, code, 200, value)
	if obj(value)["status"] != "revoked" || obj(value)["revokedBy"] != "token:strategy-officer" {
		t.Fatal("委任に紐づく許可が revoked になっていません", value)
	}

	// 委任取消後に元の POST（同じ id）を再送すると409。
	code, value = f.call("POST", "/api/permission-grants", "delegate", originalGrant)
	status(t, code, 409, value)
	problemMessage(t, value, "委任の記録が無効です。")

	// 取消済みの委任を根拠にした新しい許可も409。
	code, value = f.call("POST", "/api/permission-grants", "delegate", map[string]any{
		"id":         "70707070707070707070707070707070",
		"kind":       "implementation-limit-retry",
		"target":     "mofua-suki/a",
		"ttlSeconds": 3600,
		"evidence": map[string]any{
			"quote":        "取消後の委任で再試行",
			"statedAt":     iso(eightDaysAgo),
			"delegationId": delegationID,
		},
	})
	status(t, code, 409, value)
	problemMessage(t, value, "委任の記録が無効です。")

	// 監査に登録と取消（連鎖で取り消した許可の ID を含む）が残る（再送の重複は増えない）。
	rows, e := f.db.DB().Query("SELECT actor,action,target FROM admin_audit ORDER BY id")
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var a, act, target string
		if e = rows.Scan(&a, &act, &target); e != nil {
			t.Fatal(e)
		}
		got = append(got, a+" "+act+" "+target)
	}
	want := []string{
		"token:strategy-officer strategist-delegation:create " + delegationID,
		`token:strategy-officer strategist-delegation:revoke {"delegationId":"` + delegationID + `","revokedGrantIds":["` + grantID + `"]}`,
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("監査の記録=%v 期待=%v", got, want)
	}
}
