package startup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/pgtest"
)

// 参謀のトークンの書き出し先に有効なトークンが無ければ発行して 0600 で書き、あれば何もしない。
// ファイルが消えた・中身が合わないときは、古いトークンを取り消して発行し直し、運用の代行は引き継ぐ。
func TestProvisionStrategyOfficerTokenFile(t *testing.T) {
	ctx := context.Background()
	s := newAppStore(t)
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	dir := filepath.Join(t.TempDir(), "strategy-officer")
	file := filepath.Join(dir, "issue-desk-token")
	read := func() string {
		t.Helper()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for path, want := range map[string]os.FileMode{dir: 0o700, file: 0o600} {
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != want {
				t.Fatalf("%s の権限 %v（期待 %o）: %v", path, info.Mode().Perm(), want, err)
			}
		}
		return strings.TrimSpace(string(raw))
	}
	valid := func(value string) auth.Token {
		t.Helper()
		token, found, err := s.PCToken(ctx, auth.Hash(value))
		if err != nil || !found || token.Name != "strategy-officer" {
			t.Fatal("書き出したトークンで認証できない", token, found, err)
		}
		return token
	}

	issued, err := provisionPCTokenFile(ctx, s, "strategy-officer", file, now)
	if err != nil || !issued {
		t.Fatal("無いときに発行しない", issued, err)
	}
	first := read()
	token := valid(first)
	if _, err = s.SetDelegated(ctx, token.ID, true, now); err != nil {
		t.Fatal(err)
	}

	// 権限が崩れていても、有効なら発行し直さず権限だけ直す。
	if err = os.Chmod(file, 0o644); err != nil {
		t.Fatal(err)
	}
	if issued, err = provisionPCTokenFile(ctx, s, "strategy-officer", file, now); err != nil || issued {
		t.Fatal("有効なトークンがあるのに発行し直した", issued, err)
	}
	if read() != first {
		t.Fatal("有効なトークンを書き換えた")
	}

	for _, broken := range []func() error{
		func() error { return os.Remove(file) },
		func() error { return os.WriteFile(file, []byte("idk_"+strings.Repeat("z", 43)+"\n"), 0o600) },
	} {
		if err = broken(); err != nil {
			t.Fatal(err)
		}
		if issued, err = provisionPCTokenFile(ctx, s, "strategy-officer", file, now); err != nil || !issued {
			t.Fatal("ファイルが無い・合わないときに発行し直さない", issued, err)
		}
		next := read()
		if next == first {
			t.Fatal("同じ値を書いた")
		}
		if _, found, err := s.PCToken(ctx, auth.Hash(first)); err != nil || found {
			t.Fatal("古いトークンを取り消していない", found, err)
		}
		if !valid(next).Delegated {
			t.Fatal("運用の代行を引き継いでいない")
		}
		first = next
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatal("書き出し先に一時ファイルが残った", entries, err)
	}
}

// DBを読めない・書き出し先に書けないときは、古いトークンを取り消さずに失敗する。
func TestProvisionStrategyOfficerTokenKeepsOldTokenOnFailure(t *testing.T) {
	ctx := context.Background()
	env := pgtest.NewIsolated(t)
	s := openAppStore(t, env)
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	root := t.TempDir()
	file := filepath.Join(root, "officer", "issue-desk-token")
	if _, err := provisionPCTokenFile(ctx, s, "strategy-officer", file, now); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	old := auth.Hash(strings.TrimSpace(string(raw)))
	token, _, err := s.PCToken(ctx, old)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SetDelegated(ctx, token.ID, true, now); err != nil {
		t.Fatal(err)
	}
	kept := func(why string) {
		t.Helper()
		if token, found, err := s.PCToken(ctx, old); err != nil || !found || token.Name != "strategy-officer" || !token.Delegated {
			t.Fatal(why+"で古いトークンか運用の代行を消した", found, err)
		}
	}

	// 書き出し先に書けない（ファイルが無く、ディレクトリに書けない）。root は 0500 でも書けるので確かめない。
	if os.Geteuid() != 0 {
		locked := filepath.Join(root, "locked")
		if err = os.Mkdir(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
		if _, err = provisionPCTokenFile(ctx, s, "strategy-officer", filepath.Join(locked, "issue-desk-token"), now); err == nil {
			t.Fatal("書けない書き出し先で成功した")
		}
		kept("書けない書き出し先")
	}

	// 置き換え（rename）と権限の確認に失敗したら、確定せずにファイルを消す。
	mismatched := []byte("idk_" + strings.Repeat("y", 43) + "\n")
	for name, fail := range map[string]func(){
		"rename": func() { renameTokenFile = func(string, string) error { return errors.New("rename failed") } },
		"check":  func() { checkTokenFile = func(string, string) error { return errors.New("mode mismatch") } },
	} {
		if err = os.WriteFile(file, mismatched, 0o600); err != nil {
			t.Fatal(err)
		}
		fail()
		_, err = provisionPCTokenFile(ctx, s, "strategy-officer", file, now)
		renameTokenFile, checkTokenFile = os.Rename, privateTokenFile
		if err == nil {
			t.Fatal(name + "の失敗で成功した")
		}
		kept(name + "の失敗")
		if _, statErr := os.Stat(file); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatal(name+"の失敗で書き出し先を消していない", statErr)
		}
	}

	// DBを読めない（閉じた接続）。ファイルの中身は合わないので、読めれば発行し直す場面。
	if err = os.WriteFile(file, []byte("idk_"+strings.Repeat("z", 43)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	closed := openAppStore(t, env)
	closed.Close()
	if _, err = provisionPCTokenFile(ctx, closed, "strategy-officer", file, now); err == nil {
		t.Fatal("DBを読めないのに成功した")
	}
	kept("DBの読取失敗")
}
