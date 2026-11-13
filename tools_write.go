package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type initIn struct {
	Path string `json:"path"`
	Bare bool   `json:"bare,omitempty"`
}

func gitInit(ctx context.Context, req *mcp.CallToolRequest, in initIn) (*mcp.CallToolResult, textOut, error) {
	// The target is not a repository yet, so it cannot go through resolveRepo;
	// only the container→host path translation applies.
	target, err := filepath.Abs(in.Path)
	if err != nil {
		return nil, textOut{}, fmt.Errorf("resolve path: %w", err)
	}
	dest := translatePath(target)
	if err := checkDestination(dest); err != nil {
		return nil, textOut{}, err
	}
	args := []string{"init"}
	if in.Bare {
		args = append(args, "--bare")
	}
	args = append(args, dest)
	out, err := runGit(ctx, ".", args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type cloneIn struct {
	Path   string `json:"path"` // destination directory, created by the command
	URL    string `json:"url"`
	Branch string `json:"branch,omitempty"` // check out this branch instead of the remote HEAD
	Depth  int    `json:"depth,omitempty"`  // shallow clone, ignored for local path URLs
	Bare   bool   `json:"bare,omitempty"`
}

func gitClone(ctx context.Context, req *mcp.CallToolRequest, in cloneIn) (*mcp.CallToolResult, textOut, error) {
	if err := rejectFlag("url", in.URL); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("branch", in.Branch); err != nil {
		return nil, textOut{}, err
	}
	// The destination is not a repository yet, so it cannot go through
	// resolveRepo; only the container→host path translation applies.
	target, err := filepath.Abs(in.Path)
	if err != nil {
		return nil, textOut{}, fmt.Errorf("resolve path: %w", err)
	}
	args := []string{"clone"}
	if in.Bare {
		args = append(args, "--bare")
	}
	if in.Depth > 0 {
		args = append(args, "--depth", strconv.Itoa(in.Depth))
	}
	if in.Branch != "" {
		args = append(args, "--branch", in.Branch)
	}
	dest := translatePath(target)
	if err := checkDestination(dest); err != nil {
		return nil, textOut{}, err
	}
	args = append(args, in.URL, dest)
	// clone reports its progress on stderr.
	stdout, stderr, err := runGitFull(ctx, ".", args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: strings.TrimSpace(stdout + stderr)}, nil
}

type addIn struct {
	Path  string   `json:"path"`
	Files []string `json:"files,omitempty"` // repo-relative paths; empty + All stages everything
	All   bool     `json:"all,omitempty"`
}

func gitAdd(ctx context.Context, req *mcp.CallToolRequest, in addIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	var args []string
	switch {
	case in.All:
		args = []string{"add", "--all"}
	case len(in.Files) > 0:
		if err := rejectFlags("file", in.Files); err != nil {
			return nil, textOut{}, err
		}
		args = append([]string{"add", "--"}, in.Files...)
	default:
		return nil, textOut{}, fmt.Errorf("provide files or all=true")
	}
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	status, _ := runGit(ctx, root, "status", "--short")
	return nil, textOut{Output: strings.TrimSpace(out + "\n" + status)}, nil
}

type commitIn struct {
	Path         string   `json:"path"`
	Message      string   `json:"message"`
	Sign         *bool    `json:"sign,omitempty"` // nil = let git config (commit.gpgsign) decide; true/false override for this commit
	Amend        bool     `json:"amend,omitempty"`
	AllowEmpty   bool     `json:"allowEmpty,omitempty"`
	NoVerify     bool     `json:"noVerify,omitempty"`
	AuthorName   string   `json:"authorName,omitempty"`
	AuthorEmail  string   `json:"authorEmail,omitempty"`
	FilesToStage []string `json:"filesToStage,omitempty"`
}

type commitOut struct {
	Commit           string `json:"commit"`
	Short            string `json:"short"`
	Message          string `json:"message"`
	Signed           bool   `json:"signed"`
	SignatureStatus  string `json:"signatureStatus"` // git %G?: G good, B bad, U/X/Y/R key states, E unverifiable, N none
	SignatureSummary string `json:"signatureSummary,omitempty"`
}

func gitCommit(ctx context.Context, req *mcp.CallToolRequest, in commitIn) (*mcp.CallToolResult, commitOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, commitOut{}, err
	}
	if in.Message == "" {
		return nil, commitOut{}, fmt.Errorf("message is required")
	}
	if len(in.FilesToStage) > 0 {
		if err := rejectFlags("file", in.FilesToStage); err != nil {
			return nil, commitOut{}, err
		}
		if _, err := runGit(ctx, root, append([]string{"add", "--"}, in.FilesToStage...)...); err != nil {
			return nil, commitOut{}, err
		}
	}

	args := []string{"commit", "-m", in.Message}
	// Signing: pass no signing flag unless the caller explicitly overrides.
	// git then applies commit.gpgsign / user.signingkey / gpg.format from the
	// repo and global config — the behavior the other servers miss.
	args = append(args, signingFlags(in.Sign, "--gpg-sign", "--no-gpg-sign")...)
	if in.Amend {
		args = append(args, "--amend")
	}
	if in.AllowEmpty {
		args = append(args, "--allow-empty")
	}
	if in.NoVerify {
		args = append(args, "--no-verify")
	}
	if in.AuthorName != "" && in.AuthorEmail != "" {
		args = append(args, "--author", fmt.Sprintf("%s <%s>", in.AuthorName, in.AuthorEmail))
	}
	if _, err := runGit(ctx, root, args...); err != nil {
		return nil, commitOut{}, err
	}

	hash, err := runGit(ctx, root, "rev-parse", "HEAD")
	if err != nil {
		return nil, commitOut{}, err
	}
	hash = strings.TrimSpace(hash)
	short, _ := runGit(ctx, root, "rev-parse", "--short", "HEAD")
	status, err := signatureStatus(ctx, root, "HEAD")
	if err != nil {
		return nil, commitOut{}, err
	}
	summary, _ := runGit(ctx, root, "log", "-1", "--format=%GF")
	out := commitOut{
		Commit:           hash,
		Short:            strings.TrimSpace(short),
		Message:          in.Message,
		Signed:           status != "N",
		SignatureStatus:  status,
		SignatureSummary: strings.TrimSpace(summary),
	}
	return nil, out, nil
}

type branchInfo struct {
	Name       string `json:"name"`
	Current    bool   `json:"current"`
	CommitHash string `json:"commitHash"`
	Upstream   string `json:"upstream,omitempty"`
}

type branchIn struct {
	Path          string `json:"path"`
	Mode          string `json:"mode,omitempty"` // list (default) | create | delete | rename | show-current
	BranchName    string `json:"branchName,omitempty"`
	NewBranchName string `json:"newBranchName,omitempty"`
	StartPoint    string `json:"startPoint,omitempty"`
	Force         bool   `json:"force,omitempty"`
	All           bool   `json:"all,omitempty"`    // list: include remote branches
	Remote        bool   `json:"remote,omitempty"` // list: only remote branches
	Limit         int    `json:"limit,omitempty"`  // list: cap entries
}

type branchOut struct {
	Mode          string       `json:"mode"`
	Branches      []branchInfo `json:"branches,omitempty"`
	CurrentBranch string       `json:"currentBranch,omitempty"`
	Message       string       `json:"message,omitempty"`
}

func gitBranch(ctx context.Context, req *mcp.CallToolRequest, in branchIn) (*mcp.CallToolResult, branchOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, branchOut{}, err
	}
	mode := in.Mode
	if mode == "" {
		mode = "list"
	}
	if err := rejectWriteMode(mode, "list", "show-current"); err != nil {
		return nil, branchOut{}, err
	}
	if err := rejectFlags("branchName", []string{in.BranchName, in.NewBranchName, in.StartPoint}); err != nil {
		return nil, branchOut{}, err
	}
	switch mode {
	case "list":
		pattern := "refs/heads"
		if in.Remote {
			pattern = "refs/remotes"
		} else if in.All {
			pattern = "refs/heads refs/remotes"
		}
		args := []string{"for-each-ref", "--format=%(refname:short)%09%(HEAD)%09%(objectname)%09%(upstream:short)"}
		if in.Limit > 0 {
			args = append(args, fmt.Sprintf("--count=%d", in.Limit))
		}
		args = append(args, strings.Fields(pattern)...)
		out, err := runGit(ctx, root, args...)
		if err != nil {
			return nil, branchOut{}, err
		}
		res := branchOut{Mode: mode}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if line == "" {
				continue
			}
			f := strings.Split(line, "\t")
			b := branchInfo{Name: f[0], CommitHash: f[2]}
			if len(f) > 1 && f[1] == "*" {
				b.Current = true
			}
			if len(f) > 3 {
				b.Upstream = f[3]
			}
			res.Branches = append(res.Branches, b)
		}
		return nil, res, nil
	case "create":
		if in.BranchName == "" {
			return nil, branchOut{}, fmt.Errorf("branchName is required for mode=create")
		}
		args := []string{"branch"}
		if in.Force {
			args = append(args, "-f")
		}
		args = append(args, in.BranchName)
		if in.StartPoint != "" {
			args = append(args, in.StartPoint)
		}
		out, err := runGit(ctx, root, args...)
		if err != nil {
			return nil, branchOut{Mode: mode, Message: strings.TrimSpace(out)}, err
		}
		hash, err := runGit(ctx, root, "rev-parse", "--verify", in.BranchName)
		if err != nil {
			return nil, branchOut{}, err
		}
		cur, err := runGit(ctx, root, "branch", "--show-current")
		if err != nil {
			return nil, branchOut{}, err
		}
		// create keeps HEAD on the previous branch (git branch semantics);
		// echoing currentBranch and the new branch's hash lets callers
		// detect that without a follow-up list/show-current round-trip.
		return nil, branchOut{
			Mode:          mode,
			Message:       strings.TrimSpace(out),
			CurrentBranch: strings.TrimSpace(cur),
			Branches:      []branchInfo{{Name: in.BranchName, CommitHash: strings.TrimSpace(hash)}},
		}, nil
	case "delete":
		if in.BranchName == "" {
			return nil, branchOut{}, fmt.Errorf("branchName is required for mode=delete")
		}
		args := []string{"branch"}
		if in.Force {
			args = append(args, "-D")
		} else {
			args = append(args, "-d")
		}
		args = append(args, in.BranchName)
		out, err := runGit(ctx, root, args...)
		return nil, branchOut{Mode: mode, Message: strings.TrimSpace(out)}, err
	case "rename":
		old := in.BranchName
		if old == "" {
			cur, err := runGit(ctx, root, "branch", "--show-current")
			if err != nil {
				return nil, branchOut{}, err
			}
			old = strings.TrimSpace(cur)
		}
		if in.NewBranchName == "" {
			return nil, branchOut{}, fmt.Errorf("newBranchName is required for mode=rename")
		}
		args := []string{"branch"}
		if in.Force {
			args = append(args, "-M")
		} else {
			args = append(args, "-m")
		}
		args = append(args, old, in.NewBranchName)
		out, err := runGit(ctx, root, args...)
		return nil, branchOut{Mode: mode, Message: strings.TrimSpace(out)}, err
	case "show-current":
		out, err := runGit(ctx, root, "branch", "--show-current")
		if err != nil {
			return nil, branchOut{}, err
		}
		return nil, branchOut{Mode: mode, CurrentBranch: strings.TrimSpace(out)}, nil
	default:
		return nil, branchOut{}, fmt.Errorf("unknown mode %q (want list|create|delete|rename|show-current)", mode)
	}
}

