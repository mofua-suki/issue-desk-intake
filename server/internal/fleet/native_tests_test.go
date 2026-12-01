package fleet

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func nativeAssignments(t *testing.T) *Assignments {
	t.Helper()
	raw := assignmentsBody(t)
	Object(raw["hosts"])["mac-test"] = map[string]any{"role": "test-only", "maxImplementations": float64(1), "repositories": map[string]any{}, "testRepositories": []any{"owner/repo"}}
	assignments, err := NormalizeAssignments(raw)
	if err != nil {
		t.Fatal(err)
	}
	return assignments
}

func TestTestOnlyRoleCannotBecomeImplementer(t *testing.T) {
	assignments := nativeAssignments(t)
	if !assignments.CanTest("mac-test", "owner/repo") || assignments.CanImplement("mac-test", "owner/repo") || !assignments.CanImplement("nas", "owner/repo") {
		t.Fatal("役割が混ざりました")
	}
	for _, invalidRole := range []string{"both", "tester"} {
		raw := assignmentsBody(t)
		Object(Object(raw["hosts"])["nas"])["role"] = invalidRole
		if _, err := NormalizeAssignments(raw); err == nil {
			t.Fatal("未知の役割を受け入れました")
		}
	}
	raw := assignmentsBody(t)
	Object(Object(raw["hosts"])["nas"])["role"] = "test-only"
	Object(Object(raw["hosts"])["nas"])["testRepositories"] = []any{"owner/repo"}
	if _, err := NormalizeAssignments(raw); err == nil {
		t.Fatal("テスト専用に実装担当を登録できました")
	}
}

func TestNativeTestTargetRequiresRegisteredCommandAndMacEnvironment(t *testing.T) {
	assignments := nativeAssignments(t)
	document := Document{Defaults: map[string]any{}, Hosts: map[string]map[string]any{
		"nas":      {"repositories": []any{map[string]any{"name": "owner/repo", "nativeTestHost": "mac-test"}}},
		"other":    {"repositories": []any{map[string]any{"name": "owner/repo", "nativeTestHost": "mac-test"}}},
		"mac-test": {"environment": map[string]any{"platform": "darwin"}, "repositories": []any{map[string]any{"name": "owner/repo", "testCommand": []any{"sh", "scripts/verify-apple.sh", "macos"}}}},
	}}
	if err := validateNativeTests(document, assignments); err != nil {
		t.Fatal(err)
	}
	if NativeTestTarget(document, assignments, "nas", "owner/repo") != "mac-test" || NativeTestTarget(document, assignments, "mac-test", "owner/repo") != "" {
		t.Fatal("検証先が不正です")
	}
	Object(List(document.Hosts["other"]["repositories"])[0])["nativeTestHost"] = ""
	if err := validateNativeTests(document, assignments); err == nil {
		t.Fatal("代替実装PCがMac検証を迂回できました")
	}
	Object(List(document.Hosts["other"]["repositories"])[0])["nativeTestHost"] = "mac-test"
	Object(document.Hosts["mac-test"]["environment"])["platform"] = "linux"
	if err := validateNativeTests(document, assignments); err == nil {
		t.Fatal("LinuxにAppleネイティブ検証を配布できました")
	}
	Object(document.Hosts["mac-test"]["environment"])["platform"] = "darwin"
	Object(List(document.Hosts["mac-test"]["repositories"])[0])["testCommand"] = []any{}
	if err := validateNativeTests(document, assignments); err == nil {
		t.Fatal("固定コマンドなしの担当を受け入れました")
	}
}

func TestAlarmChecklistNativeAssignmentAndCommand(t *testing.T) {
	service := Service{FleetPath: "../../../fleet.json", AssignmentsPath: "../../../assignments.json"}
	document, assignments, err := service.Load()
	if err != nil {
		t.Fatal(err)
	}
	const repo = "mofua-suki/alarm-checklist"
	const mac = "macbook-pro-test"
	if len(assignments.Implementers[repo]) == 0 || !assignments.CanTest(mac, repo) || assignments.CanImplement(mac, repo) {
		t.Fatal("Macのテスト担当または実装担当が不正です")
	}
	for _, host := range assignments.Implementers[repo] {
		if target := NativeTestTarget(document, assignments, host, repo); target != mac {
			t.Fatalf("%s の検証先 = %q", host, target)
		}
	}
	command := Strings(RepositoryConfig(document, mac, repo)["testCommand"])
	if len(command) == 0 {
		t.Fatal("固定コマンドがありません")
	}
	for _, tc := range []struct {
		name, ios, alarm, want string
		status                 int
	}{
		{"both succeed", "0", "0", "ios\nalarmkit\n", 0},
		{"alarmkit unauthorized", "0", "3", "ios\nalarmkit\n", 3},
		{"ios fails", "7", "0", "ios\n", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "scripts"), 0700); err != nil {
				t.Fatal(err)
			}
			script := "#!/bin/sh\nprintf '%s\\n' \"$1\" >> calls\ncase \"$1\" in ios) exit \"$IOS_STATUS\";; alarmkit) exit \"$ALARM_STATUS\";; *) exit 99;; esac\n"
			if err := os.WriteFile(filepath.Join(dir, "scripts", "verify-apple.sh"), []byte(script), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(command[0], command[1:]...)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "IOS_STATUS="+tc.ios, "ALARM_STATUS="+tc.alarm)
			err := cmd.Run()
			status := 0
			if err != nil {
				if exit, ok := err.(*exec.ExitError); ok {
					status = exit.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			if err != nil {
				t.Fatal(err)
			}
			if status != tc.status || strings.TrimSpace(string(calls)) != strings.TrimSpace(tc.want) {
				t.Fatalf("終了コード=%d 実行順=%q", status, calls)
			}
		})
	}
}
