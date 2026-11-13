package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// setupRepo creates a temp repo with one committed file and returns its path.
func setupRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	ctx := context.Background()
	if _, err := runGit(ctx, dir, "init", "-b", "main"); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"user.name", "Test"}, {"user.email", "test@example.com"}} {
		if _, err := runGit(ctx, dir, "config", kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, "add", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, "commit", "-m", "initial"); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestCommitHonorsGitConfig is the core regression test: with
// commit.gpgsign=true in the repo config, git_commit must go through git's
// signing path (and fail here, no key) rather than silently writing an
// unsigned commit the way library-based servers do.
func TestCommitHonorsGitConfig(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// gpgsign on, bogus key: plain call must fail (config honored), and the
	// explicit sign=false override must succeed and report unsigned.
	if _, err := runGit(ctx, dir, "config", "commit.gpgsign", "true"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, dir, "config", "user.signingkey", "0xDEADBEEF"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := commitIn{Path: dir, Message: "second", FilesToStage: []string{"b.txt"}}
	if _, _, err := gitCommit(ctx, nil, in); err == nil {
		t.Fatal("commit with commit.gpgsign=true and no usable key must fail, proving git config is honored")
	}
	falseVal := false
	in.Sign = &falseVal
	_, out, err := gitCommit(ctx, nil, in)
	if err != nil {
		t.Fatalf("sign=false override should bypass signing: %v", err)
	}
	if out.Signed || out.SignatureStatus != "N" {
		t.Fatalf("expected unsigned commit, got signed=%v status=%q", out.Signed, out.SignatureStatus)
	}

	// Without the config, a plain commit is unsigned and succeeds.
	if _, err := runGit(ctx, dir, "config", "--unset", "commit.gpgsign"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "c.txt"), []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, out, err = gitCommit(ctx, nil, commitIn{Path: dir, Message: "third", FilesToStage: []string{"c.txt"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Signed {
		t.Fatal("expected unsigned commit without gpgsign config")
	}
	if out.Commit == "" {
		t.Fatal("expected commit hash")
	}
}

func TestStashBlameMergePush(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// stash push/list/pop
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\nTWO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitStash(ctx, nil, stashIn{Path: dir, Mode: "push", Message: "wip"}); err != nil {
		t.Fatal(err)
	}
	_, list, err := gitStash(ctx, nil, stashIn{Path: dir, Mode: "list"})
	if err != nil || len(list.Entries) != 1 || !strings.Contains(list.Entries[0], "wip") {
		t.Fatalf("stash list: %+v err=%v", list, err)
	}
	if _, _, err := gitStash(ctx, nil, stashIn{Path: dir, Mode: "pop"}); err != nil {
		t.Fatal(err)
	}

	// blame
	_, blame, err := gitBlame(ctx, nil, blameIn{Path: dir, File: "a.txt"})
	if err != nil || len(blame.Lines) != 2 || blame.Lines[0].Author != "Test" {
		t.Fatalf("blame: %+v err=%v", blame, err)
	}

	// merge conflict surfaces as a structured result, not an error
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "side", CreateBranch: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("side\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "side", FilesToStage: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "main2", FilesToStage: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	_, merge, err := gitMerge(ctx, nil, mergeIn{Path: dir, Branch: "side"})
	if err != nil {
		t.Fatalf("conflicted merge must not be an error: %v", err)
	}
	if merge.Success || !merge.Conflicts || len(merge.ConflictedFiles) != 1 {
		t.Fatalf("merge: %+v", merge)
	}
	if _, _, err := gitMerge(ctx, nil, mergeIn{Path: dir, Abort: true}); err != nil {
		t.Fatal(err)
	}

	// push to a local bare remote
	bare := filepath.Join(t.TempDir(), "remote.git")
	if _, err := runGit(ctx, ".", "init", "--bare", bare); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitRemote(ctx, nil, remoteIn{Path: dir, Mode: "add", Name: "origin", URL: bare}); err != nil {
		t.Fatal(err)
	}
	_, push, err := gitPush(ctx, nil, pushIn{Path: dir, Branch: "main", SetUpstream: true})
	if err != nil || !push.Success {
		t.Fatalf("push: %+v err=%v", push, err)
	}
}

func TestClone(t *testing.T) {
	src := setupRepo(t)
	ctx := context.Background()

	dst := filepath.Join(t.TempDir(), "clone")
	if _, _, err := gitClone(ctx, nil, cloneIn{Path: dst, URL: src}); err != nil {
		t.Fatal(err)
	}
	if log, err := runGit(ctx, dst, "log", "--oneline"); err != nil || !strings.Contains(log, "initial") {
		t.Fatalf("cloned log: %q err=%v", log, err)
	}

	bare := filepath.Join(t.TempDir(), "bare.git")
	if _, _, err := gitClone(ctx, nil, cloneIn{Path: bare, URL: src, Bare: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, bare, "rev-parse", "HEAD"); err != nil {
		t.Fatal(err)
	}
}

func TestRebase(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// Diverge main and side with a conflicting edit to the same line.
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "side", CreateBranch: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("side\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "side", FilesToStage: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("main\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "main2", FilesToStage: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}

	// Conflicted rebase surfaces as a structured result, not an error.
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "side"}); err != nil {
		t.Fatal(err)
	}
	_, rebase, err := gitRebase(ctx, nil, rebaseIn{Path: dir, Target: "main"})
	if err != nil {
		t.Fatalf("conflicted rebase must not be an error: %v", err)
	}
	if rebase.Success || !rebase.Conflicts || len(rebase.ConflictedFiles) != 1 {
		t.Fatalf("rebase: %+v", rebase)
	}

	// Abort resets the branch to its pre-rebase state.
	if _, _, err := gitRebase(ctx, nil, rebaseIn{Path: dir, Abort: true}); err != nil {
		t.Fatal(err)
	}
	status, err := runGit(ctx, dir, "status", "--porcelain")
	if err != nil || status != "" {
		t.Fatalf("post-abort status: %q err=%v", status, err)
	}

	// Resume flow: rebase again, stage the resolved file, then continue=true.
	if _, _, err := gitRebase(ctx, nil, rebaseIn{Path: dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("resolved\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitAdd(ctx, nil, addIn{Path: dir, Files: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitRebase(ctx, nil, rebaseIn{Path: dir, Continue: true}); err != nil {
		t.Fatal(err)
	}
	log, err := runGit(ctx, dir, "log", "--oneline")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "main2") || !strings.Contains(log, "side") {
		t.Fatalf("expected side replayed on main: %s", log)
	}
}

func TestRevert(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// Two successive edits of the same line: reverting the first conflicts.
	for _, e := range [][2]string{{"one\nTWO\n", "edit1"}, {"one\nTHREE\n", "edit2"}} {
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(e[0]), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: e[1], FilesToStage: []string{"a.txt"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, out, err := gitRevert(ctx, nil, revertIn{Path: dir, Commits: []string{"HEAD~1"}})
	if err != nil {
		t.Fatalf("conflicted revert must not be an error: %v", err)
	}
	if out.Success || !out.Conflicts || len(out.ConflictedFiles) != 1 {
		t.Fatalf("revert: %+v", out)
	}
	if _, _, err := gitRevert(ctx, nil, revertIn{Path: dir, Abort: true}); err != nil {
		t.Fatal(err)
	}

	// Reverting the latest change applies cleanly.
	_, out, err = gitRevert(ctx, nil, revertIn{Path: dir, Commits: []string{"HEAD"}})
	if err != nil || !out.Success {
		t.Fatalf("revert: %+v err=%v", out, err)
	}
	if content, err := os.ReadFile(filepath.Join(dir, "a.txt")); err != nil || string(content) != "one\nTWO\n" {
		t.Fatalf("reverted content: %q err=%v", content, err)
	}
}

func TestCherryPick(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// Commit on side, then pick it onto main with origin recorded.
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "side", CreateBranch: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("picked\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "side commit", FilesToStage: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	sha, err := runGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	_, out, err := gitCherryPick(ctx, nil, cherryPickIn{Path: dir, Commits: []string{strings.TrimSpace(sha)}, RecordOrigin: true})
	if err != nil || !out.Success {
		t.Fatalf("cherry-pick: %+v err=%v", out, err)
	}
	if msg, err := runGit(ctx, dir, "log", "-1", "--format=%B"); err != nil ||
		!strings.Contains(msg, "side commit") || !strings.Contains(msg, "cherry picked from commit") {
		t.Fatalf("picked message: %q err=%v", msg, err)
	}
}

func TestDestinationChecks(t *testing.T) {
	ctx := context.Background()

	// Unrestricted: any destination works.
	if _, _, err := gitInit(ctx, nil, initIn{Path: filepath.Join(t.TempDir(), "r")}); err != nil {
		t.Fatal(err)
	}
	// GIT_MCP_ALLOWED_ROOTS constrains init and clone destinations. The
	// source repo is valid so a rejection can only come from the check.
	root := t.TempDir()
	src := setupRepo(t)
	t.Setenv("GIT_MCP_ALLOWED_ROOTS", root)
	if _, _, err := gitInit(ctx, nil, initIn{Path: filepath.Join(t.TempDir(), "r")}); err == nil {
		t.Fatal("init outside GIT_MCP_ALLOWED_ROOTS must fail")
	}
	if _, _, err := gitInit(ctx, nil, initIn{Path: filepath.Join(root, "r")}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitClone(ctx, nil, cloneIn{Path: filepath.Join(t.TempDir(), "c"), URL: src}); err == nil {
		t.Fatal("clone outside GIT_MCP_ALLOWED_ROOTS must fail")
	}
	// Bind mounts make invisible destinations fail, visible ones pass.
	t.Setenv("GIT_MCP_ALLOWED_ROOTS", "")
	repo := setupRepo(t)
	withBind(t, "/workspace-mnt:"+repo)
	if _, _, err := gitClone(ctx, nil, cloneIn{Path: filepath.Join(t.TempDir(), "c"), URL: repo}); err == nil {
		t.Fatal("clone outside the visible mounts must fail")
	}
	if _, _, err := gitClone(ctx, nil, cloneIn{Path: filepath.Join(repo, "c"), URL: src}); err != nil {
		t.Fatal(err)
	}
}

func TestWorktree(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// add: default creates a branch named after the worktree at HEAD.
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "add", Name: "wt1"}); err != nil {
		t.Fatal(err)
	}
	_, list, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "list"})
	if err != nil || len(list.Worktrees) != 2 {
		t.Fatalf("list: %+v err=%v", list, err)
	}
	if list.Worktrees[0].Path != "." || list.Worktrees[0].Branch != "main" {
		t.Fatalf("main entry: %+v", list.Worktrees[0])
	}
	if list.Worktrees[1].Path != filepath.Join(".worktrees", "wt1") || list.Worktrees[1].Branch != "wt1" {
		t.Fatalf("wt1 entry: %+v", list.Worktrees[1])
	}

	// Work in the linked worktree with the normal tools, using the path as
	// the caller sees it (relative to the repo root).
	wt := filepath.Join(dir, ".worktrees", "wt1")
	if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("wt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: wt, Message: "from wt", FilesToStage: []string{"a.txt"}}); err != nil {
		t.Fatal(err)
	}
	// The linked worktree must be invisible in the main work tree's status.
	status, err := runGit(ctx, dir, "status", "--porcelain")
	if err != nil || status != "" {
		t.Fatalf("main status: %q err=%v", status, err)
	}

	// add an existing branch (side == main; not checked out anywhere).
	if _, err := runGit(ctx, dir, "branch", "side"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "add", Name: "wt2", Branch: "side"}); err != nil {
		t.Fatal(err)
	}
	_, list, err = gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "list"})
	if err != nil || len(list.Worktrees) != 3 || list.Worktrees[2].Branch != "side" {
		t.Fatalf("list after side add: %+v err=%v", list, err)
	}
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "remove", Name: "wt2"}); err != nil {
		t.Fatal(err)
	}
	_, list, err = gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "list"})
	if err != nil || len(list.Worktrees) != 2 {
		t.Fatalf("list after remove: %+v err=%v", list, err)
	}

	// The .worktrees/ layout is enforced: no escaping the directory.
	for _, bad := range []string{"../escape", "sub/x", "..", "."} {
		if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "add", Name: bad}); err == nil {
			t.Fatalf("name %q must be rejected", bad)
		}
	}
	// remove of a dirty worktree is refused without force, prune is a no-op.
	if err := os.WriteFile(filepath.Join(wt, "a.txt"), []byte("dirty\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "remove", Name: "wt1"}); err == nil {
		t.Fatal("remove of dirty worktree must be refused")
	}
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "remove", Name: "wt1", Force: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "prune"}); err != nil {
		t.Fatal(err)
	}
}