type checkoutIn struct {
	Path         string   `json:"path"`
	Target       string   `json:"target"` // branch, commit or tag
	CreateBranch bool     `json:"createBranch,omitempty"`
	Force        bool     `json:"force,omitempty"`
	Track        bool     `json:"track,omitempty"` // with createBranch: set up tracking
	Paths        []string `json:"paths,omitempty"` // restore specific files instead of switching
}

func gitCheckout(ctx context.Context, req *mcp.CallToolRequest, in checkoutIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("target", in.Target); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlags("path", in.Paths); err != nil {
		return nil, textOut{}, err
	}
	args := []string{"checkout"}
	if in.Force {
		args = append(args, "--force")
	}
	if in.CreateBranch {
		args = append(args, "-b")
		if in.Track {
			args = append(args, "--track")
		}
	}
	if len(in.Paths) > 0 {
		args = append(args, "--")
		args = append(args, in.Paths...)
	} else {
		args = append(args, in.Target)
	}
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type mergeIn struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"` // empty + Abort=true aborts the in-progress merge
	Abort    bool   `json:"abort,omitempty"`
	NoFF     bool   `json:"noFastForward,omitempty"`
	Squash   bool   `json:"squash,omitempty"`
	Strategy string `json:"strategy,omitempty"`
	Message  string `json:"message,omitempty"`
	Sign     *bool  `json:"sign,omitempty"` // nil = git config (commit.gpgsign) decides for the merge commit
}

