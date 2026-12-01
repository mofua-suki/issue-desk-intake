# 常設の指示の移行（docs/chat-operations.md『Skill・指示・フック』）:
# chat-instructions.md は issue-desk-intake の AGENTS.md から参照する形へ移し、共通設定
# （~/.claude/CLAUDE.md・~/.codex/AGENTS.md）へは配らない。以前の更新で書いた目印の範囲が残っていれば、
# その範囲（目印の行を含む）だけを消し、ファイルのほかの部分は1文字も変えない（改行・BOM・権限を保つ）。
# 目印の範囲やファイルが無ければ何もしない。組み込みと cmp・cp・mv だけで行い、消した・失敗のときだけ1行出す。
CI_BEGIN='<!-- issue-desk:chat-instructions:begin -->'
CI_END='<!-- issue-desk:chat-instructions:end -->'
CI_CR=$(printf '\r')
CI_BOM=$(printf '\357\273\277')

# ファイル $1 の中身をそのまま CI_READ に入れる（末尾の改行の有無も保つ。NUL は落ちるので呼び出し元が cmp で確かめる）。
ci_read() {
  CI_READ=''
  while ci_nl=$NL && IFS= read -r ci_l || {
    ci_nl=''
    [ -n "$ci_l" ]
  }; do
    CI_READ=$CI_READ$ci_l$ci_nl
  done <"$1"
}

# 文字列 $1 の中の $2 の数を CI_N に入れる。
ci_count() {
  CI_N=0
  ci_r=$1
  while :; do
    case "$ci_r" in
    *"$2"*)
      CI_N=$((CI_N + 1))
      ci_r=${ci_r#*"$2"}
      ;;
    *) return 0 ;;
    esac
  done
}

# 既存の本文 $1 から目印の範囲（目印の行を含む）を除いた本文を CI_NEW に入れる。
# 戻り値: 0=範囲を消した / 2=目印が無いため何もしない / 1=目印が不正（CI_REASON を設定）。
ci_strip() {
  ci_bom=''
  ci_text=$1
  case "$ci_text" in
  "$CI_BOM"*)
    ci_bom=$CI_BOM
    ci_text=${ci_text#"$CI_BOM"}
    ;;
  esac
  ci_count "$ci_text" "$CI_BEGIN"
  ci_b=$CI_N
  ci_count "$ci_text" "$CI_END"
  ci_e=$CI_N
  if [ "$ci_b" = 0 ] && [ "$ci_e" = 0 ]; then
    return 2
  elif [ "$ci_b" = 0 ]; then
    CI_REASON='終了の目印だけがあり、開始の目印がありません'
    return 1
  elif [ "$ci_e" = 0 ]; then
    CI_REASON='開始の目印だけがあり、終了の目印がありません'
    return 1
  elif [ "$ci_b" -gt 1 ] || [ "$ci_e" -gt 1 ]; then
    CI_REASON="目印が2組以上あります（開始 $ci_b・終了 $ci_e）"
    return 1
  fi
  case "${ci_text#*"$CI_BEGIN"}" in
  *"$CI_END"*) ;;
  *)
    CI_REASON='終了の目印が開始の目印より前にあります'
    return 1
    ;;
  esac
  ci_before=${ci_text%%"$CI_BEGIN"*}
  ci_after=${ci_text#*"$CI_END"}
  case "$ci_before" in
  '' | *"$NL")
    case "$ci_after" in
    "$CI_CR$NL"*) ci_after=${ci_after#"$CI_CR$NL"} ;;
    "$NL"*) ci_after=${ci_after#"$NL"} ;;
    esac
    ;;
  esac
  if [ -n "$ci_before$ci_after" ]; then
    CI_NEW=$ci_bom$ci_before$ci_after
  else
    CI_NEW=''
  fi
  return 0
}

ci_fail() {
  say "[update:skills-failed] $1 の常設の指示を消しません: $2"
}

# 対象ファイル $1 に目印の範囲があれば消す。読んだ中身がファイルと同じ（cmp）ときだけ書き換え、
# 一時ファイルは元のファイルの写し（権限を保つ）に書いてから置き換える。
ci_remove() {
  ci_file=$1
  if [ ! -e "$ci_file" ] && [ ! -L "$ci_file" ]; then
    return 0
  fi
  if [ -L "$ci_file" ]; then
    if [ -f "$ci_file" ] && [ -r "$ci_file" ] && ci_read "$ci_file" 2>/dev/null; then
      ci_strip_rc=0
      ci_strip "$CI_READ" || ci_strip_rc=$?
      [ "$ci_strip_rc" = 2 ] && return 0
    fi
    ci_fail "$ci_file" 'リンクのため変更しません'
    return 0
  fi
  if [ ! -f "$ci_file" ]; then
    ci_fail "$ci_file" 'ファイルではありません'
    return 0
  fi
  if [ ! -r "$ci_file" ] || ! ci_read "$ci_file" 2>/dev/null; then
    ci_fail "$ci_file" '読めません'
    return 0
  fi
  ci_have=$CI_READ
  ci_strip_rc=0
  ci_strip "$ci_have" || ci_strip_rc=$?
  if [ "$ci_strip_rc" = 2 ]; then
    return 0
  elif [ "$ci_strip_rc" != 0 ]; then
    ci_fail "$ci_file" "$CI_REASON"
    return 0
  fi
  ci_tmp=$ci_file.$$.tmp
  if ! cp "$ci_file" "$ci_tmp" 2>/dev/null || ! { printf '%s' "$ci_have" >"$ci_tmp"; } 2>/dev/null ||
    ! cmp -s "$ci_tmp" "$ci_file"; then
    rm -f "$ci_tmp" 2>/dev/null || :
    ci_fail "$ci_file" 'そのままの形で読めない（NUL を含むなど）か、一時ファイルを書けません'
    return 0
  fi
  if { printf '%s' "$CI_NEW" >"$ci_tmp"; } 2>/dev/null && mv -f "$ci_tmp" "$ci_file" 2>/dev/null; then
    say "[update:skills] $ci_file から常設の指示の目印の範囲を消しました"
    return 0
  fi
  rm -f "$ci_tmp" 2>/dev/null || :
  ci_fail "$ci_file" '書けません'
}

skills_instructions() {
  ci_remove "$HOME/.claude/CLAUDE.md"
  ci_remove "$HOME/.codex/AGENTS.md"
}
