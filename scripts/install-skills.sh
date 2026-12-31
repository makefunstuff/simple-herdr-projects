#!/bin/sh
# Install the shp role skills for Claude Code, Codex CLI, Antigravity CLI,
# Pi and Mistral Vibe from this repo. Copies files; never links to this tree.
# Re-running is safe. Existing files that differ are kept and reported; move
# a conflicting file aside yourself before reinstalling to update it.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
usage() {
  cat <<'USAGE'
usage: install-skills.sh [-h] [--remove] [--check]

Install the shp skills into $HOME:
  ~/.agents/skills/<name>/SKILL.md    Codex CLI, Antigravity CLI, Pi, Mistral Vibe
  ~/.claude/skills/<name>/SKILL.md    Claude Code
  ~/.pi/agent/prompts/<name>.md       Pi /name prompt adapters (forward $ARGUMENTS)

options:
  --remove  remove only unmodified files this script installs
  --check   report what would change; write nothing
  -h, --help
USAGE
}

remove=0
check=0
for arg in "$@"; do
  case "$arg" in
    --remove) remove=1 ;;
    --check) check=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "install-skills.sh: unknown option $arg" >&2; usage >&2; exit 2 ;;
  esac
done

case "${HOME:-}" in
  "") echo "install-skills.sh: HOME must be an absolute path" >&2; exit 2 ;;
  /*) ;;
  *) echo "install-skills.sh: HOME must be an absolute path" >&2; exit 2 ;;
esac

skills="coordinator-mode implementer-mode reviewer-mode shp-project-init"
agents="$HOME/.agents/skills"
claude="$HOME/.claude/skills"
pi="$HOME/.pi/agent/prompts"
status=0

# path_issue returns 0 and prints why when dst is unsafe to write through.
path_issue() {
  _p_rest=${1#"$HOME"/}
  case "$1" in
    "$HOME"/*) ;;
    *) _p_rest=$1 ;;
  esac
  _p_cur=$HOME
  while [ -n "$_p_rest" ]; do
    case "$_p_rest" in
      */*) _p_part=${_p_rest%%/*}; _p_rest=${_p_rest#*/} ;;
      *) _p_part=$_p_rest; _p_rest="" ;;
    esac
    _p_cur="$_p_cur/$_p_part"
    if [ -L "$_p_cur" ]; then
      echo "path goes through a symlink"
      return 0
    fi
    if [ -n "$_p_rest" ] && [ -e "$_p_cur" ] && [ ! -d "$_p_cur" ]; then
      echo "parent path is not a directory"
      return 0
    fi
  done
  if [ -d "$1" ]; then
    echo "is a directory"
    return 0
  fi
  if [ -e "$1" ] && [ ! -f "$1" ]; then
    echo "is not a regular file"
    return 0
  fi
  return 1
}

# install_file copies src to dst unless dst differs, which is always kept.
# It returns 0 when dst is (or, with --check, would be) the shipped copy.
install_file() {
  if _i_issue=$(path_issue "$2"); then
    echo "conflict: kept $2 ($_i_issue)" >&2
    status=1
    return 1
  fi
  if [ -f "$2" ]; then
    if cmp -s "$1" "$2"; then
      echo "same $2"
      return 0
    fi
    if [ "$check" = 1 ]; then
      echo "conflict: $2 differs from $1" >&2
    else
      echo "conflict: kept $2 (differs from $1; compare with diff, move aside, then re-run)" >&2
    fi
    status=1
    return 1
  fi
  if [ "$check" = 1 ]; then
    echo "would install $2"
    status=1
    return 0
  fi
  if ! mkdir -p "$(dirname -- "$2")"; then
    echo "error: could not create folder for $2" >&2
    status=1
    return 1
  fi
  if ! cp "$1" "$2"; then
    echo "error: could not copy $1 to $2" >&2
    status=1
    return 1
  fi
  echo "installed $2"
  return 0
}

# remove_file removes dst only when it matches src; differing files are kept.
remove_file() {
  if _r_issue=$(path_issue "$2"); then
    echo "conflict: kept $2 ($_r_issue)" >&2
    status=1
    return 1
  fi
  if [ ! -f "$2" ]; then
    return 2
  fi
  if ! cmp -s "$1" "$2"; then
    if [ "$check" = 1 ]; then
      echo "conflict: $2 differs from $1" >&2
    else
      echo "conflict: kept $2 (differs from $1; compare with diff, move aside, then re-run)" >&2
    fi
    status=1
    return 1
  fi
  if [ "$check" = 1 ]; then
    echo "would remove $2"
    status=1
    return 0
  fi
  if ! rm -f -- "$2"; then
    echo "error: could not remove $2" >&2
    status=1
    return 1
  fi
  echo "removed $2"
  return 0
}

for name in $skills; do
  src="$here/skills/$name/SKILL.md"
  adapter="$here/adapters/pi/$name.md"
  if [ "$remove" = 1 ]; then
    if remove_file "$src" "$agents/$name/SKILL.md" && [ "$check" = 0 ]; then
      rmdir "$agents/$name" 2>/dev/null || true
    fi
    if remove_file "$src" "$claude/$name/SKILL.md" && [ "$check" = 0 ]; then
      rmdir "$claude/$name" 2>/dev/null || true
    fi
    remove_file "$adapter" "$pi/$name.md" || true
    continue
  fi
  shared_ok=0
  if install_file "$src" "$agents/$name/SKILL.md"; then
    shared_ok=1
  fi
  if [ "$shared_ok" = 1 ]; then
    install_file "$adapter" "$pi/$name.md" || true
  else
    echo "skipped $pi/$name.md: shared skill $agents/$name/SKILL.md is not the shipped copy" >&2
    status=1
  fi
  install_file "$src" "$claude/$name/SKILL.md" || true
done

exit "$status"
