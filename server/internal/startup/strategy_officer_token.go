package startup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"issue-desk-intake/server/internal/auth"
	"issue-desk-intake/server/internal/contract"
	"issue-desk-intake/server/internal/fleet"
	"issue-desk-intake/server/internal/store"
)

// provisionStrategyOfficerToken makes sure the strategy officer named by
// projectCreation.strategyOfficer has a valid PC token in
// projectCreation.strategyOfficerCredentialFile, so that no one has to issue its first
// token by hand. It runs when this color becomes the writer. Failures are logged
// and never stop the intake. The token value is never logged.
func (a *App) provisionStrategyOfficerToken(ctx context.Context) {
	config := a.CurrentConfig()
	name, file := fleet.Text(fleet.Object(config.Values["projectCreation"])["strategyOfficer"]), strategyOfficerCredentialFile(config)
	if name == "" || file == "" {
		return
	}
	issued, err := provisionPCTokenFile(ctx, a.SQLite, name, file, time.Now())
	if err != nil {
		a.Log("参謀のトークン（" + name + "）を書き出し先 " + file + " に用意できません。次の起動で確かめ直します。原因: " + contract.SafeCause(err))
		return
	}
	if issued {
		a.Log("参謀のトークン（" + name + "）を発行し、書き出し先 " + file + " に保存しました。")
	}
}

// strategyOfficerCredentialFile is where the strategy officer's token is written
// (projectCreation.strategyOfficerCredentialFile; declared settings refuse keys naming
// a token), or empty when not set. The intake AIs are denied its directory like the
// other token files.
func strategyOfficerCredentialFile(config *Config) string {
	file := fleet.Text(fleet.Object(config.Values["projectCreation"])["strategyOfficerCredentialFile"])
	if file == "" {
		return ""
	}
	return absolute(config.ApplicationDir, file)
}

// provisionPCTokenFile keeps file holding a valid token of the PC name. A file that
// already holds one is left alone (its permissions are corrected). Otherwise the
// value is written to file (directory 0700, file 0600, checked after writing because
// the NAS home has ACLs where the umask may not apply) and then the name's old
// token is replaced by the new one in one transaction keeping its delegation. Any
// failure leaves the old token and its delegation as they were and removes the file.
func provisionPCTokenFile(ctx context.Context, s *store.SQLite, name, file string, now time.Time) (bool, error) {
	dir := filepath.Dir(file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	if raw, err := os.ReadFile(file); err == nil {
		token, found, err := s.PCToken(ctx, auth.Hash(strings.TrimSpace(string(raw))))
		if err != nil {
			return false, err
		}
		if found && token.Name == name {
			return false, privateTokenFile(dir, file)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	value, err := auth.NewPCToken()
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".issue-desk-token-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if err = tmp.Chmod(0o600); err == nil {
		if _, err = tmp.WriteString(value + "\n"); err == nil {
			err = tmp.Sync()
		}
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return false, err
	}
	id, err := tokenID()
	if err != nil {
		return false, err
	}
	// Put the file in place and confirm its permissions first, and commit the
	// replacement last: until the commit the old token and its delegation stay
	// valid, and a failed commit removes the file that holds the unused value.
	if err = renameTokenFile(tmp.Name(), file); err == nil {
		err = checkTokenFile(dir, file)
	}
	if err == nil {
		err = s.ReplacePCToken(ctx, store.PCTokenRecord{ID: id, Name: name, Hash: auth.Hash(value), IssuedAt: now})
	}
	if err != nil {
		_ = os.Remove(file)
		return false, err
	}
	return true, nil
}

// privateTokenFile sets the directory to 0700 and the file to 0600 and confirms both.
func privateTokenFile(dir, file string) error {
	for _, target := range []struct {
		path string
		mode os.FileMode
	}{{dir, 0o700}, {file, 0o600}} {
		if err := os.Chmod(target.path, target.mode); err != nil {
			return err
		}
		info, err := os.Stat(target.path)
		if err != nil {
			return err
		}
		if info.Mode().Perm() != target.mode {
			return fmt.Errorf("%s の権限が %o になりません（%o）", target.path, target.mode, info.Mode().Perm())
		}
	}
	return nil
}

// renameTokenFile and checkTokenFile are replaced by tests to fail the write.
var renameTokenFile, checkTokenFile = os.Rename, privateTokenFile

func tokenID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
