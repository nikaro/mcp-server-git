// Command git-mcp-server is an MCP server exposing git operations as tools.
//
// Unlike library-based servers, every operation shells out to the real git
// CLI, so local git configuration — commit.gpgsign, user.signingkey,
// gpg.format=ssh, tag.gpgsign, gpg.ssh.* — is honored exactly as it is on
// the command line. Signing is only overridden when a tool call passes an
// explicit sign=true/false.
//
// Setting GIT_MCP_READ_ONLY=true registers only read-only tools: the
// write-only tools are not exposed at all, and the mode-based tools
// (git_branch, git_remote, git_tag, git_stash, git_worktree, git_bisect)
// reject mutating modes.
//
// When the calling agent runs in a container that mounts the project under a
// different path (e.g. /workspace vs ~/Developer/myproject on the host),
// --bind /workspace:~/Developer/myproject (or GIT_MCP_BIND) translates tool
// input paths so the agent can always use its own view of the filesystem.
package main

import (
	"context"
	"flag"
	"log"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	serverName    = "git-mcp-server"
	serverVersion = "0.1.0"
)

func readOnly() *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{ReadOnlyHint: true}
}

func main() {
	bind := flag.String("bind", os.Getenv("GIT_MCP_BIND"),
		"translate agent paths to host paths, comma-separated mounts: "+
			"/container/path[:/host/path][,...]; the host side defaults to the "+
			"work-tree root of the current directory")
	flag.Parse()
	if err := setBind(*bind); err != nil {
		log.Fatal(err)
	}

	server := mcp.NewServer(&mcp.Implementation{
		Name:    serverName,
		Version: serverVersion,
	}, serverOptions())

	// Read-only tools.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_status",
		Description: "Show the working tree status (human readable) of the repository at path.",
		Annotations: readOnly(),
	}, gitStatus)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_log",
		Description: "Show commit history. maxCount caps entries (default 50), revision optionally limits the range (e.g. HEAD~10..HEAD).",
		Annotations: readOnly(),
	}, gitLog)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_diff",
		Description: "Show a diff. No target: unstaged working-tree changes; target only: working tree vs that commit; source+target: source..target range. staged=true diffs the index, paths limits to files, nameOnly/stat change the format, includeUntracked appends untracked files, contextLines sets -u (default 3).",
		Annotations: readOnly(),
	}, gitDiff)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_show",
		Description: "Show a commit (default HEAD). statOnly=true limits output to the diffstat.",
		Annotations: readOnly(),
	}, gitShow)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_blame",
		Description: "Line-by-line authorship of a file (parsed porcelain output). startLine/endLine limit the range, ignoreWhitespace passes -w.",
		Annotations: readOnly(),
	}, gitBlame)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_reflog",
		Description: "Show HEAD reflog entries (default 20).",
		Annotations: readOnly(),
	}, gitReflog)

	// Mode-based manage tools: always registered, but when GIT_MCP_READ_ONLY
	// is set their handlers reject every mutating mode.
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_branch",
		Description: "Manage branches. mode=list (default, structured list with current/commitHash/upstream; all/remote/limit filter it) | create (branchName, startPoint, force; does NOT switch HEAD — use git_checkout with createBranch=true for branch+switch; response reports currentBranch and the new branch's commitHash) | delete (branchName, force) | rename (branchName=old or current, newBranchName, force) | show-current. Only read-only modes when GIT_MCP_READ_ONLY is set.",
	}, gitBranch)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_remote",
		Description: "Manage remotes. mode=list (default) | add (name, url) | remove (name) | rename (name, newName) | get-url (name) | set-url (name, url). Only read-only modes when GIT_MCP_READ_ONLY is set.",
	}, gitRemote)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_tag",
		Description: "Tags: mode=list (limit caps entries) | create (tagName, commit, annotated, message, force; annotated/sign=true require message; sign=nil lets tag.gpgsign config decide, false forces unsigned) | delete (tagName) | verify (tagName). Only read-only modes when GIT_MCP_READ_ONLY is set.",
	}, gitTag)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_stash",
		Description: "Stash operations: mode=list|push|pop|apply|drop|clear. push takes message/includeUntracked/keepIndex/files; pop/apply/drop take stashRef (e.g. stash@{1}); list takes limit. Only read-only mode when GIT_MCP_READ_ONLY is set.",
	}, gitStash)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_worktree",
		Description: `Manage linked worktrees under .worktrees/ inside the repository (excluded from status, visible to the caller). mode=list (default, structured; paths relative to the repo root) | add (name required; branch checks out an existing branch, newBranch creates a branch (default name) optionally from startPoint) | remove (name, force=true for dirty/locked) | prune (stale entries). Only read-only mode when GIT_MCP_READ_ONLY is set.`,
	}, gitWorktree)
	mcp.AddTool(server, &mcp.Tool{
		Name:        "git_bisect",
		Description: `Bisect a regression. mode=start (optionally mark bad=<rev> (default HEAD) and good=<rev>; git checks out the first candidate once both endpoints are marked) | good | bad | skip (mark rev, default HEAD, after testing it) | log | reset (end the session, back to the original branch). Test each checked-out state, mark it, repeat until the result names the first bad commit. Only log is read-only when GIT_MCP_READ_ONLY is set.`,
	}, gitBisect)

	if !readOnlyMode() {
		// Write-only tools: not registered at all in read-only mode.
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_init",
			Description: `Initialize a new repository at path (bare=true for a bare repo). Destinations must stay inside the visible mounts (GIT_MCP_BIND) and inside GIT_MCP_ALLOWED_ROOTS when set, so the caller can see and reach what it creates.`,
		}, gitInit)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_clone",
			Description: `Clone url into path (the destination directory, created by the command). bare=true for a bare repo, depth for a shallow clone, branch to check out that branch instead of the remote HEAD. Destinations must stay inside the visible mounts (GIT_MCP_BIND) and inside GIT_MCP_ALLOWED_ROOTS when set, so the caller can see and reach what it clones.`,
		}, gitClone)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_add",
			Description: "Stage files (repo-relative paths) or everything (all=true). Returns the short status afterwards.",
		}, gitAdd)
		mcp.AddTool(server, &mcp.Tool{
			Name: "git_commit",
			Description: `Create a commit from staged changes (or filesToStage, staged atomically first).
Signing: by default NO signing flag is passed, so git's own config decides (commit.gpgsign, user.signingkey, gpg.format — exactly like the git CLI). Pass sign=true to force --gpg-sign or sign=false to force --no-gpg-sign for this commit only. The result reports whether the commit actually ended up signed (signed, signatureStatus from git's %G?).`,
		}, gitCommit)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_checkout",
			Description: "Checkout a branch/commit/tag (target), createBranch=true makes it 'git checkout -b' (track=true sets up upstream), force=true discards local changes, or pass paths to restore specific files.",
		}, gitCheckout)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_merge",
			Description: `Merge a branch. abort=true runs 'git merge --abort'. On conflicts the result has success=false, conflicts=true and the conflicted file list (not an error). Merge commits follow the same signing policy as git_commit (config by default, sign= overrides).`,
		}, gitMerge)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_rebase",
			Description: `Rebase the current branch onto target (e.g. main or origin/main); onto rebases --onto a different base. On conflicts the result has success=false, conflicts=true and the conflicted file list (not an error). abort=true runs 'git rebase --abort'; continue=true resumes once resolved conflicts are staged.`,
		}, gitRebase)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_revert",
			Description: `Revert commits (commits: SHAs or ranges like HEAD~2..HEAD) by creating inverse commits. mainline is the parent number git requires when reverting a merge commit, noCommit stages the result without committing, abort/continue manage an in-progress revert. On conflicts the result has success=false, conflicts=true and the conflicted file list (not an error).`,
		}, gitRevert)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_cherry_pick",
			Description: `Cherry-pick commits onto the current branch (commits: SHAs or ranges). recordOrigin adds the upstream SHA as a '(cherry picked from commit ...)' line (-x), noCommit stages the result without committing, abort/continue manage an in-progress pick. On conflicts the result has success=false, conflicts=true and the conflicted file list (not an error).`,
		}, gitCherryPick)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_reset",
			Description: "Reset the index/working tree: mode is soft|mixed|hard|merge|keep, target defaults to HEAD.",
		}, gitReset)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_push",
			Description: "Push to a remote (default origin). Supports branch/remoteBranch refspecs, force, forceWithLease, setUpstream, tags, delete and dryRun. Reports pushed and rejected refs.",
		}, gitPush)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_pull",
			Description: "Pull from a remote (default origin), optionally a branch, optionally with rebase=true.",
		}, gitPull)
		mcp.AddTool(server, &mcp.Tool{
			Name:        "git_fetch",
			Description: "Fetch from a remote (or all=true), optionally with prune=true.",
		}, gitFetch)
	}

	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		log.Printf("server error: %v", err)
		os.Exit(1)
	}
}
