package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// commandTimeout bounds a single git invocation. Generous because signing
// may wait on gpg-agent/pinentry.
const commandTimeout = 2 * time.Minute

// gitError is a git invocation that exited non-zero. The message carries
// stderr so the model sees git's own explanation.
type gitError struct {
	args   []string
	exit   int
	stderr string
}

func (e *gitError) Error() string {
	msg := strings.TrimSpace(e.stderr)
	if msg == "" {
		msg = "no output"
	}
	return fmt.Sprintf("git %s: exit %d: %s", strings.Join(e.args, " "), e.exit, msg)
}

// runGit executes git in dir with args (no shell, so no injection through
// metacharacters) and returns stdout. quotePath keeps non-ASCII paths
// readable instead of octal-escaped.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	out, _, err := runGitFull(ctx, dir, args...)
	return out, err
}

// runGitFull is runGit but also returns stderr and the exit code, for callers
// that need to inspect a non-zero exit (merge conflicts, push rejections).
func runGitFull(ctx context.Context, dir string, args ...string) (stdout, stderr string, err error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	full := append([]string{"-c", "core.quotepath=false"}, args...)
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Dir = dir
	// Inherit the environment so signing works: GPG_AGENT_INFO,
	// SSH_AUTH_SOCK, GNUPGHOME and friends must reach git and gpg-agent.
	cmd.Env = os.Environ()

	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err = cmd.Run()
	if err == nil {
		return outBuf.String(), errBuf.String(), nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return outBuf.String(), errBuf.String(), &gitError{args: args, exit: exitErr.ExitCode(), stderr: errBuf.String()}
	}
	return outBuf.String(), errBuf.String(), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
}

// resolveRepo validates path as a git work tree and returns its root, so a
// subdirectory of the repo works. When GIT_MCP_ALLOWED_ROOTS is set
// (os.PathListSeparator-separated), the root must lie within one of them.
func resolveRepo(path string) (string, error) {
	if path == "" {
		return "", errors.New("path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve path: %w", err)
	}
	root, err := runGit(context.Background(), abs, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", fmt.Errorf("%s is not a git work tree: %w", path, err)
	}
	root = strings.TrimSpace(root)

	if allowed := os.Getenv("GIT_MCP_ALLOWED_ROOTS"); allowed != "" {
		ok := false
		for _, a := range filepath.SplitList(allowed) {
			aAbs, err := filepath.Abs(a)
			if err != nil {
				continue
			}
			if root == aAbs || strings.HasPrefix(root, aAbs+string(os.PathSeparator)) {
				ok = true
				break
			}
		}
		if !ok {
			return "", fmt.Errorf("repository %s is outside GIT_MCP_ALLOWED_ROOTS", root)
		}
	}
	return root, nil
}

// readOnlyMode reports whether GIT_MCP_READ_ONLY restricts the server to
// read-only operations. When set, write-only tools are not registered and the
// mode-based tools reject any mode that mutates the repository.
func readOnlyMode() bool {
	switch v := strings.ToLower(strings.TrimSpace(os.Getenv("GIT_MCP_READ_ONLY"))); v {
	case "1", "true", "yes":
		return true
	}
	return false
}

// rejectWriteMode rejects a mutating mode when GIT_MCP_READ_ONLY is set;
// the listed modes stay available.
func rejectWriteMode(mode string, readOnlyModes ...string) error {
	if !readOnlyMode() {
		return nil
	}
	for _, m := range readOnlyModes {
		if mode == m {
			return nil
		}
	}
	return fmt.Errorf("mode %q is unavailable: GIT_MCP_READ_ONLY is set", mode)
}

// rejectFlag guards against flag injection: a value the caller intends as a
// positional (branch, ref, path) must never start with '-'.
func rejectFlag(name, value string) error {
	if strings.HasPrefix(value, "-") {
		return fmt.Errorf("%s %q must not start with '-'", name, value)
	}
	return nil
}

// rejectFlags is rejectFlag over a list.
func rejectFlags(name string, values []string) error {
	for _, v := range values {
		if err := rejectFlag(name, v); err != nil {
			return err
		}
	}
	return nil
}

// signingFlags maps the tri-state sign option onto git flags. nil means
// "no flag at all": git's own config (commit.gpgsign, user.signingkey,
// gpg.format, ...) decides, which is what the other servers get wrong.
// Only an explicit true/false overrides the config for this one call.
func signingFlags(sign *bool, signFlag, noSignFlag string) []string {
	if sign == nil {
		return nil
	}
	if *sign {
		return []string{signFlag}
	}
	return []string{noSignFlag}
}

// signatureStatus returns git's %G? verdict for the commit at rev:
// G good, B bad, U unknown, X expired, Y expired key, R revoked,
// E unverifiable, N no signature.
func signatureStatus(ctx context.Context, dir, rev string) (string, error) {
	out, err := runGit(ctx, dir, "log", "-1", "--format=%G?", rev)
	if err != nil {
		return "", err
	}
	s := strings.TrimSpace(out)
	if s == "" {
		return "N", nil
	}
	return s, nil
}
