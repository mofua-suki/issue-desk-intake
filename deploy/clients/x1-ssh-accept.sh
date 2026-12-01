#!/bin/sh
# 利用者がX1上で実行する。通常の22番のOpenSSHを使い、Tailscale SSHの設定は変更しない。
set -eu
PATH="$PATH:/usr/sbin:/sbin"
export PATH
fail() { printf '失敗: %s\n' "$*" >&2; exit 1; }
[ "$#" = 2 ] || fail "使い方: sudo sh $0 <NASのTailscale IPv4> <NASのホスト名>"
case "$1" in *[!0-9.]*|'') fail 'NASのTailscale IPv4が不正です。';; esac
case "$2" in *[!a-zA-Z0-9.-]*|'') fail 'NASのホスト名が不正です。';; esac
nas_ip=$1 nas_host=$2
[ "$(id -u)" = 0 ] || fail 'sudoで実行してください。'
[ "$(uname -s)" = Linux ] || fail 'LinuxのX1で実行してください。'
[ "${SUDO_USER:-}" = user ] || fail '登録済み利用者userからsudoで実行してください。'
name=$(hostname -s)
case "$name" in x1-pro1|x1-pro2) ;; *) fail "対象外のホスト名: $name";; esac
root=${ISSUE_DESK_SSH_ACCEPT_ROOT:-}
sshdir="$root/etc/ssh"
config="$sshdir/sshd_config"
drop="$sshdir/sshd_config.d/00-issue-desk-x1.conf"
ca="$sshdir/issue-desk-repair-ca.pub"
principal="$sshdir/issue-desk-principals/user"
key='ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDC3aeBe5g7h1beb/Hp52rOwcHImsvtrZaojxzh2jODi issue-desk-signer@example-nas'
[ -f "$config" ] && [ -d "$sshdir/sshd_config.d" ] || fail 'OpenSSHの設定またはsshd_config.dがありません。'
getent passwd user >/dev/null || fail '登録済み利用者userがいません。'
command -v sshd >/dev/null && command -v tailscale >/dev/null && command -v python3 >/dev/null || fail 'sshd、tailscale、python3が必要です。'
tailscale debug prefs | python3 -c 'import json,sys; p=json.load(sys.stdin); sys.exit(0 if p.get("RunSSH") is False else 1)' || fail 'Tailscale SSHが無効と確認できません。設定を確認してください。'
tail_name=$(tailscale status --json | python3 -c 'import json,sys; print(json.load(sys.stdin)["Self"]["DNSName"].split(".")[0])') || fail 'Tailscaleのホスト名を確認できません。'
[ "$tail_name" = "$name" ] || fail 'TailscaleとOSのホスト名が一致しません。'
tail_ip=$(tailscale ip -4) || fail 'Tailscale IPv4を確認できません。'
case "$tail_ip" in *[!0-9.]*|'') fail 'Tailscale IPv4が不正です。';; esac
# 自身のTailscaleアドレス経由で見えるホスト鍵を、OpenSSHのローカル公開鍵と照合する。
work=$(mktemp -d) || fail '一時領域を作れません。'
changed=0
created_dir=0
cleanup() {
  code=$?
  trap - EXIT HUP INT TERM
  set +e
  if [ "$changed" = 1 ]; then
    restored=1
    for item in drop ca principal; do
      eval "file=\$$item"
      if [ -f "$work/$item.present" ]; then cp -p "$work/$item.backup" "$file" || restored=0; else rm -f "$file" || restored=0; fi
    done
    if [ "$created_dir" = 1 ]; then rmdir "$sshdir/issue-desk-principals" || restored=0; fi
    systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || printf '復旧後のsshd再読込に失敗しました。手動で確認してください。\n' >&2
    if [ "$restored" = 1 ]; then printf '設定を元に戻しました。\n' >&2; else printf '設定の復旧に失敗しました。保存した設定を手動で確認してください。\n' >&2; fi
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
ssh-keyscan -T 5 "$tail_ip" > "$work/scanned" 2>/dev/null || fail 'Tailscale経由のSSHホスト鍵を取得できません。'
ssh-keygen -lf "$work/scanned" | awk '{print $2}' | sort -u > "$work/remote"
for f in "$sshdir"/ssh_host_*_key.pub; do [ ! -f "$f" ] || ssh-keygen -lf "$f" | awk '{print $2}'; done | sort -u > "$work/local"
[ -s "$work/remote" ] && [ -s "$work/local" ] && [ -n "$(comm -12 "$work/remote" "$work/local")" ] || fail '接続先のホスト鍵がローカルOpenSSHと一致しません。'
context="user=user,host=$nas_host,addr=$nas_ip,laddr=$tail_ip,lport=22"
effective() { sshd -T -C "$context"; }
sshd -t || fail '既存のsshd設定を検査できません。'
effective > "$work/before" || fail 'sshdの実効設定を確認できません。'
check_value() { grep -Fx "$1 $2" "$work/before" >/dev/null || fail "実効設定が競合または未対応です: $1（$2が必要）"; }
check_value pubkeyauthentication yes
check_value authenticationmethods any
check_value forcecommand none
check_value authorizedprincipalscommand none
# 既存のCAまたはprincipalの設定を置き換えない。
grep -Eq '^trustedusercakeys (none|/etc/ssh/issue-desk-repair-ca\.pub)$' "$work/before" || fail 'TrustedUserCAKeysが競合しています。'
grep -Eq '^authorizedprincipalsfile (none|/etc/ssh/issue-desk-principals/%u)$' "$work/before" || fail 'AuthorizedPrincipalsFileが競合しています。'
printf '%s\n' "$key" > "$work/ca.expected"
printf 'issue-desk-repair-%s\n' "$name" > "$work/principal.expected"
printf '%s\n' 'TrustedUserCAKeys /etc/ssh/issue-desk-repair-ca.pub' 'AuthorizedPrincipalsFile /etc/ssh/issue-desk-principals/%u' > "$work/drop.expected"
python3 - "$sshdir" "$sshdir/sshd_config.d" "$sshdir/issue-desk-principals" "$drop" "$ca" "$principal" <<'PY' || fail 'SSH設定の所有者または権限が安全ではありません。'
import os, stat, sys
for path in sys.argv[1:]:
    try:
        info = os.lstat(path)
    except FileNotFoundError:
        continue
    if stat.S_ISLNK(info.st_mode) or info.st_uid != os.geteuid() or info.st_mode & 0o022:
        sys.exit(1)
PY
if [ -d "$sshdir/issue-desk-principals" ] &&
  [ -n "$(find "$sshdir/issue-desk-principals" -mindepth 1 -maxdepth 1 ! -name user -print -quit)" ]; then
  fail '他の利用者のprincipalファイルがあるため変更しません。'
fi
for item in drop ca principal; do
  eval "file=\$$item"
  if [ -e "$file" ] || [ -L "$file" ]; then
    [ -f "$file" ] && [ ! -L "$file" ] && cmp -s "$file" "$work/$item.expected" || fail "既存ファイルが競合しています: $file"
    cp -p "$file" "$work/$item.backup"; : > "$work/$item.present"
  fi
done
[ ! -L "$sshdir/issue-desk-principals" ] || fail 'principalsディレクトリがシンボリックリンクです。'
if [ ! -d "$sshdir/issue-desk-principals" ]; then
  mkdir -m 755 "$sshdir/issue-desk-principals"
  created_dir=1
fi
changed=1
for item in ca principal drop; do
  eval "file=\$$item"
  [ -f "$work/$item.present" ] || install -m 644 "$work/$item.expected" "$file"
done
sshd -t && effective > "$work/after" || fail '変更後のsshd設定の検査に失敗しました。'
grep -Fx 'trustedusercakeys /etc/ssh/issue-desk-repair-ca.pub' "$work/after" >/dev/null &&
  grep -Fx 'authorizedprincipalsfile /etc/ssh/issue-desk-principals/%u' "$work/after" >/dev/null || fail '変更後の実効設定に受け入れ設定が反映されません。'
systemctl reload ssh 2>/dev/null || systemctl reload sshd 2>/dev/null || fail 'sshdの再読込に失敗しました。'
changed=0
printf '完了: %s は issue-desk-repair-%s を受け入れます。\n' "$name" "$name"
