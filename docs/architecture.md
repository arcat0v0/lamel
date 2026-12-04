# lamel Architecture & Technical Specification

> `lamel` (from *lamella*, thin geological/material layers) is a zero-friction, pure-Go CLI for line-level AI Agent authorship attribution and stacked modification history in Git repositories.

---

## 1. Design Goals & Hard Constraints

1. **Zero Workflow Friction**: Never require `git worktree`, never replace or shadow the `git` binary, never rewrite developer source files in V1, and always **fail-open** (hook/sync errors warn to `stderr` and exit `0`, never blocking `git commit` or `git push`).
2. **Pure Explicit Three-State Attribution**:
   - `ai`: Captured explicitly by an Agent Hook or `lamel record`. Requires non-empty `agent` and `model`; all other metadata (`operator`, `session_id`, `task_id`, `summary`, `timestamp`) is optional.
   - `human`: Explicitly declared human edit (never inferred by guesswork).
   - `unknown`: All legacy pre-adoption commits and all untracked edits not captured by `lamel`. No Commit Message heuristics.
3. **Git-Native Permanent Storage**: Single Source of Truth lives in native Git Notes (`refs/notes/lamel`) — independent of GitHub/GitLab, zero working-tree pollution, zero source merge conflicts.
4. **Compact Encoding**: Actor dictionary deduplication per commit note + merged contiguous line intervals (`[start, end]`) + whole-file single-owner shorthand (`all`). Unattributed (`unknown`) lines are omitted.
5. **Opt-In Open-Source Confidentiality**: Optional per-repo `age` multi-recipient asymmetric encryption (`filippo.io/age`). Team public keys (recipients) are stored in a hidden Git Ref (`refs/notes/lamel-config`), leaving zero extra dotfiles in the repository root.
6. **Simple, Reliable Pure-Go Implementation**: Single static binary (zero CGO) targeting Windows, macOS, Linux, and CI; shells out to system `git` for 100% compatibility with user credentials, worktrees, `git notes`, and `git blame -w -M`.

---

## 2. System Context & Data Flow

```mermaid
flowchart LR
    subgraph Capture["Capture Layer (Pluggable Adapters)"]
        CC["Claude Code Hook"]
        CX["Codex CLI Hook"]
        CR["Cursor afterFileEdit"]
        GM["Gemini CLI AfterTool"]
        AG["Antigravity PostToolUse"]
        GN["Generic CLI / Stdin JSON"]
    end

    subgraph Local["Local Working Tree (<git-dir>/lamel)"]
        LOCK["Per-File Lock"]
        WT["Snapshot + Flat Line Map"]
    end

    subgraph Git["Native Git Object Store"]
        CODE["Commits & Trees"]
        NOTES["refs/notes/lamel (Plaintext or age)"]
        CFG["refs/notes/lamel-config (Recipients)"]
    end

    subgraph HooksAndCI["Lifecycle & Rewrite Pipeline"]
        PC["post-commit Hook"]
        PR["post-rewrite Hook (amend/rebase)"]
        PP["pre-push Hook (auto notes merge/sync)"]
        CI["CI Command (lamel ci merge)"]
    end

    subgraph Query["Query CLI (Text + --json)"]
        BL["lamel blame <file>"]
        HI["lamel history <file> <line|range>"]
    end

    Capture -->|"Canonical CheckpointEvent"| LOCK --> WT
    WT --> PC --> NOTES
    PR --> NOTES
    CI -->|"Recompute Squash/Rebase Stack"| NOTES
    PP <--> NOTES
    PP <--> CFG
    CODE --> Query
    NOTES --> Query
```

---

## 3. Domain Model & Package Boundaries

Every package owns one cohesive domain boundary; stateless algorithms stay as pure functions.