func TestBisect(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	// Three more commits; the middle one breaks a.txt ("BROKEN" marker).
	edits := [][2]string{{"one\nTWO\n", "c1"}, {"one\nBROKEN\n", "c2"}, {"one\nFOUR\n", "c3"}}
	for _, e := range edits {
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte(e[0]), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: e[1], FilesToStage: []string{"a.txt"}}); err != nil {
			t.Fatal(err)
		}
	}

	// start: HEAD is bad, the initial commit good. git checks out the first
	// candidate; the caller tests each checked-out state and marks it until
	// git names the first bad commit.
	_, res, err := gitBisect(ctx, nil, bisectIn{Path: dir, Mode: "start", Bad: "HEAD", Good: "HEAD~3"})
	if err != nil {
		t.Fatal(err)
	}
	for step := 0; step < 5 && !strings.Contains(res.Output, "first bad commit"); step++ {
		content, err := runGit(ctx, dir, "show", "HEAD:a.txt")
		if err != nil {
			t.Fatal(err)
		}
		mark := "good"
		if strings.Contains(content, "BROKEN") {
			mark = "bad"
		}
		if _, res, err = gitBisect(ctx, nil, bisectIn{Path: dir, Mode: mark}); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(res.Output, "first bad commit") || !strings.Contains(res.Output, "c2") {
		t.Fatalf("bisect result: %q", res.Output)
	}

	// reset ends the session and returns to main.
	if _, _, err := gitBisect(ctx, nil, bisectIn{Path: dir, Mode: "reset"}); err != nil {
		t.Fatal(err)
	}
	if branch, err := runGit(ctx, dir, "symbolic-ref", "--short", "HEAD"); err != nil || strings.TrimSpace(branch) != "main" {
		t.Fatalf("post-reset branch: %q err=%v", branch, err)
	}
	if out, err := bisectRun(ctx, dir, "bisect", "log"); err == nil {
		t.Fatalf("bisect log after reset must fail, got %q", out)
	}
}

