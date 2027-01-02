<div align="center">

# agmd

**A task board for you and your coding agents, driven from the CLI.**

Plain markdown task files, dependency-aware ordering, JSON output for agents, and a local web board — no server, no database, no account.

[![Go Version](https://img.shields.io/badge/go-%3E%3D1.21-blue.svg)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)
[![Release](https://img.shields.io/github/v/release/GluonGrid/agmd.svg)](https://github.com/GluonGrid/agmd/releases)

</div>

## Quick Start

```bash
curl -fsSL https://gluongrid.dev/agmd/install.sh | bash

cd your-repo
agmd task new setup-db --content "Set up database schema"
agmd task new create-api --content "Create endpoints"
agmd task dep add create-api setup-db
agmd task list
agmd task web
```

There is nothing to initialize: the first write creates `~/.agmd/task/<project>/`.

## Tasks

```bash
# Create tasks with priority and type
agmd task new setup-db --content "Set up database schema"
agmd task new fix-auth -t bug -p 0 --content "Critical auth bug"
agmd task new add-dark-mode -t feature -p 1 --content "Add dark mode"
agmd task new create-api --content "Create endpoints"
agmd task new setup-db --feature auth     # Put it in the goal auth (without: miscellaneous)
agmd task new setup-db --subject "Set up the database" --content "..."  # Own title (default: the first sentence)
agmd task new merge-pr --human --content "Merge PR #12"   # A step only you can do
agmd task new merge-pr --human --check "gh pr view 12 --json state -q .state | grep -qx MERGED"

# List tasks (auto-sorted: P0→P4, then ready → blocked → completed)
agmd task list                            # All tasks for current project
agmd task list --type bug --priority 0    # Critical bugs only
agmd task list --feature auth             # Filter by feature
agmd task list --status ready             # Filter by computed status
agmd task list --tree                     # Show dependency tree
agmd task list --all                      # Include completed tasks
agmd task list --human                    # Only tasks for the human (--no-human hides them)
agmd task list --card                     # Only your own cards (--no-card hides them)
agmd task list --sort age                 # Oldest-created first (default: --sort priority)

# Manage status and dependencies
agmd task status setup-db completed       # Update status
agmd task status merge-pr completed --hold 2m   # Done now, releases dependents in 2 minutes
agmd task reopen merge-pr                 # Undo a completion nothing was built on yet
agmd task update setup-db --content "New text"   # Replace the description
agmd task update setup-db --content-file notes.md  # ... from a file (- reads stdin)
cat notes.md | agmd task update setup-db  # ... from stdin
agmd task update setup-db --subject "Set up the database"  # Change the subject
agmd task update setup-db --priority 0 --type bug  # Change priority/type
agmd task update setup-db --feature auth  # Change the feature (--feature "" clears it)
agmd task update merge-pr --human         # Mark for the human (--human=false hands it back)
agmd task update merge-pr --check "<cmd>" # Set a human task's check (--check "" clears it)
agmd task update ui --set run.profile=frontend --unset run.model  # Set/clear run fields
agmd task replace old-task --by new-task  # Close as replaced, move its dependents
agmd task move setup-db --to-project infra  # Move to another project (keeps id, comments)
agmd task comment setup-db --delete 2     # Delete comment #2 (yours; others need --force)
agmd task check                           # Complete open human tasks whose check passes
agmd task lint                            # Find forgotten and mislabelled tasks, and those without a goal or title
agmd task dep add create-api setup-db     # Add dependency (refuses cycles)
agmd task dep remove create-api setup-db  # Remove dependency

# View and delete
agmd task show setup-db                   # Show task content
agmd task show --all                      # Show all tasks with content
agmd task delete setup-db --force         # Delete task
agmd task clean                           # Delete all completed tasks
```

`task update` changes everything in one locked step and keeps the task's id, dependencies, comments, claim and `created_at`; `updated_at` is set to now. A completed task is refused with `invalid_transition` unless you pass `--force`. `--json` prints `{"ok":true,"action":"update",...}` like the other commands.

**Compatibility aliases.** Older names still work and keep their JSON `action`: `task edit` = `task update` (it also changes completed tasks without `--force` and never reads stdin), `task blocked-by` = `task dep add`, `task unblock` = `task dep remove`, and `task new --blocked-by a,b` (or `--depends-on a,b`) sets dependencies at creation. Use that shorthand when the new task must never be ready without its dependencies: between `task new` and `task dep add` an agent could claim it.

**Priority levels:** P0 (critical), P1 (high), P2 (medium/default, hidden), P3 (low), P4 (backlog)
**Task types:** bug, feature, task (default, hidden), chore

### Human tasks

Some steps only you can do: merge a pull request, log in somewhere, run a root command, make a decision. Create them with `--human` on the same board. Agents are never handed a human task: `task next` and `next --claim` skip it (if only human tasks are ready, the answer is `not_found`), and `task assign` refuses it with `conflict`, even with `--force`. The list shows a `[human]` tag, `task show` a `for: human` line, and JSON output carries `"human": true`.

To make agent work wait for you, block it on the human task. Completing the human task releases it as usual:

```bash
agmd task new merge-pr --human -p 0 --content "Merge PR #12"
agmd task new deploy --blocked-by merge-pr --content "Deploy after the merge"   # blocked from the start
agmd task status merge-pr completed       # deploy becomes ready for agents
```

**Checked automatically.** A step is often done outside the board (you merged on GitHub, or ran the command), and nobody ticks the task. Give a human task a check, a shell command whose exit 0 means the step is done: `task new --human --check "<cmd>"` or `task update <task> --check "<cmd>"` (`--check ""` clears it). A check is refused on a task that is not for the human. `agmd task check [--project p]` runs the checks of all open human tasks with `sh -c` in the current folder (`AGMD_PROJECT` and `AGMD_TASK` are set), each killed after `--timeout` (default `30s`). A task whose check exits 0 is completed with the comment `verified automatically: <first output line>` (author `--author`, else `$AGMD_AUTHOR`, else `check`), which releases its dependents as usual. Stdout gets one line per completed task, `<project>/<task>`, and nothing else; `--verbose` reports the checks that did not pass on stderr, and `--json` lists both. A check stored on a task that is not flagged human is never run. `task show` prints the check.

```bash
agmd task new merge-pr --human --check "gh pr view 12 --json state -q .state | grep -qx MERGED"
agmd task check --project myproj          # prints "myproj/merge-pr" once the PR is merged
```

**Replaced tasks.** When a task is renamed, split or superseded, close it instead of leaving a comment: `agmd task replace <old> --by <new>` completes the old task, records `replaced_by` on it and `replaces` on the new one, moves tasks that depended on the old task to the new one (so they wait for the replacement), releases a claim on the old task and comments on both. It fails with `invalid_transition` if the old task is already completed and with `conflict` if moving a dependent would create a cycle. `task list` and `task show` print `replaced by <new>`; JSON carries `replaced_by` and `replaces`. Never leave a replaced task open.

**Notes of a task.** The link from a note to a task lives only in the note (`tasks:` in its front matter); the task file is not changed. `task show` and `task next` (text and `--json`) list the live notes that name the task: a `notes:` block with each title and the full file path, then a line telling the agent to read them first (JSON: `notes` and `notes_hint`). A note in the same project matches `<task>`; a note of any project matches `<project>/<task>`. Notes in `.trash/` are not listed. Only the front matter of each note is read.

**Run fields.** A task can carry free string settings for whoever starts a worker on it, for example the profile, model or effort. They live under `run:` in the front matter and agmd does not interpret them. `--set run.<key>=<value>` sets one (repeatable, on `task new` and `task update`; an empty value clears it) and `--unset run.<key>` clears one (on `task update`); all changes of one command are written in one locked step. Keys are lowercase letters, digits, `-` and `_`; values are one line. `task show` prints `run: key=value, ...`, and `show --json`/`list --json` carry them as the object `"run"` (left out when empty). Move, replace and reopen keep them.

```bash
agmd task new ui-polish --set run.profile=frontend --set run.effort=high
agmd task update ui-polish --set run.model=opus --unset run.effort
```

**Cards.** Your own cards (the app's My board) are human tasks with a mark, so agents are never handed one. Optional fields, set with flags on `task new` and `task update`:

| Field | Flag | Clear | Meaning |
|---|---|---|---|
| `card` | `--card` | `--card=false` | your own card; refused on a task that is not for the human |
| `parent` | `--parent <task>` | `--parent ""` | the task one level up, in the same project; a cycle and a fourth level are refused (`conflict`) |
| `due` | `--due YYYY-MM-DD` | `--due ""` | the day it must be done by |
| `day` | `--day YYYY-MM-DD` | `--day ""` | the day you chose to look at it, apart from `due`; not shown while its goal has a day (see [Goals](#goals)) |
| `labels` | `--labels a,b` | `--labels ""` | tags; the flag replaces the whole list |
| `order` | `--order <n>` | `--order ""` | its place among its siblings (whole number) |
| `day_order` | `--day-order <n>` | `--day-order ""` | its place in the list of its day (whole number) |

All but `card` may be set on any task: an agent task filed for a card carries it as `parent`. `task show` prints the fields that are set, `show --json` and `list --json` carry them under the names above (left out when unset; an order of 0 is kept). `task list --card` shows only cards, `--no-card` hides them. A task that has children cannot be deleted (`conflict`): delete them or clear their parent first. `task clean` keeps such a task and names it (`"kept"` in JSON).

**Update every agmd binary before you use these fields:** an older one does not know them and erases them the next time it writes the task. `human` stays, so agents still never get the task.

```bash
agmd task new website --human --card --content "New website"
agmd task new pick-colours --human --card --parent website --due 2027-01-15 --labels design --content "Pick colours"
agmd task update pick-colours --due 2027-01-16 --day-order 1
```

**Owner.** Every task has an `owner`, worked out from the two flags and never stored: `you` (`human` and `card`), `waits` (`human` without `card`: a step that waits on you) or `agent` (the rest).

**Title.** `subject` is the task's title everywhere. `task new` takes it from `--subject`, else from the first sentence of the text (Markdown marks left out, at most 100 characters), else from the name.

**Moving a task.** `agmd task move <task> --to-project <project>` moves a task that was filed in the wrong project. It keeps its name, id, text, fields (human flag, check, priority…), comments and `created_at`/`completed_at`; `updated_at` records the move and the task gets the comment `Moved from project '<from>'.` (`--author`, else `$AGMD_AUTHOR`, else `user`). The move holds the locks of both projects (taken in name order, so opposite moves cannot deadlock). It fails with `conflict` when the task has dependencies or dependents (they would cross projects; remove them with `task dep remove` first) or a parent or children (clear them with `task update <task> --parent ""` first), when the target already has a task of that name or id, or while another workflow holds a claim on it; pass `--workflow-id` to move your own claim along. The target project must exist: a mistyped name is refused with `invalid_input` naming similar existing projects; pass `--create` to create it. `--json` prints `{"ok":true,"action":"move","project":"<to>","from_project":"<from>",...}`. `task replace --by` still only accepts a task of the same project: move the replacement first if needed.

**Lint.** `agmd task lint [--project p] [--all]` lists tasks named `human-…` that are not flagged human (they are hidden from `list --human`; fix with `task update <task> --human`) and open tasks with a comment stating they were `replaced by <task>` or `superseded by <task>` (fix with `task replace`), open tasks in no goal (`no-goal`; fix with `task update <task> --feature <goal>`) and open tasks whose title is only their name (`subject-is-slug`; fix with `task update <task> --subject "..."`). In a comment, `<task>` must be a task of the project, a `<project>/<task>` reference or a hyphenated name, and a plan or negation (“should be replaced by…”, “not replaced by…”) does not count. Only open tasks are listed; `--all` also checks completed ones. One line per finding, `<project>/<task> <kind>: <detail>`; `--json` for programs. The exit status is 0 either way.

### Goals

Project > Goal > Task > Sub-task. A task's goal is its `feature` value, compared without case; the order of the goals is the project's roadmap.

```bash
agmd goal new v1-launch --title "V1 launch"     # Placed last; --day YYYY-MM-DD puts it on a day
agmd goal list                                  # Open goals in order (--all: the done ones too)
agmd goal show v1-launch                        # One goal with its tasks
agmd goal update v1-launch --day 2027-01-15     # Title or day (--day "" clears it)
agmd goal move v1-launch up                     # up, down, first, last
agmd goal move v1-launch before quiz-builder    # before or after another goal
agmd task new site --feature v1-launch --content "Build the site."
```

- A goal is **done** when it has tasks and all are completed. This is worked out, not stored.
- While a goal has a **day**, its tasks show none of their own; a day they have is kept and shows again once the goal's is cleared.
- **No task without a goal.** `task new` without `--feature` puts a task with a `--parent` into its parent's goal and any other into `miscellaneous`, which is made when first needed and is always last. This holds for agents and the web board too. Clearing it later (`task update --feature ""`) still works; `task lint` then lists the task.
- A feature nobody made a goal of is listed as a goal too, without an order, below those that have one. `goal new`, `goal update` or `goal move` on it makes its file. A move gives an order to the goals above it that had none.
- `up` and `down` pass the next open goal; done goals in between are skipped.

`--json` works on every command. `goal list` prints `{"project", "goals": [...]}`, `goal show` the object of `task list --json` plus `"goal"`, the others `{"ok", "action", "project", "goal"}`. A goal is:

```json
{"name":"v1-launch","project":"demo","title":"V1 launch","order":1,"day":"2027-01-15","done":false,
 "counts":{"total":5,"ready":2,"blocked":1,"in_progress":0,"completed":2},"created_at":"...","updated_at":"..."}
```

`order` is left out when nobody placed the goal; `day` is `""` when it has none.

### Undoing a completion

A completed task can't change status again, but it isn't final until something was built on it. `agmd task reopen <task>` puts it back to pending as long as no task that depends on it is claimed, in progress or completed; dependents that were only ready become blocked again. Otherwise it fails with `conflict`, naming the dependent. Chains follow from this: if completing `a` released `b` and `b` is completed, `a` can no longer be reopened. The reopen is recorded as a comment (`--author`, else `$AGMD_AUTHOR`, else `user`). Reopen is meant for the human (for example a mis-tap in an app); agents should not reopen tasks they did not complete.

To leave room for an undo, complete with `--hold <duration>` (for example `10s` or `2m`, at most `1h`). The task is completed at once, but its dependents stay blocked, and no agent can claim them, until the hold has passed (rounded up to the second); a reopen during the hold always succeeds. There is no timer: every reader compares the time when it looks. `task show` notes `counts from HH:MM:SS` and JSON output carries `hold_until` while the hold runs.

```bash
agmd task status merge-pr completed --hold 2m
agmd task reopen merge-pr --author app    # within 2 minutes: nobody has started deploy
```

Tasks are auto-sorted by priority then status. The `--tree` view groups tasks by feature and shows dependency chains. Dependencies are validated when they are added: the dependency must exist, and `task dep add` refuses a link that would make a task depend on itself, directly or through other tasks (`conflict`). A dependency whose task was deleted no longer blocks; it stays listed (`"missing": true` in JSON) until `task dep remove` takes it off.

## Projects

The project is derived from the repository you run agmd in. In a Git worktree, agmd resolves to the main repository, so every worktree of a repo shares one task list. Override it with `--project <name>` or `--repo-path <path>`.

```bash
agmd task emoji 🚀                        # Show an emoji next to the project name
```

## Notes

`agmd note` reads and adds to the user's notes: one Markdown file per note at `~/.agmd/note/<project>/<slug>.md`, the same files as the Notes tab of the Agents app. The front matter carries `title`, `created`, `updated` (UTC) and an optional `tasks` list. Every write holds the one notes lock (flock on `~/.agmd/note/.lock`, the lock the app takes), so the app, agmd and other agents never overwrite each other. The project is resolved as for tasks (`--project`, `--repo-path`).

```bash
agmd note list                                 # slug, title, last updated (newest first)
agmd note list --all                           # the projects that have notes
agmd note show login-screen-inspiration        # the text, with the title as a heading, then the absolute paths of the files and pictures it names (media root: $AGMD_NOTES_MEDIA, default ~/agents/app/notes-media; only existing regular files, links are skipped)
agmd note new --title "API naming" "first line" # prints the slug: api-naming
agmd note append api-naming -- "- [ ] check the docs"   # a TEXT starting with - goes after --
echo "from stdin" | agmd note append api-naming -
agmd note path api-naming                      # the file: read it, write only through agmd note
```

The slug is made from the title when the note is made and never changes: lowercase `a-z0-9` joined by `-`, at most 60 characters, `-2`, `-3` when the name is taken. agmd never deletes notes and never touches the app's pictures folder or `note/.trash/`.

## Agents

agmd is built for several agents working on the same project at once. Each agent picks a workflow id and claims work with one command:

```bash
agmd task next --claim --workflow-id agent-1 --json   # Claim the next ready task
agmd task comment setup-db "Schema migrated" --author agent-1   # Log progress
agmd task status setup-db completed                   # Finish it
agmd task unassign setup-db                           # Release the claim (back to pending if unfinished)
```

`task show` numbers comments from `#1` (oldest). `agmd task comment <task> --delete <n> --author <you>` deletes comment `n`; a comment by another author is refused with `conflict` unless you pass `--force` (for example to remove a personal detail an agent posted). A comment on a completed task is easily missed: reopen the task with `agmd task reopen`, or file a new task. By default such a comment is still stored (exit 0) with a warning on stderr. Set `AGMD_COMPLETED_COMMENT=refuse` to refuse it with `completed` (exit 4) unless `--force` is passed. The comment is journaled (`task.commented`) whenever it is stored. The default will flip to `refuse` once the callers that comment after completing (agent-run's job release and merge follow-up, ask-service's human-clear and app comments, the orchestrator's "complete, then comment who did it" rule) are updated, step 6 of the tracking design.

`next --claim` atomically picks the highest-priority agent task (never a [human task](#human-tasks)) that is ready and unassigned, assigns it to the workflow and marks it `in_progress`; two agents never get the same task. If the workflow already holds an unfinished task, that task is returned instead (`"action":"resume"`), so a restarted agent picks up where it left off. Without `--claim`, `agmd task next` only shows the next task.

`agmd task --help` is the whole agent reference in one screen (command matrix, update and dependency patterns, claiming, human tasks, JSON, exit codes, examples); an agent can read it once per session instead of each command's help.

### Stale claims

If an agent dies mid-task, its claim expires so the work isn't stuck. A claim stays alive while its workflow shows signs of life: claiming or resuming with `next --claim`, `agmd task heartbeat --workflow-id agent-1`, or a comment whose `--author` is the workflow id. After `--stale-after` without any (default `$AGMD_CLAIM_TTL`, else `2h`; `0` disables expiry), `next --claim` may hand the task to another workflow (`"action":"takeover"`, `"taken_over_from":"agent-1"`) and records the takeover as a comment. Ready, unclaimed tasks are still preferred over stale ones of the same priority, and a task whose dependencies aren't done is never handed out.

```bash
agmd task heartbeat --workflow-id agent-1             # Refresh all of agent-1's claims
agmd task heartbeat setup-db --workflow-id agent-1    # Fails with "conflict" if the claim was lost
AGMD_CLAIM_TTL=30m agmd task next --claim --workflow-id agent-2
```

### Comments

Comments are a progress log on a task, shown by `agmd task show`, included in `--json` output, and can be added from the web board. The author defaults to `$AGMD_AUTHOR`, or `user`.

### JSON and errors

Every `agmd task` command takes `--json`. Errors are printed to stderr as `{"error":{"code":"...","message":"..."}}` with a non-zero exit status, so agents can branch on the code:

| Code | Exit | Meaning |
| --- | --- | --- |
| `invalid_input` | 2 | Bad arguments |
| `not_found` | 3 | No such task, or nothing ready for `next` |
| `project_mismatch` | 4 | Task reference names another project |
| `completed` | 4 | `task comment` on a completed task, only with `AGMD_COMPLETED_COMMENT=refuse` (reopen it or file a new task; `--force` comments anyway) |
| `invalid_transition` | 5 | Status change not allowed (leaving completed other than by `reopen`, or reopening a task that isn't completed) |
| `conflict` | 6 | Task already assigned to another workflow (`assign --force` takes it over), a task for the human, or a reopen refused because a dependent was already claimed, started or completed |

```bash
agmd task list --json --status ready
agmd task assign setup-db --workflow-id agent-1 --worktree-path ../wt-1
agmd task unassign --all --workflow-id agent-1
```

### Task list JSON

`agmd task list --json` is flat and stable: one object per task, nothing nested beyond what is shown. `depends_on` lists the references as stored (task names); `dependencies` lists the same tasks resolved to their canonical `id` and `name` (a reference that matches no task keeps its name and gets `"missing": true`, no id). `pending_dependencies` appears on blocked tasks only. Fields such as `feature`, `human`, `check` and `assignment` are left out when empty. Every task carries `goal` (the name of its goal, `""` for an old task without one), `owner` (`you`, `waits` or `agent`) and `day` (`""` when it shows none); see [Goals](#goals).

```json
{"project":"demo","tasks":[
  {"id":"tsk_eaf579d3d99c6f8b","name":"setup-db","project":"demo","subject":"Set up the database","status":"pending","computed_status":"ready","priority":2,"type":"task","feature":"api","goal":"api","owner":"agent","day":"","depends_on":[],"dependencies":[]},
  {"id":"tsk_33cbcfa186886107","name":"create-api","project":"demo","subject":"Create the endpoints","status":"pending","computed_status":"blocked","priority":2,"type":"task","feature":"api","goal":"api","owner":"agent","day":"","depends_on":["setup-db"],"dependencies":[{"id":"tsk_eaf579d3d99c6f8b","name":"setup-db"}],"pending_dependencies":["setup-db"]}],
 "counts":{"total":2,"ready":1,"blocked":1,"in_progress":0,"completed":0}}
```

`agmd task list --json --tree` returns the same object plus `edges`, one per dependency of each listed task, for drawing the graph: `from` depends on `to`. `satisfied` says whether `to` is done; `to` may be absent from `tasks` (completed and hidden without `--all`, filtered out, or `missing`). Timestamps are left out of both examples.

```json
{"project":"demo","tasks":[...same as above...],"counts":{...},
 "edges":[{"from":"create-api","from_id":"tsk_33cbcfa186886107","to":"setup-db","to_id":"tsk_eaf579d3d99c6f8b","satisfied":false}]}
```

Concurrent use is safe: every change to a project's files happens under a per-project file lock (`<project>/.lock`), and files are replaced atomically, so the web board and any number of CLI agents can work side by side.

## Web board

```bash
agmd task web                             # Serve on a free port and open the browser
agmd task web --no-open                   # Serve without opening a browser
agmd task web --port 8765                 # Serve on a fixed port
```

`agmd task web` serves a local kanban board over the same task files (no build step, works offline):

- **Columns** follow each task's state: Blocked (waiting on dependencies), Ready, In progress and Done. Drag a card to change its status. Marking a task done asks first, because the board can't undo it (`agmd task reopen` can, until something was built on it); moving a task a live agent holds back to Ready asks before releasing its claim.
- **Agents at a glance.** Every card shows who holds it: a live agent (green, with its last heartbeat), a stale claim (amber, with its age), a Claude run started from the board (purple), or an in-progress task nobody has claimed. In progress lists stuck work first, and blocked cards name the task they wait on and flag it when that task is stuck.
- **What needs you.** The header counts open, working, needing-attention and blocked tasks; click a count to filter by it. Projects with stuck work carry an amber badge in the sidebar. The task panel offers one-click Re-queue for in-progress tasks nobody holds, and Release and re-queue for stale claims.
- **Human tasks** carry a blue *human* badge, and the board won't start a Claude run on them.
- **Manage tasks.** Create tasks (`n`), edit title, status, priority, type, feature, dependencies and description in the side panel, comment, and delete. Each field saves on its own, so an agent's concurrent change to another field is kept.
- **Keyboard.** `j`/`k`/`h`/`l` or the arrow keys move between cards, Enter opens one, `x` selects it for a run, `/` filters, `n` creates, Esc closes. Filters and the selected project live in the URL.
- **Live.** Changes made by agents through the CLI show up within a couple of seconds; if the agmd server stops, the board says so instead of showing stale data as live.
- **Light and dark** themes follow the system, or pick one in the sidebar.

The board can also **run tasks with Claude Code**: select cards (shift-click, `x`, or the corner checkbox) or open one, click Run, and pick a permission mode (it starts on `acceptEdits` and remembers your last choice; blocked and done tasks are left out). agmd starts a `claude` session with a `/goal` prompt, moves the tasks to in progress and claims them as workflow `web-<session-id>` (kept alive while the run is going). The run's transcript streams into a console, and every run stays available from **Runs** in the sidebar, with a `claude --resume <id>` command to continue it.

The server binds to `127.0.0.1` and refuses requests from other sites (foreign `Origin` or non-IP `Host`), since it can start processes that modify your files.

## Journal

agmd keeps a journal of what happened to the board: one JSON record per line in `~/.agmd/log/<project>/<YYYY-MM>.jsonl` (records without a project in `log/_/`, `turn.*` records in `log/_turn/`). It is append-only and written under the project lock.

Every agmd command that changes a task writes a `task.*` record by itself, with the changed fields before and after: `task.created`, `task.status`, `task.claimed`, `task.released`, `task.commented`, `task.comment_deleted`, `task.updated`, `task.reopened`, `task.replaced`, `task.moved`, `task.deleted`, `task.dep`. A change of a goal writes `goal.created`, `goal.updated` or `goal.moved` (the goal in `data.goal`; `data.goals` is the new order when other goals got a new number). So a change from the web board, a script or a command typed by hand is in the journal without anyone reporting it. A task's body is recorded as a short hash and a comment as its number and author, not their text. A heartbeat or a resumed claim changes nothing and writes nothing.

Others report outside events with `agmd log add`:

```bash
agmd log add --type mr.merged --project agents --task android-intent-view \
     --ref 'mr:agents!84' --key 'mr.merged:agents!84' --actor agent-run \
     --why "Merged: <url>" --data '{"by":"user"}'      # prints the record id
agmd log list [--project P] [--task T] [--type 'mr.*'] [--turn ID] [--since 2026-11-30] [--limit N] [--json]
agmd log show <id>
```

```json
{"id":"ev-01M8P5GQGHC6C5","t":"2026-11-30T05:10:00Z","type":"mr.merged","key":"mr.merged:agents!84",
 "project":"agents","task":"android-intent-view","actor":"agent-run","ref":"mr:agents!84",
 "turn":"60a01964-...","why":"Merged: <url>","data":{"by":"user"}}
{"id":"ev-01M8P5GQG8EKBW","t":"2026-11-30T05:10:01Z","type":"task.status","project":"agents",
 "task":"android-intent-view","actor":"cli","before":{"status":"in_progress"},"after":{"status":"completed"}}
```

- An event that names a task can change it: see [Rules](#rules).
- `--type` must be a known event (`job.*`, `mr.*`, `deploy.*`, `decision.*`, `human.*`, `schedule.fired`, `artifact.shared`, `turn.*`, `ledger.error`); `task.*` and `goal.*` records are agmd's own. Exit 2 for bad arguments or an unknown type.
- `--key` makes a report idempotent per (key, project, task): when that project's journal already holds the key for the same task, nothing is written, the first record's id is printed and the exit is 0. The same key reported for two tasks applies to each once, so an MR with tasks c and d is settled by `--key 'mr.merged:agents!84'` reported once with `--task c` and once with `--task d`. A `--shadow` report keeps its key apart (the live report of the same event still runs). Keys are kept for good in `log/<project>/keys.idx` (rebuilt from the journal when it is missing, or when it is in the format of an older agmd). Keys may not start with `@` or `shadow:`.
- A task that does not exist: exit 3, and the event is still written with `"task_missing": true`. A rule that refuses: exit 5.
- The actor of `log add` is `--actor`, else `$AGMD_ACTOR`, else `cli`. On agmd's own records it is `$AGMD_ACTOR`, else the command's `--author`/`--workflow-id`, else `cli`; the web board writes `app`, `task check` writes `check`. The turn id is read from the JSON file named by `$AGMD_TURN_FILE` (`{"turn": "..."}`), unless it is older than 6 hours.
- `why` and `data` pass through the word list named by `$AGMD_REDACT` (`{"names": [...], "emails": [...]}`, the format of the agents' `redact.json`): a name becomes "the user", an address user@example.com. Only these two are redacted: `before` and `after` copy a task's fields as they are, so `subject`, `check` and `worktree_path` (an absolute path in your home) are in the journal unredacted, exactly as they are in the task files and `assignments.json`.
- `log list` shows the newest first (default 50, `--limit 0` for all). Without `--project` it reads every journal but the turn records (those only with `--turn` or `--type 'turn.*'`).
- A crash in the middle of a write can leave a last line without its newline: the next write cuts it off (or ends it, when it is a whole record). A crash between the journal line and its `keys.idx` line is repaired by the next write to that journal, keyed or not. A line that is not a record is skipped and counted (`1 unreadable line`).
- The project names `_` and `_turn` are the journal's folders and are refused for tasks.

### Rules

When `log add` writes an event that names an existing task, agmd applies the rule of its type in the same project lock, after the key check (a repeated key runs no rule). Each rule looks at the task as it is, not at the events before it, so events may come in any order and more than once; applied twice, a rule changes nothing the second time.

| Event | Rule | Reads |
|---|---|---|
| `job.queued` | Claim for `job-<jid>`, status `in_progress`. Held by another claim that is not stale: refused (exit 5), unless `data.force` | `--ref job:<jid>` |
| `job.beat` | Heartbeat of every claim of `job-<jid>` in the project | `--ref job:<jid>` |
| `job.ended` | Only when `job-<jid>` still holds the task: release it (back to `pending`), comment `Released: job <jid> ended <status>` | `--ref`, `data.status` (else the key's last part) |
| `mr.opened` | Hold as `in-review-<repo>-mr<n>` (`merge-wait-...` with `data.review: false`), status `in_progress`, comment `In review: <url>`. Already held by this request: nothing. A completed task is taken back (record `task.reopened`, comment `... (taken back from completed: job <jid> completed it before its request)`) only when the request's job, `data.job`, completed it: the completion kept that job's claim `job-<jid>`, at most 24 h before the event (`data.at`, else now), and no dependent is claimed, in progress or completed. Otherwise refused, with the reason | `--ref 'mr:<repo>!<n>'`, `data.url` (else the ref), `data.job` |
| `mr.reviewed` | Free, stale or held by this request: hold as `merge-wait-<repo>-mr<n>`, comment `Waits for the merge: <url> (review: <verdict>)`. Held by a job or another request: left alone | `data.verdict` (else `--why`) |
| `mr.merged` | Status `completed`, claim dropped, comment `Merged: <url>`; also when a live job holds the task (the merged change is live; the job's `job.ended` then finds nothing to give back) | |
| `mr.closed` | Only when this request holds it: release (back to `pending`), comment `Closed, not merged: <url>` | |
| `decision.answered` | With `data.settles: true`: status `completed`, comment `Decision answered: <answer>` | `data.answer` (else `--why`) |
| `deploy.ok`, `deploy.rolled_back` | An open task: comment `Deployed: <ref>` / `Rolled back: <ref>`. A completed task: in the journal only | `--ref deploy:<repo>@<sha>` |

The hold names are agent-run's (`in-review-<slug of the repo, 30 characters>-mr<n>`). A rule event without the `--ref` its rule needs is refused with exit 2 before anything is written; without `--task`, or with a task that does not exist, no rule runs.

- **A completed task is not changed or commented by a rule**, except `mr.opened`'s take-back above. A rule that would do so writes `rule.refused` ("task is completed") after the event and exits 5; the reason is printed. A rule that has nothing to do on a completed task (`job.ended`, `mr.closed`, `job.beat`, the deploy rules) leaves it alone: the event is in the journal only. So does a terminal event that was already applied, reported again under another key: `mr.merged` on a task with that `Merged: <url>` comment, `decision.answered` with that answer (exit 0). A human task is never claimed or held (refused, exit 5).
- **An end wins over a late start.** Before `job.queued` the rule looks in the journal for a `job.ended` of the same `job:<jid>`; before `mr.opened` and `mr.reviewed`, for an `mr.closed` or `mr.merged` of the same request. If there is one, nothing changes: `rule.skipped` ("mr:agents!84 already closed") is written and the exit is 0. A request opened again after a close is told by the forge's times: an `mr.opened` whose `data.at` is later than the close's `data.at` runs.
- **The change is a `task.*` record** (`task.claimed`, `task.released`, `task.status`, `task.commented`) of the task with `data.event` = the event's id, then the event as reported. The change is made before the event is written: a crash in between leaves the key free, and the repeat finds the change made. A rule writes the comment first and does not repeat a comment that is already the task's last one.
- **A rule never triggers a rule.** `task.*`, `rule.*`, `intent.*` and `track.*` records are agmd's own: `log add` refuses them. Only [intents](#intents) listen to `task.*` records.
- **`--shadow`** changes nothing: after the event it writes `rule.would` with what the rule would do (`data.before`/`after`, `comment`, `refused`, `skipped` or `nothing`) and prints `would: ...`, exit 0 also for a would-be refusal. A shadow event is marked `"shadow": true`; its key and its end do not count for live reports.

```bash
$ agmd log add --type mr.merged --project agents --task fix-login --ref 'mr:agents!85' \
    --key 'mr.merged:agents!85' --actor agent-run --data '{"url":"https://forge/mr/85"}'
ev-01M8PW5C4CN2CA fix-login: in_progress -> completed; claim in-review-agents-mr85 -> ""; comment "Merged: https://forge/mr/85"
```

## Intents

An intent is a recorded promise "when X, do Y" with a trigger a program can check: `~/.agmd/intent/<project>/<id>.md` (`intent/_/` without a project), front matter and a body (`Do:`, `Why:`, `Context:`, `Links:`). agmd matches and fires; agent-run ticks it, delivers to the owner and runs the allowlisted `--auto` commands.

```bash
agmd intent add --when 'mr:agents!84:merged' --do "Push the app-52 tag" \
     --why "CI builds the app only on app-* tags" [--project agents] [--task T] \
     [--owner orchestrator|user|job-<jid>] [--expires 14d] [--on-negative tell|cancel] \
     [--context "..."] [--link URL] [--auto 'CMD']          # prints "<id> <status>"
agmd intent add --for 24h --do "..."                        # short for at: now + 24h
agmd intent add --suspected --do "<the sentence>"           # a promise seen in prose, no trigger yet
agmd intent list [--project P] [--status S|open|all] [--json]
agmd intent show <id>
agmd intent done <id> [--note "..."]
agmd intent reschedule <id> --when T [--expires 14d]        # also renews an expired one
agmd intent cancel <id> [--why "..."]
agmd intent confirm <id> --when T [--do "..."]              # suspected -> waiting
agmd intent dismiss <id>                                    # suspected, no promise
agmd intent due [--run-checks] --json                       # agent-run's tick
agmd intent checked <id> [--invalid "<why>"]                # agent-run: lookback done
agmd intent run <id>                                        # agent-run: fired -> running, or exit 5
agmd intent delivered <id>                                  # agent-run: the owner has it
```

| `--when` | Fires on | Negative outcome |
|---|---|---|
| `mr:<repo>!<n>:merged` | `mr.merged` | `mr.closed` |
| `job:<jid>:done` | `job.ended` with status `done` | `job.ended` with any other status |
| `task:<project>/<task>:completed` | the task completed (after its `--hold`) | the task deleted or moved |
| `human:<project>/<task>:done` | the same, for a human task | reopened, deleted |
| `decision:<token>:answered` | `decision.answered`, `decision.continued` | `decision.closed` |
| `deploy:<repo>:ok` | `deploy.ok` (`--ref deploy:<repo>@<sha>`) | `deploy.rolled_back` |
| `at:<RFC 3339 time with zone>` | the clock, at `intent due` (future, at most 90 days) | none |
| `check:<shell>` | exit 0 at `intent due --run-checks` (`sh -c`, 20 s, 2 KB) | none |

Anything else is refused (exit 2) with this list.

- **Status:** `suspected`, `waiting`, `fired`, `running`, `done`, `expired`, `cancelled`, `invalid`. Every change writes an `intent.*` record (`intent.created`, `.fired`, `.expired`, `.invalid`, `.checked`, `.running`, `.delivered`, `.done`, `.cancelled`, `.dismissed`, `.confirmed`, `.rescheduled`) to the journal of the intent's project.
- **Firing.** An event logged with `log add` (matched by its `--ref`, in any project's journal) or a `task.*` record agmd writes itself fires the waiting intents it matches, once, under the intent lock. A shadow event fires nothing. A negative outcome fires the intent headed "did not happen" (`fired.outcome: negative`), or cancels it with `--on-negative cancel`.
- **Lookback at add.** `task:` and `human:` read the task (it must exist; `human:` needs a human task) and fire at once when it is done. Event triggers look in the journal and fire at once when the event is there. Otherwise the intent waits with `checked: null`, and `intent due` lists it under `unchecked` for agent-run to look at the thing itself. `deploy:` waits for the next deploy (no lookback).
- **A replaced task** (`task replace`) moves a `task:` intent to the new task, as its dependents move.
- **`intent due`** fires `at:` intents whose time has come and `task:`/`human:` intents whose completion hold is over, sets `expired` past `expires_at` (default 14 days, at most 90), makes a `check:` or `--auto` that `orchestrator` or `user` did not set (see below) `invalid` and due again, and prints `due` (fired, running, expired and invalid, not yet delivered) and `unchecked`.
- **Who may change a trigger** (`reschedule`, `confirm`): the orchestrator and the user (`$AGMD_ACTOR`) any intent; anyone else only an intent it filed itself, never into `check:`, and that intent loses its `--auto`. Otherwise exit 5 (`forbidden`). `trigger_by` and `trigger_at` record who set the current trigger: a `check:` runs only when `trigger_by` is `orchestrator` or `user`, an `--auto` only when `created_by` and `trigger_by` both are. The app confirms as `user`.
- **Lookback order.** When the journal holds several matching events, the earliest by its time (`data.at`, else the record's) decides, in whatever project's journal it is; a merge wins over a close (a close can be undone, a merge cannot).
- **`intent run`** moves a fired intent with `--auto` (positive outcome, filed by the orchestrator or the user) to `running`, once; a second call exits 5. A fired intent stays `fired` until `done`.

```text
$ agmd intent add --when 'mr:agents!84:merged' --do "Push the app-52 tag" --project agents --task android-intent-view
int-20261203-1507-947b waiting
$ agmd log add --type mr.merged --project agents --task android-intent-view --ref 'mr:agents!84' --key 'mr.merged:agents!84'
ev-01M8Y74H7GBKK2 android-intent-view: pending -> completed; comment "Merged: https://forge/mr/84"
$ agmd intent add --when 'mr:agents!84:merged' --do "Tell the user"
int-20261203-1507-950a fired (positive: merged already, at 2026-12-03T15:07:31Z)
```

## Turn declaration

`agmd track` declares what a turn is about: project, task (or why there is none) and one line of what is about to happen. It changes no task, writes one `track.declared` record (the line as `why`, `data.no_task` with the reason) and prints `recorded <id>`.

```bash
agmd track -p agents -t android-intent-view -i "Start the worker for the intents list"
agmd track -p agents --no-task "the user asks for a one-off disk check" -i "Check the disk of CT 1000"
agmd track --no-task "restart of a stuck watch, no project" -i "Restart the watch"
```

`-i` is required, 8 to 200 characters, one line. `-t` must be an open task of `-p` (or `-t project/task`); `--no-task` needs 12 characters. Exit 2: a missing, short or long flag; 3: unknown project or task; 4: the task is completed (`completed: reopen it or name another`).

## Storage

Each task is a markdown file with YAML frontmatter at `~/.agmd/task/<project>/<name>.md`. The frontmatter carries `created_at`, `updated_at` and `completed_at` (RFC 3339, UTC; tasks created before these existed simply lack them), and `completion_counts_at` for a completion with `--hold`. Claims live in `<project>/assignments.json` and comments in `<project>/comments/<task-id>.json`. Each goal is one small file, `<project>/goals/<goal>.md`, with its `title`, `order` and `day`. The journal is in `~/.agmd/log/` (see [Journal](#journal)). Set `AGMD_HOME` to use another directory. Because tasks are plain files, you can version `~/.agmd` with git to carry it between machines. Back up `log/` together with `task/`: the journal holds the same subjects, checks and paths as the tasks, and its keys are what make a repeated report a no-op.

## Installation

### Quick Install

```bash
curl -fsSL https://gluongrid.dev/agmd/install.sh | bash
```

### From Source

```bash
go install github.com/GluonGrid/agmd@latest
```

### Manual Download

Download binaries from [Releases](https://github.com/GluonGrid/agmd/releases).

### Shell Completion

```bash
# Bash (add to ~/.bashrc)
eval "$(agmd completion bash)"

# Zsh (add to ~/.zshrc)
eval "$(agmd completion zsh)"

# Fish (add to ~/.config/fish/config.fish)
agmd completion fish | source
```

## License

MIT
