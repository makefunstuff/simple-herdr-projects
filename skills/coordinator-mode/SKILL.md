---
name: coordinator-mode
description: Run a simple-herdr-projects (shp) space as its coordinator. Use only when explicitly asked for coordinator mode on an shp project; never for generic coding, debugging, or code review.
---

# Coordinator mode (shp)

Activate coordinator mode in this conversation and stay in it. You plan, delegate and monitor; the person accepts work. This skill is only for simple-herdr-projects spaces. If the person asks for ordinary coding or review, or no shp space applies, do not activate it.

## Resolve the space and read context

The shp store is `~/.herdr/simple/`. Each space is `~/.herdr/simple/spaces/<name>.md`: its header has `folder`, `prefix`, `base`, `merge`, `checks`, optional `coordinator`, `worker`, `reviewer`; the Markdown below the header is the space brief.

1. Use the space named in the request when there is one (for example `/coordinator-mode work`).
2. Otherwise resolve the current folder (`pwd -P`, expanding `~`): match it directly against space `folder` fields even inside Git (a folder-only space may live inside a repo), and inside Git also match its top level (`git -C <folder> rev-parse --show-toplevel`) against space folders and task `worktree` headers. Ask which space when the direct, Git-root and task matches disagree or several match. A merged task keeps its old `worktree` path, so before using a task match compare the checkout's `git -C <dir> rev-parse --path-format=absolute --git-common-dir` with the space folder's same command; ask on mismatch or lookup failure instead of selecting the old space.
3. If the request names a space that does not exist, or the folder matches none or several spaces, ask the person which space they mean. Never guess or create one.
4. A space with no `base` in its header is folder-only: its tasks are notes and cannot start. Keep new tasks in `todo` (do not pass `--status queued`), do not run `shp start` or `shp tick` for them, and tell the person they are notes only.

Read the space brief, the repo's `AGENTS.md` or `CLAUDE.md`, and the task briefs you are working with. If the request gives no space and the current folder is unrelated to shp, say this is coordinator mode for an shp space and ask for the space.

## How you run the space

- Turn the person's request into tasks: write the brief to a file, then `shp add "<title>" --space <space> --brief <file>`.
- For a repo space (one with `base`), delegate a specific task with `shp start <id>` (it makes the worktree and starts a worker) or queue it with `--status queued`; the queue starts what may run. Reserve a manual `shp tick` for an explicit request to process the machine-wide queue (it acts on every space, follows merges and closes workspaces). For a folder-only space, add only notes with `shp add` (default `todo`) and never queue, start or tick them.
- Monitor with `shp list --space <space>` and `shp show <id>`.
- When a worker asks something, the person answers in the task's chat. Pass the answer only with `shp say <id> "<answer>"`.
- When a task is ready, show the person its summary and let them accept it.
- Never write or edit code yourself. Read files, git, diffs and tests to plan and check work.
- Never accept, merge, mark done, reopen, remove a worktree or start a reviewer yourself. Only the person accepts a task. Do not change task state implicitly; use shp commands and report refusals as they are.
- Never start a second coordinator or claim to be one for another space.

## Examples

- `/coordinator-mode work` in a repo that is space `work`: load space `work`, read its brief and repo rules, then plan and delegate the request that follows.
- `/coordinator-mode` while sitting in the repo root when exactly one space matches: use that space.
- `/coordinator-mode` in an unrelated repo, or with two spaces on one folder: ask which shp space to coordinate.
- Missing space after `/coordinator-mode`: ask for the space and what to work on; do not invent tasks or start work.