type mergeOut struct {
	Success         bool     `json:"success"`
	Conflicts       bool     `json:"conflicts"`
	ConflictedFiles []string `json:"conflictedFiles,omitempty"`
	Message         string   `json:"message"`
	Signed          bool     `json:"signed"`
	SignatureStatus string   `json:"signatureStatus,omitempty"`
}

func gitMerge(ctx context.Context, req *mcp.CallToolRequest, in mergeIn) (*mcp.CallToolResult, mergeOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, mergeOut{}, err
	}
	// A non-fast-forward merge without -m opens an editor for the message;
	// no-op the editor so git keeps its default MERGE_MSG instead of
	// blocking on (or failing without) a TTY.
	args := []string{"-c", "core.editor=true", "merge"}
	if in.Abort {
		args = append(args, "--abort")
	} else {
		if err := rejectFlag("branch", in.Branch); err != nil {
			return nil, mergeOut{}, err
		}
		if in.NoFF {
			args = append(args, "--no-ff")
		}
		if in.Squash {
			args = append(args, "--squash")
		}
		if in.Strategy != "" {
			args = append(args, "--strategy="+in.Strategy)
		}
		if in.Message != "" {
			args = append(args, "-m", in.Message)
		}
		// Same signing policy as commit: no flag unless explicitly overridden,
		// so commit.gpgsign applies to the merge commit via git itself.
		args = append(args, signingFlags(in.Sign, "--gpg-sign", "--no-gpg-sign")...)
		args = append(args, in.Branch)
	}
	stdout, stderr, err := runGitFull(ctx, root, args...)
	combined := stdout + stderr
	if err != nil {
		// A merge that stops on conflicts exits non-zero; that is a result,
		// not a failure — surface the conflicted files for the model to act on.
		if !in.Abort && strings.Contains(combined, "CONFLICT") {
			return nil, mergeOut{
				Success:         false,
				Conflicts:       true,
				ConflictedFiles: conflictedFiles(ctx, root),
				Message:         strings.TrimSpace(combined),
			}, nil
		}
		return nil, mergeOut{}, err
	}
	out := mergeOut{Success: true, Message: strings.TrimSpace(combined)}
	if !in.Abort && !in.Squash {
		if s, err := signatureStatus(ctx, root, "HEAD"); err == nil {
			out.Signed = s != "N"
			out.SignatureStatus = s
		}
	}
	return nil, out, nil
}

// sequencerOut is the shared result of the history-sequencing tools
// (rebase, revert, cherry-pick) that can stop on conflicts.
type sequencerOut struct {
	Success         bool     `json:"success"`
	Conflicts       bool     `json:"conflicts"`
	ConflictedFiles []string `json:"conflictedFiles,omitempty"`
	Message         string   `json:"message"`
}

// conflictedFiles lists files with unresolved conflicts after a merge,
// rebase, revert or cherry-pick stopped on them. Best effort: the list is
// empty when git cannot report it.
func conflictedFiles(ctx context.Context, root string) []string {
	files, _ := runGit(ctx, root, "diff", "--name-only", "--diff-filter=U")
	var out []string
	for _, f := range strings.Split(files, "\n") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	return out
}

