# Skills: shp roles in any agent harness

Four portable [Agent Skills](https://agentskills.io/specification) live once in `skills/` in this repo:

| Skill | Role |
| --- | --- |
| `coordinator-mode` | Run an shp space: plan, delegate, monitor; never edit code or accept work. |
| `implementer-mode` | Work an assigned task as its worker (the existing `worker` role). |
| `reviewer-mode` | Review one committed task read-only and report blocker/major/minor findings. |
| `shp-project-init` | Set up or update a space, choose implementer and reviewer, and stay as its coordinator. |

Each `SKILL.md` uses only portable frontmatter (`name`, `description`). Explicit invocation and shp-only routing descriptions plus the first instruction aim to keep them out of unrelated coding and review; there is no mechanical enforcement. Each resolves the space by repo root or named space and the task by ID or unambiguous worktree, and asks when ambiguous.

## Prerequisites

- Current `shp` on `PATH` (`go build -o shp .`), including `shp space configure`. `hc` and `herdr-app` are needed to launch workers/reviewers.
- `sh`, `cp`, `cmp` for the installer. No dependencies, plugin system or global instruction/settings edits.

## Install, update, remove

Run from this repo checkout; the installer copies standalone files (never links to the checkout or a worktree), so installed skills keep working if the checkout moves.

```sh
sh scripts/install-skills.sh           # install missing files; identical files are a no-op
sh scripts/install-skills.sh --check   # show what would change; write nothing
sh scripts/install-skills.sh --remove  # remove only unmodified files this script installed
```

Targets:

| Harness | Skill folder | Extra |
| --- | --- | --- |
| Claude Code | `~/.claude/skills/<name>/SKILL.md` | — |
| Codex CLI | `~/.agents/skills/<name>/SKILL.md` | — |
| Antigravity CLI (`agy`) | `~/.agents/skills/<name>/SKILL.md` | shared path; legacy `~/.gemini/antigravity-cli/skills` is not used |
| Pi | `~/.agents/skills/<name>/SKILL.md` | `~/.pi/agent/prompts/<name>.md` forwarding `/name` + `$ARGUMENTS` to the shared skill |
| Mistral Vibe | `~/.agents/skills/<name>/SKILL.md` | — |

Re-running is safe. A destination that exists and differs from the repo copy is always kept and reported as a conflict. To update or remove a conflicting file, compare it (`diff <installed> <repo copy>`), move it into a fresh persistent backup directory so no earlier backup is overwritten and temp cleanup cannot remove it (`backup=$(mktemp -d "$HOME/shp-skills-backup.XXXXXXXX") && mv <installed> "$backup"/ && test ! -e <installed> && echo "$backup"`), then re-run the installer. The installer refuses to write through a symlinked path or treat a directory as a file, and removes empty skill folders only after removing a verified shipped file. Removal deletes every byte-identical copy at the twelve listed paths (even a manual copy); preview it with `sh scripts/install-skills.sh --remove --check`. It never touches `~/.herdr/simple`, `config.md`, settings or other skills.

Manual removal: prefer `--remove`; it touches only the twelve installed files and empty folders.

## Invocation, reload and discovery

Names are the same everywhere: `/coordinator-mode [space]`, `/implementer-mode [task-id]`, `/reviewer-mode [task-id] [report-path]`, `/shp-project-init [repo-folder]`. Missing or ambiguous arguments make the skill ask instead of guessing.

| Harness | Example invocation in a fresh agent in the repo | Check discovery / reload |
| --- | --- | --- |
| Claude Code | `/shp-project-init`, `/coordinator-mode work`, `/implementer-mode WORK-3`, `/reviewer-mode WORK-3 /tmp/report.md` | `/` menu lists them; `/doctor` reports skill health; start a new session if needed |
| Codex CLI | `/skills` picker, or `$shp-project-init`, `$coordinator-mode work`, `$implementer-mode WORK-3`, `$reviewer-mode WORK-3` | `/skills` lists them; typing `$` offers them; restart if a change does not appear |
| Antigravity CLI | `/shp-project-init`, `/coordinator-mode work`, `/implementer-mode WORK-3`, `/reviewer-mode WORK-3 /tmp/report.md` | `/` menu lists them; `/skills reload` reloads from disk |
| Pi | `/shp-project-init`, `/coordinator-mode work`, `/implementer-mode WORK-3`, `/reviewer-mode WORK-3` (native `/skill:implementer-mode WORK-3` also works) | `/reload`; `/` completion shows `/name` templates and `/skill:name` commands |
| Mistral Vibe | `/shp-project-init`, `/coordinator-mode work`, `/implementer-mode WORK-3`, `/reviewer-mode WORK-3 /tmp/report.md` | `/skills` lists scope and source; `/reload` if a change does not show |

Notes: Codex uses `/skills` or `$name`; Antigravity and Vibe turn Agent Skills into `/name` commands; Pi uses `/skill:name`, with the thin prompt adapters adding `/name`; Claude Code uses `/name`. Automatic `shp resume` remains Claude only and refuses a Claude worker or coordinator argv without `--model`, so ask for a model when choosing Claude for those roles. `/shp-project-init` persists the caller's harness and confirmed model/argv on a space with no coordinator setting (or asks if you explicitly prefer to keep following global changes).

## Example: init, then roles

In a repo checkout, in any harness above:

```
/shp-project-init
```

It identifies the repo or owning space (including from inside a task worktree), creates or finds the space, asks together for missing implementer (worker) and reviewer harness/model/argv choices (including `--model` for Claude), shows the effective choices (`shp space configure <space> --expect-folder <root>`), persists them for this space only, and leaves this conversation as coordinator without launching another coordinator or starting tasks. Re-running is safe: brief, metadata and unchanged settings stay; `--expect-folder` refuses a misaddressed space. Existing folder-only spaces (no `base`) are preserved and cannot start tasks; `shp space add` only adds git repos.

Then, in fresh agents for the space:

```
/coordinator-mode work
/reviewer-mode WORK-3
```

Run `/implementer-mode WORK-3` only in the task's Chat tab as its sole live `herdr.task=WORK-3` worker terminal (launched by `shp start`), or after the person arranges a verified handoff. In an ordinary fresh session the skill stops and asks for that handoff before changing state; the task must be `working` and not marked `PAUSED:` or `STOPPED:`.

In Codex CLI the same example is `$shp-project-init`, `$coordinator-mode work`, `$reviewer-mode WORK-3` and `$implementer-mode WORK-3` (in that labelled worker Chat tab), or pick them from `/skills`; see the [Codex skills guide](https://learn.chatgpt.com/docs/build-skills).

## Generic fallback

Agents with Agent Skills support can load the `skills/<name>/` folders directly. With no skill support, paste or point the agent at the installed `SKILL.md`:

```
Read ~/.agents/skills/implementer-mode/SKILL.md and follow it for task WORK-3.
```
