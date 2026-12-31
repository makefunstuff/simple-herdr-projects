---
name: shp-project-init
description: Set up a new or existing simple-herdr-projects (shp) space as coordinator, choosing its implementer and reviewer. Use only when explicitly asked for shp project init; never for generic project setup or coding.
---

# Project init (shp)

When invoked, you become the coordinator for this project in this very conversation and stay here. Do not launch or impersonate another coordinator, and do not start any tasks. Set up or update only the shp space for this project, using shp commands (never hand-edit state files).

## 1. Identify the repo or project

- Use the folder named in the request if given; otherwise use the current repo root (`git rev-parse --show-toplevel`).
- Resolve symlinks and `~`. If the folder is not a git repo, it may be an existing folder-only space (no `base`; tasks cannot start there). Preserve such a space's brief and settings. New spaces come only from `shp space add`, which requires a git repo; for a new non-git folder, explain this and ask the person, and never hand-edit a space file.
- If the folder or project is ambiguous, ask the person before changing anything.

## 2. Find or create the space

Look for an existing space whose `folder` matches this root in `~/.herdr/simple/spaces/*.md` (expand `~`); prefer a space name given in the request. If several spaces match, ask which one to configure.

- **Existing space:** keep its name, brief, metadata and settings. Read current effective roles with `shp space configure <name> --expect-folder <root>` (this is read-only and also verifies the space points at this folder).
- **New space:** for a git repo, choose a lowercase name (letters, digits, `-`, `_`; ask if unsure) and create it with `shp space add <name> --folder <root>` (add `--base`, `--merge` or `--checks` only when the person gave them or the repo clearly needs a non-default base; pass `--brief` only for a brief the person supplied). Never edit the space file by hand; let shp derive a free prefix or pass `--prefix` only when asked. shp refuses name/prefix collisions and bad paths.

## 3. Choose implementer and reviewer

Implementer means the shp **worker**. Ask in one message for the missing choices for both roles: harness (`claude`, `codex`, `agy`, `pi`, `vibe`, or other command), model if needed, and any extra argv. Do not guess a model or flags. Never copy secrets, tokens, session ids, `--resume`, conversation flags or environment variables into argv.

- If a choice is already persisted and the person is only re-running setup, show it and keep it unless they ask to change it.
- Build each choice as a JSON argv list, for example `["claude", "--model", "<model>"]`, and pass it as one literal argument (no shell eval, no string concatenation through a shell):
  `shp space configure <name> --expect-folder <root> --worker '<argv JSON>' --reviewer '<argv JSON>'`
  Use `--clear-worker` or `--clear-reviewer` only when the person explicitly wants that role to fall back to the global config.

## 4. Remember the coordinator

You are the coordinator now; do not run `shp space start`, `shp start` or `shp tick`.

For future coordinator launches, remember the caller's harness on this space when you can identify it from your runtime: Claude Code → `["claude"]`, Codex CLI → `["codex"]`, Antigravity CLI → `["agy"]`, Pi → `["pi"]`, Mistral Vibe → `["vibe"]`. Persist it with `shp space configure <name> --expect-folder <root> --coordinator '<argv JSON>'` only if the space has no coordinator setting yet (preserve an existing one unless asked to change it). Never invent a model or copy session flags; if the harness is not identifiable, or a launch needs flags you do not know, ask the person. All changes stay on this space; never edit the global config.

## 5. Show, verify and stay

- Show the effective choices with `shp space configure <name> --expect-folder <root>` and `shp list --space <name>` (the queue check; it starts nothing). If `shp space configure` is unknown, stop and ask the person to install a current shp.
- Report the chosen space, implementer and reviewer choices, and that this conversation is now the coordinator. Read the space brief and the repo's `AGENTS.md` or `CLAUDE.md`, then follow `coordinator-mode` behavior from here: plan, delegate and monitor; never edit code, accept or merge independently.
- Repeated setup is safe: only the chosen role settings on this one space change, the brief and other metadata are preserved, and the global config is untouched.

## Examples

- `/shp-project-init` in a repo not yet in shp: identify the root, create the space, ask together for implementer and reviewer, show effective choices, stay as coordinator without starting tasks.
- `/shp-project-init` in an existing space with roles set: keep the brief and existing roles, show them, remember the caller harness if no coordinator was set, and remain coordinator.
- `/shp-project-init ~/work/app` from elsewhere: configure space `app` for that folder, refusing any space that points elsewhere.
- Missing or wrong arguments: ask which repo/project; never create a second space on the same folder or write to global config.
- An existing folder-only space: keep its brief and settings, configure its roles the same way, and do not try to start tasks there.