// runSequencer executes a rebase, revert or cherry-pick command and maps a
// conflict stop onto a structured result instead of an error: the caller
// resolves the listed files, stages them and resumes with continue=true.
func runSequencer(ctx context.Context, root string, args []string, resuming bool) (sequencerOut, error) {
	stdout, stderr, err := runGitFull(ctx, root, args...)
	combined := stdout + stderr
	if err != nil {
		if !resuming && strings.Contains(combined, "CONFLICT") {
			return sequencerOut{
				Success:         false,
				Conflicts:       true,
				ConflictedFiles: conflictedFiles(ctx, root),
				Message:         strings.TrimSpace(combined),
			}, nil
		}
		return sequencerOut{}, err
	}
	return sequencerOut{Success: true, Message: strings.TrimSpace(combined)}, nil
}

type rebaseIn struct {
	Path     string `json:"path"`
	Target   string `json:"target,omitempty"` // upstream to rebase onto; ignored by abort/continue
	Onto     string `json:"onto,omitempty"`   // rebases --onto a different base
	Abort    bool   `json:"abort,omitempty"`
	Continue bool   `json:"continue,omitempty"`
}

func gitRebase(ctx context.Context, req *mcp.CallToolRequest, in rebaseIn) (*mcp.CallToolResult, sequencerOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, sequencerOut{}, err
	}
	resuming := in.Abort || in.Continue
	// Rebase --continue replays the commit with an editor prompt for its
	// message; force the editor to a no-op so the original message is
	// reused unchanged instead of blocking on (or failing without) a TTY.
	args := []string{"-c", "core.editor=true", "rebase"}
	if in.Abort {
		args = append(args, "--abort")
	} else if in.Continue {
		args = append(args, "--continue")
	} else {
		if err := rejectFlag("target", in.Target); err != nil {
			return nil, sequencerOut{}, err
		}
		if in.Onto != "" {
			args = append(args, "--onto", in.Onto)
		}
		args = append(args, in.Target)
	}
	out, err := runSequencer(ctx, root, args, resuming)
	return nil, out, err
}

type revertIn struct {
	Path     string   `json:"path"`
	Commits  []string `json:"commits,omitempty"` // SHAs or ranges, e.g. HEAD~2..HEAD
	Abort    bool     `json:"abort,omitempty"`
	Continue bool     `json:"continue,omitempty"`
	Mainline int      `json:"mainline,omitempty"` // -m N; git requires it to revert a merge commit
	NoCommit bool     `json:"noCommit,omitempty"` // stage the inverse change without committing
}

func gitRevert(ctx context.Context, req *mcp.CallToolRequest, in revertIn) (*mcp.CallToolResult, sequencerOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, sequencerOut{}, err
	}
	resuming := in.Abort || in.Continue
	// core.editor=true keeps every message-editing prompt a no-op, so the
	// tool never blocks on (or fails without) a TTY — see gitRebase.
	args := []string{"-c", "core.editor=true", "revert"}
	if in.Abort {
		args = append(args, "--abort")
	} else if in.Continue {
		args = append(args, "--continue")
	} else {
		if len(in.Commits) == 0 {
			return nil, sequencerOut{}, fmt.Errorf("commits is required")
		}
		if err := rejectFlags("commit", in.Commits); err != nil {
			return nil, sequencerOut{}, err
		}
		args = append(args, "--no-edit")
		if in.Mainline > 0 {
			args = append(args, "-m", strconv.Itoa(in.Mainline))
		}
		if in.NoCommit {
			args = append(args, "--no-commit")
		}
		args = append(args, in.Commits...)
	}
	out, err := runSequencer(ctx, root, args, resuming)
	return nil, out, err
}

type cherryPickIn struct {
	Path         string   `json:"path"`
	Commits      []string `json:"commits,omitempty"`      // SHAs or ranges, e.g. main..backport
	RecordOrigin bool     `json:"recordOrigin,omitempty"` // -x: append "(cherry picked from commit ...)"
	NoCommit     bool     `json:"noCommit,omitempty"`     // stage the result without committing
	Abort        bool     `json:"abort,omitempty"`
	Continue     bool     `json:"continue,omitempty"`
}

func gitCherryPick(ctx context.Context, req *mcp.CallToolRequest, in cherryPickIn) (*mcp.CallToolResult, sequencerOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, sequencerOut{}, err
	}
	resuming := in.Abort || in.Continue
	// core.editor=true keeps every message-editing prompt a no-op, so the
	// tool never blocks on (or fails without) a TTY — see gitRebase.
	args := []string{"-c", "core.editor=true", "cherry-pick"}
	if in.Abort {
		args = append(args, "--abort")
	} else if in.Continue {
		args = append(args, "--continue")
	} else {
		if len(in.Commits) == 0 {
			return nil, sequencerOut{}, fmt.Errorf("commits is required")
		}
		if err := rejectFlags("commit", in.Commits); err != nil {
			return nil, sequencerOut{}, err
		}
		if in.RecordOrigin {
			args = append(args, "-x")
		}
		if in.NoCommit {
			args = append(args, "--no-commit")
		}
		args = append(args, in.Commits...)
	}
	out, err := runSequencer(ctx, root, args, resuming)
	return nil, out, err
}

