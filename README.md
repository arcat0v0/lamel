<div align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo.svg">
    <img alt="lamel logo" src="docs/assets/logo.svg" width="84" height="84">
  </picture>

  <h1>lamel</h1>

  <p><strong>Line-level AI Agent code attribution and stacked modification history in native Git Notes.</strong></p>

  <p>
    <a href="#how-it-works">How It Works</a> &middot;
    <a href="#quick-start">Quick Start</a> &middot;
    <a href="#supported-agents">Supported Agents</a> &middot;
    <a href="#usage">Usage</a> &middot;
    <a href="#opt-in-encryption">Encryption</a> &middot;
    <a href="#ci-pr-merge-integration">CI Merge</a> &middot;
    <a href="docs/architecture.md">Architecture</a>
  </p>

  <p>
    English &middot; <a href="README.zh-CN.md">简体中文</a>
  </p>
</div>

---

`lamel` (from *lamella*, thin layers — echoing stacked layers of edits) is a non-intrusive CLI for tracking AI authorship and code evolution at the line level. Even across rebases, squashes, and PR merges, stacked modification history remains intact — stored natively in Git Notes (`refs/notes/lamel`) with zero pollution to your source files or repository layout.

## Highlights

- **Line-level attribution & stacked provenance**: Inspect which AI agent and model wrote any line (`lamel blame`), and trace every AI or human revision a line has undergone over time (`lamel history`) — captured directly from file-edit events rather than commit-message heuristics.
- **Turnkey Coding Agent integration**: A single `lamel setup` wires up Claude Code, Codex CLI, Cursor, OpenCode, Gemini CLI, and more, alongside a generic CLI interface for custom editors and scripts.
- **Non-intrusive Git workflow**: Never wraps or aliases `git`. Keep your normal staging, commit, and push habits — background hooks fail open by design and never block `git commit` or `git push`.
- **Preserved across rewrites & PR merges**: Automatically composes and retains modification stacks through `commit --amend`, interactive `rebase`/`squash`, partial staging (`git add -p`), and remote `Squash & Merge` / `Rebase & Merge`.
- **Zero repo clutter, 100% Git-native**: No source-code annotations, no extra dotfiles in the repository root, no merge conflicts, and no external servers — attribution syncs natively via `refs/notes/lamel`.
- **Optional encryption for public repos**: Per-repository `age` multi-recipient encryption keeps AI usage metadata readable only by teammates and authorized CI in open-source repositories.

---

## How It Works

```mermaid
flowchart LR
    subgraph Capture["1. Capture"]
        AG["Agent Hooks & Plugins"]
        MN["lamel record"]
    end

    subgraph Local["2. Working-Tree State"]
        WT["Snapshots & Line Spans (<git-dir>/lamel/)"]
    end

    subgraph Lifecycle["3. Git Lifecycle & CI"]
        PC["post-commit (Settle)"]
        PR["post-rewrite (Amend / Rebase)"]
        PP["pre-push (Best-Effort Sync)"]
        CI["lamel ci merge (PR Squash / Rebase)"]
    end

    subgraph Store["4. Native Git Refs"]
        NOTES["refs/notes/lamel"]
        CFG["refs/notes/lamel-config"]
    end

    subgraph Query["5. Query CLI"]
        BL["lamel blame"]
        HI["lamel history"]
    end

    AG --> WT
    MN --> WT
    WT --> PC --> NOTES
    PR --> NOTES
    CI --> NOTES
    PP <--> NOTES
    PP <--> CFG
    NOTES --> BL
    NOTES --> HI
```

### Lifecycle Walkthrough

1. **Working-Tree Capture (`lamel record` via Agent Hooks)**
   - Coding agent hooks or extensions invoke `lamel record --adapter <name> --phase pre|post` around file edits.
   - On `pre` hooks, `lamel` diffs the file on disk against its last snapshot (or `HEAD`) and clears attribution (`unknown`) on any intervening untracked edits.
   - On `post` hooks, `lamel` computes a Myers line diff (or isolates structured `edits[]` for adapters without a pre-hook), assigns newly inserted/modified lines to the event's actor, preserves previous owners on untouched lines, and stores ephemeral state under `<git-dir>/lamel/` with per-file advisory locking. Linked `git worktree` checkouts automatically resolve to separate `<git-dir>/lamel/` directories while sharing Git Notes.

