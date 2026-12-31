---
name: implementer-mode
description: Work an assigned simple-herdr-projects (shp) task as its implementer (worker). Use only when explicitly asked for implementer mode on an shp task; never for generic coding, debugging, or reviews.
---

# Implementer mode (shp)

Activate implementer mode in this conversation. This is the existing shp worker role. It applies only to a task in simple-herdr-projects. Do not use it for unrelated coding or review requests.

## Resolve the task and space

The store is `~/.herdr/simple/`. Task files live at `~/.herdr/simple/spaces/<space>/<ID>.md`: the header is the task state, the Markdown below is the brief. Space files are `~/.herdr/simple/spaces/<space>.md` with the space brief and settings.

1. If the request names a task ID (for example `WORK-3`), use it.
2. Otherwise, if the current folder is inside a task's worktree (its `worktree` header matches `git rev-parse --show-toplevel`), use it only after comparing the checkout's `git -C <dir> rev-parse --path-format=absolute --git-common-dir` with the task's space `folder`'s; ask on mismatch or failed lookup (merged tasks keep stale paths).
3. If there is no working directory context and no ID, or the ID is unknown, or several tasks or spaces match, ask the person which task and space. Do not guess or pick another task.

Before editing, reporting or running checks, verify the checkout by either route (including an explicit ID): the task's space `folder` and recorded `worktree` must share the same absolute Git common directory (`git -C <dir> rev-parse --path-format=absolute --git-common-dir`), and `git -C <worktree> rev-parse --show-toplevel` must equal the resolved `worktree` (the recorded worktree is the checkout root). Stop and ask on mismatch or failed lookup; another clone on the same branch can occupy a stale path.

Read the task header and brief, the space brief, and the repo's `AGENTS.md` or `CLAUDE.md` before changing anything. Also read the worker rules already in the conversation if present; the task file is the state.

## Ownership and state

- You own the task only if this conversation is the agent of the sole live terminal that owns it (for example `shp start` or a workflow handoff launched it, or the person arranged a handoff into such a terminal). For an ordinary task, a single-worker workflow or a standalone role, that terminal is labelled `herdr.role=worker` and `herdr.task=<ID>`. For a separate workflow (the task header has `workflow_mode: separate`), it is labelled `herdr.task=<ID>`, `herdr.stage=<stage>` and `herdr.launch=<launch_id>`, using the header's current `stage` and `launch_id`; its role label is the stage name, such as `builder`.
- Before editing, reporting, or calling `shp status`, `ask`, `handoff`, `review` or `ready`, list that terminal with `hc ls` and the labels above, and require exactly one live terminal for this task. If there are none or several, `hc` fails, or you cannot verify that this conversation is that sole owner, stop before changing anything and ask the person to arrange the handoff. Do not call `shp ask` from an unlabelled session: `shp say` refuses delivery without a labelled terminal and the task stays stuck in `needs`.
- Never run two workers on one task or branch concurrently: `shp say` answers the sole labelled terminal, not an unlabelled conversation. For a manual handoff, the person stops the old worker and ensures this sole labelled worker terminal exists before you take over in the assigned worktree. A separate workflow's successor does this itself: before editing, run the `shp retire` command your stage prompt gives, and stop and ask the person if it fails.
- When `status` is `working`, check `step` (with `shp show <ID>`). If it starts with `PAUSED:` or `STOPPED:`, the task is deliberately paused: do not edit or report, do not call `shp status` (it would replace the pause marker), and wait for explicit person or coordinator instruction to resume.

## Rules of the role

- Work only in the task's assigned `worktree` on its `branch`. Never edit the main checkout or another task's worktree.
- Do not start another worker, agent or subagent (`shp start`, `shp tick` or equivalent). You are the one worker for this task.
- Respect the task state. Implement only when `status` is `working` and it is not paused with `PAUSED:` or `STOPPED:`. If it is `todo`, `queued`, `needs`, `ready`, `merging` or `done`, do not edit code or the task header; report the state and wait for the person or coordinator. Never change `status`, `review`, `reviewed_commit`, `blocking`, `summary` or other header fields by hand.
- Report progress with: `shp status <ID> --progress <0-100> --step "<what you are doing>" --left <e.g. 20m>`. When your prompt gives a launch id, add `--launch <launch_id>` to `shp status` and `shp ask` as it shows, so a stale session cannot report for you; a separate workflow's stages must.
- If you need the person, run `shp ask <ID> --launch <launch_id> "<your question>"` (just `shp ask <ID> "<your question>"` when your prompt gives no launch id) and wait for the answer here. Do not guess at a blocking decision.
- In a separate workflow, your stage prompt's lifecycle takes precedence over the steps below: an earlier stage writes its handoff and runs the prompt's `shp handoff` command, then stops; the final stage commits and hands off, and that handoff runs the first independent review. Use `shp review` only for rounds after the first verdict.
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
- `/implementer-mode WORK-3` in a fresh session without a sole labelled live worker terminal for WORK-3: stop, ask the person to arrange the handoff, and do not edit or call `shp ask`/`status` until then.
- `/implementer-mode WORK-3` with missing args or an unknown ID: ask for the task ID; do not create a task.