type resetIn struct {
	Path   string `json:"path"`
	Mode   string `json:"mode"` // soft | mixed | hard | merge | keep
	Target string `json:"target,omitempty"`
}

func gitReset(ctx context.Context, req *mcp.CallToolRequest, in resetIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	mode := strings.ToLower(in.Mode)
	switch mode {
	case "soft", "mixed", "hard", "merge", "keep":
	default:
		return nil, textOut{}, fmt.Errorf("mode must be soft, mixed, hard, merge or keep")
	}
	target := in.Target
	if target == "" {
		target = "HEAD"
	}
	if err := rejectFlag("target", target); err != nil {
		return nil, textOut{}, err
	}
	out, err := runGit(ctx, root, "reset", "--"+mode, target)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type stashIn struct {
	Path             string   `json:"path"`
	Mode             string   `json:"mode"` // list | push | pop | apply | drop | clear
	Message          string   `json:"message,omitempty"`
	IncludeUntracked bool     `json:"includeUntracked,omitempty"`
	KeepIndex        bool     `json:"keepIndex,omitempty"`
	StashRef         string   `json:"stashRef,omitempty"` // e.g. stash@{1}
	Files            []string `json:"files,omitempty"`    // push: limit to these paths
	Limit            int      `json:"limit,omitempty"`    // list: cap entries
}

type stashOut struct {
	Mode    string   `json:"mode"`
	Entries []string `json:"entries,omitempty"`
	Message string   `json:"message,omitempty"`
}

func gitStash(ctx context.Context, req *mcp.CallToolRequest, in stashIn) (*mcp.CallToolResult, stashOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, stashOut{}, err
	}
	mode := in.Mode
	if mode == "" {
		mode = "list"
	}
	if err := rejectWriteMode(mode, "list"); err != nil {
		return nil, stashOut{}, err
	}
	var args []string
	switch mode {
	case "list":
		args = []string{"stash", "list", "--format=%gd%x09%ct%x09%gs"}
		if in.Limit > 0 {
			args = append(args, fmt.Sprintf("-%d", in.Limit))
		}
	case "clear":
		args = []string{"stash", "clear"}
	case "push":
		args = []string{"stash", "push"}
		if in.Message != "" {
			args = append(args, "-m", in.Message)
		}
		if in.IncludeUntracked {
			args = append(args, "--include-untracked")
		}
		if in.KeepIndex {
			args = append(args, "--keep-index")
		}
		if len(in.Files) > 0 {
			if err := rejectFlags("file", in.Files); err != nil {
				return nil, stashOut{}, err
			}
			args = append(args, "--")
			args = append(args, in.Files...)
		}
	case "pop", "apply":
		args = []string{"stash", mode}
		if in.StashRef != "" {
			if err := rejectFlag("stashRef", in.StashRef); err != nil {
				return nil, stashOut{}, err
			}
			args = append(args, in.StashRef)
		}
	case "drop":
		args = []string{"stash", "drop"}
		if in.StashRef != "" {
			if err := rejectFlag("stashRef", in.StashRef); err != nil {
				return nil, stashOut{}, err
			}
			args = append(args, in.StashRef)
		}
	default:
		return nil, stashOut{}, fmt.Errorf("unknown mode %q (want list|push|pop|apply|drop|clear)", mode)
	}
	stdout, stderr, err := runGitFull(ctx, root, args...)
	if err != nil {
		// pop/apply conflict: stash kept, exit non-zero — report, don't fail hard.
		if (mode == "pop" || mode == "apply") && strings.Contains(stdout+stderr, "CONFLICT") {
			return nil, stashOut{Mode: mode, Message: strings.TrimSpace(stdout + stderr)}, nil
		}
		return nil, stashOut{}, err
	}
	res := stashOut{Mode: mode, Message: strings.TrimSpace(stdout + stderr)}
	if mode == "list" {
		for _, l := range strings.Split(strings.TrimSpace(stdout), "\n") {
			if l != "" {
				res.Entries = append(res.Entries, l)
			}
		}
	}
	return nil, res, nil
}

type pushIn struct {
	Path           string `json:"path"`
	Remote         string `json:"remote,omitempty"` // default origin
	Branch         string `json:"branch,omitempty"`
	RemoteBranch   string `json:"remoteBranch,omitempty"`
	Force          bool   `json:"force,omitempty"`
	ForceWithLease bool   `json:"forceWithLease,omitempty"`
	SetUpstream    bool   `json:"setUpstream,omitempty"`
	Tags           bool   `json:"tags,omitempty"`
	Delete         bool   `json:"delete,omitempty"`
	DryRun         bool   `json:"dryRun,omitempty"`
}

type pushOut struct {
	Success      bool     `json:"success"`
	Remote       string   `json:"remote"`
	PushedRefs   []string `json:"pushedRefs,omitempty"`
	RejectedRefs []string `json:"rejectedRefs,omitempty"`
	Message      string   `json:"message"`
}

var (
	pushRefRe    = regexp.MustCompile(`\s+(\S+)\s+->\s+(\S+)`)
	pushRejectRe = regexp.MustCompile(`!\s+\[rejected\]\s+(\S+)`)
)