| Package | Responsibility | Dependencies |
| :--- | :--- | :--- |
| `internal/attribution` | Pure domain model (`Kind`, `Actor`, `Span`, `FileAttribution`, `NoteDoc`), invariant validation, span coalescing, whole-file folding, line-diff mapping, and Squash stack composition. | Stdlib only (zero I/O) |
| `internal/crypto` | Optional `age` multi-recipient encryption/decryption codec (`Codec` interface), header auto-detection (seamless plaintext → encrypted migration), local identity loading. | `filippo.io/age` |
| `internal/gitcli` | Explicit `Runner` interface + `Repo` object wrapping system `git` (`rev-parse`, `notes`, `diff`, `blame -w -M`, `log`, `config`, `push/fetch`). | Stdlib |
| `internal/config` | Per-repo opt-in status, encryption toggle, hidden `refs/notes/lamel-config` serialization/sync, and local `.git/config` cache. | `gitcli` |
| `internal/worktree` | Ephemeral working-tree checkpoint state under `<git-dir>/lamel/` (naturally isolated per linked `git worktree`), per-file lock, baseline snapshot diffing, and partial-staging commit settlement. | `attribution`, `gitcli` |
| `internal/adapter` | Canonical `CheckpointEvent` parser + 9 adapters (`claude-code`, `codex-cli`, `cursor`, `gemini-cli`, `antigravity`, `omp`, `pi`, `opencode`, `generic`) + idempotent `lamel setup` global hook installer. | `attribution` |
| `internal/hook` | Non-destructive chained Git Hook manager (`post-commit`, `post-rewrite`, `pre-push`), compatible with `.git/hooks`, `core.hooksPath`, Husky, and Lefthook; strict fail-open execution. | `gitcli`, `worktree`, `config`, `rewrite` |
| `internal/rewrite` | History rewrite & merge attribution engine (`amend`, `rebase`, local `squash`, CI remote `Squash & Merge` / `Rebase & Merge`, and deterministic 3-way/union `refs/notes/lamel` merge). | `attribution`, `crypto`, `gitcli`, `config` |
| `internal/query` | `blame` (current line owner + optional cross-commit depth) and `history` (full stacked modification timeline across commits + Squash stacks), delegating `-w` and `-M` to native Git. | `attribution`, `crypto`, `gitcli` |
| `internal/cli` | Command dispatch, flags, structured text / `--json` rendering, exit-code discipline. | All internal services |

---

## 4. Data Contracts & Storage Schemas

### 4.1 Git Note Payload (`refs/notes/lamel`)

Stored per Commit SHA as compact UTF-8 JSON (or `age`-encrypted ciphertext wrapping that JSON).

