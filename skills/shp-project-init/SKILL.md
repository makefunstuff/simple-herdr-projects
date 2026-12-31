---
name: shp-project-init
description: Set up a new or existing simple-herdr-projects (shp) space as coordinator, choosing its implementer and reviewer. Use only when explicitly asked for shp project init; never for generic project setup or coding.
---

# Project init (shp)

When invoked, you become the coordinator for this project in this very conversation and stay here. Do not launch or impersonate another coordinator, and do not start any tasks. Set up or update only the shp space for this project, using shp commands (never hand-edit state files).

Before the first write, check compatibility: run `shp space --help` and confirm it lists `configure` (an older shp answers `shp space configure --help` with the parent help and succeeds, so do not rely on that). If `configure` is missing, stop and ask the person to install a current shp; create or change nothing.

## 1. Identify the repo or project

- Resolve the candidate folder first: the folder named in the request if given, else the current directory (`pwd -P`). If it is inside a Git worktree, read its top level (`git -C <folder> rev-parse --show-toplevel`) and absolute git directories with `git -C <folder> rev-parse --path-format=absolute --git-dir --git-common-dir` (always compare absolute paths; a main checkout subdirectory can print mixed formats).
- Apply the same ownership checks to an explicit path and to the current directory: match the task `worktree` headers in `~/.herdr/simple/spaces/*/*.md` and the space `folder` fields against the resolved folder and its git top level. A merged task keeps its old `worktree` path after cleanup, so before switching roots verify repository identity: resolve the candidate checkout's and the matched space folder's common dirs with `git -C <dir> rev-parse --path-format=absolute --git-common-dir`. If either lookup fails or the common dirs differ, stop and ask; do not switch to the old space or create one on another repository's path. Only when they match, resolve the owning space and permanent `folder` and configure that space; never create a space on a temporary checkout, even when its path was passed explicitly. If the folder is a linked worktree (absolute `--git-dir` differs from absolute `--git-common-dir`) with no matching space or task, identify the main worktree with `git -C <folder> worktree list --porcelain`, verify its root and common dir, and ask for the permanent checkout if the main entry is bare or cannot be verified. If the folder is ambiguous, ask.
- For an ordinary repo checkout, the project root is the git top level. If the folder is not a git repo, it may be an existing folder-only space (no `base`; tasks cannot start there) or a notes folder. Preserve an existing folder-only space's brief and settings. New spaces come only from `shp space add`, which requires a git repo; for a new non-git folder, explain this and ask the person, and never hand-edit a space file.

## 2. Find or create the space

Look for an existing space whose `folder` matches this root in `~/.herdr/simple/spaces/*.md` (expand `~`); prefer a space name given in the request. If several spaces match, ask which one to configure.

- **Existing space:** keep its name, brief, metadata and settings. Read current effective roles with `shp space configure <name> --expect-folder <root>` (this is read-only and also verifies the space points at this folder).
- **New space:** for a git repo, choose a lowercase name (letters, digits, `-`, `_`; ask if unsure) and create it with `shp space add <name> --folder <root>` (add `--base`, `--merge` or `--checks` only when the person gave them or the repo clearly needs a non-default base; pass `--brief` only for a brief the person supplied). Never edit the space file by hand; let shp derive a free prefix or pass `--prefix` only when asked. shp refuses name/prefix collisions and bad paths.

## 3. Choose implementer and reviewer

Implementer means the shp **worker**. Ask in one message for the missing choices for both roles: harness (`claude`, `codex`, `agy`, `pi`, `vibe`, or other command), model if needed, and any extra argv. Do not guess a model or flags. Never copy secrets, tokens, session ids, `--resume`, conversation flags or environment variables into argv.

- If a choice is already persisted and the person is only re-running setup, show it and keep it unless they ask to change it.
- Build each choice as a JSON argv list, for example `["claude", "--model", "<model>"]`, and pass it as one literal argument (no shell eval, no string concatenation through a shell):
  `shp space configure <name> --expect-folder <root> --worker '<argv JSON>' --reviewer '<argv JSON>'`
  A Claude worker needs `--model <model>` for automatic `shp resume`; ask for the model if missing rather than inventing one. Use `--clear-worker` or `--clear-reviewer` only when the person explicitly wants that role to fall back to the global config.

## 4. Remember the coordinator

You are the coordinator now; do not run `shp space start`, `shp start` or `shp tick`.

Preserve an existing space `coordinator` setting. If the space has none, identify the caller's harness from your runtime when certain: Claude Code → `claude`, Codex CLI → `codex`, Antigravity CLI → `agy`, Pi → `pi`, Mistral Vibe → `vibe`, and read the effective global coordinator (`shp config` and `shp space configure <name> --expect-folder <root>`). Persist the caller's harness on this space with a confirmed model and safe arguments using `shp space configure <name> --expect-folder <root> --coordinator '<argv JSON>'`, rather than leaving it unset and following later global changes. If the global coordinator uses the same harness, offer its model and safe flags as the proposed argv; otherwise ask the person for the model and extra argv. Ask whether the person explicitly prefers to keep following global coordinator changes instead; only then leave the space setting unset. If the harness is not identifiable, ask. Automatic `shp resume` is Claude only and refuses a Claude argv without `--model`, so never invent a model; never copy secrets, session flags or flags from another harness. All changes stay on this space; never edit the global config.

## 5. Show, verify and stay

- Show the effective choices with `shp space configure <name> --expect-folder <root>` and `shp list --space <name>` (the queue check; it starts nothing).
- Report the chosen space, implementer and reviewer choices, and that this conversation is now the coordinator. Read the space brief and the repo's `AGENTS.md` or `CLAUDE.md`, then follow `coordinator-mode` behavior from here: plan, delegate and monitor; never edit code, accept or merge independently.
- Repeated setup is safe: only the chosen role settings on this one space change, the brief and other metadata are preserved, and existing global settings are untouched; role selections stay local to the space. On a brand-new store, `shp space add` creates `config.md` with the normal defaults as first-use behavior.

## Examples

- `/shp-project-init` in a repo not yet in shp: identify the root, create the space, ask together for implementer and reviewer, show effective choices, stay as coordinator without starting tasks.
- `/shp-project-init` in an existing space with roles set: keep the brief and existing roles, show them, remember the caller harness if no coordinator was set, and remain coordinator.
- `/shp-project-init ~/work/app` from elsewhere: configure space `app` for that folder, refusing any space that points elsewhere.
- Missing or wrong arguments: ask which repo/project; never create a second space on the same folder or write to global config.
- An existing folder-only space: keep its brief and settings, configure its roles the same way, and do not try to start tasks there.