func gitPush(ctx context.Context, req *mcp.CallToolRequest, in pushIn) (*mcp.CallToolResult, pushOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, pushOut{}, err
	}
	remote := in.Remote
	if remote == "" {
		remote = "origin"
	}
	if err := rejectFlag("remote", remote); err != nil {
		return nil, pushOut{}, err
	}
	if err := rejectFlags("branch", []string{in.Branch, in.RemoteBranch}); err != nil {
		return nil, pushOut{}, err
	}

	args := []string{"push"}
	if in.Delete {
		if in.Branch == "" && in.RemoteBranch == "" {
			return nil, pushOut{}, fmt.Errorf("branch or remoteBranch is required with delete")
		}
		args = append(args, "--delete")
	}
	args = append(args, remote)
	switch {
	case in.Branch != "" && in.RemoteBranch != "" && in.RemoteBranch != in.Branch:
		args = append(args, in.Branch+":"+in.RemoteBranch)
	case in.Branch != "":
		args = append(args, in.Branch)
	case in.RemoteBranch != "":
		args = append(args, "HEAD:"+in.RemoteBranch)
	}
	switch {
	case in.Force:
		args = append(args, "--force")
	case in.ForceWithLease:
		args = append(args, "--force-with-lease")
	}
	if in.SetUpstream {
		args = append(args, "--set-upstream")
	}
	if in.Tags {
		args = append(args, "--tags")
	}
	if in.DryRun {
		args = append(args, "--dry-run")
	}

	// git push reports progress on stderr.
	stdout, stderr, err := runGitFull(ctx, root, args...)
	combined := stdout + stderr
	if err != nil {
		return nil, pushOut{}, err
	}
	res := pushOut{Success: true, Remote: remote, Message: strings.TrimSpace(combined)}
	for _, l := range strings.Split(combined, "\n") {
		if m := pushRefRe.FindStringSubmatch(l); m != nil {
			res.PushedRefs = append(res.PushedRefs, m[1]+" -> "+m[2])
		}
		if m := pushRejectRe.FindStringSubmatch(l); m != nil {
			res.RejectedRefs = append(res.RejectedRefs, m[1])
		}
	}
	res.Success = len(res.RejectedRefs) == 0
	return nil, res, nil
}

type pullIn struct {
	Path   string `json:"path"`
	Remote string `json:"remote,omitempty"`
	Branch string `json:"branch,omitempty"`
	Rebase bool   `json:"rebase,omitempty"`
}

func gitPull(ctx context.Context, req *mcp.CallToolRequest, in pullIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	// A non-fast-forward pull opens an editor for the merge message; no-op
	// the editor so git keeps its default message without a TTY.
	args := []string{"-c", "core.editor=true", "pull"}
	if in.Rebase {
		args = append(args, "--rebase")
	}
	if in.Remote != "" {
		if err := rejectFlag("remote", in.Remote); err != nil {
			return nil, textOut{}, err
		}
		args = append(args, in.Remote)
	}
	if in.Branch != "" {
		if err := rejectFlag("branch", in.Branch); err != nil {
			return nil, textOut{}, err
		}
		args = append(args, in.Branch)
	}
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type fetchIn struct {
	Path   string `json:"path"`
	Remote string `json:"remote,omitempty"`
	All    bool   `json:"all,omitempty"`
	Prune  bool   `json:"prune,omitempty"`
}

func gitFetch(ctx context.Context, req *mcp.CallToolRequest, in fetchIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	args := []string{"fetch"}
	if in.All {
		args = append(args, "--all")
	}
	if in.Prune {
		args = append(args, "--prune")
	}
	if in.Remote != "" {
		if err := rejectFlag("remote", in.Remote); err != nil {
			return nil, textOut{}, err
		}
		args = append(args, in.Remote)
	}
	out, err := runGit(ctx, root, args...)
	if err != nil {
		return nil, textOut{}, err
	}
	return nil, textOut{Output: out}, nil
}

type tagIn struct {
	Path      string `json:"path"`
	Mode      string `json:"mode"` // list | create | delete | verify
	TagName   string `json:"tagName,omitempty"`
	Commit    string `json:"commit,omitempty"` // create: commit to tag (default HEAD)
	Message   string `json:"message,omitempty"`
	Annotated bool   `json:"annotated,omitempty"`
	Force     bool   `json:"force,omitempty"`
	Sign      *bool  `json:"sign,omitempty"`  // create: nil = git config (tag.gpgsign) decides; false forces unsigned via -c
	Limit     int    `json:"limit,omitempty"` // list: cap entries
}

func gitTag(ctx context.Context, req *mcp.CallToolRequest, in tagIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	mode := in.Mode
	if mode == "" {
		mode = "list"
	}
	if err := rejectWriteMode(mode, "list", "verify"); err != nil {
		return nil, textOut{}, err
	}
	switch mode {
	case "list":
		// tag list has no --count; cap the lines in Go.
		out, err := runGit(ctx, root, "tag", "--list", "--format=%(refname:short)%09%(objecttype)%09%(subject)")
		if err != nil {
			return nil, textOut{}, err
		}
		if in.Limit > 0 {
			lines := strings.Split(strings.TrimSpace(out), "\n")
			if len(lines) > in.Limit {
				out = strings.Join(lines[:in.Limit], "\n")
			}
		}
		return nil, textOut{Output: out}, nil
	case "create":
		if err := rejectFlag("tagName", in.TagName); err != nil {
			return nil, textOut{}, err
		}
		if in.TagName == "" {
			return nil, textOut{}, fmt.Errorf("tagName is required for mode=create")
		}
		if err := rejectFlag("commit", in.Commit); err != nil {
			return nil, textOut{}, err
		}
		// -a/-s without -m opens an editor, and tag.gpgsign=true in the repo
		// config triggers the prompt even for an unannotated create; keep the
		// editor a no-op like the sequencer tools so creation never blocks.
		args := []string{"-c", "core.editor=true", "tag"}
		// Explicit sign=false must beat tag.gpgsign=true; git tag has no
		// --no-sign, so override the config for this one command.
		if in.Sign != nil && !*in.Sign {
			args = append([]string{"-c", "tag.gpgsign=false"}, args...)
		}
		if in.Force {
			args = append(args, "-f")
		}
		switch {
		case in.Sign != nil && *in.Sign:
			if in.Message == "" {
				return nil, textOut{}, fmt.Errorf("message is required when sign=true")
			}
			args = append(args, "-s", "-m", in.Message)
		case in.Annotated:
			if in.Message == "" {
				return nil, textOut{}, fmt.Errorf("message is required when annotated=true")
			}
			args = append(args, "-a", "-m", in.Message)
		}
		args = append(args, in.TagName)
		if in.Commit != "" {
			args = append(args, in.Commit)
		}
		out, err := runGit(ctx, root, args...)
		return nil, textOut{Output: out}, err
	case "delete":
		if err := rejectFlag("tagName", in.TagName); err != nil {
			return nil, textOut{}, err
		}
		out, err := runGit(ctx, root, "tag", "-d", in.TagName)
		return nil, textOut{Output: out}, err
	case "verify":
		if err := rejectFlag("tagName", in.TagName); err != nil {
			return nil, textOut{}, err
		}
		// %G? gives the signature verdict; verify exits non-zero on bad/missing.
		out, err := runGit(ctx, root, "tag", "-v", in.TagName)
		return nil, textOut{Output: out}, err
	default:
		return nil, textOut{}, fmt.Errorf("unknown mode %q (want list|create|delete|verify)", mode)
	}
}

type worktreeIn struct {
	Path       string `json:"path"`
	Mode       string `json:"mode"`                 // list | add | remove | prune
	Name       string `json:"name,omitempty"`       // add/remove: directory under .worktrees/
	Branch     string `json:"branch,omitempty"`     // add: existing branch to check out
	NewBranch  string `json:"newBranch,omitempty"`  // add: branch to create (defaults to name)
	StartPoint string `json:"startPoint,omitempty"` // add: start point for newBranch (default HEAD)
	Force      bool   `json:"force,omitempty"`      // remove: override dirty/locked protection
}

type worktreeInfo struct {
	Path   string `json:"path"`
	Head   string `json:"head"`
	Branch string `json:"branch,omitempty"` // empty when detached
}

type worktreeOut struct {
	Mode      string         `json:"mode"`
	Worktrees []worktreeInfo `json:"worktrees,omitempty"`
	Message   string         `json:"message,omitempty"`
}

// worktreeName validates the directory name for a managed worktree. Only a
// single safe path token is accepted: the layout .worktrees/<name> keeps
// worktrees inside the main work tree, where the caller can see them.
func worktreeName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, "-") {
		return "", fmt.Errorf("name must be a single path token (no separators, '.' or '..')")
	}
	return name, nil
}