2. **Commit Settlement (`post-commit` Hook)**
   - When you commit normally with `git commit`, the chained `post-commit` hook inspects files modified in `HEAD` and intersects the committed tree with `<git-dir>/lamel/`.
   - Standard full-file commits project directly and clean up file state; partially staged commits (`git add -p`) attribute only committed lines and rebase the remaining unstaged attribution onto the new `HEAD`.
   - Contiguous spans with identical owners are coalesced, single-owner files fold to `"all"`, `unknown` lines are omitted, and the resulting JSON (or `age` ciphertext) is attached to `HEAD` in `refs/notes/lamel`.

3. **History Rewrites, Merges & Sync (`post-rewrite`, `pre-push`, `ci merge`)**
   - **`post-rewrite`**: Maps `<old-sha> <new-sha>` pairs from Git. 1-to-1 rewrites (`amend`, `rebase`) reconcile existing notes (including newly amended edits); N-to-1 rewrites (`rebase -i` squash/fixup) compose chronological modification stacks per line range.
   - **`lamel ci merge`**: Walks PR commits `base..head` after a remote `Squash & Merge` or `Rebase & Merge`, composes or replays each commit's attribution onto the merged commit(s), and pushes updated notes.
   - **`pre-push` / `lamel sync`**: Fetches `refs/notes/lamel` and `refs/notes/lamel-config`, checks ref ancestry to fast-forward cleanly (preserving key revocations) or deterministically union-merges diverged notes per commit, then pushes notes.

4. **Line & Stacked History Queries (`blame` & `history`)**
   - `lamel blame` delegates whitespace-insensitive and move-aware blame (`git blame -w -M`) to native Git, resolves each commit's decoded Note, and computes the cross-commit layer depth (`1L`, `2L`, ...) for every line.
   - `lamel history` follows file lineage across commits (including renames, `--no-ff` merges, and squash stacks) to print the full oldest-to-newest provenance timeline for a line or range.

### Three-State Attribution Model

| State | Source | Stored in `refs/notes/lamel` |
| :--- | :--- | :--- |
| `ai` | Agent hook/plugin or `lamel record --kind ai` (requires non-empty `agent` and `model`) | Yes (`agent`, `model`, plus optional `operator`, `session_id`, `task_id`, `summary`, `ts`) |
| `human` | Explicit `lamel record --kind human` | Yes |
| `unknown` | Legacy commits before adoption, or any untracked edit outside `lamel` | Omitted (implicit default) |

<details>
<summary>Example <code>refs/notes/lamel</code> payload (JSON before optional <code>age</code> encryption)</summary>

```json
{
  "v": 1,
  "actors": {
    "a1": {
      "kind": "ai",
      "agent": "claude-code",
      "model": "claude-opus-4-6"
    },
    "a2": {
      "kind": "ai",
      "agent": "codex-cli",
      "model": "gpt-5.4"
    }
  },
  "files": {
    "internal/auth/token.go": {
      "all": "a1"
    },
    "internal/auth/middleware.go": {
      "spans": [
        { "s": 1, "e": 40, "a": "a1" },
        { "s": 41, "e": 44, "stack": ["a1", "a2"] },
        { "s": 45, "e": 120, "a": "a1" }
      ]
    }
  }
}
```

</details>

---

## Installation

### Prebuilt Binaries (Recommended)

