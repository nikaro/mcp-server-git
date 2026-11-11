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

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

// binds holds the path translations (--bind / GIT_MCP_BIND): the server runs
// where the repositories actually live, while the calling agent may see them
// under different, container-mounted paths. Tool input paths are mapped
// container→host before any git invocation, so the agent can use its own view
// of the filesystem.
//
// NOTE: only input paths are translated; tool output (git stdout, structured
// results) is never rewritten host→container. Ceiling: git run inside a work
// tree prints repo-relative paths, so outputs are mount-agnostic today; error
// text may echo host-side paths, which still works when echoed back since
// unmapped paths pass through. If output rewriting becomes needed, reverse-map
// bindTo→bindFrom at the runGitFull return site — skip diff/blame *content*,
// where the literal host path can legitimately appear as data.
var binds []pathBind

type pathBind struct{ from, to string }

// setBind adds path translations. specs is a comma-separated list of mounts,
// each "/container[:/host]"; when a host side is omitted it defaults to the
// work-tree root of the server's working directory (the typical case: the
// agent mounts exactly the repository the server was started in).
func setBind(specs string) error {
	for _, spec := range strings.Split(specs, ",") {
		spec = strings.TrimSpace(spec)
		if spec == "" {
			continue
		}
		if err := setBindOne(spec); err != nil {
			return err
		}
	}
	return nil
}

// setBindOne adds a single "/container[:/host]" mount.
func setBindOne(spec string) error {
	container, host, hasHost := strings.Cut(spec, ":")
	if container == "" {
		return fmt.Errorf("invalid --bind %q: empty container path", spec)
	}
	// The container side is the agent's mount point: it must already be
	// absolute, relative paths cannot be resolved in the agent's filesystem.
	container, err := expandHome(container)
	if err != nil {
		return fmt.Errorf("invalid --bind %q: %w", spec, err)
	}
	if !filepath.IsAbs(container) {
		return fmt.Errorf("invalid --bind %q: container path must be absolute", spec)
	}
	if container, err = filepath.Abs(container); err != nil {
		return fmt.Errorf("invalid --bind %q: %w", spec, err)
	}
	switch {
	case hasHost && host != "":
		if host, err = expandHome(host); err != nil {
			return fmt.Errorf("invalid --bind %q: %w", spec, err)
		}
		if host, err = filepath.Abs(host); err != nil {
			return fmt.Errorf("invalid --bind %q: %w", spec, err)
		}
	default:
		root, err := runGit(context.Background(), "", "rev-parse", "--show-toplevel")
		if err == nil {
			host = strings.TrimSpace(root)
		} else {
			// Not inside a repository: fall back to the working directory
			// itself; the per-call work-tree validation then reports why a
			// mapped path is unusable.
			host, _ = os.Getwd()
		}
	}
	binds = append(binds, pathBind{from: container, to: host})
	return nil
}

// serverOptions builds the MCP server options. When path translation is
// active, the instructions announce it so the agent knows to just use its own
// paths. Only agent-side mount points are named: the instructions reach the
// agent's context and must not leak host-side paths.
func serverOptions() *mcp.ServerOptions {
	opts := &mcp.ServerOptions{}
	if len(binds) > 0 {
		roots := make([]string, 0, len(binds))
		for _, b := range binds {
			roots = append(roots, b.from)
		}
		// Multi-line on purpose: clients like pi render the first line alone
		// as the server summary in their system prompt.
		opts.Instructions = "Git MCP server; tool path arguments are transparently translated from the agent's view of the filesystem to the host view.\n" +
			"Mount points: " + strings.Join(roots, ", ") +
			". Always pass paths as you see them; host-side paths are not exposed."
	}
	return opts
}

// translatePath maps an absolute path from the agent's view onto the host
// view. Paths outside every bound mount pass through unchanged, so host-side
// paths keep working when no mount applies to them.
func translatePath(abs string) string {
	for _, b := range binds {
		if abs == b.from || strings.HasPrefix(abs, b.from+string(filepath.Separator)) {
			return b.to + abs[len(b.from):]
		}
	}
	return abs
}

// checkDestination validates where init and clone may create a repository.
// Two constraints apply to the host-side destination: with bind mounts
// configured (an agent running behind a container), it must land inside one
// of them or the caller would create a repository its file tools can never
// see; with GIT_MCP_ALLOWED_ROOTS set, it must additionally stay inside the
// sandbox. Repositories created elsewhere cannot be operated on by
// resolveRepo-bound tools anyway.
func checkDestination(dest string) error {
	if len(binds) > 0 {
		visible := false
		for _, b := range binds {
			if dest == b.to || strings.HasPrefix(dest, b.to+string(filepath.Separator)) {
				visible = true
				break
			}
		}
		if !visible {
			return fmt.Errorf("destination %s is outside the mounts visible to the caller (GIT_MCP_BIND)", dest)
		}
	}
	if allowed := os.Getenv("GIT_MCP_ALLOWED_ROOTS"); allowed != "" {
		for _, a := range filepath.SplitList(allowed) {
			aAbs, err := filepath.Abs(a)
			if err != nil {
				continue
			}
			if dest == aAbs || strings.HasPrefix(dest, aAbs+string(os.PathSeparator)) {
				return nil
			}
		}
		return fmt.Errorf("destination %s is outside GIT_MCP_ALLOWED_ROOTS", dest)
	}
	return nil
}

// expandHome resolves a leading ~ to the user's home directory.
func expandHome(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	return p, nil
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
	abs = translatePath(abs)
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