func TestBranchModes(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()

	_, created, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "create", BranchName: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	if created.CurrentBranch != "main" {
		t.Fatalf("create must not switch HEAD, current=%q", created.CurrentBranch)
	}
	if len(created.Branches) != 1 || created.Branches[0].Name != "feature" || created.Branches[0].Current || created.Branches[0].CommitHash == "" {
		t.Fatalf("create response: %+v", created)
	}
	_, list, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "list"})
	if err != nil || len(list.Branches) != 2 {
		t.Fatalf("branch list: %+v err=%v", list, err)
	}
	var feat *branchInfo
	for i, b := range list.Branches {
		if b.Name == "feature" {
			feat = &list.Branches[i]
		}
		if b.Name == "main" && !b.Current {
			t.Fatal("main should be marked current")
		}
	}
	if feat == nil || feat.CommitHash == "" {
		t.Fatalf("feature branch missing hash: %+v", list.Branches)
	}
	if _, cur, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "show-current"}); err != nil || cur.CurrentBranch != "main" {
		t.Fatalf("show-current: %q err=%v", cur.CurrentBranch, err)
	}
	if _, _, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "rename", BranchName: "feature", NewBranchName: "feat2"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "delete", BranchName: "feat2", Force: true}); err != nil {
		t.Fatal(err)
	}
	_, list, _ = gitBranch(ctx, nil, branchIn{Path: dir, Mode: "list"})
	if len(list.Branches) != 1 {
		t.Fatalf("after delete: %+v", list.Branches)
	}
}