// mainWorktreeRoot resolves the primary work tree of the repository, so
// managed worktrees land under its .worktrees/ even when the caller passes
// a path inside a linked worktree.
func mainWorktreeRoot(ctx context.Context, root string) string {
	out, err := runGit(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return root
	}
	common := strings.TrimSpace(out)
	if main := strings.TrimSuffix(common, "/.git"); main != common {
		return main
	}
	return root
}

// excludeWorktrees keeps .worktrees/ out of the main work tree's status and
// 'git add --all': without it every linked worktree would surface as
// untracked and be staged wholesale. Best effort — a failure to update the
// exclude file must not fail the add.
func excludeWorktrees(root string) {
	exclude := filepath.Join(root, ".git", "info", "exclude")
	data, err := os.ReadFile(exclude)
	if err == nil && strings.Contains(string(data), ".worktrees/") {
		return
	}
	f, err := os.OpenFile(exclude, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if len(data) > 0 && data[len(data)-1] != '\n' {
		_, _ = f.WriteString("\n")
	}
	_, _ = f.WriteString(".worktrees/\n")
}

func gitWorktree(ctx context.Context, req *mcp.CallToolRequest, in worktreeIn) (*mcp.CallToolResult, worktreeOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, worktreeOut{}, err
	}
	main := mainWorktreeRoot(ctx, root)
	mode := in.Mode
	if mode == "" {
		mode = "list"
	}
	if err := rejectWriteMode(mode, "list"); err != nil {
		return nil, worktreeOut{}, err
	}
	switch mode {
	case "list":
		out, err := runGit(ctx, main, "worktree", "list", "--porcelain")
		if err != nil {
			return nil, worktreeOut{}, err
		}
		wts, err := parseWorktrees(ctx, main, out)
		if err != nil {
			return nil, worktreeOut{}, err
		}
		return nil, worktreeOut{Mode: mode, Worktrees: wts}, nil
	case "add":
		name, err := worktreeName(in.Name)
		if err != nil {
			return nil, worktreeOut{}, err
		}
		target := filepath.Join(main, ".worktrees", name)
		var args []string
		switch {
		case in.Branch != "":
			if in.NewBranch != "" || in.StartPoint != "" {
				return nil, worktreeOut{}, fmt.Errorf("branch is mutually exclusive with newBranch/startPoint")
			}
			if err := rejectFlag("branch", in.Branch); err != nil {
				return nil, worktreeOut{}, err
			}
			args = []string{"worktree", "add", target, in.Branch}
		default:
			branch := in.NewBranch
			if branch == "" {
				branch = name
			}
			args = []string{"worktree", "add", "-b", branch, target}
			if in.StartPoint != "" {
				if err := rejectFlag("startPoint", in.StartPoint); err != nil {
					return nil, worktreeOut{}, err
				}
				args = append(args, in.StartPoint)
			}
		}
		out, err := runGit(ctx, main, args...)
		if err != nil {
			return nil, worktreeOut{}, err
		}
		excludeWorktrees(main)
		return nil, worktreeOut{Mode: mode, Message: strings.TrimSpace(out)}, nil
	case "remove":
		name, err := worktreeName(in.Name)
		if err != nil {
			return nil, worktreeOut{}, err
		}
		args := []string{"worktree", "remove"}
		if in.Force {
			args = append(args, "--force")
		}
		out, err := runGit(ctx, main, append(args, filepath.Join(main, ".worktrees", name))...)
		if err != nil {
			return nil, worktreeOut{}, err
		}
		return nil, worktreeOut{Mode: mode, Message: strings.TrimSpace(out)}, nil
	case "prune":
		out, err := runGit(ctx, main, "worktree", "prune")
		if err != nil {
			return nil, worktreeOut{}, err
		}
		return nil, worktreeOut{Mode: mode, Message: strings.TrimSpace(out)}, nil
	default:
		return nil, worktreeOut{}, fmt.Errorf("unknown mode %q (want list|add|remove|prune)", mode)
	}
}