Download the archive for your OS and architecture (`linux`, `darwin`, `windows` on `amd64` / `arm64`) from [GitHub Releases](https://github.com/arcat0v0/lamel/releases), verify against `checksums.txt`, and place `lamel` (`lamel.exe` on Windows) on your `PATH`:

```bash
# Verify archive checksum (Linux / macOS)
sha256sum -c checksums.txt --ignore-missing
```

### Build from Source

Requires **Go 1.26+** (pure Go, zero CGO) and **Git** on `PATH`.

```bash
git clone https://github.com/arcat0v0/lamel.git
cd lamel
go install ./cmd/lamel
```

Or build a standalone binary locally:

```bash
CGO_ENABLED=0 go build -trimpath -o bin/lamel ./cmd/lamel
```

Verify installation:

```bash
lamel version
```

---

## Quick Start

### 1. Install global Coding Agent hooks (once per machine)

```bash
# Preview changes without writing files
lamel setup --dry-run

# Install hooks/extensions for all supported agents
lamel setup

# Or target specific agents only
lamel setup --agent claude-code,codex-cli,opencode
```

### 2. Enable `lamel` in a Git repository (or globally by default)

```bash
# Enable in the current repository
cd /path/to/your-repo
lamel init

# Or enable by default for all Git repositories on this machine
lamel enable --global

# Opt out (or re-enable) a specific repository, or inspect status
lamel disable
lamel enable
lamel status
```

`lamel init` enables tracking (`git config lamel.enabled true`), configures `remote.origin.fetch` refspecs for `refs/notes/lamel` and `refs/notes/lamel-config`, and non-destructively chains `post-commit`, `post-rewrite`, and `pre-push` hooks (preserving existing hooks, `core.hooksPath`, Husky, or Lefthook). When `lamel enable --global` is set, `lamel record` automatically chains default `.git/hooks` on first edit in uninitialized repositories (skipping custom worktree `core.hooksPath` such as `.husky` with a one-time notice).

### 3. Code, commit normally, and inspect provenance

```bash
# Inspect current line-level owner and stacked layer depth
lamel blame internal/auth/middleware.go

# Inspect full chronological modification history for line 42 (or range 40:44 / 40-44)
lamel history internal/auth/middleware.go 42
```

Example `lamel blame` output:

```text
1   a1b2c3d4  ai:claude-code/claude-opus-4-6  1L  package auth
2   a1b2c3d4  ai:claude-code/claude-opus-4-6  1L
3   f9e8d7c6  ai:codex-cli/gpt-5.4            2L  func VerifyToken(tok string) error {
```

Example `lamel history` output:

```text
1  a1b2c3d4  ai:claude-code/claude-opus-4-6  internal/auth/middleware.go:3-3  Alice <alice@example.com>  2026-12-04T09:00:00Z  feat: add auth middleware
2  f9e8d7c6  ai:codex-cli/gpt-5.4            internal/auth/middleware.go:3-3  Alice <alice@example.com>  2026-12-04T09:15:00Z  fix: harden token validation
```

---

## Supported Agents

| Adapter | Installed Path | Hook / Extension Events |
| :--- | :--- | :--- |
| `claude-code` | `~/.claude/settings.json` | `PreToolUse`, `PostToolUse` (`Edit\|Write\|MultiEdit`) |
| `codex-cli` | `~/.codex/hooks.json` | `PreToolUse`, `PostToolUse`, `Stop` |
| `cursor` | `~/.cursor/hooks.json` | `afterFileEdit` |
| `gemini-cli` | `~/.gemini/settings.json` | `AfterTool` (`write_file\|replace`) |
| `antigravity` | `~/.gemini/config/hooks.json` | `PreToolUse`, `PostToolUse` (`write_file\|edit_file`) |
| `omp` | `~/.omp/agent/extensions/lamel.ts` | `tool_call`, `tool_result` |
| `pi` | `~/.pi/agent/extensions/lamel.ts` | `tool_call`, `tool_result` |
| `opencode` | `~/.config/opencode/plugins/lamel.js` | `tool.execute.before`, `tool.execute.after` (v1 & v2) |
| `generic` | Manual / Custom CLI | Explicit `lamel record` flags or stdin JSON |

> **Note for Codex CLI**: Modern Codex CLI versions prompt to trust new hook commands in `~/.codex/hooks.json` on first run. Approve the `lamel` hook entries once so Codex executes them automatically.

---

## Usage

### Blame & History Queries

```bash
# Blame at a specific revision, or include whitespace-only changes
lamel blame path/to/file.go --rev HEAD~1
lamel blame path/to/file.go --no-ignore-ws

# Machine-readable JSON output (supported by all query and management commands)
lamel blame path/to/file.go --json
lamel history path/to/file.go 10:25 --json
lamel history path/to/file.go 10-25 --rev main
```

### Manual / Custom Recording (`generic` Adapter)

Use `lamel record` directly from custom scripts, editors, or to explicitly tag human edits:

```bash
# Snapshot baseline before editing (optional)
lamel record --phase pre --file internal/service.go

# Attribute modified lines to an AI agent + model
lamel record --phase post \
  --kind ai \
  --agent my-agent \
  --model my-model \
  --file internal/service.go \
  --task-id PROJ-42 \
  --summary "refactor retry loop"

# Explicitly attribute modified lines to a human edit
lamel record --phase post --kind human --file internal/service.go
```

### Synchronizing Notes

The `pre-push` hook automatically runs `lamel sync --best-effort`. You can also synchronize manually at any time:

```bash
lamel sync
lamel sync --remote upstream --best-effort
```

---

## Opt-In Encryption

For public or open-source repositories where AI attribution metadata should stay readable only by your team, `lamel` supports native `age` multi-recipient encryption (`filippo.io/age`). Recipient public keys live in the hidden ref `refs/notes/lamel-config` (never checked out into your working tree), and decryption auto-detects plaintext vs encrypted notes for seamless migration.

### Enable Encryption on a Repository

```bash
# Generate a local X25519 identity (~/.config/lamel/identity.txt) and enable encryption
lamel init --encrypt --generate-key

# Or initialize with explicit team recipient public keys
lamel init --encrypt --recipient age1... --recipient age1...
```

### Manage Identities & Team Recipients

```bash
# Create an identity file explicitly (optionally enabling encryption in the current repo)
lamel keys init --label alice-laptop --encrypt

# Add a teammate or CI public key (automatically re-encrypts existing notes unless --no-reencrypt is set)
lamel keys add age1... --label bob-workstation

# Revoke a recipient and rotate all existing notes
lamel keys remove age1...

# Disable encryption when removing the final recipient
lamel keys remove age1... --disable-encryption

# Inspect current encryption mode, recipients, and active local identity source
lamel keys list
```

### Identity Resolution Order

When decrypting notes, `lamel` loads private keys in this order:

1. `LAMEL_AGE_KEY` environment variable (recommended for CI secrets)
2. `LAMEL_AGE_KEY_FILE` environment variable
3. `git config lamel.identityFile`
4. `~/.config/lamel/identity.txt`

Private keys (`AGE-SECRET-KEY-...`) are automatically redacted from `stdout` and `stderr`.

---

## CI PR Merge Integration

When a PR is merged remotely via **Squash & Merge** or **Rebase & Merge**, Git creates new commit SHA(s) on the target branch. Run `lamel ci merge` in CI to compose or replay attribution from `base..head` onto the merged commit(s) and push `refs/notes/lamel`:

```bash
# Fetch commit history and attribution notes first
git fetch origin refs/notes/lamel:refs/notes/lamel refs/notes/lamel-config:refs/notes/lamel-config || true

# Recompute and push attribution onto the merged commit(s)
lamel ci merge \
  --base "$BASE_SHA" \
  --head "$PR_HEAD_SHA" \
  --merged "$MERGED_SHA" \
  --remote origin
```

- Pass `--no-push` for dry verification before pushing notes.
- If the repository uses `age` encryption, inject a CI recipient private key via the `LAMEL_AGE_KEY` secret environment variable.

---

## CLI Reference

| Command | Description |
| :--- | :--- |
| `lamel setup [--agent <list>] [--bin <path>] [--dry-run] [--json]` | Install or update global hooks/plugins for supported Coding Agents |
| `lamel init [--encrypt] [--generate-key] [--recipient <key>...] [--remote <name>] [--json]` | Enable `lamel`, configure fetch refspecs, and chain Git hooks in the current repo |
| `lamel record [--adapter <name>] [--phase pre\|post] [--kind ...] [--agent ...] [--model ...] [--file <path>...]` | Capture a working-tree edit checkpoint |
| `lamel blame <file> [--rev <ref>] [--no-ignore-ws] [--json]` | Show current line-level attribution and layer count |
| `lamel history <file> <line\|start:end\|start-end> [--rev <ref>] [--json]` | Show full chronological stacked modification history |
| `lamel sync [--remote <name>] [--best-effort] [--json]` | Fetch, deterministically merge, and push attribution & config notes |
| `lamel keys <init\|add\|remove\|list> [flags]` | Manage local `age` identity and repository recipients |
| `lamel ci merge --base <sha> --head <sha> --merged <sha> [--remote <name>] [--no-push] [--json]` | Recompute and attach notes after remote PR Squash/Rebase Merge |
| `lamel version [--json]` | Print `lamel` version |

---

## Development & Documentation

- Architecture & technical specification: [docs/architecture.md](docs/architecture.md)
- Versioning & release policy: [docs/versioning.md](docs/versioning.md)

```bash
go vet ./...
go test ./...
go build -o bin/lamel ./cmd/lamel
```

On environments with CGO enabled, run the race detector with `go test -race ./...`.

---

## Star History

<a href="https://www.star-history.com/?repos=arcat0v0%2Flamel&type=date&legend=top-left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=arcat0v0/lamel&type=date&theme=dark&legend=top-left" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=arcat0v0/lamel&type=date&legend=top-left" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=arcat0v0/lamel&type=date&legend=top-left" />
  </picture>
</a>