```json
{
  "v": 1,
  "actors": {
    "a1": {
      "kind": "ai",
      "agent": "claude-code",
      "model": "claude-opus-4-6",
      "operator": {
        "name": "Alice",
        "email": "alice@example.com"
      },
      "session_id": "sess_01",
      "task_id": "PROJ-42",
      "summary": "implement token refresh",
      "ts": "2026-12-04T04:15:00Z"
    },
    "a2": {
      "kind": "ai",
      "agent": "codex-cli",
      "model": "gpt-astra"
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

#### Schema Invariants
- `v`: Always `1` for V1 schema.
- `actors`: Deduplicated map (`"a1"`, `"a2"`, ...). For `kind == "ai"`, `agent` and `model` MUST be non-empty strings. `operator`, `session_id`, `task_id`, `summary`, and `ts` are optional (`omitempty`).
- `files`: Repo-relative POSIX paths (`/` separators on all OSes).
  - Normal single commits emit flat ownership: either `"all": "<actorID>"` (when 100% of committed lines in the file share one actor) or `"spans": [{"s": start, "e": end, "a": "<actorID>"}]` (1-based inclusive line numbers, strictly sorted, non-overlapping, adjacent identical owners merged).
  - Squash-merged commits emit `"stack": ["a1", "a2", ...]` (oldest → newest, consecutive duplicates collapsed) on ranges touched by multiple sequential commits (or `"all_stack"` if the entire file shares the exact same stack).
  - Any line absent from `files` is implicitly `unknown`. Commits with zero `ai`/`human` attributed lines write no Note.

### 4.2 Hidden Repo Configuration Ref (`refs/notes/lamel-config`)

Stored as a single commit/blob tree on `refs/notes/lamel-config` (never checked out into the working tree):

```json
{
  "v": 1,
  "encryption": "age",
  "recipients": [
    {
      "key": "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p",
      "label": "alice-workstation"
    },
    {
      "key": "age1...",
      "label": "github-actions-ci"
    }
  ]
}
```

- When `encryption == "none"` (default), notes are stored in plaintext JSON.
- When `encryption == "age"`, every newly written or rewritten note is encrypted for all `recipients` using `filippo.io/age` (binary age format, prefixed with standard `age-encryption.org/v1\n`).
- Decryption inspects the payload prefix: if it begins with `age-encryption.org/v1\n`, decrypt using the local identity (`LAMEL_AGE_KEY` → `LAMEL_AGE_KEY_FILE` → `git config lamel.identityFile` → `~/.config/lamel/identity.txt`); otherwise parse directly as plaintext JSON. This allows toggling encryption on existing repos without breaking historical queries.

---

## 5. Working-Tree Tracking & Commit Settlement

### 5.1 State Directory & Worktree Isolation
- Ephemeral state lives in `<git-dir>/lamel/` where `<git-dir>` comes from `git rev-parse --git-dir`.
- In standard checkouts this resolves to `.git/lamel/`. In linked `git worktree` checkouts it resolves to `<common-git-dir>/worktrees/<name>/lamel/`, automatically isolating concurrent worktrees while sharing `refs/notes/lamel`.
- Each tracked relative path maps to a hashed state directory containing:
  - `lock` (advisory file lock with bounded retry, fail-open on timeout)
  - `snapshot` (last observed file bytes)
  - `state.json` (flat merged spans of current working-tree lines + actor table)

### 5.2 Edit Attribution State Machine
1. **Optional `PreToolUse` Sync** (for Claude Code, Codex CLI, Antigravity):
   - Compare current disk file vs `snapshot` (or `HEAD` blob if first touch).
   - Any lines modified since last `snapshot` occurred outside tracked Agent hooks → clear their attribution (`unknown`), update `snapshot`.
2. **`PostToolUse` / `afterFileEdit` / `lamel record`**:
   - Compute line diff between `snapshot` (or `HEAD` blob) and current disk file.
   - For adapters without `PreToolUse` that supply structured `edits` (`old_string`/`new_string`, e.g., Cursor `afterFileEdit`), first map unchanged lines and isolate the exact edited hunk so prior human edits aren't misattributed.
   - Assign newly inserted/modified lines to the event's `Actor`; keep previous actors on untouched context lines; drop deleted lines.
   - Update `snapshot` and `state.json`.
3. **Commit Settlement (`post-commit` Hook)**:
   - Inspect files changed in `HEAD` via `git diff-tree --no-commit-id -r --name-status HEAD`.
   - For each modified/added file in `HEAD`, read the committed blob (`git show HEAD:<path>`) and intersect its lines with `state.json`:
     - If committed blob equals `snapshot` (standard full-file commit), project directly and delete file state.
     - If committed blob differs from `snapshot` (e.g., partial staging via `git add -p`), map committed added/changed lines against `state.json` by line diff, write committed attributions to the Note, and rebase remaining unstaged diff in `state.json` onto `HEAD`.
   - Coalesce spans, fold whole-file ownership, encode (and optionally `age`-encrypt), attach to `HEAD` in `refs/notes/lamel`.

---

## 6. History Rewrite, Merge & Sync Mechanics

### 6.1 Local Rewrites (`post-rewrite` Hook)
- Git passes `<old-sha> <new-sha>` pairs on `stdin` for `amend` and `rebase`.
- **1-to-1 rewrite** (`amend`, regular `rebase` commit):
  - Copy/reconcile old commit's `NoteDoc` against the new commit's diff (merging any newly committed working-tree attributions during `git commit --amend`).
- **N-to-1 rewrite** (`rebase -i` squash/fixup):
  - Collect all `old-sha`s mapping to the same `new-sha` in topological order and invoke `attribution.ComposeSquash` to produce the consolidated stacked `NoteDoc`.

### 6.2 Remote PR Squash & Rebase Merge (`lamel ci merge`)
- Invoked from GitHub Actions / GitLab CI after PR merge:
  ```bash
  lamel ci merge --base <base-sha> --head <pr-head-sha> --merged <merged-sha>
  ```
- Walks commits in `base..head`, loads and decrypts each commit's `NoteDoc`, simulates line evolution + stacking across every commit in the PR, reconciles final line positions against `git diff base..merged`, writes the merged Note onto `<merged-sha>` (re-encrypted with current recipients if enabled), and pushes `refs/notes/lamel`.

### 6.3 Non-Destructive Hook Chaining & Auto-Sync
- `lamel init` detects active hooks directory (`git config --path core.hooksPath` if set, else `<git-dir>/hooks`).
- Existing hook scripts are **never overwritten**: `lamel` appends a delimited idempotent invocation block (`# >>> lamel hook >>> ... # <<< lamel hook <<<`) or wraps cleanly, preserving original exit codes.
- `pre-push` hook runs `lamel sync --best-effort`: fetches `refs/notes/lamel` and `refs/notes/lamel-config`, runs deterministic per-commit union merge if diverged, pushes notes, and **always exits `0`** even if offline or lacking remote push rights.