func TestReadOnlyMode(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()
	t.Setenv("GIT_MCP_READ_ONLY", "true")

	// Read modes still work.
	if _, _, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "list"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitStash(ctx, nil, stashIn{Path: dir, Mode: "list"}); err != nil {
		t.Fatal(err)
	}
	// Mutating modes are rejected.
	if _, _, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "create", BranchName: "x"}); err == nil {
		t.Fatal("branch create must be rejected in read-only mode")
	}
	if _, _, err := gitStash(ctx, nil, stashIn{Path: dir, Mode: "push"}); err == nil {
		t.Fatal("stash push must be rejected in read-only mode")
	}
	if _, _, err := gitRemote(ctx, nil, remoteIn{Path: dir, Mode: "add", Name: "o", URL: "u"}); err == nil {
		t.Fatal("remote add must be rejected in read-only mode")
	}
	if _, _, err := gitTag(ctx, nil, tagIn{Path: dir, Mode: "create", TagName: "v1"}); err == nil {
		t.Fatal("tag create must be rejected in read-only mode")
	}
	if _, _, err := gitBranch(ctx, nil, branchIn{Path: dir, Mode: "show-current"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitWorktree(ctx, nil, worktreeIn{Path: dir, Mode: "add", Name: "x"}); err == nil {
		t.Fatal("worktree add must be rejected in read-only mode")
	}
	if _, _, err := gitBisect(ctx, nil, bisectIn{Path: dir, Mode: "start"}); err == nil {
		t.Fatal("bisect start must be rejected in read-only mode")
	}
}

func TestFlagInjectionRejected(t *testing.T) {
	dir := setupRepo(t)
	if _, _, err := gitCheckout(context.Background(), nil, checkoutIn{Path: dir, Target: "--upload-pack=x"}); err == nil {
		t.Fatal("branch starting with '-' must be rejected")
	}
	if _, _, err := gitAdd(context.Background(), nil, addIn{Path: dir, Files: []string{"--evil"}}); err == nil {
		t.Fatal("file starting with '-' must be rejected")
	}
	if _, _, err := gitClone(context.Background(), nil, cloneIn{Path: filepath.Join(t.TempDir(), "c"), URL: "--upload-pack=x"}); err == nil {
		t.Fatal("url starting with '-' must be rejected")
	}
}

// withBind installs a bind mapping and restores the unset state afterwards.
func withBind(t *testing.T, spec string) {
	t.Helper()
	if err := setBind(spec); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { binds = nil })
}

