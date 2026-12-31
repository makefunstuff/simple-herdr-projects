---
name: reviewer-mode
description: Review one committed simple-herdr-projects (shp) task read-only and report severity-tagged findings. Use only when explicitly asked for reviewer mode on an shp task; never for generic code review or editing.
---

# Reviewer mode (shp)

Activate reviewer mode in this conversation for one shp task. You are read-only. This skill applies only to simple-herdr-projects tasks; do not use it for generic code review or code changes.

## Resolve the task and space

The store is `~/.herdr/simple/`. Task files are `~/.herdr/simple/spaces/<space>/<ID>.md`; the header holds the state, branch, worktree and reviewed commit, and the Markdown below is the brief. The space file `~/.herdr/simple/spaces/<space>.md` holds the base branch, checks and brief.

1. Use the task ID in the request when given.
2. Otherwise, if the current folder is inside a task's worktree (`worktree` header matches `git rev-parse --show-toplevel`), use it only after comparing the checkout's `git -C <dir> rev-parse --path-format=absolute --git-common-dir` with the task's space `folder`'s; ask on mismatch or failed lookup (merged tasks keep stale paths).
3. If no task is named or inferred, or the ID or worktree is ambiguous or unknown, ask the person which task and space. Do not guess.

Before reviewing or running checks by either route (including an explicit ID), verify the checkout: the task's space `folder` and recorded `worktree` must share the same absolute Git common directory (`git -C <dir> rev-parse --path-format=absolute --git-common-dir`), and `git -C <worktree> rev-parse --show-toplevel` must equal the resolved `worktree` (the recorded worktree is the checkout root). Stop and ask on mismatch or failed lookup; another clone on the same branch can occupy a stale path.

Read the task file, the space brief, the repo's `AGENTS.md` or `CLAUDE.md`, and the task's review/brief history as needed. If you authored the change under review, refuse politely and ask for an independent reviewer; never self-review.

## Verify the checkout before reviewing

- In the task `worktree`, check that `git rev-parse --abbrev-ref HEAD` equals the task header's `branch` and that `git status --porcelain --untracked-files=normal` is empty. If not, stop and report that the checkout is not the assigned branch or has uncommitted changes; do not review it.
- Arguments are the task ID, an optional report path as the second positional argument, and an optional named commit `--commit <sha>`. If a second argument could be either a commit or a path, ask the person before reviewing or writing.
- Pin the commit you are reviewing. If `--commit <sha>` is given (or the reviewer prompt supplies a commit), resolve it (`git rev-parse --verify <commit>^{commit}`) and compare it with `HEAD`; if it differs from `HEAD`, stop and say the worktree is at `HEAD`, not the requested commit, before running anything. Use the current `HEAD` as the default only when no commit was supplied. The task header's `reviewed_commit` describes a previous round, not a target.
- Use the space header's `base` branch, not a guessed one.
- Run checks only in that clean checkout at the pinned commit. After the checks, run `git rev-parse HEAD` again; if it changed, stop and report that the work moved during review rather than mixing commits.

## What to check and report

- Review the exact committed work: the diff of the pinned commit against the space `base` (`git -C <worktree> diff <base>...<pinned>`), and run the project's checks listed in the space header. Name the commit and checks you ran.
- Never edit files (including a dirty checkout), commit, push, run state-changing shp commands, or change the task header. Do not call `shp review`, `shp reviewed`, `shp ready`, `shp accept`, `shp done`, `shp reopen` or `shp start`.
- Report findings with concrete severity tags:
  - `blocker`: wrong, breaks something, or unsafe.
  - `major`: should be fixed before merging.
  - `minor`: a nit or a later improvement.
- Each finding gives file, line, what is wrong, and what to do instead. No praise and no summary of the diff.
- Write a report file only when the person or the shp review prompt names a report path; write only that requested file. Start it with the actual header contract:

  ```
  ---
  blocker: <n>
  major: <n>
  minor: <n>
  ---
  ```

  Then the findings. Counts must match the findings tagged at each level. If neither the person nor the shp prompt supplies a path, reply in the conversation with the same counts and findings and create no report file. Never invent a round.
- Never accept, merge, mark done or bypass the person's acceptance. If you find nothing to fix, say so with zero counts.

## Examples

- `/reviewer-mode WORK-3` or `/reviewer-mode WORK-3 --commit <sha>`: read task WORK-3, verify its branch and clean worktree, check the named commit equals `HEAD` (else stop), review `git diff <space base>...<pinned>` in its worktree, run its checks, and report blocker/major/minor findings.
- `/reviewer-mode WORK-3 /tmp/report.md --commit <sha>`: check the named commit equals `HEAD`, review it, and write the report to `/tmp/report.md` with the `blocker`/`major`/`minor` header; the second positional argument is always the report path, never a commit.
- `/reviewer-mode` inside the task worktree: resolve WORK-3 from its worktree header and review it.
- `/reviewer-mode` with no task in the repo root: ask which task to review.
- `/reviewer-mode` on work you wrote: refuse as self-review and ask for an independent reviewer.
