<div align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/logo-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="docs/assets/logo.svg">
    <img alt="lamel logo" src="docs/assets/logo.svg" width="84" height="84">
  </picture>

  <h1>lamel</h1>

  <p><strong>基于原生 Git Notes 的行级 AI Agent 代码归属与叠层修改历史追踪工具。</strong></p>

  <p>
    <a href="#工作原理">工作原理</a> &middot;
    <a href="#快速开始">快速开始</a> &middot;
    <a href="#支持的-agent">支持的 Agent</a> &middot;
    <a href="#使用指南">使用指南</a> &middot;
    <a href="#可选加密">可选加密</a> &middot;
    <a href="#ci-pr-合并集成">CI 合并集成</a> &middot;
    <a href="docs/architecture.md">架构文档</a>
  </p>

  <p>
    <a href="README.md">English</a> &middot; 简体中文
  </p>
</div>

---

`lamel`（源自 *lamella*，意为薄叠层/层片，呼应一层层叠加的修改历史）是一款无侵入的命令行工具，用于追踪每一行代码的 AI 生成与演进归属。即便经历 Rebase、Squash 或 PR 合并，逐层叠加的修改历史依然完整保留；所有元数据原生存储于 Git Notes（`refs/notes/lamel`），对源码与仓库结构零污染。

## 核心特性

- **行级归属与叠层溯源**：精准定位当前每一行出自哪个 Agent 与模型（`lamel blame`），并可按时间线回溯单行代码历经的多轮 AI 或人工修改（`lamel history`）；归属数据直接捕获自真实编辑事件，不依赖提交信息推断。
- **主流 Agent 一键接入**：执行一次 `lamel setup` 即可接入 Claude Code、Codex CLI、Cursor、OpenCode、Gemini CLI 等主流工具，亦可通过通用接口对接自定义脚本与编辑器。
- **无侵入融入现有工作流**：不封装、不代理 `git` 命令，完全保留原有的编码、提交与推送习惯；所有钩子均采用故障放行机制，绝不阻塞 `git commit` 与 `git push`。
- **历史重写与合并零丢失**：无论是本地 `commit --amend`、交互式 `rebase`/`squash`、`git add -p` 部分暂存，还是远端 PR 的 `Squash & Merge` / `Rebase & Merge`，历次修改归属均会自动叠层保留。
- **零仓库污染，Git 原生同步**：不改动业务源码，不在仓库根目录生成额外配置文件，零代码合并冲突；无需外部服务，所有记录通过 `refs/notes/lamel` 随仓库原生同步。
- **面向公开仓库的可选加密**：支持按仓库启用 `age` 多接收方加密，仅持有密钥的团队成员与授权 CI 可解密查阅，避免在开源仓库中暴露内部 AI 使用信息。

---

## 工作原理