func TestBindTranslatesContainerPaths(t *testing.T) {
	repo := setupRepo(t)
	ctx := context.Background()
	withBind(t, "/workspace-mnt:"+repo)

	// Multiple mounts: a comma-separated spec registers each mount point,
	// all mapping onto the same work tree here.
	withBind(t, "/second-mnt:"+repo+",/third-mnt:"+repo)
	if _, _, err := gitStatus(ctx, nil, statusIn{Path: "/second-mnt"}); err != nil {
		t.Fatalf("status via second mount: %v", err)
	}
	if got := translatePath("/third-mnt/x"); got != filepath.Join(repo, "x") {
		t.Fatalf("third mount: got %q", got)
	}

	// The whole flow: a path under the agent's mount resolves, maps onto the
	// host work tree and succeeds without the mount existing locally.
	if err := os.Mkdir(filepath.Join(repo, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitStatus(ctx, nil, statusIn{Path: "/workspace-mnt/sub"}); err != nil {
		t.Fatalf("status via bound container path: %v", err)
	}
	if _, _, err := gitStatus(ctx, nil, statusIn{Path: "/workspace-mnt"}); err != nil {
		t.Fatalf("status via mount root: %v", err)
	}
	// Prefix boundaries: a sibling directory name must not be swallowed.
	if got := translatePath("/workspace-mntfoo"); got != "/workspace-mntfoo" {
		t.Fatalf("prefix confusion: got %q", got)
	}
	// Paths outside the mount pass through untouched.
	if got := translatePath("/opt/other"); got != "/opt/other" {
		t.Fatalf("passthrough: got %q", got)
	}
}

func TestBindDefaultHostSide(t *testing.T) {
	repo := setupRepo(t)
	t.Chdir(repo)
	withBind(t, "/workspace-mnt")

	if len(binds) != 1 {
		t.Fatalf("expected one mount, got %d", len(binds))
	}
	// rev-parse may report the symlink-resolved form, compare canonical.
	want, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	got, err := filepath.EvalSymlinks(binds[0].to)
	if err != nil {
		t.Fatalf("default host side %q: %v", binds[0].to, err)
	}
	if got != want {
		t.Fatalf("default host side = %q, want %q", got, want)
	}
}

func TestBindInvalidSpec(t *testing.T) {
	for _, spec := range []string{"relative/path:/tmp", ":/tmp", ":"} {
		if err := setBind(spec); err == nil {
			t.Fatalf("setBind(%q) must fail", spec)
		}
	}
}

func TestBindServerInstructions(t *testing.T) {
	// Without mounts, no instructions are advertised.
	opts := serverOptions()
	if opts != nil && opts.Instructions != "" {
		t.Fatalf("no mounts configured, got instructions %q", opts.Instructions)
	}

	repo := setupRepo(t)
	withBind(t, "/workspace-mnt:"+repo+",/second-mnt:"+repo)
	in := serverOptions().Instructions
	if !strings.Contains(in, "/workspace-mnt") || !strings.Contains(in, "/second-mnt") {
		t.Fatalf("instructions must name the agent-side mounts: %q", in)
	}
	// The instructions reach the agent's context: host-side paths must stay out.
	if strings.Contains(in, repo) {
		t.Fatalf("instructions must not expose host-side paths: %q", in)
	}
}

// TestTagMergePullNoEditor: git tag -a/-s without -m, a non-fast-forward git
// merge and a non-fast-forward git pull all prompt for a message in an
// editor; without a TTY that blocks or fails. The server must no-op the
// editor (core.editor=true, like the sequencer tools) so git falls back to
// its default message, and annotated/sign tag creation must require a
// message up front.
func TestTagMergePullNoEditor(t *testing.T) {
	dir := setupRepo(t)
	ctx := context.Background()
	// A repo-level editor that fails if git ever launches it; the server's
	// core.editor=true must override it for every command below.
	if _, err := runGit(ctx, dir, "config", "core.editor", "false"); err != nil {
		t.Fatal(err)
	}

	_, _, err := gitTag(ctx, nil, tagIn{Path: dir, Mode: "create", TagName: "v1", Annotated: true})
	if err == nil || !strings.Contains(err.Error(), "message is required") {
		t.Fatalf("annotated create without a message must fail fast, got %v", err)
	}
	if _, _, err := gitTag(ctx, nil, tagIn{Path: dir, Mode: "create", TagName: "v1", Annotated: true, Message: "release v1"}); err != nil {
		t.Fatalf("annotated create with a message must not open an editor: %v", err)
	}
	out, err := runGit(ctx, dir, "tag", "-l", "--format=%(objecttype) %(subject)", "v1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "tag release v1") {
		t.Fatalf("expected annotated tag object with message, got %q", out)
	}

	// Diverge main and side so merging cannot fast-forward; without -m git
	// would launch the (failing) editor.
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "side", CreateBranch: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s.txt"), []byte("s\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "side", FilesToStage: []string{"s.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCheckout(ctx, nil, checkoutIn{Path: dir, Target: "main"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "m.txt"), []byte("m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "main2", FilesToStage: []string{"m.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitMerge(ctx, nil, mergeIn{Path: dir, Branch: "side"}); err != nil {
		t.Fatalf("merge without -m must keep the default message, not open an editor: %v", err)
	}
	msg, err := runGit(ctx, dir, "log", "-1", "--format=%s")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "Merge branch 'side'") {
		t.Fatalf("expected default merge message, got %q", msg)
	}

	// Same guarantee for a non-fast-forward pull. git >= 2.27 refuses a
	// divergent pull without a reconcile strategy; pick merge so the editor
	// path is what gets exercised.
	if _, err := runGit(ctx, dir, "config", "pull.rebase", "false"); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(t.TempDir(), "remote.git")
	if _, err := runGit(ctx, ".", "init", "--bare", "-b", "main", bare); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitRemote(ctx, nil, remoteIn{Path: dir, Mode: "add", Name: "origin", URL: bare}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitPush(ctx, nil, pushIn{Path: dir, Branch: "main"}); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	if _, err := runGit(ctx, ".", "clone", bare, clone); err != nil {
		t.Fatal(err)
	}
	for _, kv := range [][2]string{{"user.name", "Test"}, {"user.email", "test@example.com"}} {
		if _, err := runGit(ctx, clone, "config", kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(clone, "c.txt"), []byte("c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, clone, "add", "c.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, clone, "commit", "-m", "remote"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(ctx, clone, "push", "origin", "HEAD:main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "d.txt"), []byte("d\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitCommit(ctx, nil, commitIn{Path: dir, Message: "local", FilesToStage: []string{"d.txt"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := gitPull(ctx, nil, pullIn{Path: dir, Remote: "origin", Branch: "main"}); err != nil {
		t.Fatalf("pull without -m must keep the default message, not open an editor: %v", err)
	}
	if msg, err = runGit(ctx, dir, "log", "-1", "--format=%s"); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(msg, "Merge branch 'main'") {
		t.Fatalf("expected default pull merge message, got %q", msg)
	}
}
