# Versioning & Release Policy

This document defines how `lamel` versions releases, embeds build metadata, verifies multi-platform artifacts, and publishes GitHub Releases.

---

## 1. Semantic Versioning & Schema Decoupling

`lamel` follows [Semantic Versioning 2.0.0](https://semver.org/) with Git tags as the single source of truth:

- **Stable releases**: `vMAJOR.MINOR.PATCH` (for example, `v0.1.0`, `v1.0.0`)
- **Pre-releases**: `vMAJOR.MINOR.PATCH-(alpha|beta|rc).<N>` (for example, `v0.1.0-rc.1`)

### Compatibility Rules

- **`0.x` series (initial V1 releases starting at `v0.1.0`)**:
  - `MINOR` bumps (`0.2.0`) introduce new features, new Coding Agent adapters, or controlled CLI adjustments.
  - `PATCH` bumps (`0.1.1`) contain bug fixes, adapter protocol fixes, and documentation/build corrections.
- **`1.0.0+` series**:
  - `MAJOR`: breaking CLI flags, exit codes, JSON schemas, or incompatible Git Notes storage changes.
  - `MINOR`: backward-compatible features, adapters, and optional JSON fields.
  - `PATCH`: backward-compatible bug fixes.
- **Git Notes schema decoupling**:
  - The `"v": 1` schema field in `refs/notes/lamel` and `refs/notes/lamel-config` evolves independently of CLI versions.
  - Newer CLI releases maintain read compatibility with historical `v: 1` notes so existing attribution history remains queryable.

---

## 2. Build Metadata Injection

No version constant is manually bumped in source files. `cmd/lamel` resolves build metadata in two layers:

1. **Release / CI builds (highest precedence)** via Go `-ldflags`:
   ```bash
   -trimpath -ldflags "-s -w -X main.version=<tag> -X main.commit=<sha> -X main.date=<rfc3339-utc>"
   ```
2. **Local development & `go install` builds (fallback)** via `runtime/debug.ReadBuildInfo()`:
   - Falls back to `Main.Version` when built from a tagged module version (`vX.Y.Z`), otherwise `dev`.
   - Extracts `vcs.revision`, `vcs.time`, and appends `-dirty` to `commit` when `vcs.modified=true`.

`lamel version` prints `lamel <version> (commit <short-sha>, built <date>)`, and `lamel version --json` emits:

```json
{
  "name": "lamel",
  "version": "v0.1.0",
  "commit": "8fec3cdb26d4...",
  "date": "2026-12-04T12:00:00Z"
}
```

---

## 3. Branching, Tagging & Rollback Policy

- **Trunk-based development**: `main` is the primary releasable branch protected by CI (`ci.yml`).
- **Ancestry enforcement**: Release CI verifies that the target commit (or pre-existing tag) is an ancestor of `origin/main`.
- **Immutable releases**: Published tags and release binaries are never overwritten or force-moved. If a regression ships in `v0.1.0`, fix it on `main` and release `v0.1.1` (noting any caveat in the `v0.1.0` release notes).

---

## 4. Manual Release Process (No Auto-Release)

Releases are **never** triggered automatically on branch or tag push. Every release is explicitly initiated via GitHub Actions `workflow_dispatch` (`.github/workflows/release.yml`):

### Trigger via GitHub UI or `gh` CLI

```bash
# Recommended: create a Draft Release for review before publishing
gh workflow run release.yml -f version=v0.1.0 -f ref=main -f draft=true

# Or publish directly after all checks pass
gh workflow run release.yml -f version=v0.1.0 -f ref=main -f draft=false
```

### Workflow Stages

1. **`validate`**:
   - Validates `version` against `^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.[1-9][0-9]*)?$`.
   - Rejects duplicate versions if a GitHub Release (draft or published) already exists for `version`.
   - Supports both workflows seamlessly:
     - **Workflow-managed tagging (default)**: resolves `ref` (default `main`), verifies it is an ancestor of `origin/main`, and defers tag creation until publish time (for drafts) or pushes an annotated tag after all tests pass (for immediate publish).
     - **Pre-pushed local tag**: if `refs/tags/<version>` already exists on `origin`, checks out that exact tag commit and verifies it is an ancestor of `origin/main`.
   - Automatically classifies `-alpha.*`, `-beta.*`, and `-rc.*` versions as GitHub **Pre-release**.
2. **`test` (Linux, macOS, Windows gate)**:
   - Runs `go vet ./...` and full unit + integration tests across `ubuntu-latest`, `macos-latest` (with `-race`), and `windows-latest` (`CGO_ENABLED=0`).
   - Builds the native binary with release `-ldflags` and verifies `lamel version --json` matches the expected `version`, `commit`, and `date` on each OS.
3. **`release` (6-platform static packaging)**:
   - Cross-compiles `CGO_ENABLED=0` static binaries with `-trimpath` and release `-ldflags`.
   - Generates archives, creates sorted SHA-256 `checksums.txt`, and uploads everything to GitHub Releases with categorized release notes from `.github/release.yml`.

---

## 5. Release Artifacts & Verification

| OS | Architecture | Archive |
| :--- | :--- | :--- |
| Linux | `amd64` | `lamel_<version>_linux_amd64.tar.gz` |
| Linux | `arm64` | `lamel_<version>_linux_arm64.tar.gz` |
| macOS | `amd64` | `lamel_<version>_darwin_amd64.tar.gz` |
| macOS | `arm64` | `lamel_<version>_darwin_arm64.tar.gz` |
| Windows | `amd64` | `lamel_<version>_windows_amd64.zip` |
| Windows | `arm64` | `lamel_<version>_windows_arm64.zip` |
| All | Checksums | `checksums.txt` (SHA-256) |

Each archive contains the `lamel` (or `lamel.exe`) executable and `README.md` (plus `LICENSE` if present).

### SHA-256 Repository Compatibility Note

`arcat0v0/lamel` uses Git's `object-format=sha256`. Both CI workflows use `actions/checkout@v7` for native SHA-256 repository support. Because Go's public module proxy (`proxy.golang.org`) and older Git/Go toolchains have limited support for direct fetching from SHA-256 Git remotes, prebuilt GitHub Release archives and `git clone` + `go install ./cmd/lamel` are the primary supported distribution channels.