// parseWorktrees converts 'git worktree list --porcelain' into structured
// entries. Paths under the main work tree are shown relative to it, so the
// caller can address .worktrees/<name> in its own view of the filesystem.
func parseWorktrees(ctx context.Context, main, porcelain string) ([]worktreeInfo, error) {
	var wts []worktreeInfo
	var cur *worktreeInfo
	for _, line := range strings.Split(porcelain, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "worktree "):
			wts = append(wts, worktreeInfo{})
			cur = &wts[len(wts)-1]
			cur.Path = strings.TrimPrefix(line, "worktree ")
			if rel, err := filepath.Rel(main, cur.Path); err == nil && rel != "" && !strings.HasPrefix(rel, "..") {
				cur.Path = rel
			}
		case cur != nil && strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimPrefix(line, "HEAD ")
		case cur != nil && strings.HasPrefix(line, "branch "):
			cur.Branch = strings.TrimPrefix(strings.TrimPrefix(line, "branch "), "refs/heads/")
		}
	}
	return wts, nil
}

type bisectIn struct {
	Path string `json:"path"`
	Mode string `json:"mode"`           // start | good | bad | skip | log | reset
	Bad  string `json:"bad,omitempty"`  // start: rev known to be bad (default HEAD)
	Good string `json:"good,omitempty"` // start: rev known to be good
	Rev  string `json:"rev,omitempty"`  // good/bad/skip: rev to mark (default HEAD)
}

// bisectRun combines stdout and stderr: bisect prints its candidate
// selection and verdict on either stream.
func bisectRun(ctx context.Context, root string, args ...string) (string, error) {
	stdout, stderr, err := runGitFull(ctx, root, args...)
	return strings.TrimSpace(stdout + stderr), err
}

// gitBisect drives a bisection session across multiple calls: start marks
// the endpoints, each checked-out candidate is tested by the caller and
// marked with good/bad/skip until git names the first bad commit, then
// reset ends the session. There is deliberately no bisect run mode: it
// would mean executing arbitrary commands for the caller.
func gitBisect(ctx context.Context, req *mcp.CallToolRequest, in bisectIn) (*mcp.CallToolResult, textOut, error) {
	root, err := resolveRepo(in.Path)
	if err != nil {
		return nil, textOut{}, err
	}
	if err := rejectWriteMode(in.Mode, "log"); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("bad", in.Bad); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("good", in.Good); err != nil {
		return nil, textOut{}, err
	}
	if err := rejectFlag("rev", in.Rev); err != nil {
		return nil, textOut{}, err
	}
	switch in.Mode {
	case "start":
		out, err := bisectRun(ctx, root, "bisect", "start")
		if err != nil {
			return nil, textOut{}, err
		}
		for _, mark := range []struct{ rev, arg string }{{in.Bad, "bad"}, {in.Good, "good"}} {
			if mark.rev == "" {
				continue
			}
			m, err := bisectRun(ctx, root, "bisect", mark.arg, mark.rev)
			if err != nil {
				return nil, textOut{}, err
			}
			out += "\n" + m
		}
		return nil, textOut{Output: out}, nil
	case "good", "bad", "skip":
		args := []string{"bisect", in.Mode}
		if in.Rev != "" {
			args = append(args, in.Rev)
		}
		out, err := bisectRun(ctx, root, args...)
		return nil, textOut{Output: out}, err
	case "log":
		out, err := bisectRun(ctx, root, "bisect", "log")
		return nil, textOut{Output: out}, err
	case "reset":
		out, err := bisectRun(ctx, root, "bisect", "reset")
		return nil, textOut{Output: out}, err
	default:
		return nil, textOut{}, fmt.Errorf("unknown mode %q (want start|good|bad|skip|log|reset)", in.Mode)
	}
}
