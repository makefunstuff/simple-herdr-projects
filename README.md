# simple-herdr-projects

Small project management for coding agents on [herdr](https://herdr.dev): spaces, coordinators, tasks, a git worktree per task, review and Accept, with nothing more on top.

## Why

It keeps the ideas that work (one coordinator per project, tasks with a brief and a status, one agent and one worktree per task, a review before merge, and real questions when an agent needs you) and drops the weight around them. It isn't an app layered over Herdr, and there are no layouts to install, no web app and no migrations.

## Principles

- **Plain files.** A task is one Markdown file with a small header. You can read it, grep it and edit it by hand.
- **No migrations, ever.** New fields are only ever added, and old files keep working.
- **herdr-core is the runtime.** Agents are ordinary `hc` terminals with labels, and each started task gets its own workspace and tabs.
- **Honest states.** A task is "needs you" only when its agent actually asks something. A message counts as delivered only once it has been sent.
- **One config file.** It sets which CLI and model each role (coordinator, worker, reviewer) runs.
- **Small.** One CLI, one small board panel and a phone client. Anything else needs a good reason.

## Status

Early design. See [`docs/design.md`](docs/design.md). Skills for running shp spaces and tasks from Claude Code, Codex CLI, Antigravity CLI, Pi or Mistral Vibe are in [`docs/skills.md`](docs/skills.md).

## Build

Go 1.27, standard library only.

```
go build -o shp .
go test ./...
```

## After a reboot

herdr-core brings kept terminals back as plain shells. `shp resume` types the role's resume command into each Assistant tab, and each Chat tab of a working, needs or ready task, that is a bare shell again, then tells the agent the machine restarted. A working task whose step starts with `PAUSED:` or `STOPPED:` is told to stay paused, like one that needs you or is ready. A session is found by its first prompt, which must start like shp's guides ("You are the Assistant for", "You are the worker for task <ID> "); after a `/clear` the older session is the one found. It supports `claude` (`--resume <session>`), `pi` (`--session <path>`) and `agy` (`--conversation <id>`), waiting for each one's status app (`claude-code`, `pi`, `antigravity`). It prints one line per tab and leaves running agents alone, so it is safe to run any time. To run it after every boot (at 1, 3 and 10 minutes, in case herdr-core is slow to bring its terminals back):

```
cp systemd/shp-resume.* ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable shp-resume.timer
```

## Credits

The concepts follow [Shepherdr](https://github.com/eliasstravik/shepherdr) (MIT). This is a separate, from-scratch implementation.

## License

MIT

## Roles and workflows

A role is a Markdown prompt in `~/.herdr/simple/roles/<name>.md`, with an
optional `agent: ["argv", ...]` frontmatter. Built-ins are `worker`,
`reviewer` and `assistant`; a file shadows a built-in, and
`~/.config/herdr-core/templates/<name>.md` is the next lookup. Placeholders
`{{id}}`, `{{space}}`, `{{worktree}}`, `{{branch}}` and `{{task}}` are filled
in task prompts. Assistant prompts instead use `{{space}}`, `{{folder}}`
and `{{file}}`. shp always adds the task/space identity, lifecycle and review-gate
instructions, so a custom prompt never drops them.

Which argv a role runs: `--agent` on `shp add` wins. For the built-in roles
(worker, reviewer, assistant) the space's own setting (`shp space configure
--worker`, `--reviewer`, `--coordinator`) comes next, then the global role
file's `agent`. A named custom role's own `agent` comes before the space's
`worker`. `config.md` is last.

Use a role on its own with `shp add "Title" --role planner --brief brief.md`,
where the brief says what to plan and to commit the plan as `docs/plan.md`,
so the review has something to read. A role file:

```
---
agent: ["pi", "--model", "<model>"]
---
Read the brief and the repo rules. Write a scoped plan with proof steps.
On its own, commit the plan where the brief asks; in a separate workflow,
the stage prompt names the handoff file.
```
 A workflow is
`~/.herdr/simple/workflows/<name>.md`:

```
---
steps: ["planner", "worker"]
mode: separate
---
```

Save this as `plan-build.md` and select it with
`shp add "Title" --workflow plan-build --brief brief.md`, where the brief says
what to build; the planner works from it. `shp add` prints the new id and
leaves the task in `todo`: run `shp start <id>` to launch the first step now,
or add `--status queued` and the next `shp tick` starts it when a slot is free.
For a single worker, save a second file, `plan-build-one.md`:

```
---
steps: ["planner", "worker"]
mode: single
---
```

Select it the same way, `shp add "Title" --workflow plan-build-one --brief
brief.md`, then `shp start <id>`. Neither workflow
selector can be combined with `--role`. A workflow is copied into the task
when it is added, so editing the file later does not change running tasks.

`mode: single` gives one worker every step's instructions in order; that worker
performs all the steps, reports each stage in order with
`shp status <id> --stage <step> --launch <launch-id>`, and runs `shp review <id>` to launch a
separate reviewer before `shp ready`. `mode: separate` launches a distinct agent
per step, using each role's `agent` or the config defaults, and each step hands off with
`shp handoff <id> --stage <current-stage> --launch <launch-id> --file <output>`.
That launches the next step as a fresh agent, and the final handoff runs the
normal independent review. The new agent must first run the `shp retire`
command in its prompt before editing; that ends the previous agent and keeps
the task paused or asking if a question is open. `shp show <id>` and `--json`
show `role`, `workflow`, `stage` and the current `launch_id`. Use the exact
handoff command from the active prompt; a replacement session has a new ID.

If a handoff fails before transfer, fix the reported cause and repeat it with
the same output. If a successor's launch was interrupted, the task records
`successor` (a tab address, or `pending`) and possibly `successor_uncertain`;
handoffs and restarts refuse until you check Herdr, close that successor tab,
and remove both lines from the task file. Then, if the recorded owner is still
running, repeat the handoff from that tab; if it is gone, set the task to
`todo` and run `shp start <id>` to restart its saved stage with its saved
input.

An interrupted first launch records different markers: `pending_launch`,
`uncertain`, `orphan` and `orphan_workspace`. `start`, `say`, `resume`,
handoff, review and ready refuse while any is set. Close the launch's
workspace or tab in Herdr, remove those lines, set the task to `todo` and run
`shp start <id>`.

The argv shp resolves from a role, space or config is kept in a private file,
not the task header, so `show` and `list` never print it. An explicit
`--agent` argv is part of the task header and is visible: never put
credentials in `--agent`. `shp say` sends an answer only to a confirmed
running agent; if the terminal is a bare shell, run `shp resume` for a
claude, pi or agy agent, or for another agent restart the task as above. It types into an
interpreter (`node`, `python3`, ...) only when the script comes right after
it, as in `["node", "agent.js"]`: options there could make it read typed text
as code, so put them in the environment instead: `["env",
"NODE_OPTIONS=--trace-deprecation", "node", "agent.js"]`. After
the first independent verdict, use `shp review` for fixes rather than handing
off again. If the first final review hits the round limit, only the person may
repeat the final handoff command with `--again`.

To identify the guide, check `~/.herdr/simple/roles/<name>.md` first, then
`~/.config/herdr-core/templates/<name>.md`. If neither is present, a built-in
uses the embedded guide. Move overrides aside to try a shipped guide without
losing any edits. Single mode uses the first step's agent unless overridden
with `--agent`; separate mode takes argv from each role and rejects `--agent`.
A running agent is resumed or answered with the argv it
was launched with, even if its role file changes later; edits apply on the next
launch. Old shipped worker guides can stay in `~/.config/herdr-core/templates`;
their lifecycle lines are skipped in newer prompts, while your own additions
are kept.