---

## 7. Agent Adapter Contracts (V1)

All nine adapters (eight hookable agents and `generic`) translate agent-specific payloads into one canonical `CheckpointEvent` and write **only** protocol-compliant output to `stdout` (diagnostics always go to `stderr`).

| Adapter | User Global Config | Hook Event | Stdin / Arg Format | Stdout Contract | Model Resolution |
| :--- | :--- | :--- | :--- | :--- | :--- |
| `claude-code` | `~/.claude/settings.json` | `PreToolUse`, `PostToolUse` (`Edit\|Write\|MultiEdit`) | snake_case JSON stdin (`session_id`, `model`, `tool_input.file_path`) | empty / `{}` | `payload.model` → transcript fallback → env |
| `codex-cli` | `~/.codex/hooks.json` (+ legacy `config.toml` `notify`) | `PreToolUse`, `PostToolUse`, `Stop` | snake_case JSON stdin (`session_id`, `model`, `tool_name`, `tool_input`) or last CLI arg | empty / `{}` | `payload.model` → `~/.codex/config.toml` fallback |
| `cursor` | `~/.cursor/hooks.json` | `afterFileEdit` | snake_case JSON stdin (`file_path`, `edits[]`, `workspace_roots`) | empty / `{}` | `payload.model` → env/config fallback |
| `gemini-cli` | `~/.gemini/settings.json` | `AfterTool` (`write_file\|replace`) | snake_case JSON stdin (`session_id`, `transcript_path`, `tool_input.file_path`) | **strict `{}`** | `payload.model` → `transcript_path` → `GEMINI_MODEL` |
| `antigravity` | `~/.gemini/config/hooks.json` | `PreToolUse`, `PostToolUse` (`write_file\|edit_file`) | camelCase JSON stdin (`conversationId`, `modelName`, `toolCall.args.Path`) | `{"decision":"allow"}` (Pre) / **strict `{}`** (Post) | `payload.modelName` |
| `omp` | `~/.omp/agent/extensions/lamel.ts` | `tool_call`, `tool_result` | JSON stdin with tool input, session and model | `{}` | payload → `~/.omp/agent/config.yml` → `OMP_MODEL` |
| `pi` | `~/.pi/agent/extensions/lamel.ts` | `tool_call`, `tool_result` | JSON stdin with tool input, session and model | `{}` | payload → `~/.pi/agent/settings.json` → `PI_MODEL` |
| `opencode` | `~/.config/opencode/plugins/lamel.js` | `tool.execute.before`, `tool.execute.after` | JSON stdin with tool args, metadata and session model | `{}` | payload → `~/.config/opencode/opencode.json` → `OPENCODE_MODEL` |
| `generic` | N/A | Manual / Custom Agent CLI | flags (`--agent`, `--model`, `--file`, `--kind`) or stdin JSON | empty / `--json` | required `--model` when `kind=ai` |

