#!/bin/sh
# Install the shp role skills for Claude Code, Codex CLI, Antigravity CLI,
# Pi and Mistral Vibe from this repo. Copies files; never links to this tree.
# Re-running is safe; differing existing files are kept unless --force is given.
set -eu

here=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
usage() {
  cat <<'USAGE'
usage: install-skills.sh [-h] [--force] [--remove] [--check]

Install the shp skills into $HOME:
  ~/.agents/skills/<name>/SKILL.md    Codex CLI, Antigravity CLI, Pi, Mistral Vibe
  ~/.claude/skills/<name>/SKILL.md    Claude Code
  ~/.pi/agent/prompts/<name>.md       Pi /name prompt adapters (forward $ARGUMENTS)

options:
  --force   replace (or with --remove, delete) existing files that differ
  --remove  remove only the files this script installs
  --check   report what would change; write nothing
  -h, --help
USAGE
}

force=0
remove=0
check=0
for arg in "$@"; do
  case "$arg" in
    --force) force=1 ;;
    --remove) remove=1 ;;
    --check) check=1 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "install-skills.sh: unknown option $arg" >&2; usage >&2; exit 2 ;;
  esac
done

skills="coordinator-mode implementer-mode reviewer-mode shp-project-init"
agents="$HOME/.agents/skills"
claude="$HOME/.claude/skills"
pi="$HOME/.pi/agent/prompts"
status=0

path_issue() { # exits 0 and prints why when dst is unsafe to write through
  dst=$1
  case "$dst" in
    "$HOME"/*) rest=${dst#"$HOME"/} ;;
    *) rest=$dst ;;
  esac
  cur=$HOME
  while [ -n "$rest" ]; do
    case "$rest" in
      */*) part=${rest%%/*}; rest=${rest#*/} ;;
      *) part=$rest; rest="" ;;
    esac
    cur="$cur/$part"
    if [ -L "$cur" ]; then
      echo "path goes through a symlink"
      return 0
    fi
  done
  if [ -d "$dst" ]; then
    echo "is a directory"
    return 0
  fi
  if [ -e "$dst" ] && [ ! -f "$dst" ]; then
    echo "is not a regular file"
    return 0
  fi
  return 1
}

install_file() { # source destination
  src=$1
  dst=$2
  if issue=$(path_issue "$dst"); then
    echo "conflict: kept $dst ($issue)" >&2
    status=1
    return 0
  fi
  if [ -f "$dst" ]; then
    if cmp -s "$src" "$dst"; then
      echo "same $dst"
      return 0
    fi
    if [ "$check" = 1 ]; then
      echo "would update $dst"
      status=1
      return 0
    fi
    if [ "$force" = 1 ]; then
      cp "$src" "$dst"
      echo "updated $dst"
    else
      echo "conflict: kept $dst (differs from $src; pass --force to replace)" >&2
      status=1
    fi
    return 0
  fi
  if [ "$check" = 1 ]; then
    echo "would install $dst"
    status=1
    return 0
  fi
  mkdir -p "$(dirname -- "$dst")"
  cp "$src" "$dst"
  echo "installed $dst"
}

remove_file() { # source destination; keeps a differing existing file unless --force
  src=$1
  dst=$2
  if issue=$(path_issue "$dst"); then
    echo "conflict: kept $dst ($issue)" >&2
    status=1
    return 0
  fi
  if [ -f "$dst" ]; then
    if ! cmp -s "$src" "$dst" && [ "$force" != 1 ]; then
      echo "conflict: kept $dst (differs from $src; pass --force to remove it)" >&2
      status=1
      return 0
    fi
    if [ "$check" = 1 ]; then
      echo "would remove $dst"
      status=1
      return 0
    fi
    rm -f -- "$dst"
    echo "removed $dst"
  fi
}

for name in $skills; do
  for target in "$agents/$name/SKILL.md" "$claude/$name/SKILL.md" "$pi/$name.md"; do
    if [ "$target" = "$pi/$name.md" ]; then
      src="$here/adapters/pi/$name.md"
    else
      src="$here/skills/$name/SKILL.md"
    fi
    if [ "$remove" = 1 ]; then
      remove_file "$src" "$target"
    else
      install_file "$src" "$target"
    fi
  done
done

if [ "$remove" = 1 ] && [ "$check" = 0 ]; then
  for name in $skills; do
    rmdir "$agents/$name" 2>/dev/null || true
    rmdir "$claude/$name" 2>/dev/null || true
  done
fi

exit "$status"
