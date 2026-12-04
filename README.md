# lamel

`lamel` is a zero-friction, pure-Go CLI for line-level AI Agent code attribution and stacked modification history in Git repositories.

## Highlights

- **Zero workflow friction**: Never forces `git worktree` or custom `git` wrappers; fail-open hooks never block `git commit` or `git push`.
- **Explicit three-state attribution**: Clearly separates `ai` (`agent` + `model` required), `human`, and `unknown`.
- **Git-native storage**: Compact line-range and whole-file records stored in `refs/notes/lamel` (zero source pollution, zero code merge conflicts).
- **Opt-in encryption**: Optional per-repo `age` multi-recipient encryption with hidden recipient config in `refs/notes/lamel-config` for open-source repositories.
- **Full history fidelity**: Handles `amend`, `rebase`, local `squash`, and remote PR `Squash & Merge` / `Rebase & Merge`.

## Documentation

- Architecture & technical specification: [docs/architecture.md](docs/architecture.md)

## Development

```bash
go test -race ./...
go build -o bin/lamel ./cmd/lamel
```
