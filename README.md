# git-mcp-server

An MCP (Model Context Protocol) server that exposes git operations as tools,
written in Go on the official
[MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk).

## Description

`git-mcp-server` lets MCP clients (Claude Desktop, pi, and others) read and
modify git repositories through a curated set of tools. Every operation shells
out to the real `git` CLI rather than a git library, so the repository behaves
exactly as it does on the command line — including commit and tag signing, which
follows your local git configuration (`commit.gpgsign`, `user.signingkey`,
`gpg.format`, `gpg.ssh.*`, `tag.gpgsign`).

## Features

- 19 tools covering status, log, diff, show, blame, reflog,
  branch/remote/tag/stash management, checkout, add, commit, merge, reset,
  fetch, pull, push, init
- Commit/merge/tag signing honors git config by default; each tool accepts an
  optional `sign` flag to override per call, and results report the actual
  signature status
- Structured JSON results (e.g. blame lines, merge conflicts, push rejections)
  alongside raw git output where useful
- Safety: arguments are passed as a real argv (no shell), `--` separates file
  lists, and positional values starting with `-` are rejected
- Optional repository confinement via an allow-list of root directories

## Prerequisites

- Go >= 1.26 (to build)
- `git` on `PATH` at runtime
- For signed commits/tags: a configured signing key (GPG or SSH) reachable
  through the environment (`GNUPGHOME`, `SSH_AUTH_SOCK`, ...)

## Installation

```bash
git clone <this-repo-url> git-mcp-server
cd git-mcp-server
go build -o git-mcp-server .
```

## Usage

The server speaks MCP over stdio:

```bash
./git-mcp-server
```

Register it in your MCP client, for example:

```json
{
  "mcpServers": {
    "git": {
      "command": "/path/to/git-mcp-server",
      "env": {
        "GIT_MCP_ALLOWED_ROOTS": "/home/me/projects"
      }
    }
  }
}
```

### Tools

One tool per git subcommand; operations within a subcommand are selected with a
`mode` parameter.

- **Read**: `git_status`, `git_log`, `git_diff`
  (`target`/`source`/`staged`/`paths`/`nameOnly`/`stat`/`includeUntracked`/`contextLines`),
  `git_show`, `git_blame` (`file`, `startLine`/`endLine`, `ignoreWhitespace`),
  `git_reflog`
- **Manage**: `git_branch` (mode=list|create|delete|rename|show-current),
  `git_remote` (list|add|remove|rename|get-url|set-url), `git_tag`
  (list|create|delete|verify), `git_stash` (list|push|pop|apply|drop|clear),
  `git_worktree` (list|add|remove|prune; managed .worktrees/ layout),
  `git_bisect` (start|good|bad|skip|log|reset)
- **Write**: `git_init`, `git_clone` (`url`, `bare`, `depth`, `branch`),
  `git_add`, `git_commit` (`message`, `sign`, `amend`, `allowEmpty`, `noVerify`,
  `authorName`/`authorEmail`, `filesToStage`), `git_checkout` (`target`,
  `createBranch`, `track`, `force`, `paths`), `git_merge` (`branch`, `abort`,
  `noFastForward`, `squash`, `strategy`, `message`, `sign`), `git_rebase`
  (`target`, `onto`, `abort`, `continue`), `git_revert` (`commits`, `mainline`,
  `noCommit`, `abort`, `continue`), `git_cherry_pick` (`commits`,
  `recordOrigin`, `noCommit`, `abort`, `continue`), `git_reset`
  (`mode`=soft|mixed|hard|merge|keep, `target`), `git_push`, `git_pull`,
  `git_fetch`

All tools take a `path` pointing anywhere inside the repository (it is resolved
to the work-tree root).

## Configuration

| Variable                | Description                                                                                                                                                                                                                  | Default                   |
| ----------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------- |
| `GIT_MCP_ALLOWED_ROOTS` | `os.PathListSeparator`-separated allow-list of repository roots; when set, any repo outside it is rejected, as is any `git_init`/`git_clone` destination outside it                                                          | unset (all repos allowed) |
| `GIT_MCP_READ_ONLY`     | `true`/`1`/`yes`: expose only read-only tools. Write-only tools (`git_commit`, `git_push`, ...) are not registered, and the mode-based tools reject mutating modes                                                           | unset (all tools)         |
| `GIT_MCP_BIND`          | `--bind` flag equivalent: `/container/path[:/host/path]` path translation, see [Path binding](#path-binding). When set, `git_init`/`git_clone` destinations must land inside a mount so the caller can reach what it created | unset (no translation)    |

The server inherits the process environment, so agent sockets and GPG home
directories are passed through to git.

### Path binding

When the calling agent runs in a container that mounts the project under a
different path than the host (where this server executes), set a binding so
every tool input path is translated transparently — no per-tool instructions to
the agent needed:

```json
{
  "mcpServers": {
    "git": {
      "command": "/path/to/git-mcp-server",
      "args": ["--bind", "/workspace:~/Developer/myproject"],
      "env": { "GIT_MCP_ALLOWED_ROOTS": "/home/me" }
    }
  }
}
```

The value is a comma-separated list of mounts, each
`/container/path[:/host/path]` (also via the `GIT_MCP_BIND` variable), so
several mounted repositories can share one server:

```bash
git-mcp-server --bind "/workspace:~/Developer/myproject,/other-mnt:~/work/other"
```

The container side is the path space the agent sees and must be absolute; `~`
expands to the home directory on both sides. When the host side is omitted, it
defaults to the work-tree root of the server's working directory — start the
server from the repository and `--bind /workspace` is enough. Paths outside
every bound mount pass through unchanged, so host-side paths keep working too.
When a binding is active, the server announces the translation (naming only
agent-side mount points) in its MCP `instructions` so the agent knows to just
use its own paths. `GIT_MCP_ALLOWED_ROOTS` is applied _after_ translation, i.e.
it lists host-side roots.

## Testing

```bash
go test ./...
```

The test suite covers commit signing behavior against git config, branch modes,
stash, blame, merge-conflict reporting, push to a local bare remote, and
flag-injection rejection.

## Contributing

Open an issue or a pull request. Keep changes small, run `go vet ./...` and
`go test ./...` before submitting.
