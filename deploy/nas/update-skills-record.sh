# 配布先内のリンクをたどらない。配布先自身と既存の親も検査する。
skills_safe_path() {
  sp_path=$1
  while [ "$sp_path" != "$HOME" ]; do
    [ ! -L "$sp_path" ] || return 1
    sp_path=${sp_path%/*}
    [ -n "$sp_path" ] || return 1
  done
}

skills_no_links() (
  for sl_entry in "$1"/* "$1"/.[!.]* "$1"/..?*; do
    [ ! -L "$sl_entry" ] || exit 1
    [ -e "$sl_entry" ] || continue
    if [ -d "$sl_entry" ]; then skills_no_links "$sl_entry" || exit 1; fi
  done
)

# 一つの配布先ごとに、記録検証・配布・回収・記録の置換を行う。
skills_destination() {
  sd_dir=$1
  sd_record=$sd_dir/.issue-desk-deployed
  sd_old=''
  if ! skills_safe_path "$sd_dir"; then
    say "[update:skills-failed] $sd_dir にリンクがあるため処理できません"
    return 1
  fi
  if [ -e "$sd_record" ] || [ -L "$sd_record" ]; then
    if [ -L "$sd_record" ] || [ ! -f "$sd_record" ] || [ ! -r "$sd_record" ]; then
      say "[update:skills-failed] $sd_record を読めません"
      return 1
    fi
    while IFS= read -r sd_name || [ -n "$sd_name" ]; do
      if ! skills_name_ok "$sd_name"; then
        say "[update:skills-failed] $sd_record の名前が不正です"
        return 1
      fi
      case "$NL$sd_old" in *"$NL$sd_name$NL"*)
        say "[update:skills-failed] $sd_record に重複があります"; return 1;; esac
      sd_old=$sd_old$sd_name$NL
    done <"$sd_record" || { say "[update:skills-failed] $sd_record を読めません"; return 1; }
    sd_bytes=$(wc -c <"$sd_record") || { say "[update:skills-failed] $sd_record を読めません"; return 1; }
    sd_parsed_bytes=$(printf '%s' "$sd_old" | wc -c) || return 1
    if [ "$sd_bytes" -ne "$sd_parsed_bytes" ]; then
      say "[update:skills-failed] $sd_record が不完全または不正です"
      return 1
    fi
  fi
  if [ -e "$sd_dir" ] && ! ls -A "$sd_dir" >/dev/null; then
    say "[update:skills-failed] $sd_dir の一覧を読めません"
    return 1
  fi
  for sd_entry in "$sd_dir"/* "$sd_dir"/.[!.]* "$sd_dir"/..?*; do
    [ -d "$sd_entry" ] || [ -L "$sd_entry" ] || continue
    sd_name=${sd_entry##*/}
    case "$NL$SK_NAMES$sd_old" in *"$NL$sd_name$NL"*) continue;; esac
    say "[update:skills] 正本の無い Skill（消していません）: $sd_entry"
  done
  sd_rest=$sd_old
  while [ -n "$sd_rest" ]; do
    sd_name=${sd_rest%%"$NL"*}; sd_rest=${sd_rest#*"$NL"}
    case "$NL$SK_NAMES" in *"$NL$sd_name$NL"*) continue;; esac
    if [ "$DRY_RUN" = 1 ]; then
      plan "[update:skills] 回収予定: $sd_dir/$sd_name"
    fi
  done
  [ "$DRY_RUN" != 1 ] || return 0
  # 配布先のSkillにリンクがあれば、書込み・回収とも行わない。
  sd_rest=$SK_NAMES
  while [ -n "$sd_rest" ]; do
    sd_name=${sd_rest%%"$NL"*}; sd_rest=${sd_rest#*"$NL"}
    if [ -L "$sd_dir/$sd_name" ] || { [ -d "$sd_dir/$sd_name" ] && ! skills_no_links "$sd_dir/$sd_name"; }; then
      say "[update:skills-failed] $sd_dir/$sd_name にリンクがあるため処理できません"
      return 1
    fi
  done
  skills_mkdir "$sd_dir" || { say "[update:skills-failed] $sd_dir を作れません"; return 1; }
  sd_rest=$SK_NAMES
  while [ -n "$sd_rest" ]; do
    sd_name=${sd_rest%%"$NL"*}; sd_rest=${sd_rest#*"$NL"}
    skills_copy "$sd_name" "$sd_dir/$sd_name" || { say "[update:skills-failed] $SK_ERROR"; return 1; }
  done
  # 記録が既に一致する場合は回収対象もなく、置換を行う必要はない。
  if [ -f "$sd_record" ] && [ "$sd_old" = "$SK_NAMES" ]; then
    return 0
  fi
  sd_tmp=$(mktemp "$sd_dir/.issue-desk-deployed.XXXXXXXXXX") || { say "[update:skills-failed] $sd_record の一時ファイルを作れません"; return 1; }
  if ! printf '%s' "$SK_NAMES" >"$sd_tmp"; then
    rm -f "$sd_tmp"; say "[update:skills-failed] $sd_record を書けません"; return 1
  fi
  sd_rest=$sd_old
  while [ -n "$sd_rest" ]; do
    sd_name=${sd_rest%%"$NL"*}; sd_rest=${sd_rest#*"$NL"}
    case "$NL$SK_NAMES" in *"$NL$sd_name$NL"*) continue;; esac
    if [ -L "$sd_dir/$sd_name" ] || { [ -e "$sd_dir/$sd_name" ] && [ ! -d "$sd_dir/$sd_name" ]; }; then
      rm -f "$sd_tmp"; say "[update:skills-failed] $sd_dir/$sd_name はディレクトリではないため回収できません"; return 1
    fi
  done
  sd_rest=$sd_old
  while [ -n "$sd_rest" ]; do
    sd_name=${sd_rest%%"$NL"*}; sd_rest=${sd_rest#*"$NL"}
    case "$NL$SK_NAMES" in *"$NL$sd_name$NL"*) continue;; esac
    if [ -L "$sd_dir/$sd_name" ] || { [ -e "$sd_dir/$sd_name" ] && [ ! -d "$sd_dir/$sd_name" ]; } || ! rm -rf -- "$sd_dir/$sd_name"; then
      rm -f "$sd_tmp"; say "[update:skills-failed] $sd_dir/$sd_name を回収できません"; return 1
    fi
  done
  if ! mv -f "$sd_tmp" "$sd_record"; then
    rm -f "$sd_tmp"; say "[update:skills-failed] $sd_record を更新できません"; return 1
  fi
}