---

## 8. CLI Surface (V1)

- `lamel setup [--agent <name>...] [--dry-run]` — Install/update user-level hooks for supported Coding Agents once.
- `lamel init [--encrypt] [--recipient <age-pubkey>...] [--generate-key]` — Enable `lamel` in the current Git repo (sets fetch refspec, chains Git hooks, initializes optional `age` config ref).
- `lamel record --adapter <name> [--phase pre|post]` / `lamel record --kind ai --agent <name> --model <name> --file <path>` — Record a working-tree checkpoint.
- `lamel blame <file> [--rev <ref>] [--json] [--no-ignore-ws]` — Line-level current attribution (leveraging `git blame -w -M` by default) + cross-commit layer count.
- `lamel history <file> <line|start:end> [--rev <ref>] [--json]` — Full chronological stacked modification history across commits and Squash stacks.
- `lamel sync [--remote origin] [--best-effort]` — Fetch, deterministically merge, and push `refs/notes/lamel` and `refs/notes/lamel-config`.
- `lamel keys <init|add|remove|list>` — Manage `age` identity & team recipient public keys in `refs/notes/lamel-config`.
- `lamel ci merge --base <sha> --head <sha> --merged <sha>` — Recompute and attach Squash/Rebase Merge attribution note in CI.
- `lamel version [--json]` — Print CLI version and build info.

---

## 9. V2 Roadmap (Explicitly Deferred)

- **Function Anchor Comment Syntax**: Single-line `@lamel: <id>` (lightweight brace/indent block scan + optional `@lamel-end`) anchored to Git Notes so source files never auto-rewrite and cross-file moves keep history by logical ID.
- **Consumer Extensions**: IDE inline blame extensions (VS Code / Cursor) and optional local Web viewer built directly atop `lamel ... --json`.

---

## 10. TDD & Verification Strategy

1. **Unit Tests (`internal/attribution`, `internal/crypto`, `internal/adapter`)**:
   - Table-driven tests covering actor validation (`ai` requires non-empty `agent` + `model`, `human`/`unknown` rules), span coalescing, whole-file folding, multi-edit diff projection, Squash stacking, `age` multi-recipient encrypt/decrypt + plaintext auto-detection, and all 9 adapter payload parsers.
2. **Real-Git Integration Tests (`test/integration`)**:
   - Every integration test spins up an isolated temp directory with clean `HOME`, `GIT_CONFIG_GLOBAL`, real local repo + bare remote repo, and executes the real `git` binary + `lamel` CLI end-to-end:
     - Single commit with mixed `ai` (2 agents) + `unknown` edits → `lamel blame` & `lamel history`
     - Cross-commit stacked history (Claude Code → Codex CLI → explicit `human` → formatting commit with `-w` → file rename with `-M`)
     - Partial staging (`git add -p` simulation)
     - Linked `git worktree` concurrent editing isolation
     - `git commit --amend`, `git rebase`, `rebase -i` squash, and simulated remote `Squash & Merge` (`lamel ci merge`)
     - Multi-clone concurrent `refs/notes/lamel` push & deterministic merge (`lamel sync`)
     - Opt-in `age` encryption: ciphertext verification on bare remote, authorized decryption, unauthorized rejection, key addition/removal, and plaintext → encrypted migration
     - Fail-open hook verification (broken config/offline remote never fails `git commit` or `git push`)
