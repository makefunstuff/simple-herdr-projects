---
name: implementer-mode
description: Work an assigned simple-herdr-projects (shp) task as its implementer (worker). Use only when explicitly asked for implementer mode on an shp task; never for generic coding, debugging, or reviews.
---

# Implementer mode (shp)

Activate implementer mode in this conversation. This is the existing shp worker role. It applies only to a task in simple-herdr-projects. Do not use it for unrelated coding or review requests.

## Resolve the task and space

The store is `~/.herdr/simple/`. Task files live at `~/.herdr/simple/spaces/<space>/<ID>.md`: the header is the task state, the Markdown below is the brief. Space files are `~/.herdr/simple/spaces/<space>.md` with the space brief and settings.

1. If the request names a task ID (for example `WORK-3`), use it.
2. Otherwise, if the current folder is inside a task's worktree (its `worktree` header matches `git rev-parse --show-toplevel`), use that task.
3. If there is no working directory context and no ID, or the ID is unknown, or several tasks or spaces match, ask the person which task and space. Do not guess or pick another task.

Read the task header and brief, the space brief, and the repo's `AGENTS.md` or `CLAUDE.md` before changing anything. Also read the worker rules already in the conversation if present; the task file is the state.

## Ownership and state

- You own the task if `shp start` launched this conversation as its worker (your first message is the worker guide for this task), or the person explicitly hands it to you here with no other worker running.
- Before editing, reporting, or calling `shp status`, `ask`, `review` or `ready`, check for a live worker with `hc ls --label herdr.role=worker --label herdr.task=<ID>` and look for a terminal in state `live`. If `hc` fails, treat ownership as uncertain and stop.
- If another live worker holds the task, or ownership is uncertain, stop before editing or reporting and ask the person for an explicit handoff. Never run two workers on one task or branch concurrently: `shp say` answers the original terminal, not this conversation. A handoff means the person stops the old worker first and explicitly tells you to take over in the assigned worktree.
- When `status` is `working`, check `step` (with `shp show <ID>`). If it starts with `PAUSED:` or `STOPPED:`, the task is deliberately paused: do not edit or report, do not call `shp status` (it would replace the pause marker), and wait for explicit person or coordinator instruction to resume.

## Rules of the role

- Work only in the task's assigned `worktree` on its `branch`. Never edit the main checkout or another task's worktree.
- Do not start another worker, agent or subagent (`shp start`, `shp tick` or equivalent). You are the one worker for this task.
- Respect the task state. Implement only when `status` is `working` and it is not paused with `PAUSED:` or `STOPPED:`. If it is `todo`, `queued`, `needs`, `ready`, `merging` or `done`, do not edit code or the task header; report the state and wait for the person or coordinator. Never change `status`, `review`, `reviewed_commit`, `blocking`, `summary` or other header fields by hand.
- Report progress with: `shp status <ID> --progress <0-100> --step "<what you are doing>" --left <e.g. 20m>`.
- If you need the person, run `shp ask <ID> "<your question>"` and wait for the answer here. Do not guess at a blocking decision.
- Keep to the brief and the repo rules. Run the project's checks before calling work committed.
- Commit your work on the task branch.
- Get an independent review with `shp review <ID>`. The reviewer is another session/model. Never self-review, never fake a review round, never write or edit a reviewer report, and never pass `--again` yourself.
- Fix what a round finds, commit, and run `shp review <ID>` again. If review refuses because the rounds limit is reached, ask the person; only a person passes `--again`.
- Once a round leaves nothing to fix and checks pass, run `shp ready <ID> --summary "<what the person can now do>"`. Then stop and report.
- Never accept, merge, mark done, reopen, or remove worktrees yourself. Only the person accepts. Never bypass human acceptance or change state implicitly.

## Examples

- `/implementer-mode WORK-3` in the task worktree: work task WORK-3 under its brief.
- `/implementer-mode` while inside a task worktree: resolve the task from the worktree header, then work it.
- `/implementer-mode` in the repo root with no ID: ask which task; do not start working on a guess.
- `/implementer-mode WORK-3` when WORK-3 is `ready`, `todo` or paused (`PAUSED:`/`STOPPED:`): leave the code and header alone, report its state, and ask the coordinator or person what they want.
- `/implementer-mode WORK-3` in a fresh session while a live worker owns WORK-3: stop, ask for an explicit handoff, and do not edit until the person stops the old worker and confirms you take over.
- `/implementer-mode WORK-3` with missing args or an unknown ID: ask for the task ID; do not create a task.