```mermaid
flowchart LR
    subgraph Capture["1. 捕获"]
        AG["Agent Hooks 与插件"]
        MN["lamel record"]
    end

    subgraph Local["2. 工作区状态"]
        WT["快照与行区间 (<git-dir>/lamel/)"]
    end

    subgraph Lifecycle["3. Git 生命周期与 CI"]
        PC["post-commit (提交固化)"]
        PR["post-rewrite (Amend / Rebase)"]
        PP["pre-push (尽力同步)"]
        CI["lamel ci merge (PR Squash / Rebase)"]
    end

    subgraph Store["4. 原生 Git Refs"]
        NOTES["refs/notes/lamel"]
        CFG["refs/notes/lamel-config"]
    end

    subgraph Query["5. 查询 CLI"]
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

### 生命周期详解

1. **工作区捕获（通过 Agent Hooks 调用 `lamel record`）**
   - 编程 Agent 的 Hook 或扩展会在文件编辑前后调用 `lamel record --adapter <name> --phase pre|post`。
   - 在 `pre` 阶段，`lamel` 会将磁盘上的当前文件与上一次快照（或 `HEAD`）做差异对比，并将期间任何未被追踪的外部修改清除归属（标记为 `unknown`）。
   - 在 `post` 阶段，`lamel` 计算 Myers 行级 diff（对于没有 `pre` Hook 的适配器，则直接隔离其结构化 `edits[]` 变更），将新增/修改的行归属给当前事件对应的归属主体，保留未改动行的原有归属，并通过单文件建议锁将临时状态存放在 `<git-dir>/lamel/` 下。关联的 `git worktree` 检出目录会自动解析到各自独立的 `<git-dir>/lamel/` 目录，同时共享同一份 Git Notes。

2. **提交固化（`post-commit` Hook）**
   - 当你正常执行 `git commit` 提交代码时，链式挂载的 `post-commit` Hook 会检查 `HEAD` 中发生变更的文件，并将已提交的文件树与 `<git-dir>/lamel/` 中的临时状态求交集。
   - 常规整文件提交会直接映射归属并清理对应文件状态；部分暂存提交（`git add -p`）则仅固化已提交行的归属，并将其余未暂存修改的归属变基（rebase）到新的 `HEAD` 上。
   - 归属主体相同的相邻行区间会被自动合并，单一归属者的文件会折叠为 `"all"`，`unknown` 行会被省略，最终生成的 JSON（或经 `age` 加密后的密文）会附加到 `refs/notes/lamel` 中的 `HEAD` 提交上。

3. **历史重写、合并与同步（`post-rewrite`、`pre-push`、`ci merge`）**
   - **`post-rewrite`**：读取 Git 传入的 `<old-sha> <new-sha>` 映射对。对于 1 对 1 重写（`amend`、`rebase`），会校准已有 Note（包含新 amend 进来的修改）；对于 N 对 1 重写（`rebase -i` 的 squash/fixup），会按行区间按时间顺序合成修改叠层。
   - **`lamel ci merge`**：在远端完成 `Squash & Merge` 或 `Rebase & Merge` 后，遍历 PR 的提交范围 `base..head`，将各提交的归属信息合成或重放到合并后的提交上，并推送更新后的 Notes。
   - **`pre-push` / `lamel sync`**：拉取 `refs/notes/lamel` 和 `refs/notes/lamel-config`，先检查引用祖先关系以实现干净的快进更新（从而保留密钥吊销操作），若存在分叉则按提交执行确定性的并集合并，随后推送 Notes。

4. **行级归属与叠层历史查询（`blame` 与 `history`）**
   - `lamel blame` 将忽略空白差异与代码移动感知的溯源计算（`git blame -w -M`）委派给原生 Git，随后解析每个提交对应的解码后 Note，并为每一行计算跨提交叠层深度（`1L`、`2L` 等）。
   - `lamel history` 跨提交追踪文件谱系（涵盖文件重命名、`--no-ff` 合并以及 squash 叠层），按从旧到新的顺序输出指定行或行区间的完整归属时间线。

### 三态归属模型

| 状态 | 来源 | 是否存储在 `refs/notes/lamel` 中 |
| :--- | :--- | :--- |
| `ai` | Agent Hook/插件，或 `lamel record --kind ai`（要求 `agent` 与 `model` 非空） | 是（记录 `agent`、`model`，以及可选的 `operator`、`session_id`、`task_id`、`summary`、`ts`） |
| `human` | 显式调用 `lamel record --kind human` | 是 |
| `unknown` | 引入 `lamel` 之前的历史提交，或任何在 `lamel` 之外发生的未追踪编辑 | 省略（隐式默认值） |

<details>
<summary><code>refs/notes/lamel</code> 数据结构示例（可选 <code>age</code> 加密前的 JSON）</summary>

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

## 安装

### 预编译二进制文件（推荐）

前往 [GitHub Releases](https://github.com/arcat0v0/lamel/releases) 下载对应操作系统与架构（`linux`、`darwin`、`windows`，支持 `amd64` / `arm64`）的压缩包，使用 `checksums.txt` 校验完整性，并将 `lamel`（Windows 为 `lamel.exe`）放入你的 `PATH` 路径中：

```bash
# 校验压缩包校验和（Linux / macOS）
sha256sum -c checksums.txt --ignore-missing
```

### 从源码构建

需要 **Go 1.26+**（纯 Go，零 CGO）以及在 `PATH` 中可用的 **Git**。

```bash
git clone https://github.com/arcat0v0/lamel.git
cd lamel
go install ./cmd/lamel
```

或者在本地构建独立的二进制文件：

```bash
CGO_ENABLED=0 go build -trimpath -o bin/lamel ./cmd/lamel
```

验证安装：

```bash
lamel version
```

---

## 快速开始

### 1. 安装全局 Coding Agent Hooks（每台机器仅需一次）

```bash
# 预览将要进行的更改，不实际写入文件
lamel setup --dry-run

# 为所有支持的 Agent 安装 Hook/扩展
lamel setup

# 或仅针对指定 Agent 安装
lamel setup --agent claude-code,codex-cli,opencode
```

### 2. 在 Git 仓库中启用 `lamel`（或设为本机全局默认开启）

```bash
# 在当前仓库启用
cd /path/to/your-repo
lamel init

# 或为本机所有 Git 仓库默认开启记录
lamel enable --global

