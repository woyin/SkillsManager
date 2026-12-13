# SkillsManager (sm)

[![Go Reference](https://pkg.go.dev/badge/github.com/woyin/skills-manager.svg)](https://pkg.go.dev/github.com/woyin/skills-manager)
[![Go Version](https://img.shields.io/badge/Go-1.26+-00ADD8?style=flat&logo=go)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![Release](https://img.shields.io/github/v/tag/woyin/skills-manager?label=release&sort=semver)](https://github.com/woyin/skills-manager/releases)

A CLI tool for managing AI agent skills (Codex, Claude, Gemini, OpenCode, Hermes, OpenClaw) and MCP server configurations across multiple projects — built around a **cross-project personal Skill Registry** that you own, reuse by name, deploy via Profiles, and refresh with a single `sm update`.

## Table of Contents

- [Design Philosophy](#design-philosophy)
- [Installation](#installation)
- [Commands](#commands)
- [Project Config](#project-config-smjson)
- [Directory Structure](#directory-structure)
- [Web Dashboard](#web-dashboard)
- [Supported AI Assistants](#supported-ai-assistants)
- [aivo Integration](#aivo-integration)
- [Architecture](#architecture)
- [Contributing](#contributing)
- [Release](#release)
- [License](#license)

> **New:** `sm` is a Registry-first skills manager — `sm list` shows your Registry inventory, `sm add` registers into the `global` category by default, `sm install <name>` installs from the Registry, and `sm update` refreshes every updatable original. It also supports 75 AI coding agents, GitHub/GitLab shorthand, Well-Known Skills endpoints, and the `use`/`find` commands. See [Supported AI Assistants](#supported-ai-assistants) for the full list.

## Design Philosophy

SkillsManager is a **cross-project personal Skill Registry**: one user-owned
library of skill originals under `~/.sm/registry`, reused by name across all of
your projects and agents, deployed in batches through Profiles, and refreshed
with a single `sm update`.

- **Registry first** — `sm add` registers a skill original once; `sm install <name>`
  deploys it anywhere by name; `sm update` refreshes every updatable original in
  one command.
- **Profile batch deployment** — Profiles reference existing Registry skills and
  MCP definitions; `sm install --profile` deploys the whole set atomically.
- **One-shot update** — Link Installs point at Registry originals, so refreshing
  the Registry updates every project and agent directory at once.

### One Original, All Symlinks

The registry holds the original files. All installed locations (`~/.codex/skills/`, `~/.claude/skills/`, `~/.gemini/skills/`, etc.) are symlinks pointing back to the registry. This means:

- **No duplication** — disk space is minimal
- **Instant updates** — update the registry, all installations reflect the change
- **Easy cleanup** — remove the registry entry, all symlinks break visibly

### Profiles as Presets

A profile references a set of **existing Registry skills and MCP definitions** for
a scenario (e.g., "cloudflare development", "frontend", "security audit").
`profile create`/`update` validate every reference before saving, and
`sm install --profile` deploys the whole set atomically. Projects reference a
profile as a base, then layer ad-hoc additions on top.

### Global by Default, Narrow When Needed

New registrations default to `global/` (all tools), so the common case needs no
flags. Use `--codex`, `--claude`, etc. to narrow a skill to a single agent, or
deploy domain-specific skills per-project via Profiles to keep each project's AI
environment focused and lightweight.

### Special Directories

| Directory | Behavior |
|-----------|----------|
| `global/` | Installs to all tools |
| `codex-only/` | Installs to Codex only |
| `claude-only/` | Installs to Claude only |
| `gemini-only/` | Installs to Gemini only |
| `opencode-only/` | Installs to OpenCode only |
| `hermes-only/` | Installs to Hermes only |
| `openclaw-only/` | Installs to OpenClaw only |

All other directories are user-defined categories. Skills in category directories install to all tools by default.

## Upgrade from older versions

See [docs/upgrades/registry-first-migration.md](docs/upgrades/registry-first-migration.md)
for the Registry-first migration: old `.sm-origin.json` compatibility, ref-kind
inference, duplicate-name cleanup, and the changed defaults (`sm install <name>`,
`sm list`, `sm update`, `sm rm`).

## Installation

### Homebrew (macOS/Linux)

formula 内嵌于本仓库 `Formula/` 目录,每次发版由 CI 自动同步版本号与各平台 SHA-256(见 `.github/scripts/sync_formula.py`)。先用自定义 URL 指向本仓库,再安装:

```bash
brew tap woyin/skills-manager https://github.com/woyin/SkillsManager
brew install woyin/skills-manager/sm
```

> Homebrew 6.0+ 首次安装第三方 tap 会提示信任(trust),按提示确认即可。后续升级:`brew upgrade sm`。

### 一键脚本 (curl | bash)

无需 Homebrew,从 `latest` release 拉取与当前平台匹配的预编译二进制,解压到 `~/.local/bin`(可用 `BIN_DIR` 覆盖):

```bash
curl -fsSL https://raw.githubusercontent.com/woyin/SkillsManager/latest/install.sh | bash
```

> `latest` 标签由 CI 在每次发版后自动移动到最新提交(见 [.github/workflows/release.yml](.github/workflows/release.yml))。

### Go

```bash
go install github.com/woyin/skills-manager@latest
```

### Build from source

```bash
git clone https://github.com/woyin/skills-manager.git
cd skills-manager
go build -o sm .
# Move to PATH
mv sm /usr/local/bin/
```

## Commands

### `sm add <source> [category]`

Register a skill or MCP into your personal, cross-project Registry. Registration
only — it never installs into agent dirs. Deploy a registered skill by name with
`sm install <name>` (Registry Install).

#### Source Formats

All source-based commands (`add`, `install`, `use`) accept:

```
owner/repo                        GitHub shorthand (default branch)
owner/repo@skill-name             Shorthand + skill filter
owner/repo#branch                 Shorthand + specific branch/tag
owner/repo#branch@skill-name      Shorthand + branch + skill filter
github:owner/repo                 Explicit GitHub prefix
gitlab:org/repo                   Explicit GitLab prefix
https://github.com/owner/repo     Full GitHub URL
https://github.com/owner/repo/tree/main/skills/my-skill  Tree URL (branch + path)
git@github.com:owner/repo.git     SSH git URL
./my-local-skills                 Local path
https://skills.example.com        Well-Known Skills endpoint (`install` / `use`)
https://skills.example.com/.well-known/agent-skills/demo  Direct Well-Known skill URL (`use`)
```

For a Well-Known Source, `sm` probes `/.well-known/agent-skills/index.json`
and `/.well-known/skills/index.json`. Both Skills Discovery Protocol v1 and v2
are supported; v2 artifacts are digest-verified before use.

A skill's identity comes from the `name:` field in its `SKILL.md` frontmatter
(1–64 lowercase letters, digits, or single hyphens) and is **globally unique**
across the whole Registry. `add` validates name + description before writing
anything, and never invents a name from the source path. Local directories and
single `SKILL.md` files are copied in as independent snapshots (re-running
`sm add` refreshes them).

```bash
# Register from GitHub (default category: global)
sm add github.com/user/repo/path

# Register a specific skill from a bundle
sm add owner/repo@my-skill

# Register from a local path or a single SKILL.md file
sm add ./my-skill
sm add ./SKILL.md

# Register all skills found in a multi-skill source
sm add owner/repo --all

# Register MCP definition
sm add github.com/user/mcp-server --mcp
sm add ./cloudflare.mcp.json --mcp
```

**Flags:**
- `--all` — Register all skills discovered in a multi-skill source
- `--force` — Force replace when the name is already registered from a different source
- `--ref <branch|tag|commit>` — Git ref to register from (resolved and recorded; tag/commit stay pinned)
- `--global` — Register into `global/` (all tools; **default**)
- `--codex` — Register into `codex-only/` directory
- `--claude` — Register into `claude-only/` directory
- `--gemini` — Register into `gemini-only/` directory
- `--opencode` — Register into `opencode-only/` directory
- `--hermes` — Register into `hermes-only/` directory
- `--openclaw` — Register into `openclaw-only/` directory
- `--mcp` — Treat as MCP server definition
- `-l, --list` — List available skills in source without registering
- `-s, --skill <names>` — Register specific skills by name (use `*` or `--all` for all)
- `--copy` — Compatibility alias (registration always copies originals into the Registry)

> Re-registering the same name from the same source refreshes it; replacing a
> name from a different source requires `--force` (all Link Installs are affected).

### `sm rm <name> [category]`

Remove a skill original from the Registry (ADR 0017). If any known project or
global installation still references the original, `rm` refuses and lists the
references; use `--force` to remove all known installs and lock entries first,
then delete the original. Inaccessible historical projects are reported.

To remove only an Installed Skill while keeping the Registry original, use
`sm uninstall` instead.

```bash
sm rm my-skill
sm rm my-skill --force
sm rm cloudflare --mcp
```

**Flags:**
- `--force` — Force-remove: clean all known Link Installs and lock entries first, then delete the Registry original
- `-a, --agent <agents>` — Target specific agents
- `-s, --skill <names>` — Specify skills to remove (use `*` for all)
- `--project` — Only clean project-level installs (`./<agent>/skills`)
- `--global` — Remove from `global/` directory
- `--codex` — Remove from `codex-only/` directory
- `--claude` — Remove from `claude-only/` directory
- `--gemini` — Remove from `gemini-only/` directory
- `--opencode` — Remove from `opencode-only/` directory
- `--hermes` — Remove from `hermes-only/` directory
- `--openclaw` — Remove from `openclaw-only/` directory
- `--mcp` — Remove MCP server definition

### `sm install [source]`

Install skills and MCP. Three modes:

- **Registry Install** (`sm install <name>`): install an already-registered
  skill by name from the local Registry. Never touches the network; if the name
  is not in the Registry, it errors with a Register hint instead of guessing.
- **Source mode / Direct Install** (`sm install <source>`): discover skills from
  a repository, URL, or local path, store originals in the Registry, and symlink
  into agent dirs. Defaults: **project scope**, **detected agents**; use
  `--global` / `--agent` to override.
- **Profile mode** (no source): install a profile + extra skills/MCP into a
  project directory.

```bash
# Registry Install — deploy a registered skill by name (no network)
sm install my-skill
sm install my-skill --global -a claude

# Direct Install — typical: project scope + detected agents
sm install github.com/user/repo

# Direct Install — specific skill / agent / global
sm install github.com/user/repo --skill my-skill --agent claude-code --global

# Direct Install — all skills into all agents
sm install github.com/user/repo --all

# List skills available in a source
sm install github.com/user/repo --list

# Install from a Well-Known Skills endpoint
sm install https://skills.example.com --skill demo

# Profile mode — in project directory
cd ~/my-project
sm install --profile cloudflare

# Or specify directory
sm install --profile frontend --dir ~/my-project
```

**Registry Install notes:**
- A bare name (e.g. `sm install foo`) is always resolved against the Registry.
- To install a local directory that happens to share a skill's name, spell the
  source explicitly: `sm install ./foo`.

**Direct Install flags:**
- `-a, --agent <agents>` — Target agents (default: detected on PATH; `*` = all)
- `-g, --global` — Global scope instead of project default
- `-s, --skill <names>` — Install specific skills by name (use `*` for all)
- `--all` — Install all skills to all agents without prompts
- `--copy` — Copy files instead of symlinking
- `-y, --yes` — Skip all confirmation prompts
- `-l, --list` — List available skills in source without installing
- `--from-lock` — Restore project skills from `skills-lock.json` (reproducible install)

**Profile-mode flags:**
- `--profile` — Profile name to install
- `--dir` — Project directory (default: current dir)

#### Reproducible Installs (`skills-lock.json`)

When you run `sm install <source>` in project scope, `sm` writes a `skills-lock.json` in the project root. This lockfile records each installed skill's source, source type, skill path, and a content hash — commit it to version control for reproducible installs across machines and CI:

```bash
# Install a skill (writes skills-lock.json)
sm install github.com/user/repo --skill my-skill -y

# Teammate / CI restores the exact same skills
sm install --from-lock -y
```

`--from-lock` groups locked skills by source, re-clones Git sources or re-fetches Well-Known Sources, and reinstalls the exact skill set. Local-path skills are skipped (they can't be restored from a lockfile alone). `sm uninstall` removes entries from `skills-lock.json` automatically.


`sm update` refuses repositories with uncommitted changes. For registered skills that were valid before update, it validates required frontmatter after pull and automatically resets to previous commit if update breaks skill validity. Local edits are never discarded.

Snapshot installs at a Git branch, tag, or commit. Use a full commit hash for reproducibility across machines:

```bash
sm install github.com/user/repo --ref v1.2.0 --all
sm install github.com/user/repo --ref 0123456789abcdef --agent codex --skill my-skill
```

Offline install uses exact source and `--ref` cache keys and never starts a network clone:

```bash
sm install github.com/user/repo --ref <full-commit-hash> --offline --all
```

Each cache stores source, requested ref, resolved commit, and creation time metadata. `sm cache` uses this metadata for provenance even when Git remote configuration changes.

Pinned sources use isolated caches and detached HEADs. `sm update` reports them as `pinned` and leaves them unchanged. Re-run install with another `--ref` to upgrade deliberately.

Remote Git source installs keep one persistent clone under `~/.sm/data/sources/`. Symlink targets remain valid after `sm` exits, repeated installs reuse the clone, and `sm update` refreshes Registry originals (and thereby cached sources). Well-Known Sources are fetched on demand instead; project installs record their endpoint in `skills-lock.json`, so `sm update` can re-fetch and refresh them. Installs made with `--copy` keep separate agent-dir trees—update refreshes the Registry and warns that copies are not rewritten. Use `sm update --in-place` to refresh Copy Installs in place.

Project mode reads `.sm.json` if present, creates symlinks in tool-specific skills directories, writes `.mcp.json`, and records the installation in the SQLite database.

### `sm uninstall`

Remove SkillsManager symlinks from AI tool skill directories. Does not remove registry entries, profiles, or real skill directories.

Default scope is global agent skill directories. Use `--project` for current project directories, `--agent` for selected agents, and `--skill` for selected skills. Use `--all -y` when you intentionally want the broad uninstall behavior.

```bash
# Remove all SkillsManager global symlinks
sm uninstall

# Remove one global skill from all agents
sm uninstall --skill my-skill

# Remove all global skills from one agent
sm uninstall --agent codex

# Remove one skill from one agent
sm uninstall --agent codex --skill my-skill

# Remove current project skill symlinks only
sm uninstall --project

# Remove project skill symlinks in another directory
sm uninstall --project --dir ~/my-project

# Explicit broad uninstall
sm uninstall --all -y
```

**Flags:**
- `-a, --agent <agents>` — Target agents (default: detected on PATH; `*` = all)
- `-g, --global` — Global scope instead of project default
- `-s, --skill <names>` — Target specific skills (use `*` for all)
- `--project` — Target project skill directories instead of global agent directories
- `--dir` — Project directory for `--project` (default: current directory)
- `--all` — Remove all SkillsManager symlinks from selected scope
- `-y, --yes` — Confirm destructive `--all` uninstall

### `sm plan`

Preview, check, and apply the **Curation Plan** for a project's Installed
Skills. It is preview-first (read-only by default) and proposes explicit
adds, removes, and leaves with a reason for each; `sm status` stays your
concise health report (ADR 0022).

```bash
sm plan                  # preview a Curation Plan
sm plan --json           # machine-readable preview (CI / editors)
sm plan --check          # exit nonzero unless the plan is satisfied
sm plan --apply          # explicitly apply (preflighted, atomic)
```

**Explicit application.** The plan changes nothing until you run `--apply`
(or confirm interactively). Application is preflighted and atomic, using the
same safety standard as Profile Install (ADR 0020).

**Layered baseline.** Plans evaluate against the project's explicit Profile/​
`.sm.json` first; Team Catalog policies and project-environment inference are
reserved for later tranches (ADR 0021).

**Safe removal boundary.** Application removes only project-scope Link
Installs that the baseline owns (`.sm.json` `curation.managed`). Manual
installations, Copy Installs, and entries whose ownership is unknown are
reported as cleanup candidates but never auto-removed (ADR 0023).

**New / bootstrap projects.** A project without an explicit target gets a
Bootstrap Curation Plan that recommends only. Applying requires choosing an
explicit target first (ADR 0028):

```bash
sm plan --apply --profile cloudflare
sm plan --apply --skill my-skill
```

Only then does `sm` create/update `.sm.json` and install the selected
composition atomically.

**Flags:**
- `--dir` — project directory (default: current dir)
- `--apply` — explicitly apply the plan
- `--json` — machine-readable output
- `--check` — CI gate: exit nonzero unless satisfied
- `--profile` — explicit curation target profile (bootstrap)
- `--skill` — explicit curation target skill(s) (bootstrap, repeatable)

### `sm status`

Project health one-pager: profile, project installs, global summary, broken/orphan issues, next steps.

```bash
sm status
sm status --dir ~/my-project
```


### `sm init [name]`

Two modes of operation:

1. **Without arguments:** Initialize a project with a `.sm.json` configuration file.
2. **With a name:** Create a new `SKILL.md` template in a subdirectory.

```bash
# Initialize project config
cd ~/my-project
sm init

# With a profile
sm init --profile cloudflare

# Create a new skill template
sm init my-skill

# Create in a custom directory
sm init my-skill --dir custom-path
```

**Flags:**
- `--profile` — Profile name to use as base (project mode)
- `--dir` — Directory name for skill template (default: skill name)

### `sm update [skills...]`

Refresh every updatable original in the personal Registry by default, so all
Link Installs across projects observe the refreshed content without visiting
each project (ADR 0008).

```bash
# Update the entire Registry (default)
sm update

# Update specific Registry Skills by name
sm update frontend-design web-design-guidelines

# Update only Registry Skills referenced by the current project
sm update --project [--dir PATH]

# Update only Registry Skills referenced by global Agent installs
sm update --global

# Refresh project Copy Installs in place from their own origin
sm update --in-place

# Non-interactive
sm update -y
```

Tracking Git Skills (default branch or named branch) are updated; pinned
tag/commit Skills and local Snapshot Skills are healthy skips; Orphan Skills
(damaged provenance) are errors. Sources update independently — a failed source
keeps its prior valid originals while other sources continue, and any failure
makes the exit code non-zero.

**Flags:**
- `-p, --project` — Only update Registry Skills referenced by the project (with `--dir PATH`)
- `-g, --global` — Only update Registry Skills referenced by global Agent installs
- `--in-place` — Refresh project Copy Install entities in place from their origin (no Registry change)
- `--dir <path>` — Project root for installed-skill scan (default: current directory)
- `-y, --yes` — Skip prompts
- `--registry <dir>` selects a Registry directory. Use `sm update` for the entire default Registry.

### `sm check`

Verify installation integrity.

```bash
sm check
sm check --fix  # Auto-repair broken symlinks
```

Scans all tool skill directories for broken or orphaned symlinks and checks project records in the database.

**Flags:**
- `--fix` — Auto-fix broken symlinks and stale records

### `sm doctor`

Check environment and dependencies.

```bash
sm doctor
```

Verifies all AI tool CLI binaries (Git, Claude, Codex, Gemini, OpenCode, Hermes, OpenClaw, Go), directories, database, environment variables, and Registry integrity (duplicate names across categories, orphan skills, corrupt provenance metadata). Also detects optional [aivo](https://github.com/yuanchuan/aivo) integration.

### `sm list`

Show the personal Registry inventory by default (your reusable skill originals).
Use `--installed` to list Installed Skills (what agents can load in agent dirs).

```bash
# Registry inventory (default)
sm list

# Installed skills
sm list --installed

# Only project-level installs
sm list --installed --project

# Only global installs
sm list --installed --global

# Filter by agent
sm list --installed -a claude

# Registry MCP definitions
sm list --mcp
```

**Flags:**
- `--installed` — List Installed Skills (agent dirs) instead of the Registry inventory
- `--project` / `-g, --global` — Scope installed listing
- `-a, --agent <agents>` — Filter agents
- `--dir <path>` — Project root for installed listing
- `--json` — Output as JSON
- `--mcp` — MCP only (registry view)
- `--skills` — Skills only
- `--registry <dir>` selects a Registry directory. Use `sm list` for the default view.

### `sm profile`

Manage skill profiles. A profile references **existing** Registry skills and MCP
definitions for a scenario (e.g. "cloudflare development", "frontend", "security
audit"). `profile create`/`update` validate every reference before saving — an
unknown skill or MCP fails the command and leaves the old profile untouched.
`sm install --profile` deploys the whole set atomically (no partial installs).

```bash
# List available profiles
sm profile list

# Show profile contents
sm profile show cloudflare

# Create a new profile
sm profile create my-profile --skills "skill-a,skill-b" --mcp "mcp-server"

# Delete a profile
sm profile delete my-profile
```

**Flags (create):**
- `--skills` — Comma-separated list of skills
- `--mcp` — Comma-separated list of MCP servers

### Preview, drift and version recovery

```bash
sm status --json
sm plan --check --json
sm plan --apply --json
sm diff --dir . --check --json
sm update --dry-run --json
sm update demo --json
sm history demo --json
sm rollback demo <id>
sm rollback demo <id> --apply
sm prune demo
sm prune demo --apply --json
sm retention --max-versions 20 --max-bytes 104857600 --auto
sm backup --name before-update --json
sm restore before-update --dry-run --json
```

`plan --check` exits nonzero for an unsatisfied target. `plan --apply --json` **executes** the plan and prints the result. Combining `--check` with `--apply` is an error. The dashboard's Projects tab compares current and expected states in a read-only view.

`diff` checks project lock entries, managed installations in `.sm.json` and recorded installation paths. It prefers a locked hash and otherwise compares with the current Registry original. `--check` exits nonzero for changed, missing, broken or unverifiable entries. Untracked manual installations are outside its scope. Project uninstalls retire earlier installation records for the same path until it is installed again. Older databases cannot identify intentional removals made before this upgrade.

`update --dry-run` lists local targets without fetching. Actual updates support JSON counts for updates, skips and errors. Missing names, damaged provenance and refresh failures exit nonzero. Pinned versions and local snapshots are healthy skips. Drop the former boolean `--registry` alias from scripts or pass a directory.

Before refreshing Git-origin Registry originals, sm saves versions in `history/` under the data directory. Rollback previews by default and snapshots the current version before applying. Links follow the restored original. Copies and project locks remain unchanged. New snapshots track empty directories, executable bits and resolvable relative links within the skill. Older IDs remain readable. Use Git history for direct Git checkouts. History is independent of backup rotation and consumes disk space.

Saved versions can be bounded per skill. `sm prune` previews the cleanup plan and `--apply` deletes it; `--max-versions` and `--max-bytes` override the stored limits for one run. The policy lives in `<data>/history-retention.json` (`automatic`, `maxVersions`, `maxBytes`; `0` means unlimited) and `sm retention` prints or updates it. Automatic cleanup is **off** by default; with `--auto` a successful `sm update` or `sm rollback --apply` prunes only the skills it just refreshed, and only after the write transaction commits — any update error skips cleanup. The newest snapshot of each skill is the latest rollback point and is always kept, even when it alone exceeds a limit; re-saving existing content refreshes its timestamp so it stays the newest. Cleanup verifies every snapshot before deleting (legacy IDs included), keeps unreadable or tampered snapshots, never follows symbolic links and rejects a linked history root. `--json` prints the plan.

Backups use SQLite online snapshots, including committed WAL data. Successful writes replace same-name archives. Restore overlays archived files, retains extra files and attempts rollback on write errors. Close other writers before restoring. If SQLite confirms corruption, restore validates the replacement and retains the damaged database under `corrupt-*` in the data directory. A nonempty WAL or rollback journal blocks this recovery. Backup rejects symbolic links and special files.

### Offline transfers

```bash
sm sync export team.json --profile team --skill demo
sm sync export team.json --profile team --skill demo --apply
# Transfer the file to the destination device
sm sync import team.json --json
sm sync import team.json --apply
```

Both commands preview by default. The JSON bundle (up to 64 MiB encoded) includes selected profiles, their referenced skills and explicitly selected skills. It contains skill file bytes. Exchange bundles only with trusted devices. MCP entries are name references. Local source paths become snapshot identifiers. Databases, history and agent directories stay on the source device. Import keeps identical entries and rejects conflicts. Deploy with `sm install --profile team` in the destination project.

### `sm backup` / `sm restore`

Create and restore configuration backups.

```bash
# Create backup
sm backup
sm backup --name "pre-upgrade"
sm backup --rotate 5  # Keep only 5 most recent

# Restore from backup
sm restore backup-20260607-150405
sm restore --latest
```

Backups include the database, registry, and profiles. Restoring automatically creates a pre-restore backup for safety.

**Flags (backup):**
- `--name` — Custom backup name
- `--rotate` — Keep only N most recent backups

**Flags (restore):**
- `--latest` — Restore from the most recent backup

### `sm completion [bash|zsh|fish|powershell]`

Generate shell completion scripts.

```bash
# Bash
source <(sm completion bash)

# Zsh
source <(sm completion zsh)

# Fish
sm completion fish | source

# PowerShell
sm completion powershell | Out-String | Invoke-Expression
```

### `sm prompt`

Manage prompt sets for different AI coding assistants. Prompt sets are collections of tool-specific prompt files (e.g., `CLAUDE.md`, `AGENTS.md`, `GEMINI.md`) stored as JSON in the registry.

```bash
# List available prompt sets
sm prompt list

# Show contents of a prompt set
sm prompt show my-prompts

# Apply a prompt set to a project
sm prompt apply my-prompts --dir ~/my-project

# Apply only specific prompt files
sm prompt apply my-prompts --tools CLAUDE.md,AGENTS.md

# Create a prompt set from current project
sm prompt create my-prompts --dir ~/my-project

# Create from specific files only
sm prompt create my-prompts --files CLAUDE.md,AGENTS.md

# Delete a prompt set
sm prompt delete my-prompts
```

**Flags (apply):**
- `--dir` — Project directory (default: current dir)
- `--tools` — Comma-separated list of prompt files to apply (default: all in set)

**Flags (create):**
- `--dir` — Project directory (default: current dir)
- `--files` — Comma-separated list of prompt files to include (default: `CLAUDE.md,AGENTS.md,GEMINI.md`)


### `sm use <source>`

Use a skill without installing it. Resolves the source (same formats as `sm add`), writes the selected skill to a temporary directory, and either prints a generated prompt to stdout or starts a supported agent interactively.

```bash
# Print skill prompt to stdout (pipe to an agent)
sm use owner/repo --skill my-skill | claude

# Start an agent interactively with the skill
sm use owner/repo --skill my-skill --agent claude-code

# Use a local skill directory
sm use ./my-skill

# Use a skill from a Well-Known endpoint
sm use https://skills.example.com --skill demo
```

**Flags:**
- `-s, --skill` — Specific skill to use
- `-a, --agent` — Start an agent interactively

### `sm find [query]`

Search for installed skills interactively or by keyword. Without arguments in an interactive terminal, shows an fzf-style picker to browse skills.

```bash
# Interactive picker (fzf-style browse)
sm find

# Search by keyword
sm find typescript
sm find "web design"
```

### `sm browse [query]`

Browse and search the online [skills.sh](https://skills.sh) directory. Selected skills can be installed directly.

```bash
# Browse all skills (interactive picker or table)
sm browse

# Search for a specific skill
sm browse typescript

# Browse trending skills
sm browse --trending

# Browse hot skills
sm browse --hot

# Browse skills for a specific agent
sm browse --agent claude-code

# Browse skills by topic
sm browse --topic react
```

Set `SKILLS_SH_TOKEN` or `VERCEL_OIDC_TOKEN` environment variable for API access.
Without a token, skill data is scraped from the public website.

### `sm export` / `sm import`

Export and import configuration.

```bash
# Export everything to file
sm export --output config.json

# Export only registry, profiles, and prompt sets
sm export --include registry,profiles,prompts --output config.json

# Export to stdout
sm export

# Import from file (merge mode, default)
sm import config.json

# Import from stdin
sm import -

# Import with replace mode
sm import config.json --replace

# Dry run (preview changes)
sm import config.json --dry-run
```

**Flags (export):**
- `-o, --output` — Output file path (default: stdout)
- `--include` — Comma-separated list of items to export: `registry`, `profiles`, `prompts`, `projects` (default: all)

**Flags (import):**
- `--merge` — Merge with existing data (default)
- `--replace` — Replace existing data (clear everything first)
- `--dry-run` — Show what would be imported without making changes
- `--merge` and `--replace` are mutually exclusive

### `sm web`

Start the web dashboard.

```bash
sm web           # Default port 3721
sm web -p 8080   # Custom port
```

**Flags:**
- `-p, --port` — Port to listen on (default: 3721)

### Global flags

All commands accept these persistent path flags, which default to user-scoped storage:

- `--registry` — Registry directory path (default: `~/.sm/registry`)
- `--data` — Data directory path (default: `~/.sm/data`)
- `--profiles` — Profiles directory path (default: `~/.sm/profiles`)
- `-v, --version` — Print the version and exit

## Project Config (.sm.json)

Projects store their configuration in `.sm.json`:

```json
{
  "profile": "cloudflare",
  "skills": ["extra-skill"],
  "mcp": ["extra-mcp"]
}
```

The profile is the base. `skills` and `mcp` arrays are ad-hoc additions.

## Directory Structure

```
SkillsManager/
├── cmd/                     ← CLI commands (Cobra)
│   ├── root.go
│   ├── add.go
│   ├── rm.go
│   ├── install.go
│   ├── uninstall.go
│   ├── status.go
│   ├── init.go
│   ├── update.go
│   ├── check.go
│   ├── doctor.go
│   ├── list.go
│   ├── profile.go
│   ├── prompt.go
│   ├── backup.go
│   ├── restore.go
│   ├── export.go
│   ├── import.go
│   ├── web.go
│   └── completion.go
├── internal/                ← Core packages
│   ├── registry/            ← Skill & MCP registry management
│   ├── installer/           ← Symlink-based install flow
│   ├── profile/             ← Profile loader & manager
│   ├── project/             ← .sm.json config handler
│   ├── prompt/              ← Prompt set manager
│   ├── db/                  ← SQLite database (projects & installations)
│   ├── backup/              ← Backup & restore logic
│   ├── symlink/             ← Symlink create/verify/cleanup
│   ├── tool/                ← AI tool definitions & detection
│   └── aivo/                ← Optional aivo integration
├── web/                     ← Web dashboard
│   ├── handler.go           ← REST API handlers
│   └── static/              ← Embedded frontend (HTML/CSS/JS)
├── registry/                ← Skill & MCP data
│   ├── skills/
│   │   ├── global/          ← Special: all tools
│   │   ├── codex-only/      ← Special: Codex only
│   │   ├── claude-only/     ← Special: Claude only
│   │   ├── gemini-only/     ← Special: Gemini only
│   │   ├── opencode-only/   ← Special: OpenCode only
│   │   ├── hermes-only/     ← Special: Hermes only
│   │   ├── openclaw-only/   ← Special: OpenClaw only
│   │   └── ...
│   └── mcp/
│       └── ...
├── profiles/                ← Profile definitions
├── data/                    ← Local state (gitignored)
│   ├── sm.db                ← SQLite database
│   └── backups/             ← Configuration backups
├── Formula/                 ← Homebrew formula (CI 自动同步版本/校验和)
├── install.sh               ← 一键安装脚本(从 latest release 拉取)
├── docs/                    ← Upgrade notes and benchmark baseline
├── .github/workflows/       ← CI/CD (Go tests + 多平台 release + formula 同步)
├── go.mod
└── LICENSE
```

Prompt sets are stored under `registry/prompts/`.

### `sm --version`

Show the current version.

```bash
sm --version
```

## Web Dashboard

The `sm web` command starts an embedded HTTP server with a browser-based dashboard for browsing and monitoring your skills, MCP servers, projects, and installation history.

### Tabs

| Tab | Description |
|-----|-------------|
| **Overview** | Summary stats (skills, MCP servers, projects, health), aivo integration status, recent installs |
| **Registry** | All skills grouped by category (with special directory badges), MCP server details |
| **Projects** | Registered projects with profile, extra skills, and last install time |
| **History** | Full install history with filter and sort (newest/oldest/project A-Z) |

### REST API

The dashboard is powered by the following endpoints:

| Endpoint | Description |
|----------|-------------|
| `GET /api/registry` | List all skills and MCP servers with details |
| `GET /api/projects` | List all registered projects |
| `GET /api/history` | List all installation records |
| `GET /api/check` | Run health check (broken/orphaned symlinks, missing projects) |
| `GET /api/tools` | Detect installed AI tools and skill directories |
| `GET /api/aivo` | aivo integration status, active key/model, token usage, key health |

All endpoints return JSON. The frontend is embedded into the binary at build time via `//go:embed`.

## Supported AI Assistants

SkillsManager supports **67+ AI coding agents**. Here are the primary ones:

| Assistant | `--agent` | Skills Directory | Config File |
|-----------|-----------|-----------------|-------------|
| Claude Code | `claude-code` | `~/.claude/skills/` | `CLAUDE.md` |
| Codex | `codex` | `~/.codex/skills/` | `AGENTS.md` |
| Gemini CLI | `gemini-cli` | `~/.gemini/skills/` | `GEMINI.md` |
| OpenCode | `opencode` | `~/.config/opencode/skills/` | `OPENCODE.md` |
| Hermes | `hermes-agent` | `~/.hermes/skills/` | `HERMES.md` |
| OpenClaw | `openclaw` | `~/.openclaw/skills/` | `OPENCLAW.md` |
| Cursor | `cursor` | `~/.cursor/skills/` | — |
| Cline | `cline` | `~/.agents/skills/` | — |
| Windsurf | `windsurf` | `~/.codeium/windsurf/skills/` | — |
| GitHub Copilot | `github-copilot` | `~/.copilot/skills/` | — |
| Kiro CLI | `kiro-cli` | `~/.kiro/skills/` | — |
| Roo Code | `roo` | `~/.roo/skills/` | — |
| Amp | `amp` | `~/.config/agents/skills/` | — |
| Goose | `goose` | `~/.config/goose/skills/` | — |

And 50+ more agents. Use `sm install <name> --agent <name>` (Registry Install), `sm install <source> --agent <name>` (Direct Install), or `sm list --installed -a <name>` with any supported agent.

## aivo Integration

SkillsManager optionally integrates with [aivo](https://github.com/yuanchuan/aivo), an AI tool launcher and API key manager.

- `sm doctor` detects aivo installation, reports version, key count, active key, and unhealthy keys
- `sm status` shows the active aivo key and usage stats when aivo is installed
- The web dashboard (`sm web`) displays aivo stats in the Overview tab

aivo is **optional** — all sm commands work without it. To install:

```bash
brew install yuanchuan/tap/aivo
```

## Architecture

SkillsManager is built with Go and uses the following stack:

| Component | Technology |
|-----------|-----------|
| CLI framework | [Cobra](https://github.com/spf13/cobra) |
| Database | [SQLite](https://gitlab.com/cznic/sqlite) (pure Go, no CGO required) |
| Web frontend | Vanilla HTML/CSS/JS, embedded via `//go:embed` |
| Build/Release | GitHub Actions (6 platforms: linux/darwin/windows × amd64/arm64) |
| Distribution | Homebrew tap + Go install + GitHub Releases |

### Key Design Decisions

- **Registry-first** — The Registry is the user-owned cross-project original library; installs are by-name deployments, not copies
- **Provenance metadata** — Every registered skill records its origin (`.sm-origin.json`): source kind, ref kind, resolved commit — so `sm update` knows what to refresh and what to leave pinned
- **Symlink-based installs** — Registry holds originals; tool directories get symlinks for zero-dup and instant updates
- **Atomic operations** — Profile installs preflight everything before writing and roll back on failure; `sm rm` refuses while references remain
- **Embedded web UI** — Single binary with no external dependencies; static files bundled at compile time
- **Pure Go SQLite** — No CGO required, enabling easy cross-compilation and static binaries
- **Profile system** — Declarative project configuration; profiles reference existing Registry skills and provide reusable presets

## Contributing

Before submitting changes:

```bash
go test ./...
go build -o sm .
```

Keep registry data, profiles, and local SQLite state out of unrelated code changes. Add focused tests for CLI behavior, registry rules, installer flows, and web API changes.

## Release

GitHub Actions builds release binaries only when a release tag is pushed:

```bash
git tag v0.1.0
git push origin v0.1.0
```

Supported tag patterns are `v*`, `release`, and `release-*`. Versioned tags such as `v0.1.0` are preferred because they create stable release history. Each release includes binaries for Linux (amd64/arm64), macOS (amd64/arm64), and Windows (amd64/arm64) with SHA-256 checksums.

In addition, each versioned release automatically:

- regenerates `Formula/sm.rb` with the new version and per-platform SHA-256 (via `.github/scripts/sync_formula.py`), committed back to `main`;
- moves the `latest` tag to the newest commit, so `install.sh` and direct downloads always point at the newest release.

## License

[MIT](LICENSE) © 2026 woyin

### `sm cache`

Inspect persistent remote-source caches, including source URL, commit, tracking/pinned mode, reference count, and disk size:

```bash
sm cache
sm cache --prune -y
```

`--prune` removes only caches with zero links from global agent directories and projects recorded by SkillsManager. Confirmation is required because unrecorded project links cannot protect a cache.