# 单独关闭/重新开启某个仓库，或查看当前生效状态
lamel disable
lamel enable
lamel status
```

`lamel init` 会启用归属追踪（`git config lamel.enabled true`），为 `refs/notes/lamel` 和 `refs/notes/lamel-config` 配置 `remote.origin.fetch` refspec，并以非破坏方式链式挂载 `post-commit`、`post-rewrite` 与 `pre-push` Hook（保留已有 Hook、`core.hooksPath`、Husky 或 Lefthook 配置）。开启 `lamel enable --global` 后，尚未执行过 `lamel init` 的仓库会在首次 `lamel record` 时自动补齐默认 `.git/hooks`（若仓库自定义了工作区内的 `core.hooksPath` 如 `.husky`，则不会擅自改动并给出一次性提示）。

### 3. 正常编码提交并查看归属溯源

```bash
# 查看当前行级归属与叠层深度
lamel blame internal/auth/middleware.go

# 查看第 42 行（或区间 40:44 / 40-44）的完整时间顺序修改历史
lamel history internal/auth/middleware.go 42
```

`lamel blame` 输出示例：

```text
1   a1b2c3d4  ai:claude-code/claude-opus-4-6  1L  package auth
2   a1b2c3d4  ai:claude-code/claude-opus-4-6  1L
3   f9e8d7c6  ai:codex-cli/gpt-5.4            2L  func VerifyToken(tok string) error {
```

`lamel history` 输出示例：

```text
1  a1b2c3d4  ai:claude-code/claude-opus-4-6  internal/auth/middleware.go:3-3  Alice <alice@example.com>  2026-12-04T09:00:00Z  feat: add auth middleware
2  f9e8d7c6  ai:codex-cli/gpt-5.4            internal/auth/middleware.go:3-3  Alice <alice@example.com>  2026-12-04T09:15:00Z  fix: harden token validation
```

---

## 支持的 Agent

| 适配器 | 安装路径 | Hook / 扩展事件 |
| :--- | :--- | :--- |
| `claude-code` | `~/.claude/settings.json` | `PreToolUse`、`PostToolUse`（`Edit\|Write\|MultiEdit`） |
| `codex-cli` | `~/.codex/hooks.json` | `PreToolUse`、`PostToolUse`、`Stop` |
| `cursor` | `~/.cursor/hooks.json` | `afterFileEdit` |
| `gemini-cli` | `~/.gemini/settings.json` | `AfterTool`（`write_file\|replace`） |
| `antigravity` | `~/.gemini/config/hooks.json` | `PreToolUse`、`PostToolUse`（`write_file\|edit_file`） |
| `omp` | `~/.omp/agent/extensions/lamel.ts` | `tool_call`、`tool_result` |
| `pi` | `~/.pi/agent/extensions/lamel.ts` | `tool_call`、`tool_result` |
| `opencode` | `~/.config/opencode/plugins/lamel.js` | `tool.execute.before`、`tool.execute.after`（v1 与 v2） |
| `generic` | 手动 / 自定义 CLI | 显式 `lamel record` 参数或标准输入 JSON |

> **Codex CLI 说明**：新版 Codex CLI 在首次运行时会提示你信任 `~/.codex/hooks.json` 中新增的 Hook 命令。只需批准一次 `lamel` 的 Hook 条目，之后 Codex 便会自动执行它们。

---

## 使用指南

### Blame 与历史查询

```bash
# 查询指定版本的归属，或包含仅空白字符的变更
lamel blame path/to/file.go --rev HEAD~1
lamel blame path/to/file.go --no-ignore-ws

# 输出机器可读的 JSON（所有查询与管理命令均支持）
lamel blame path/to/file.go --json
lamel history path/to/file.go 10:25 --json
lamel history path/to/file.go 10-25 --rev main
```

### 手动 / 自定义记录（`generic` 适配器）

你可以在自定义脚本、编辑器中直接调用 `lamel record`，或用于显式标记人工编辑：

```bash
# 编辑前记录基线快照（可选）
lamel record --phase pre --file internal/service.go

# 将修改的行归属给指定的 AI Agent 与模型
lamel record --phase post \
  --kind ai \
  --agent my-agent \
  --model my-model \
  --file internal/service.go \
  --task-id PROJ-42 \
  --summary "refactor retry loop"

# 显式将修改的行归属为人工编辑
lamel record --phase post --kind human --file internal/service.go
```

### 同步 Notes

`pre-push` Hook 会自动执行 `lamel sync --best-effort`。你也可以随时手动同步：

```bash
lamel sync
lamel sync --remote upstream --best-effort
```

---

## 可选加密

对于希望 AI 归属元数据仅对团队内部可见的公开仓库或开源项目，`lamel` 原生支持 `age` 多接收方加密（`filippo.io/age`）。接收方公钥保存在隐藏引用 `refs/notes/lamel-config` 中（绝不会检出到工作区），解密时会自动识别明文与加密 Note，支持平滑迁移。

### 为仓库启用加密

```bash
# 生成本地 X25519 身份密钥（~/.config/lamel/identity.txt）并启用加密
lamel init --encrypt --generate-key

# 或使用指定的团队接收方公钥初始化
lamel init --encrypt --recipient age1... --recipient age1...
```

### 管理身份密钥与团队接收方

```bash
# 显式创建身份密钥文件（可选在当前仓库启用加密）
lamel keys init --label alice-laptop --encrypt

# 添加团队成员或 CI 公钥（除非指定 --no-reencrypt，否则会自动重新加密已有 Notes）
lamel keys add age1... --label bob-workstation

# 吊销某个接收方并对所有已有 Notes 执行密钥轮换
lamel keys remove age1...

# 移除最后一个接收方时关闭加密
lamel keys remove age1... --disable-encryption

# 查看当前加密模式、接收方列表及生效的本地身份密钥来源
lamel keys list
```

### 身份密钥解析顺序

解密 Notes 时，`lamel` 会按以下顺序加载私钥：

1. `LAMEL_AGE_KEY` 环境变量（推荐用于 CI Secret）
2. `LAMEL_AGE_KEY_FILE` 环境变量
3. `git config lamel.identityFile`
4. `~/.config/lamel/identity.txt`

私钥（`AGE-SECRET-KEY-...`）会自动从 `stdout` 与 `stderr` 中脱敏隐藏。

---

## CI PR 合并集成

当 PR 在远端通过 **Squash & Merge** 或 **Rebase & Merge** 合并时，Git 会在目标分支上生成新的提交 SHA。可在 CI 中运行 `lamel ci merge`，将 `base..head` 范围内的归属信息合成或重放到合并后的提交上，并推送 `refs/notes/lamel`：

```bash
# 先拉取提交历史与归属 Notes
git fetch origin refs/notes/lamel:refs/notes/lamel refs/notes/lamel-config:refs/notes/lamel-config || true

# 重新计算归属信息并推送到合并后的提交上
lamel ci merge \
  --base "$BASE_SHA" \
  --head "$PR_HEAD_SHA" \
  --merged "$MERGED_SHA" \
  --remote origin
```

- 在推送 Notes 前，可传入 `--no-push` 进行试运行验证。
- 若仓库启用了 `age` 加密，请通过 `LAMEL_AGE_KEY` Secret 环境变量注入 CI 接收方的私钥。

---

## CLI 参考

| 命令 | 说明 |
| :--- | :--- |
| `lamel setup [--agent <list>] [--bin <path>] [--dry-run] [--json]` | 为支持的 Coding Agent 安装或更新全局 Hook/插件 |
| `lamel init [--encrypt] [--generate-key] [--recipient <key>...] [--remote <name>] [--json]` | 在当前仓库启用 `lamel`、配置拉取 refspec 并链式挂载 Git Hooks |
| `lamel record [--adapter <name>] [--phase pre\|post] [--kind ...] [--agent ...] [--model ...] [--file <path>...]` | 捕获一次工作区编辑检查点 |
| `lamel blame <file> [--rev <ref>] [--no-ignore-ws] [--json]` | 查看当前行级归属与叠层数 |
| `lamel history <file> <line\|start:end\|start-end> [--rev <ref>] [--json]` | 按时间顺序查看完整的叠层修改历史 |
| `lamel sync [--remote <name>] [--best-effort] [--json]` | 拉取、确定性合并并推送归属与配置 Notes |
| `lamel keys <init\|add\|remove\|list> [flags]` | 管理本地 `age` 身份密钥与仓库接收方 |
| `lamel ci merge --base <sha> --head <sha> --merged <sha> [--remote <name>] [--no-push] [--json]` | 在远端 PR 执行 Squash/Rebase Merge 后重新计算并附加 Notes |
| `lamel version [--json]` | 输出 `lamel` 版本信息 |

---

## 开发与文档

- 架构与技术规范：[docs/architecture.md](docs/architecture.md)
- 版本管理与发布策略：[docs/versioning.md](docs/versioning.md)

```bash
go vet ./...
go test ./...
go build -o bin/lamel ./cmd/lamel
```

在启用了 CGO 的环境中，可使用 `go test -race ./...` 运行竞态检测。

---

## Star History

<a href="https://www.star-history.com/?repos=arcat0v0%2Flamel&type=date&legend=top-left">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=arcat0v0/lamel&type=date&theme=dark&legend=top-left" />
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=arcat0v0/lamel&type=date&legend=top-left" />
    <img alt="Star History Chart" src="https://api.star-history.com/svg?repos=arcat0v0/lamel&type=date&legend=top-left" />
  </picture>
</a>
